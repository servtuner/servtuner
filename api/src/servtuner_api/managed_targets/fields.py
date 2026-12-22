"""The field shapes of the managed specs: Kubernetes names and quantities, images, Secret
references, tolerations, and where a Kubernetes target's weights come from."""

from __future__ import annotations

import math
import re
from typing import Annotated, Any, Literal

from pydantic import BaseModel, ConfigDict, Field, model_validator

# A DNS label: Kubernetes object names, namespaces and the Service host.
DNS_LABEL = r"^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$"


# A DNS subdomain: the name of a Kubernetes Secret or DeviceClass, dots allowed.
DNS_SUBDOMAIN = r"^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$"
MAX_DNS_SUBDOMAIN = 253  # characters, Kubernetes' limit


SecretName = Annotated[str, Field(pattern=DNS_SUBDOMAIN, max_length=MAX_DNS_SUBDOMAIN)]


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


def pinned_image(image: str) -> str:
    """An image pinned by a tag other than latest, or by a digest."""
    has_digest = "@sha256:" in image
    tag = image.split("@")[0].rsplit("/", 1)[-1].partition(":")[2]
    if not tag and not has_digest:
        raise ValueError("pin the image with a tag or a digest")
    if tag == "latest" and not has_digest:
        raise ValueError("the latest tag moves; pin a version or a digest")
    return image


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


# What a PUT does with a host target's credential slot (ManagedTargetService.update).
HOST_CREDENTIAL_ON_UPDATE = (
    "On a host target, a credential: on PUT, leaving it out keeps the stored one; null removes it."
)


class SecretKeyRef(BaseModel):
    """A key of a Secret in the managed namespace, by name only (root rule 4)."""

    model_config = ConfigDict(extra="forbid")

    name: SecretName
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

    name: SecretName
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
