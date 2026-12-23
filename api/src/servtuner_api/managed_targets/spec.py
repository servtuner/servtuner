"""The managed target template: what is stored, and the checks it passes."""

from __future__ import annotations

import re
from collections.abc import Mapping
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

from servtuner_api.managed_targets.fields import (
    DNS_LABEL,
    HOST_CREDENTIAL_ON_UPDATE,
    IMAGE,
    QUANTITY,
    HubModel,
    MirrorModel,
    ModelCache,
    ModelSource,
    ObjectStoreModel,
    SecretKeyRef,
    SecretName,
    Toleration,
    pinned_image,
    quantity_value,
)
from servtuner_api.managed_targets.kv_offload import (
    KV_OFFLOAD_OWNED_ENV,
    KvOffloadSpec,
    checked_kv_offload,
)

# The port vLLM serves on in every managed Deployment.
SERVING_PORT = 8000


# The label that ties every object of a managed target together (and nothing else).
MANAGED_TARGET_LABEL = "servtuner.dev/managed-target"


# The run label naming the managed target a run measured (its id, lower case like the session
# label): New run's Benchmark and tuning sessions set it, and the target's page lists by it.
MANAGED_TARGET_RUN_LABEL = "servtuner.managed-target"
# Its name beside the id, so a run still names its server after the server is deleted.
MANAGED_TARGET_NAME_LABEL = "servtuner.managed-target-name"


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
    secret: SecretName | None = None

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


def checked_base_flags(flags: list[str]) -> list[str]:
    """Flags never tuned, and none the deployer sets itself."""
    owned = sorted({flag.split("=", 1)[0] for flag in flags} & SERVTUNER_OWNED_FLAGS)
    if owned:
        raise ValueError(f"servtuner sets {', '.join(owned)} itself")
    return flags


def spaced_flag(flags: list[str]) -> str | None:
    """What is wrong when a flag is written ``--port 28000``: each flag is one argument, so the
    server would read the space as part of its name. A value after ``=`` may hold spaces. Checked
    when a target is saved, not when a stored one is read, so an old target still opens."""
    for flag in flags:
        name = flag.split("=", 1)[0]
        if not re.search(r"\s", name):
            continue
        if not re.search(r"\s", name.strip()):
            return "a flag has a space before or after it"
        first = name.split()[0]
        # Only a flag's name is repeated: anything else on the line may be a credential.
        wanted = f"{first}=value" if first.startswith("--") else "--flag=value"
        return f"write {wanted}, with = and no space before the value"
    return None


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
