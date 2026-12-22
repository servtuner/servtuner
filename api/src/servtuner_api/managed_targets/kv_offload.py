"""The KV offload layer of a managed target: LMCache beside vLLM, where it runs, and the checks its
settings and knobs pass."""

from __future__ import annotations

from collections.abc import Mapping, Sequence
from typing import TYPE_CHECKING, Any, Literal

from pydantic import BaseModel, ConfigDict, Field, field_validator, model_validator

from servtuner_api.managed_targets.fields import (
    DNS_SUBDOMAIN,
    HOST_CREDENTIAL_ON_UPDATE,
    IMAGE,
    MAX_DNS_SUBDOMAIN,
    SecretKeyRef,
    pinned_image,
    under_registry,
)

# Types only: the specs hold a KvOffloadSpec, so the checks below tell them apart by placement.
if TYPE_CHECKING:
    from servtuner_api.managed_targets.spec import HostTargetSpec, ManagedTargetSpec

# LMCache's HTTP frontend beside vLLM (lmcache server --http-port, its default): its metrics and
# the pages the snapshot reads. Its request port stays on the pod's loopback.
LMCACHE_HTTP_PORT = 8080
# LMCache's request port: lmcache server's --port default, which vLLM's connector reaches.
LMCACHE_PORT = 5555


# The largest memory tier a target may ask for, in GB (LMCache's --l1-size-gb, GiB): far above any
# one host's RAM, so only a typo is refused here; the launcher checks the host's free memory.
MAX_KV_OFFLOAD_GB = 4096


# With a KV offload layer, servtuner renders vLLM's connector (--kv-transfer-config) itself, and
# vLLM refuses --num-gpu-blocks-override beside it (LMCache needs the KV cache sized from measured
# memory).
KV_TRANSFER_CONFIG_FLAG = "--kv-transfer-config"
KV_OFFLOAD_OWNED_FLAGS = frozenset({KV_TRANSFER_CONFIG_FLAG, "--num-gpu-blocks-override"})


# LMCache reports anonymous usage statistics unless this is set; the deployer sets it to 1.
LMCACHE_NO_TRACKING_ENV = "DO_NOT_TRACK"


# Where vLLM's LMCache connector reads the key it sends: the server's --api-key-file guards the
# request port the connector talks to as well as the frontend, and refuses a connector without it.
# The deployer points it at the server's own key file.
LMCACHE_KEY_FILE_ENV = "LMCACHE_API_KEY_FILE"


# The variables servtuner owns beside a KV offload layer, so a target's env may not set them: the
# two the deployer sets, and LMCache's other key sources (LMCACHE_API_KEY and the legacy HTTP
# pair), since the connector refuses to start when it finds more than one key.
KV_OFFLOAD_OWNED_ENV = frozenset(
    {
        LMCACHE_NO_TRACKING_ENV,
        LMCACHE_KEY_FILE_ENV,
        "LMCACHE_API_KEY",
        "LMCACHE_HTTP_API_KEY",
        "LMCACHE_HTTP_API_KEY_FILE",
    }
)


# Where LMCache runs on a Kubernetes target: in vLLM's own container (container, the default and
# the layout of targets saved before the choice existed), or in a container of its own in vLLM's
# pod (sidecar), from LMCache's image, sharing vLLM's GPUs through a DRA device class.
KvOffloadPlacement = Literal["container", "sidecar"]


# The sidecar's defaults: the NVIDIA DRA driver's device class for whole GPUs, and the LMCache
# image the sidecar layout was verified with (under the install's registry: default_sidecar_image).
DEFAULT_SIDECAR_DEVICE_CLASS = "gpu.nvidia.com"
DEFAULT_SIDECAR_IMAGE = "lmcache/standalone:v0.5.8"


def default_sidecar_image(registry: str | None) -> str:
    """The image a sidecar runs when kv_offload names none: LMCache's, under the install's
    registry, where an air-gapped install's archive puts it."""
    return under_registry(DEFAULT_SIDECAR_IMAGE, registry)


# The only transfer path between vLLM and a sidecar: the server pulls vLLM's KV cache through
# device handles over the shared /dev/shm. engine_driven (and auto, which accepts it) is not the
# sidecar's: only lmcache_driven was verified across two containers.
SIDECAR_TRANSFER_MODE = "lmcache_driven"


# Why the sidecar layout pins each knob below.
_SIDECAR_TRANSFER_REASON = f"KV moves {SIDECAR_TRANSFER_MODE} between its two containers"
_SIDECAR_ISOLATED_REASON = (
    "isolated IPC fails across two containers: it cannot open the KV cache vLLM's memory"
    " allocator hands over"
)


# LMCache's knobs the sidecar layout pins: the values each accepts, and why. Both transfer mode
# knobs (the server's and the connector's) lmcache_driven, and isolated IPC off on both sides.
# An absent connector transfer mode (its default, auto) is accepted: auto resolves to
# lmcache_driven on CUDA. An explicit auto is refused all the same, to keep the rule strict.
SIDECAR_KNOB_VALUES: dict[str, tuple[frozenset[str | int | float | bool], str]] = {
    "lmcache.supported_transfer_mode": (
        frozenset({SIDECAR_TRANSFER_MODE}),
        _SIDECAR_TRANSFER_REASON,
    ),
    "lmcache.mp.mp_transfer_mode": (frozenset({SIDECAR_TRANSFER_MODE}), _SIDECAR_TRANSFER_REASON),
    "lmcache.isolated_ipc": (frozenset({False}), _SIDECAR_ISOLATED_REASON),
    "lmcache.mp.isolated_ipc": (frozenset({False}), _SIDECAR_ISOLATED_REASON),
}


class KvOffloadSpec(BaseModel):
    """A KV offload layer beside vLLM: an LMCache server and its memory tier. On Kubernetes the
    server runs in vLLM's own container (placement container), from the target's image, which
    must carry LMCache: it reaches vLLM's KV cache through the GPU and /dev/shm the two share; or
    in a container of its own beside vLLM's (placement sidecar). Every deployment starts its cache
    empty.
    """

    model_config = ConfigDict(extra="forbid")

    kind: Literal["lmcache"] = "lmcache"
    # Kubernetes only: where LMCache runs. A change of a deployed target redeploys it.
    placement: KvOffloadPlacement = "container"
    # A sidecar's: the DRA device class its claim names, which gives vLLM's and LMCache's
    # containers the same GPUs (default DEFAULT_SIDECAR_DEVICE_CLASS), and LMCache's image
    # (default default_sidecar_image: DEFAULT_SIDECAR_IMAGE under the install's registry).
    device_class: str | None = Field(
        default=None, pattern=DNS_SUBDOMAIN, max_length=MAX_DNS_SUBDOMAIN
    )
    sidecar_image: str | None = Field(default=None, pattern=IMAGE, max_length=512)
    # The memory tier, in GB of host RAM LMCache pins (--l1-size-gb); a knob
    # (lmcache.l1_size_gb) overrides it for one deploy.
    memory_tier_gb: float = Field(gt=0, le=MAX_KV_OFFLOAD_GB)
    # An optional disk tier behind it, in GB (GiB) of disk LMCache keeps (its fs_native adapter,
    # capped, with LRU eviction). Kubernetes: an emptyDir on the node's disk; a host: a directory
    # the launcher owns. Either starts empty at every deployment, as the memory tier does.
    disk_tier_gb: float | None = Field(default=None, gt=0, le=MAX_KV_OFFLOAD_GB)
    # The key of LMCache's HTTP frontend (lmcache server --api-key-file). Kubernetes: a Secret in
    # the managed namespace, required: the frontend listens on the pod's network for Prometheus
    # and bench, and without a key anyone who reaches the pod could change the cache. A host: a
    # copy of the key its launcher gives LMCache (servtuner launcher --lmcache-api-key-file; the
    # lmcache_api_key credential). With it the frontend opens on the host's network, so bench reads
    # it and runs can be tuned; without it the frontend stays on the host's loopback.
    api_key: SecretKeyRef | None = Field(default=None, description=HOST_CREDENTIAL_ON_UPDATE)
    # A host: the ports LMCache listens on (its request port on loopback, which vLLM's connector
    # reaches, and its HTTP frontend), when the defaults (5555, 8080) are taken there.
    # On Kubernetes they are the pod's own and fixed.
    port: int | None = Field(default=None, ge=1, le=65535)
    http_port: int | None = Field(default=None, ge=1, le=65535)

    @field_validator("sidecar_image")
    @classmethod
    def _pinned(cls, image: str | None) -> str | None:
        return None if image is None else pinned_image(image)

    @model_validator(mode="after")
    def _sidecar_settings(self) -> KvOffloadSpec:
        if self.placement != "sidecar" and (
            self.device_class is not None or self.sidecar_image is not None
        ):
            raise ValueError(
                "device_class and sidecar_image are for placement sidecar: in vLLM's container"
                " LMCache runs from the target's image on vLLM's GPUs"
            )
        return self


# Why a host target with kv_offload and no LMCache key cannot be tuned: its frontend stays on the
# host's loopback, so its runs carry no LMCache series and its advisor has nothing to read.
KV_OFFLOAD_NOT_TUNED_ON_HOST = (
    "a host target with kv_offload needs LMCache's key to be tuned: without it LMCache's"
    " frontend stays on the host's loopback, so the runs give its advisor nothing to read."
    " Start the launcher with --lmcache-api-key-file and give servtuner the same key"
    " (PUT /managed-targets/{id}/credentials/lmcache_api_key)"
)

# The prefix of LMCache's knobs: its server's lmcache.<flag> and its connector's lmcache.mp.<key>.
LMCACHE_KNOB_PREFIX = "lmcache."

# The knob that turns a target's KV offload on or off for one deploy (a tuning session's A/B),
# and its values: on as the spec has it, or off.
KV_OFFLOAD_KNOB = "kv_offload"
KV_OFFLOAD_ON, KV_OFFLOAD_OFF = "lmcache", "none"


def space_knob_names(space: Mapping[str, Any]) -> list[str]:
    """The knobs a search space names, tuned then fixed. servtuner propose checks its shape later,
    so anything else in it is left to that."""
    knobs, base = space.get("knobs"), space.get("base")
    tuned = knobs if isinstance(knobs, list) else []
    names = [str(knob.get("name", "")) for knob in tuned if isinstance(knob, dict)]
    return names + ([str(name) for name in base] if isinstance(base, dict) else [])


def kv_offload_session_problem(
    spec: ManagedTargetSpec | HostTargetSpec, space: Mapping[str, Any]
) -> str | None:
    """Why a tuning session cannot tune this target with this space, as far as KV offload goes:
    a host's LMCache needs its key, and LMCache knobs need a target that runs LMCache."""
    if spec.placement == "host" and spec.kv_offload is not None and spec.kv_offload.api_key is None:
        return KV_OFFLOAD_NOT_TUNED_ON_HOST
    names = space_knob_names(space)
    lmcache = sorted(
        {name for name in names if name.startswith(LMCACHE_KNOB_PREFIX) or name == KV_OFFLOAD_KNOB}
    )
    if lmcache and spec.kv_offload is None:
        return (
            f"the search space tunes LMCache ({', '.join(lmcache)}), but the target has no"
            " kv_offload: add one to its spec, or drop those knobs"
        )
    if spec.kv_offload is not None and spec.kv_offload.placement == "sidecar":
        pinned = sorted(set(names) & SIDECAR_KNOB_VALUES.keys())
        if pinned:
            return (
                f"the search space tunes {', '.join(pinned)}, which kv_offload placement sidecar"
                f" pins ({SIDECAR_TRANSFER_MODE} transfer, no isolated IPC): drop those knobs"
            )
    return None


def sidecar_knob_problems(knobs: Mapping[str, Any]) -> list[str]:
    """Why these LMCache knobs cannot run with kv_offload placement sidecar: only lmcache_driven
    transfer without isolated IPC works across two containers."""
    return [
        f"knob {name}={knobs[name]!r}: kv_offload placement sidecar takes only"
        f" {' or '.join(sorted(map(repr, allowed)))} ({reason})"
        for name, (allowed, reason) in SIDECAR_KNOB_VALUES.items()
        if name in knobs and knobs[name] not in allowed
    ]


def lmcache_port_clash(spec: HostTargetSpec) -> str | None:
    """Why LMCache's ports on the host clash with vLLM's or each other, or None. Checked on save
    and at deploy, never when a stored target is read: one saved before the check must still
    list, show and delete."""
    if spec.kv_offload is None:
        return None
    ports = [
        spec.port,
        spec.kv_offload.port or LMCACHE_PORT,
        spec.kv_offload.http_port or LMCACHE_HTTP_PORT,
    ]
    if len(set(ports)) == len(ports):
        return None
    return (
        f"vLLM's port {spec.port} and LMCache's ports ({ports[1]} for requests, {ports[2]} for "
        "its frontend) must differ: set kv_offload port or http_port"
    )


def placement_moved(
    current: ManagedTargetSpec | HostTargetSpec, new: ManagedTargetSpec | HostTargetSpec
) -> bool:
    """Whether a spec change moves LMCache between vLLM's container and a sidecar: only between
    two Kubernetes specs, the one kind that has the choice."""
    return (
        current.placement == "kubernetes"
        and new.placement == "kubernetes"
        and current.kv_offload is not None
        and new.kv_offload is not None
        and current.kv_offload.placement != new.kv_offload.placement
    )


def deployed_with_offload(args: Sequence[str]) -> bool:
    """Whether a deployment's vLLM args connect it to LMCache: what was deployed, which the
    kv_offload knob may have turned off whatever the spec says."""
    return any(arg.split("=", 1)[0] == KV_TRANSFER_CONFIG_FLAG for arg in args)


def checked_kv_offload(server: str, kv_offload: KvOffloadSpec | None, flags: list[str]) -> None:
    """A KV offload layer runs beside vLLM only, and its connector flags are servtuner's."""
    if kv_offload is None:
        return
    if server != "vllm":
        raise ValueError("kv_offload runs beside vLLM only")
    owned = sorted({flag.split("=", 1)[0] for flag in flags} & KV_OFFLOAD_OWNED_FLAGS)
    if owned:
        raise ValueError(
            f"with kv_offload, servtuner sets {', '.join(owned)} itself, or vLLM refuses it"
        )
