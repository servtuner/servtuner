"""LMCache beside vLLM: on Kubernetes a second process in vLLM's own container (placement
container) or a container of its own (placement sidecar, deployer.sidecar); on a host, a process
the host's launcher starts before vLLM (render_host_kv_offload).

The server reaches vLLM's KV cache through the GPU and /dev/shm. In vLLM's container both run from
the target's image, which must carry LMCache: the container's command starts ``lmcache server``,
waits for its frontend, then starts ``vllm serve`` with the target's args; when either process ends
the container ends, so kubelet restarts the pair together and the cache starts empty again.
"""

from __future__ import annotations

import shlex
from collections.abc import Mapping
from dataclasses import dataclass
from typing import Any

from servtuner_api.deployer.base import DeployInputError, LMCacheDisk, LMCacheRenderer
from servtuner_api.managed_targets.fields import (
    SecretKeyRef,
    memory_quantity,
    quantity_value,
    under_registry,
)
from servtuner_api.managed_targets.kv_offload import (
    DEFAULT_SIDECAR_DEVICE_CLASS,
    KV_OFFLOAD_KNOB,
    KV_OFFLOAD_OFF,
    KV_OFFLOAD_ON,
    LMCACHE_HTTP_PORT,
    LMCACHE_KNOB_PREFIX,
    LMCACHE_PORT,
    KvOffloadSpec,
    default_sidecar_image,
)
from servtuner_api.managed_targets.spec import HostTargetSpec, ManagedTargetSpec
from servtuner_api.version import DEV_VERSION

# LMCache's request port is bound to the pod's loopback: only vLLM, in the same container or in
# the same pod (whose containers share one network namespace), connects to it.
LMCACHE_SERVER_URL = f"tcp://127.0.0.1:{LMCACHE_PORT}"


# The container port name of LMCache's frontend, on the Service and the scrape.
LMCACHE_PORT_NAME = "lmcache"


LMCACHE_KEY_MOUNT = "/etc/servtuner/lmcache"


LMCACHE_KEY_FILE = f"{LMCACHE_KEY_MOUNT}/api-key"


# The knobs LMCache will not start without, and the one the spec sets: the memory tier's size.
MEMORY_TIER_KNOB = "lmcache.l1_size_gb"


EVICTION_POLICY_KNOB = "lmcache.eviction_policy"


# LMCache requires an eviction policy and has no default; LRU is the plain one.
DEFAULT_EVICTION_POLICY = "LRU"


# Bytes of memory the LMCache server needs beyond its memory tier: its Python runtime, torch and
# its CUDA context. An allowance until a managed run measures it: unmeasured in vLLM's container
# and in a sidecar's alike, so both layouts count the same.
LMCACHE_OVERHEAD_BYTES = 2 * 1024**3


# --l1-size-gb is in GiB: LMCache allocates size_gb * 1024**3 bytes.
GIB = 1024**3


# The share of the memory tier in use at which LMCache starts evicting
# (--eviction-trigger-watermark's default, which servtuner leaves as it is).
LMCACHE_EVICTION_WATERMARK = 0.8


# Where a Kubernetes server's disk tier lives: an emptyDir, so every pod starts with it empty.
LMCACHE_DISK_MOUNT = "/var/cache/lmcache"
LMCACHE_DISK_VOLUME = "lmcache-disk"


# The emptyDir's size limit over the disk tier: LMCache evicts once a second after its usage passes
# the watermark, and a live check under heavy reuse saw it reach 0.98 of the cap between passes;
# writes in flight and the adapter's temporary files sit on top. A volume past its limit evicts the
# pod, so the limit leaves a quarter more.
LMCACHE_DISK_HEADROOM = 1.25


def kv_offload_disk_limit(disk_tier_gb: float) -> str:
    """The emptyDir sizeLimit of a disk tier of this many GB (GiB)."""
    return memory_quantity(disk_tier_gb * GIB * LMCACHE_DISK_HEADROOM)


def kv_offload_server_bytes(memory_tier_gb: float) -> float:
    """The LMCache server's memory: its memory tier and its overhead. A sidecar's container asks
    for this much."""
    return memory_tier_gb * GIB + LMCACHE_OVERHEAD_BYTES


def kv_offload_container_bytes(vllm_bytes: float, memory_tier_gb: float) -> float:
    """The container's memory with LMCache in it: vLLM's own and the server's."""
    return vllm_bytes + kv_offload_server_bytes(memory_tier_gb)


# The flags servtuner sets on the server: where it listens and its key. The catalog refuses each
# of them as a knob.
OWNED_SERVER_ARGS = (
    "--host=127.0.0.1",
    f"--port={LMCACHE_PORT}",
    "--http-host=0.0.0.0",
    f"--http-port={LMCACHE_HTTP_PORT}",
    f"--api-key-file={LMCACHE_KEY_FILE}",
)


# How long the server may take to answer /healthcheck: it allocates and pins its memory tier
# first, which takes minutes for a large tier. Inside the startup probe's 30 minutes.
LMCACHE_BOOT_SECONDS = 600


# The health check: python3, which every vLLM image has, with no proxy, since a target's env may set
# one for Hugging Face and the frontend is on the pod's loopback.
HEALTH_CHECK = (
    "import sys, urllib.request;"
    " urllib.request.build_opener(urllib.request.ProxyHandler({})).open(sys.argv[1], timeout=2)"
)


# The container's entrypoint, in bash, which vLLM's images carry. It runs the server with the args
# quoted in, waits for /healthcheck (open without the key), then runs vllm serve with the
# container's args ("$@"), and watches both: when either ends, it stops the other and the
# container ends with the status of the one that ended first, so a boot failure keeps its code
# (a server that ends with 0 is still a failure). A frontend that never answers ends the
# container with the last check's error. SIGTERM reaches both, and vLLM never starts after it.
# The watch polls each second: wait -n misses a process bash has already reaped.
ENTRYPOINT = """\
lmcache server {server_args} &
lmcache_pid=$!
vllm_pid=
terminating=
trap 'terminating=1; kill -TERM $lmcache_pid $vllm_pid 2>/dev/null' TERM INT
deadline=$(( SECONDS + {boot_seconds} ))
until error=$(python3 -c {health_check} {health_url} 2>&1); do
  checked=$?
  if [[ -n $terminating ]]; then
    wait
    exit 143
  fi
  if ! kill -0 "$lmcache_pid" 2>/dev/null; then
    wait "$lmcache_pid"
    status=$?
    echo "servtuner: the LMCache server exited (status $status) before its frontend answered" >&2
    exit $(( status == 0 ? 1 : status ))
  fi
  if (( checked == 127 || SECONDS >= deadline )); then
    echo "servtuner: LMCache's frontend did not answer within {boot_seconds} s: $error" >&2
    kill -TERM "$lmcache_pid" 2>/dev/null
    wait
    exit 1
  fi
  sleep 1
done
if [[ -n $terminating ]]; then
  wait
  exit 143
fi
vllm serve "$@" &
vllm_pid=$!
while kill -0 "$lmcache_pid" 2>/dev/null && kill -0 "$vllm_pid" 2>/dev/null; do
  sleep 1 &
  wait $!
done
ended=$vllm_pid
if kill -0 "$vllm_pid" 2>/dev/null; then
  ended=$lmcache_pid
  echo "servtuner: the LMCache server exited while vLLM ran; stopping vLLM" >&2
fi
wait "$ended"
status=$?
if [[ $ended == "$lmcache_pid" && -z $terminating ]] && (( status == 0 )); then
  status=1
fi
kill -TERM "$lmcache_pid" "$vllm_pid" 2>/dev/null
wait
exit "$status"
"""


# $0 of the entrypoint, as ps and the log show it.
ENTRYPOINT_NAME = "servtuner-vllm-lmcache"

# vLLM with LMCache as each release publishes it, tagged with the release's version
# (docker-bake.hcl vllm-lmcache, .github/workflows/release.yml); a site registry keeps the path.
RELEASED_IMAGE = "ghcr.io/servtuner/servtuner-vllm-lmcache"


def released_image(version: str, registry: str | None) -> str | None:
    """This release's vLLM with LMCache image, under the install's registry when it has one (as
    global.imageRegistry names images: it replaces ghcr.io); None for a build no release stamped,
    which has no published image."""
    if version == DEV_VERSION:
        return None
    return under_registry(f"{RELEASED_IMAGE}:{version}", registry)


@dataclass(frozen=True)
class KvOffloadSidecar:
    """LMCache in a container of its own: its image, and the DRA device class of the GPU claim
    its container and vLLM's share."""

    image: str
    device_class: str


@dataclass(frozen=True)
class KvOffloadPod:
    """What LMCache adds to vLLM's pod: the server's args (servtuner's then the knobs'), the
    memory of the container it runs in (in vLLM's, vLLM's own with the tier and the server's
    overhead; in a sidecar, the tier and the overhead), and the frontend's key."""

    server_args: list[str]
    memory: str
    api_key: SecretKeyRef
    # The disk tier's emptyDir sizeLimit; None without a disk tier.
    disk_size_limit: str | None = None
    # Where LMCache runs: None in vLLM's container.
    sidecar: KvOffloadSidecar | None = None

    def command(self) -> list[str]:
        script = ENTRYPOINT.format(
            server_args=shlex.join(self.server_args),
            boot_seconds=LMCACHE_BOOT_SECONDS,
            health_check=shlex.quote(HEALTH_CHECK),
            health_url=shlex.quote(f"http://127.0.0.1:{LMCACHE_HTTP_PORT}/healthcheck"),
        )
        return ["bash", "-c", script, ENTRYPOINT_NAME]


def with_offload_choice[AnySpecT: ManagedTargetSpec | HostTargetSpec](
    spec: AnySpecT, knobs: Mapping[str, Any]
) -> tuple[AnySpecT, dict[str, Any]]:
    """The spec and knobs one deploy uses, after the kv_offload knob: none deploys the target
    without KV offload (its LMCache knobs dropped), lmcache as its spec has it. Without the knob,
    both are unchanged."""
    rest = {name: value for name, value in knobs.items() if name != KV_OFFLOAD_KNOB}
    choice = knobs.get(KV_OFFLOAD_KNOB)
    if choice is None or choice == KV_OFFLOAD_ON:
        if choice == KV_OFFLOAD_ON and spec.kv_offload is None:
            raise DeployInputError(
                [
                    f"knob {KV_OFFLOAD_KNOB}={KV_OFFLOAD_ON}: this target has no kv_offload in its"
                    " spec"
                ]
            )
        return spec, rest
    if choice != KV_OFFLOAD_OFF:
        raise DeployInputError(
            [f"knob {KV_OFFLOAD_KNOB} is {KV_OFFLOAD_ON} or {KV_OFFLOAD_OFF}, not {choice!r}"]
        )
    rest = {name: value for name, value in rest.items() if not name.startswith(LMCACHE_KNOB_PREFIX)}
    return spec.model_copy(update={"kv_offload": None}), rest


def split_knobs(knobs: Mapping[str, Any]) -> tuple[dict[str, Any], dict[str, Any]]:
    """A knob set as vLLM's knobs and LMCache's."""
    server = {
        name: value for name, value in knobs.items() if not name.startswith(LMCACHE_KNOB_PREFIX)
    }
    lmcache = {name: value for name, value in knobs.items() if name.startswith(LMCACHE_KNOB_PREFIX)}
    return server, lmcache


def render_kv_offload(
    spec: ManagedTargetSpec,
    lmcache_knobs: Mapping[str, Any],
    render: LMCacheRenderer | None,
    image_registry: str | None = None,
) -> tuple[KvOffloadPod, list[str]]:
    """LMCache's part of a deploy: the pod's additions, and the vLLM args for its connector. A
    sidecar with no image runs the default under the install's registry."""
    assert spec.kv_offload is not None and spec.kv_offload.api_key is not None  # the spec's rules
    if render is None:
        raise DeployInputError(["this servtuner cannot render LMCache's flags: no bench binary"])
    knobs = _offload_knobs(spec.kv_offload, lmcache_knobs)
    disk_gb = spec.kv_offload.disk_tier_gb
    disk = LMCacheDisk(LMCACHE_DISK_MOUNT, disk_gb) if disk_gb is not None else None
    rendered = render(knobs, LMCACHE_SERVER_URL, disk)
    # The catalog checked the tier's type and range.
    tier_gb = float(knobs[MEMORY_TIER_KNOB])
    sidecar: KvOffloadSidecar | None = None
    if spec.kv_offload.placement == "sidecar":
        sidecar = KvOffloadSidecar(
            spec.kv_offload.sidecar_image or default_sidecar_image(image_registry),
            spec.kv_offload.device_class or DEFAULT_SIDECAR_DEVICE_CLASS,
        )
        memory = memory_quantity(kv_offload_server_bytes(tier_gb))
    else:
        memory = memory_quantity(kv_offload_container_bytes(quantity_value(spec.memory), tier_gb))
    pod = KvOffloadPod(
        [*OWNED_SERVER_ARGS, *rendered.server_args],
        memory,
        spec.kv_offload.api_key,
        kv_offload_disk_limit(disk_gb) if disk_gb is not None else None,
        sidecar,
    )
    return pod, rendered.vllm_args


def _offload_knobs(kv_offload: KvOffloadSpec, lmcache_knobs: Mapping[str, Any]) -> dict[str, Any]:
    """The knobs LMCache starts with: the spec's memory tier and LRU, which a knob overrides."""
    return {
        MEMORY_TIER_KNOB: kv_offload.memory_tier_gb,
        EVICTION_POLICY_KNOB: DEFAULT_EVICTION_POLICY,
        **lmcache_knobs,
    }


def render_host_kv_offload(
    spec: HostTargetSpec, lmcache_knobs: Mapping[str, Any], render: LMCacheRenderer | None
) -> tuple[dict[str, Any], list[str]]:
    """LMCache's part of a host deploy: the launcher's kv_offload request, and the vLLM args for
    its connector. LMCache's request port is on the host's loopback (vLLM is its only client).
    Its frontend opens on the host's network when servtuner has the key the launcher gives it
    (kv_offload api_key), so bench and Prometheus read it from off the host; the launcher refuses
    that without its own key. Otherwise the frontend stays on loopback."""
    assert spec.kv_offload is not None
    if render is None:
        raise DeployInputError(["this servtuner cannot render LMCache's flags: no bench binary"])
    port = spec.kv_offload.port or LMCACHE_PORT
    http_port = spec.kv_offload.http_port or LMCACHE_HTTP_PORT
    rendered = render(_offload_knobs(spec.kv_offload, lmcache_knobs), f"tcp://127.0.0.1:{port}")
    owned = [
        "--host=127.0.0.1",
        f"--port={port}",
        f"--http-host={'0.0.0.0' if spec.kv_offload.api_key is not None else '127.0.0.1'}",
        f"--http-port={http_port}",
    ]
    request: dict[str, Any] = {"args": [*owned, *rendered.server_args], "env": {}}
    # The launcher keeps the disk tier in a directory of its own and adds the adapter itself: a
    # request never names a path on the host.
    if spec.kv_offload.disk_tier_gb is not None:
        request["disk_tier_gb"] = spec.kv_offload.disk_tier_gb
    return request, rendered.vllm_args
