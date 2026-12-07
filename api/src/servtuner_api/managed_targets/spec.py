"""The managed target template: what is stored, and the checks it passes."""

from __future__ import annotations

import math
import re
from collections.abc import Mapping, Sequence
from typing import Annotated, Any, Literal

from pydantic import (
    BaseModel,
    ConfigDict,
    Discriminator,
    Field,
    Tag,
    TypeAdapter,
    field_validator,
    model_validator,
)

# A DNS label: Kubernetes object names, namespaces and the Service host.
DNS_LABEL = r"^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$"


# A Kubernetes quantity such as 8, 500m, 32Gi or 200G.
QUANTITY = r"^[0-9]+(\.[0-9]+)?(m|k|M|G|T|P|E|Ki|Mi|Gi|Ti|Pi|Ei)?$"


# Kubernetes quantity suffixes as multipliers: decimal (k = 1000), binary (Ki = 1024), milli.
QUANTITY_FACTORS = {
    "m": 1e-3,
    "": 1,
    **{suffix: 1000**power for power, suffix in enumerate("kMGTPE", start=1)},
    **{f"{suffix}i": 1024**power for power, suffix in enumerate("KMGTPE", start=1)},
}


def quantity_value(quantity: str) -> float:
    """A Kubernetes quantity (matching QUANTITY) as a plain number: "16Gi" is 16 * 1024**3."""
    number = re.match(r"^[0-9]+(\.[0-9]+)?", quantity)
    assert number is not None
    return float(number.group(0)) * QUANTITY_FACTORS[quantity[number.end() :]]


def cpu_quantity(cores: float) -> str:
    """Cores as Kubernetes writes them: whole cores plainly, else millicores (bench's sizing
    package writes its patches the same way)."""
    if cores == int(cores):
        return str(int(cores))
    return f"{round(cores * 1000)}m"


# Binary units, largest first: a memory quantity takes the largest one that divides it.
MEMORY_UNITS = (("Gi", 1024**3), ("Mi", 1024**2), ("Ki", 1024))


def memory_quantity(size: float) -> str:
    """Bytes in the largest binary unit that divides them, as bench's sizing package writes them."""
    whole = math.ceil(size)
    for suffix, unit in MEMORY_UNITS:
        if whole % unit == 0:
            return f"{whole // unit}{suffix}"
    return str(whole)


# An image with a tag or a digest. "latest" is refused separately: runs must
# record what actually ran, and a moving tag cannot say.
IMAGE = (
    r"^[a-z0-9][a-z0-9._/:-]*[a-z0-9](:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(@sha256:[a-f0-9]{64})?$"
)


# The port vLLM serves on in every managed Deployment.
SERVING_PORT = 8000

# LMCache's HTTP frontend beside vLLM (lmcache server --http-port, its default): its metrics and
# the pages the snapshot reads. Its request port stays on the pod's loopback.
LMCACHE_HTTP_PORT = 8080
# LMCache's request port: lmcache server's --port default, which vLLM's connector reaches.
LMCACHE_PORT = 5555


# The label that ties every object of a managed target together (and nothing else).
MANAGED_TARGET_LABEL = "servtuner.dev/managed-target"


# The run label naming the managed target a run measured (its id, lower case like the session
# label): New run's Benchmark and tuning sessions set it, and the target's page lists by it.
MANAGED_TARGET_RUN_LABEL = "servtuner.managed-target"


MAX_DESCRIPTION = 500


MAX_GPUS = 8  # one node: multi-node serving is out of scope


# An environment variable name, as POSIX shells spell one.
ENV_NAME = r"^[A-Za-z_][A-Za-z0-9_]*$"


# Variables the deployer sets itself (the model cache and the token Secret).
SERVTUNER_OWNED_ENV = frozenset(
    {
        "HF_HOME",
        "HF_TOKEN",
        "HF_ENDPOINT",
        "HF_HUB_OFFLINE",
        "AWS_ENDPOINT_URL",
        "AWS_ACCESS_KEY_ID",
        "AWS_SECRET_ACCESS_KEY",
        "AWS_EC2_METADATA_DISABLED",
        "RUNAI_STREAMER_S3_USE_VIRTUAL_ADDRESSING",
    }
)


# Flags the deployer sets itself, so a base flag may not: the model and where it
# is served, the cache path, and the transport. bench's servtunerOwnedFields
# (target/catalog.go) keeps the same flags from being knobs.
SERVTUNER_OWNED_FLAGS = frozenset(
    {
        "--model",
        "--served-model-name",
        "--host",
        "--port",
        "--download-dir",
        "--ssl-keyfile",
        "--ssl-certfile",
        "--ssl-ca-certs",
        "--ssl-cert-reqs",
        "--enable-ssl-refresh",
    }
)


# What a PUT does with a host target's credential slot (ManagedTargetService.update).
HOST_CREDENTIAL_ON_UPDATE = (
    "On a host target, a credential: on PUT, leaving it out keeps the stored one; null removes it."
)


class SecretKeyRef(BaseModel):
    """A key of a Secret in the managed namespace, by name only (root rule 4)."""

    model_config = ConfigDict(extra="forbid")

    name: str = Field(pattern=DNS_LABEL)
    key: str = Field(min_length=1, max_length=253)


class Toleration(BaseModel):
    """A pod toleration, as Kubernetes spells it (camelCase tolerationSeconds included)."""

    model_config = ConfigDict(extra="forbid")

    key: str | None = None
    operator: Literal["Exists", "Equal"] = "Equal"
    value: str | None = None
    effect: Literal["NoSchedule", "PreferNoSchedule", "NoExecute"] | None = None
    # How long a NoExecute taint is tolerated before eviction; Kubernetes' own name (a negative
    # value means zero there, so it is taken as given).
    tolerationSeconds: int | None = None  # noqa: N815

    @model_validator(mode="before")
    @classmethod
    def _without_a_value_for_exists(cls, data: Any) -> Any:
        # The API server refuses Exists with a value, and an earlier servtuner stored such
        # tolerations without complaint: dropping the value keeps what Exists means and lets those
        # stored servers load, deploy and be edited.
        if isinstance(data, dict) and data.get("operator") == "Exists" and data.get("value"):
            return {key: value for key, value in data.items() if key != "value"}
        return data

    @model_validator(mode="after")
    def _as_kubernetes_accepts(self) -> Toleration:
        # The API server refuses it, and would fail every pod created with it. None is stored: the
        # field was refused until it was added.
        if self.tolerationSeconds is not None and self.effect != "NoExecute":
            raise ValueError("tolerationSeconds applies to effect NoExecute only")
        return self


class ModelCache(BaseModel):
    """The PVC that keeps the weights across restarts (HF_HOME), so a restart downloads nothing."""

    model_config = ConfigDict(extra="forbid")

    size: str = Field(pattern=QUANTITY)
    storage_class: str | None = Field(default=None, pattern=DNS_LABEL)


class HubModel(BaseModel):
    """Download the weights from Hugging Face into the model cache (the default)."""

    model_config = ConfigDict(extra="forbid")

    kind: Literal["hub"] = "hub"


class MirrorModel(BaseModel):
    """Download them from an internal Hugging Face mirror instead (HF_ENDPOINT)."""

    model_config = ConfigDict(extra="forbid")

    kind: Literal["mirror"]
    endpoint: str = Field(pattern=r"^https?://\S+$", max_length=512)


class PvcModel(BaseModel):
    """Read them from a claim the operator seeded with a model archive, and never download
    (HF_HUB_OFFLINE=1). servtuner never deletes the claim."""

    model_config = ConfigDict(extra="forbid")

    kind: Literal["pvc"]
    claim: str = Field(pattern=DNS_LABEL)


class ObjectStoreCredentials(BaseModel):
    """A Secret holding the store's access keys, by key name; never a value."""

    model_config = ConfigDict(extra="forbid")

    name: str = Field(pattern=DNS_LABEL)
    access_key_id_key: str = Field(default="access_key_id", min_length=1, max_length=253)
    secret_access_key_key: str = Field(default="secret_access_key", min_length=1, max_length=253)


class ObjectStoreModel(BaseModel):
    """Stream the weights from an object store someone else filled: vLLM's Run:ai
    Model Streamer reads safetensors from s3://, gs:// or az:// straight into GPU memory
    (--load-format runai_streamer, in the stock vllm-openai image). Without credentials vLLM uses
    the pod's own identity (EKS Pod Identity, IRSA, GKE Workload Identity)."""

    model_config = ConfigDict(extra="forbid")

    kind: Literal["object_store"]
    uri: str = Field(pattern=r"^(s3|gs|az)://[^/\s]+(/\S*)?$", max_length=1024)
    # An S3-compatible store (RustFS, Ceph RGW, MinIO, …): path-style addressing, no EC2 metadata.
    endpoint: str | None = Field(default=None, pattern=r"^https?://\S+$", max_length=512)
    credentials: ObjectStoreCredentials | None = None

    @model_validator(mode="after")
    def _s3_options(self) -> ObjectStoreModel:
        if not self.uri.startswith("s3://") and (self.endpoint or self.credentials):
            raise ValueError(
                "endpoint and credentials apply to s3:// only; gs:// and az:// use pod identity"
            )
        return self


ModelSource = Annotated[
    HubModel | MirrorModel | PvcModel | ObjectStoreModel, Field(discriminator="kind")
]


class IssuerRef(BaseModel):
    """The cert-manager issuer of the target's own certificate."""

    model_config = ConfigDict(extra="forbid")

    kind: Literal["Issuer", "ClusterIssuer"]
    name: str = Field(min_length=1, max_length=253)
    group: str = "cert-manager.io"


class PlainTransport(BaseModel):
    """Plain HTTP (the default): no TLS from vLLM. Use it where a mesh or an encrypted network
    encrypts the hop, or for local testing."""

    model_config = ConfigDict(extra="forbid")

    enabled: Literal[False] = False


class TlsTransport(BaseModel):
    """vLLM serves TLS with the target's own certificate: from a cert-manager issuer, or a
    kubernetes.io/tls Secret only this target uses. Client certificates are not offered yet
    (client_auth is none), so the shape can take them later without changing."""

    model_config = ConfigDict(extra="forbid")

    enabled: Literal[True]
    client_auth: Literal["none"] = "none"
    issuer: IssuerRef | None = None
    secret: str | None = Field(default=None, pattern=DNS_LABEL)

    @model_validator(mode="after")
    def _one_source(self) -> TlsTransport:
        if (self.issuer is None) == (self.secret is None):
            raise ValueError("tls needs exactly one certificate source: issuer or secret")
        return self


# A plain union, not a discriminated one: OpenAPI discriminators are strings, so a boolean one
# would reach the frontend's types as "true" and "false". The Literal enabled fields and
# extra="forbid" already make the two unambiguous.
Transport = PlainTransport | TlsTransport


def checked_env(env: dict[str, str]) -> dict[str, str]:
    """vLLM's environment: variable names only, and none servtuner sets itself."""
    bad = sorted(name for name in env if not re.match(ENV_NAME, name))
    if bad:
        raise ValueError(f"not environment variable names: {', '.join(bad)}")
    owned = sorted(set(env) & SERVTUNER_OWNED_ENV)
    if owned:
        raise ValueError(
            f"servtuner sets {', '.join(owned)} itself (the token comes from hf_token)"
        )
    return env


# The flags the deployer sets on an SGLang server (manifests.serving_args), kept out of its base
# flags for the same reason.
SGLANG_OWNED_FLAGS = frozenset(
    {
        "--model-path",
        "--model",
        "--served-model-name",
        "--host",
        "--port",
        "--download-dir",
        "--enable-metrics",
        "--ssl-keyfile",
        "--ssl-certfile",
        "--ssl-ca-certs",
        "--enable-ssl-refresh",
    }
)

# The model servers a managed target can run.
ModelServer = Literal["vllm", "sglang"]


def checked_sglang_flags(flags: list[str]) -> None:
    """An SGLang target's base flags: none of the flags servtuner sets on SGLang."""
    owned = sorted({flag.split("=", 1)[0] for flag in flags} & SGLANG_OWNED_FLAGS)
    if owned:
        raise ValueError(f"servtuner sets {', '.join(owned)} itself")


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


def under_registry(image: str, registry: str | None) -> str:
    """An image under the install's registry (global.imageRegistry), named as the chart's
    servtuner.withRegistry names it: the first path component is replaced when it is a registry
    host (it has a "." or ":" or is "localhost"), else the registry is prefixed; the repository path
    is kept. Unchanged without a registry."""
    if not registry:
        return image
    first, slash, rest = image.partition("/")
    if slash and ("." in first or ":" in first or first == "localhost"):
        image = rest
    return f"{registry.rstrip('/')}/{image}"


def default_sidecar_image(registry: str | None) -> str:
    """The image a sidecar runs when kv_offload names none: LMCache's, under the install's
    registry, where an air-gapped install's archive puts it."""
    return under_registry(DEFAULT_SIDECAR_IMAGE, registry)


# A DNS subdomain: the name of a Kubernetes DeviceClass.
DNS_SUBDOMAIN = r"^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$"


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
    device_class: str | None = Field(default=None, pattern=DNS_SUBDOMAIN, max_length=253)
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


def kv_offload_session_problem(
    spec: ManagedTargetSpec | HostTargetSpec, space: Mapping[str, Any]
) -> str | None:
    """Why a tuning session cannot tune this target with this space, as far as KV offload goes:
    a host's LMCache needs its key, and LMCache knobs need a target that runs LMCache."""
    if (
        isinstance(spec, HostTargetSpec)
        and spec.kv_offload is not None
        and spec.kv_offload.api_key is None
    ):
        return KV_OFFLOAD_NOT_TUNED_ON_HOST
    # The space is checked by servtuner propose later; here only its names count.
    knobs, base = space.get("knobs"), space.get("base")
    names = (
        [str(knob.get("name", "")) for knob in knobs if isinstance(knob, dict)]
        if isinstance(knobs, list)
        else []
    )
    names += [str(name) for name in base] if isinstance(base, dict) else []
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
        isinstance(current, ManagedTargetSpec)
        and isinstance(new, ManagedTargetSpec)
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


def pinned_image(image: str) -> str:
    """An image pinned by a tag other than latest, or by a digest."""
    has_digest = "@sha256:" in image
    tag = image.split("@")[0].rsplit("/", 1)[-1].partition(":")[2]
    if not tag and not has_digest:
        raise ValueError("pin the image with a tag or a digest")
    if tag == "latest" and not has_digest:
        raise ValueError("the latest tag moves; pin a version or a digest")
    return image


def checked_base_flags(flags: list[str]) -> list[str]:
    """Flags never tuned, and none the deployer sets itself."""
    owned = sorted({flag.split("=", 1)[0] for flag in flags} & SERVTUNER_OWNED_FLAGS)
    if owned:
        raise ValueError(f"servtuner sets {', '.join(owned)} itself")
    return flags


class ManagedTargetSpec(BaseModel):
    """A model server (vLLM, or SGLang) on Kubernetes: the image, model and resources the
    deployer creates, and the flags never tuned."""

    model_config = ConfigDict(extra="forbid")

    placement: Literal["kubernetes"] = "kubernetes"
    # Which server the image runs; targets stored before SGLang support are vLLM.
    server: ModelServer = "vllm"
    image: str = Field(pattern=IMAGE, max_length=512)
    model: str = Field(min_length=1, max_length=256)
    served_model_name: str | None = Field(default=None, min_length=1, max_length=256)
    # 0 requests no GPU: a vLLM on its CPU backend, or the mock.
    gpus: int = Field(ge=0, le=MAX_GPUS)
    cpu: str = Field(pattern=QUANTITY)
    memory: str = Field(pattern=QUANTITY)
    node_selector: dict[str, str] = Field(default_factory=dict)
    tolerations: list[Toleration] = Field(default_factory=list)
    hf_token: SecretKeyRef | None = None
    base_flags: list[str] = Field(default_factory=list)
    # Plain environment variables for vLLM (VLLM_* settings and the like); never a secret: the
    # Hugging Face token comes from hf_token, a Secret reference.
    env: dict[str, str] = Field(default_factory=dict)
    # Where the weights live: the cache servtuner creates (hub, mirror), or a seeded claim (pvc).
    model_cache: ModelCache | None = None
    model_source: ModelSource = Field(default_factory=HubModel)
    transport: Transport = Field(default_factory=PlainTransport)
    # /dev/shm, a memory-backed volume: tensor parallel workers (NCCL) and large models exchange
    # data through it. Unset, it is unbounded (up to the memory limit, which it counts against).
    shm_size: str | None = Field(default=None, pattern=QUANTITY)
    # An LMCache server beside vLLM, a second process in vLLM's container. memory is vLLM's own:
    # the deployer adds the memory tier and the server's overhead to the container's limit.
    kv_offload: KvOffloadSpec | None = None

    @model_validator(mode="after")
    def _kv_offload(self) -> ManagedTargetSpec:
        checked_kv_offload(self.server, self.kv_offload, self.base_flags)
        if self.kv_offload is not None and self.kv_offload.api_key is None:
            raise ValueError(
                "kv_offload on Kubernetes needs api_key: a Secret holding the key of LMCache's"
                " frontend, which listens on the pod's network"
            )
        if self.kv_offload is not None and (
            self.kv_offload.port is not None or self.kv_offload.http_port is not None
        ):
            raise ValueError(
                "kv_offload port and http_port are for hosts: on Kubernetes LMCache listens on"
                " the pod's own ports"
            )
        if self.kv_offload is not None and self.kv_offload.placement == "sidecar" and not self.gpus:
            raise ValueError(
                "kv_offload placement sidecar needs a GPU: LMCache's container shares vLLM's GPUs"
                " to reach its KV cache, and a target with gpus 0 has none"
            )
        owned = sorted(set(self.env) & KV_OFFLOAD_OWNED_ENV)
        if self.kv_offload is not None and owned:
            raise ValueError(
                f"with kv_offload, servtuner owns {', '.join(owned)}: it keeps LMCache's usage"
                " statistics off and gives LMCache and vLLM's connector their one key"
            )
        return self

    @model_validator(mode="after")
    def _one_model_cache(self) -> ManagedTargetSpec:
        downloads = isinstance(self.model_source, HubModel | MirrorModel)
        if not downloads and self.model_cache is not None:
            raise ValueError(
                f"a {self.model_source.kind} model source keeps no download cache: drop model_cache"
            )
        if downloads and self.model_cache is None:
            raise ValueError("model_cache is required: the weights are downloaded into it")
        if isinstance(self.model_source, ObjectStoreModel) and any(
            flag.split("=", 1)[0] == "--load-format" for flag in self.base_flags
        ):
            raise ValueError("an object_store model source sets --load-format itself")
        return self

    @model_validator(mode="after")
    def _sglang_flags(self) -> ManagedTargetSpec:
        if self.server != "sglang":
            return self
        if isinstance(self.model_source, ObjectStoreModel):
            raise ValueError(
                "an SGLang target cannot stream from an object store: use hub, mirror or pvc"
            )
        checked_sglang_flags(self.base_flags)
        return self

    @model_validator(mode="after")
    def _shm_within_memory(self) -> ManagedTargetSpec:
        # Kubernetes charges a memory-backed volume to the pod's memory limit: a /dev/shm as big
        # as the memory would leave vLLM nothing and get it OOM-killed.
        if self.shm_size and quantity_value(self.shm_size) >= quantity_value(self.memory):
            raise ValueError(
                f"shm_size {self.shm_size} counts against memory {self.memory}: make it smaller"
            )
        return self

    @field_validator("image")
    @classmethod
    def _pinned(cls, image: str) -> str:
        return pinned_image(image)

    @field_validator("env")
    @classmethod
    def _env(cls, env: dict[str, str]) -> dict[str, str]:
        return checked_env(env)

    @field_validator("base_flags")
    @classmethod
    def _base_flags(cls, flags: list[str]) -> list[str]:
        return checked_base_flags(flags)


class TargetMetricsRef(BaseModel):
    """How the host's vLLM is labelled in Prometheus: its scrape job and the pod label it gives the
    series (namespace is the target's own), plus its GPU exporter's host label, if any."""

    model_config = ConfigDict(extra="forbid")

    job: str = Field(min_length=1, max_length=253)
    pod: str = Field(pattern=DNS_LABEL)
    node: str | None = Field(default=None, min_length=1, max_length=253)


class HostTargetSpec(BaseModel):
    """A model server (vLLM, or SGLang) on a host outside Kubernetes, run by ``servtuner
    launcher`` there. The launcher's token and the server's API key are Secrets in the runs
    namespace, by name only."""

    model_config = ConfigDict(extra="forbid")

    placement: Literal["host"]
    # Which server the launcher starts; targets stored before hosts could run SGLang are vLLM.
    server: ModelServer = "vllm"
    # The host record this server runs on: its hardware and price. Optional: targets
    # saved before hosts existed have none.
    host_id: str | None = Field(default=None, min_length=26, max_length=26)
    launcher_url: str = Field(pattern=r"^https?://[^/\s]+/?$", max_length=512)
    # Set with the target, or afterwards through PUT .../credentials/launcher_token (a pasted
    # token servtuner keeps in a Secret it owns); deploys need it.
    launcher_token: SecretKeyRef | None = Field(default=None, description=HOST_CREDENTIAL_ON_UPDATE)
    # The vLLM base URL clients reach (through any port proxy), and the port vLLM binds on the host.
    endpoint: str = Field(pattern=r"^http://[^\s]+/v1$", max_length=512)
    port: int = Field(default=SERVING_PORT, ge=1, le=65535)
    model: str = Field(min_length=1, max_length=256)
    served_model_name: str | None = Field(default=None, min_length=1, max_length=256)
    base_flags: list[str] = Field(default_factory=list)
    env: dict[str, str] = Field(default_factory=dict)
    auth: SecretKeyRef | None = Field(default=None, description=HOST_CREDENTIAL_ON_UPDATE)
    metrics: TargetMetricsRef
    # An LMCache server the host's launcher starts beside vLLM (its lmcache executable).
    kv_offload: KvOffloadSpec | None = None

    @field_validator("env")
    @classmethod
    def _env(cls, env: dict[str, str]) -> dict[str, str]:
        return checked_env(env)

    @field_validator("base_flags")
    @classmethod
    def _base_flags(cls, flags: list[str]) -> list[str]:
        return checked_base_flags(flags)

    @model_validator(mode="after")
    def _sglang_flags(self) -> HostTargetSpec:
        if self.server == "sglang":
            checked_sglang_flags(self.base_flags)
        return self

    @model_validator(mode="after")
    def _kv_offload(self) -> HostTargetSpec:
        checked_kv_offload(self.server, self.kv_offload, self.base_flags)
        if self.kv_offload is not None and self.kv_offload.placement != "container":
            raise ValueError(
                "kv_offload placement sidecar is for Kubernetes targets: on a host the launcher"
                " runs LMCache as a process beside vLLM"
            )
        return self


def _placement(value: Any) -> str:
    """Targets stored before hosts existed have no placement: they are Kubernetes targets."""
    if isinstance(value, dict):
        return str(value.get("placement", "kubernetes"))
    return str(getattr(value, "placement", "kubernetes"))


AnyTargetSpec = Annotated[
    Annotated[ManagedTargetSpec, Tag("kubernetes")] | Annotated[HostTargetSpec, Tag("host")],
    Discriminator(_placement),
]


SPEC_ADAPTER: TypeAdapter[ManagedTargetSpec | HostTargetSpec] = TypeAdapter(AnyTargetSpec)


def parse_spec(stored: Mapping[str, Any]) -> ManagedTargetSpec | HostTargetSpec:
    return SPEC_ADAPTER.validate_python(stored)
