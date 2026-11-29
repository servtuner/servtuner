"""Whether a model fits a managed server's GPUs, before the first deploy.

``servtuner model-size`` reads the model's size from where its weights come from (Hugging
Face, a mirror, an S3-compatible store). From that the estimate states a **lower bound** on
the GPU memory the server needs: the weights plus the KV cache of one request at the model's
longest context. The server's own overhead (CUDA context, activations, CUDA graphs) comes on
top and is measured by the first boot, so the estimate never claims a fit it cannot know:
"does not fit" is certain, "fits" says how much is left for that overhead and more KV cache.
"""

from __future__ import annotations

import math
from typing import Any, Literal, Protocol

from pydantic import BaseModel, ConfigDict, Field

from servtuner_api.hosts import HostResource
from servtuner_api.managed_targets.spec import (
    MAX_GPUS,
    HubModel,
    MirrorModel,
    ModelSource,
    ObjectStoreModel,
    PvcModel,
    SecretKeyRef,
)

GIB = 1024**3
# Why an offline install gives no estimate for weights from Hugging Face.
OFFLINE_HUB = (
    "This install is offline, so the model is not read from Hugging Face: choose a mirror or an "
    "object store as the weights' source to get an estimate. The first boot measures it either way."
)
# What every estimate leaves out, said once.
OVERHEAD_NOTE = (
    "The server also needs memory of its own (CUDA context, activations, CUDA graphs), measured "
    "by the first boot."
)


class EstimateRequest(BaseModel):
    """POST /managed-targets/estimate: the fields of a managed server the estimate needs."""

    model_config = ConfigDict(extra="forbid")

    model: str = Field(min_length=1, max_length=256)
    placement: Literal["kubernetes", "host"] = "kubernetes"
    gpus: int = Field(default=1, ge=0, le=MAX_GPUS)
    model_source: ModelSource | None = None
    hf_token: SecretKeyRef | None = None
    host_id: str | None = Field(default=None, min_length=1, max_length=64)


class EstimateView(BaseModel):
    """The estimate, or why there is none (``readable`` False with ``reason``)."""

    model_config = ConfigDict(extra="forbid")

    readable: bool
    reason: str | None = None
    weights_bytes: int | None = None
    parameters: int | None = None
    dtype: str | None = None
    quantization: str | None = None
    max_context: int | None = None
    kv_bytes_per_token: int | None = None
    # Some layers use sliding-window or linear attention: the real cache is smaller.
    kv_is_upper_bound: bool | None = None
    kv_cache_reason: str | None = None
    # Weights plus one request at max_context: the least the server needs, before its overhead.
    gpu_memory_needed_bytes: int | None = None
    gpus: int
    # The GPUs' memory in total, when servtuner knows it (a host's record), and where it came from.
    gpu_memory_bytes: int | None = None
    gpu_memory_source: str | None = None
    fits: bool | None = None
    # What is left for the server's overhead and more KV cache when it fits.
    spare_bytes: int | None = None
    # The model cache must hold the weights' files (a Kubernetes server with a cache).
    minimum_cache: str | None = None
    basis: list[str] = Field(default_factory=list)


class ModelSizer(Protocol):
    """``servtuner model-size`` with the request's Secrets (targets.checker.TargetChecker)."""

    def model_size(self, request: dict[str, Any], secret_names: list[str]) -> dict[str, Any]: ...


class HostLookup(Protocol):
    def get(self, host_id: str) -> HostResource: ...


def model_size_request(body: EstimateRequest) -> tuple[dict[str, Any], list[str]]:
    """The model-size request for the server's weights source, and the Secrets it names.

    A mirror's or a store's TLS is the scheme of the URL the server itself is given (vLLM's
    HF_ENDPOINT, the streamer's endpoint): the same connection, declared once by the user."""
    source = body.model_source or HubModel()
    secrets: list[str] = []
    request: dict[str, Any] = {"model": body.model}
    match source:
        case HubModel():
            request["source"] = {"kind": "hub"}
        case MirrorModel(endpoint=endpoint):
            request["source"] = {
                "kind": "mirror",
                "endpoint": endpoint,
                "tls": endpoint.startswith("https://"),
            }
        case PvcModel(claim=claim):
            request["source"] = {"kind": "pvc", "claim": claim}
        case ObjectStoreModel(uri=uri, endpoint=endpoint, credentials=credentials):
            store: dict[str, Any] = {"kind": "object_store", "uri": uri}
            if endpoint:
                store |= {"endpoint": endpoint, "tls": endpoint.startswith("https://")}
            if credentials:
                store["credentials"] = {
                    "secret": credentials.name,
                    "access_key_id_key": credentials.access_key_id_key,
                    "secret_access_key_key": credentials.secret_access_key_key,
                }
                secrets.append(credentials.name)
            request["source"] = store
    if body.hf_token and isinstance(source, HubModel | MirrorModel):
        request["hf_token"] = {"secret": body.hf_token.name, "key": body.hf_token.key}
        secrets.append(body.hf_token.name)
    return request, secrets


def estimate_fit(
    body: EstimateRequest, sizer: ModelSizer, hosts: HostLookup, *, offline: bool
) -> EstimateView:
    """Read the model's size and compare its lower bound with the GPUs' memory, when known."""
    gpus, gpu_memory, gpu_source = _gpu_memory(body, hosts)
    known = {"gpus": gpus, "gpu_memory_bytes": gpu_memory, "gpu_memory_source": gpu_source}
    if offline and isinstance(body.model_source or HubModel(), HubModel):
        return EstimateView(readable=False, reason=OFFLINE_HUB, **known)
    request, secrets = model_size_request(body)
    size = sizer.model_size(request, secrets)
    if not size["readable"]:
        return EstimateView(readable=False, reason=size["reason"], **known)
    return _from_size(body, size, **known)


def _gpu_memory(body: EstimateRequest, hosts: HostLookup) -> tuple[int, int | None, str | None]:
    """The GPU count and their memory in total: a host's record gives both; on Kubernetes only
    the count is known."""
    if body.placement == "host" and body.host_id:
        host = hosts.get(body.host_id)
        if host.hardware and host.hardware.gpus:
            cards = host.hardware.gpus
            # The smallest card bounds a tensor-parallel server: each holds an equal share.
            return len(cards), min(card.memory_bytes for card in cards) * len(cards), host.name
    return body.gpus, None, None


def _from_size(
    body: EstimateRequest,
    size: dict[str, Any],
    *,
    gpus: int,
    gpu_memory_bytes: int | None,
    gpu_memory_source: str | None,
) -> EstimateView:
    weights = int(size["weights_bytes"])
    kv = size.get("kv_cache")
    max_context = size.get("max_context")
    basis = [f"Weights {_gib(weights)}, read from the model's safetensors headers."]
    needed = weights
    if kv and max_context:
        one_request = kv["bytes_per_token"] * max_context
        needed += one_request
        bound = ", an upper bound: some layers keep less" if kv["is_upper_bound"] else ""
        basis.append(
            f"One {max_context:,}-token request's KV cache {_gib(one_request)} "
            f"({kv['bytes_per_token']:,} bytes a token{bound})."
        )
    else:
        basis.append(f"KV cache not included: {size.get('kv_cache_reason', 'no max context')}.")
    basis.append(OVERHEAD_NOTE)
    fits = spare = None
    if gpu_memory_bytes is not None:
        fits = needed <= gpu_memory_bytes
        spare = gpu_memory_bytes - needed if fits else None
    has_cache = body.placement == "kubernetes" and isinstance(
        body.model_source or HubModel(), HubModel | MirrorModel
    )
    return EstimateView(
        readable=True,
        weights_bytes=weights,
        parameters=size.get("parameters"),
        dtype=size.get("dtype"),
        quantization=size.get("quantization"),
        max_context=max_context,
        kv_bytes_per_token=kv["bytes_per_token"] if kv else None,
        kv_is_upper_bound=kv["is_upper_bound"] if kv else None,
        kv_cache_reason=size.get("kv_cache_reason"),
        gpu_memory_needed_bytes=needed,
        gpus=gpus,
        gpu_memory_bytes=gpu_memory_bytes,
        gpu_memory_source=gpu_memory_source,
        fits=fits,
        spare_bytes=spare,
        # Whole GiB, at least the weights' files.
        minimum_cache=f"{math.ceil(weights / GIB)}Gi" if has_cache else None,
        basis=basis,
    )


def _gib(size: int) -> str:
    return f"{size / GIB:.1f} GiB"
