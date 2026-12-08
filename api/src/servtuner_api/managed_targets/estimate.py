"""Whether a model fits a managed server's GPUs, before the first deploy.

``servtuner model-size`` reads the model's size from where its weights come from (Hugging
Face, a mirror, an S3-compatible store). From that the estimate states a **lower bound** on
the GPU memory the server needs: the weights plus the KV cache of one request at the model's
longest context. The server's own overhead (CUDA context, activations, CUDA graphs) comes on
top and is measured by the first boot, so the estimate never claims a fit it cannot know:
"does not fit" is said only when certain (the weights alone, or the weights and an exact KV
cache for one request, exceed the GPUs used), "may not fit" when the KV figure is an upper
bound, and "fits" says how much is left for that overhead and more KV cache. The GPUs used are
the server's tensor-parallel size, else one: vLLM loads onto one GPU unless told otherwise.

On Kubernetes, the container's memory request is checked the same way against the matching
nodes' allocatable memory. With KV offload, that request holds LMCache's memory tier (host
memory it pins) and the server's overhead beside vLLM's own, so a tier no node can give is
"does not fit"; the estimate also says how many tokens the tier holds before it evicts.
"""

from __future__ import annotations

import math
from collections.abc import Mapping
from dataclasses import dataclass
from typing import Any, Literal, Protocol

from pydantic import BaseModel, ConfigDict, Field, ValidationError, model_validator

from servtuner_api.hosts import HostResource
from servtuner_api.managed_targets.fields import (
    QUANTITY,
    HubModel,
    MirrorModel,
    ModelSource,
    ObjectStoreModel,
    PvcModel,
    SecretKeyRef,
    Toleration,
    quantity_value,
)
from servtuner_api.managed_targets.kv_offload import MAX_KV_OFFLOAD_GB, KvOffloadPlacement
from servtuner_api.managed_targets.memory_fit import (
    MemoryFit,
    MemoryRequest,
    Verdict,
    node_memory_fit,
)
from servtuner_api.managed_targets.node_gpus import (
    GIB,
    MIB,
    NOMINAL_SHORTFALL,
    NodeLister,
    NodesUnreadableError,
    format_gib,
    gpu_memory_on_nodes,
)
from servtuner_api.managed_targets.spec import MAX_GPUS
from servtuner_api.models.generated.model_size_result_schema import ModelSizeResult
from servtuner_api.targets.common import CheckUnavailableError

# Why an offline install gives no estimate for weights from Hugging Face.
OFFLINE_HUB = (
    "This install is offline, so the model is not read from Hugging Face: choose a mirror or an "
    "object store as the weights' source to get an estimate."
)
# Why a Kubernetes server with no GPU request has no estimate.
NO_GPU = "No GPU is requested, so there is no GPU memory to estimate."
# The model cache holds the tokenizer, config and other repository files beside the weights.
CACHE_MARGIN_GIB = 1
# The least memory vLLM used besides the weights and the KV cache on real boots (vLLM 0.34,
# RTX 3070: Qwen2.5-0.5B 0.87 GiB, Qwen3-0.6B 0.94, Qwen2.5-1.5B 1.09, Qwen3-1.7B 1.25; about
# 0.25 GiB non-torch and 0.4 GiB of CUDA graphs, activations growing with the model). A floor
# from small models: it only marks a fit as tight, never decides that a model does not fit.
# Per GPU: under tensor parallelism every card holds its own context and graphs.
VLLM_OVERHEAD_FLOOR_BYTES = int(0.87 * GIB)
# The least container memory the estimate believes: below it a value is a typo ("64m" is milli).
MIN_MEMORY_BYTES = MIB
# A bound on the tolerations an estimate takes: far more than the taints one node carries.
MAX_TOLERATIONS = 64
# What every estimate leaves out, said once.
OVERHEAD_NOTE = (
    "The server also needs memory of its own (CUDA context, activations, CUDA graphs), measured "
    "by the first boot."
)


class EstimateRequest(BaseModel):
    """POST /managed-targets/estimate: the fields of a managed server the estimate needs."""

    model_config = ConfigDict(extra="forbid")

    model: str = Field(min_length=1, max_length=256)
    server: Literal["vllm", "sglang"] = "vllm"
    placement: Literal["kubernetes", "host"] = "kubernetes"
    gpus: int = Field(default=1, ge=0, le=MAX_GPUS)
    model_source: ModelSource | None = None
    hf_token: SecretKeyRef | None = None
    host_id: str | None = Field(default=None, min_length=1, max_length=64)
    # From the server's flags or knobs, as the UI reads them with the knob catalog. Without a
    # tensor-parallel size the server loads onto one GPU, so one GPU is what counts.
    tensor_parallel_size: int | None = Field(default=None, ge=1, le=MAX_GPUS)
    max_model_len: int | None = Field(default=None, ge=1)
    # Where a Kubernetes server may run, to match the nodes whose GPUs count.
    node_selector: dict[str, str] = Field(default_factory=dict)
    tolerations: list[Toleration] = Field(default_factory=list, max_length=MAX_TOLERATIONS)
    # A Kubernetes server's container memory (vLLM's own), and its KV offload memory tier in GB
    # (kv_offload.memory_tier_gb): the deployer adds the tier and LMCache's overhead to it.
    memory: str | None = Field(default=None, pattern=QUANTITY)
    kv_offload_memory_tier_gb: float | None = Field(default=None, gt=0, le=MAX_KV_OFFLOAD_GB)
    # kv_offload.placement: with sidecar, the tier and LMCache's overhead are a container of their
    # own beside vLLM's.
    kv_offload_placement: KvOffloadPlacement = "container"

    @model_validator(mode="after")
    def _memory_and_kv_offload(self) -> EstimateRequest:
        # "64m" is milli: a typo for 64M or 64Mi, and far below what any server needs.
        if self.memory is not None and quantity_value(self.memory) < MIN_MEMORY_BYTES:
            raise ValueError(f"memory {self.memory} is under 1Mi: Mi or Gi was meant")
        # The spec's own rule: KV offload sits beside vLLM.
        if self.kv_offload_memory_tier_gb is not None and self.server != "vllm":
            raise ValueError("kv_offload_memory_tier_gb: KV offload runs beside vLLM only")
        if self.kv_offload_placement == "sidecar" and self.placement != "kubernetes":
            raise ValueError("kv_offload_placement sidecar is for Kubernetes targets")
        return self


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
    # The context one request is sized for: --max-model-len when set, else the model's longest.
    context_tokens: int | None = None
    kv_bytes_per_token: int | None = None
    # Some layers use sliding-window or linear attention: the real cache is smaller.
    kv_is_upper_bound: bool | None = None
    kv_cache_reason: str | None = None
    # Weights plus one request at context_tokens: the least the server needs, before its overhead.
    gpu_memory_needed_bytes: int | None = None
    # The GPUs the server's weights spread over: its tensor-parallel size, else one.
    gpus_used: int = 1
    # Their memory in total, when servtuner knows it (a host's record), and where it came from.
    gpu_memory_bytes: int | None = None
    gpu_memory_source: str | None = None
    # does_not_fit is certain; may_not_fit when the KV figure is an upper bound; absent when the
    # GPUs' memory is unknown.
    verdict: Verdict | None = None
    # What is left for the server's overhead and more requests when it fits.
    spare_bytes: int | None = None
    # It fits, but leaves less than vLLM's own overhead measured on small models.
    is_tight: bool | None = None
    # The model cache must hold the model's files (a Kubernetes server with a cache).
    minimum_cache: str | None = None
    # The container's memory request (vLLM's, plus the memory tier and LMCache's overhead with
    # KV offload in vLLM's container), and, with LMCache in a sidecar, the sidecar's (the tier and
    # the overhead); together, against the matching nodes' allocatable memory: the smallest
    # node's, and whether a node can give it (does_not_fit when none can; absent when a figure is
    # unknown).
    container_memory_bytes: int | None = None
    sidecar_memory_bytes: int | None = None
    node_memory_bytes: int | None = None
    memory_verdict: Verdict | None = None
    # The KV offload memory tier, and the tokens it holds before it evicts (with the model's KV
    # bytes per token).
    memory_tier_bytes: int | None = None
    memory_tier_tokens: int | None = None
    memory_reason: str | None = None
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
    body: EstimateRequest,
    sizer: ModelSizer,
    hosts: HostLookup,
    *,
    offline: bool,
    nodes: NodeLister | None = None,
    products: Mapping[str, int] | None = None,
) -> EstimateView:
    """Read the model's size and compare its lower bound with the GPUs' memory, when known."""
    gpus_used = body.tensor_parallel_size or 1
    if body.placement == "kubernetes" and body.gpus == 0:
        return EstimateView(readable=False, reason=NO_GPU, gpus_used=0)
    if offline and isinstance(body.model_source or HubModel(), HubModel):
        return _unreadable(body, OFFLINE_HUB, gpus_used, nodes)
    request, secrets = model_size_request(body)
    try:
        size = ModelSizeResult.model_validate(sizer.model_size(request, secrets))
    except ValidationError as error:
        raise CheckUnavailableError(
            f"servtuner model-size answered out of contract: {error}"
        ) from None
    if not size.readable or size.weights_bytes is None:
        reason = size.reason or "servtuner model-size read no weights."
        return _unreadable(body, reason, gpus_used, nodes)
    return _from_size(body, size, gpus_used, hosts, nodes, products or {})


def _unreadable(
    body: EstimateRequest, reason: str, gpus_used: int, nodes: NodeLister | None
) -> EstimateView:
    """No GPU estimate, but the memory check, which needs nothing of the model's size."""
    basis: list[str] = []
    fit = node_memory_fit(_memory_request(body), None, None, nodes, basis)
    return EstimateView(
        readable=False, reason=reason, gpus_used=gpus_used, basis=basis, **_memory_fields(fit)
    )


def _memory_request(body: EstimateRequest) -> MemoryRequest:
    return MemoryRequest(
        placement=body.placement,
        memory=body.memory,
        memory_tier_gb=body.kv_offload_memory_tier_gb,
        node_selector=body.node_selector,
        tolerations=body.tolerations,
        gpus=body.gpus,
        sidecar=body.kv_offload_placement == "sidecar",
    )


def _memory_fields(fit: MemoryFit) -> dict[str, Any]:
    return {
        "container_memory_bytes": fit.container,
        "sidecar_memory_bytes": fit.sidecar,
        "node_memory_bytes": fit.node,
        "memory_verdict": fit.verdict,
        "memory_tier_bytes": fit.tier,
        "memory_tier_tokens": fit.tier_tokens,
        "memory_reason": fit.reason,
    }


def _from_size(
    body: EstimateRequest,
    size: ModelSizeResult,
    gpus_used: int,
    hosts: HostLookup,
    nodes: NodeLister | None,
    products: Mapping[str, int],
) -> EstimateView:
    weights = size.weights_bytes or 0
    kv = size.kv_cache
    context = min(body.max_model_len or size.max_context or 0, size.max_context or 0) or None
    basis = [f"Weights {_gib(weights)}, read from the model's safetensors headers."]
    one_request = None
    if kv and context:
        one_request = kv.bytes_per_token * context
        bound = ", an upper bound: some layers keep less" if kv.is_upper_bound else ""
        limit = " (--max-model-len)" if body.max_model_len else ""
        basis.append(
            f"One {context:,}-token request{limit}: KV cache {_gib(one_request)} "
            f"({kv.bytes_per_token:,} bytes a token{bound})."
        )
    else:
        reason = size.kv_cache_reason or "the model states no max context"
        basis.append(f"KV cache not included: {reason}.")
    needed = weights + (one_request or 0)
    basis.append(
        f"Spread over {gpus_used} GPU{'s' if gpus_used > 1 else ''}: "
        + (
            "the tensor-parallel size."
            if body.tensor_parallel_size
            else "no tensor parallelism set."
        )
    )
    basis.append(OVERHEAD_NOTE)
    # Before the GPUs' lines: a GPU verdict's reason is the basis's last line.
    memory_fit = node_memory_fit(
        _memory_request(body), kv.bytes_per_token if kv else None, context, nodes, basis
    )
    gpus = _gpu_memory(body, gpus_used, hosts, nodes, products, basis)
    memory = gpus.smallest
    verdict: Verdict | None = None
    spare = None
    is_tight = None
    if gpus.problem:
        verdict = "does_not_fit"
        basis.append(gpus.problem)
    elif gpus.smallest is not None and gpus.largest is not None:
        # What is certain holds for the largest card the server might get; a node that does not
        # say its memory might be larger still.
        certain = gpus.unknown_nodes == 0
        if weights > gpus.largest:
            verdict = "does_not_fit" if certain else "may_not_fit"
            unsaid = (
                "" if certain else ": a matching node that does not say its memory might be larger"
            )
            basis.append(
                f"The weights alone are more than the {_gib(gpus.largest)} of the GPUs "
                f"used{unsaid}."
            )
        elif needed > gpus.largest:
            # vLLM refuses to start when the KV cache cannot hold one request at its context,
            # so an exact figure over the memory is certain; an upper bound may still fit.
            exact = certain and not (kv and kv.is_upper_bound)
            verdict = "does_not_fit" if exact else "may_not_fit"
            if kv and kv.is_upper_bound:
                why = "some layers keep less than this figure, so the first boot will tell"
            elif not certain:
                why = "a matching node that does not say its memory might be larger"
            else:
                why = "a shorter --max-model-len may"
            basis.append(
                f"The weights fit, but one {context:,}-token request's KV cache does not fit "
                f"after them: {why}."
            )
        elif needed > gpus.smallest:
            verdict = "may_not_fit"
            basis.append(
                f"It fits the larger matching nodes ({_gib(gpus.largest)}) but not the smaller "
                f"({_gib(gpus.smallest)}): a node selector for the larger ones makes it certain."
            )
        elif one_request is not None:
            verdict, spare = "fits", gpus.smallest - needed
            # What a published size might really leave: the card reports less than it says.
            real_spare = spare - (int(gpus.smallest * NOMINAL_SHORTFALL) if gpus.is_nominal else 0)
            floor = VLLM_OVERHEAD_FLOOR_BYTES * gpus_used
            if real_spare < 0:
                verdict = "may_not_fit"
                basis.append(
                    "It fits the card's published size, but cards report a little less than "
                    "that, and the margin is smaller than the difference."
                )
            elif not certain:
                # A node that does not say its memory may hold a smaller card than any that do.
                verdict = "may_not_fit"
                basis.append(
                    f"It fits every matching node that says its memory, but {gpus.unknown_nodes} "
                    "do(es) not and might have a smaller card: a node selector makes it certain."
                )
            elif body.server == "vllm" and real_spare < floor:
                # Only a final fit is tight; a published size is judged on what it may leave.
                is_tight = True
                # An upper-bound KV figure means at least this much is left, maybe more.
                left = (
                    f"at least {_gib(real_spare)}" if kv and kv.is_upper_bound else _gib(real_spare)
                )
                per_gpu = f" ({_gib(VLLM_OVERHEAD_FLOOR_BYTES)} a GPU)" if gpus_used > 1 else ""
                basis.append(
                    f"Tight: {left} left, less than the {_gib(floor)}{per_gpu} vLLM itself used "
                    "on the smallest models measured."
                )
    has_cache = body.placement == "kubernetes" and isinstance(
        body.model_source or HubModel(), HubModel | MirrorModel
    )
    return EstimateView(
        readable=True,
        weights_bytes=weights,
        parameters=size.parameters,
        dtype=size.dtype,
        quantization=size.quantization,
        max_context=size.max_context,
        context_tokens=context,
        kv_bytes_per_token=kv.bytes_per_token if kv else None,
        kv_is_upper_bound=kv.is_upper_bound if kv else None,
        kv_cache_reason=size.kv_cache_reason,
        gpu_memory_needed_bytes=needed,
        gpus_used=gpus_used,
        gpu_memory_bytes=memory,
        gpu_memory_source=gpus.source,
        verdict=verdict,
        spare_bytes=spare,
        is_tight=is_tight,
        # The files on disk, a tied head the server skips included, plus the repository's rest.
        minimum_cache=(
            f"{math.ceil((size.file_bytes or weights) / GIB) + CACHE_MARGIN_GIB}Gi"
            if has_cache
            else None
        ),
        **_memory_fields(memory_fit),
        basis=basis,
    )


@dataclass(frozen=True)
class _GpuMemory:
    """The memory of the GPUs the server would use, in total over them: the smallest and the
    largest it might get, and what qualifies it."""

    smallest: int | None = None
    largest: int | None = None
    source: str | None = None
    is_nominal: bool = False
    unknown_nodes: int = 0
    problem: str | None = None


def _gpu_memory(
    body: EstimateRequest,
    gpus_used: int,
    hosts: HostLookup,
    nodes: NodeLister | None,
    products: Mapping[str, int],
    basis: list[str],
) -> _GpuMemory:
    """The memory of the GPUs the server uses, and a problem that rules it out. A host's record
    gives its cards; on Kubernetes the matching nodes' labels do, when the api may read nodes.
    What the nodes add (a mixed pool, MIG, shared GPUs) goes into ``basis``."""
    if body.placement == "kubernetes":
        if gpus_used > body.gpus:
            return _GpuMemory(problem=_too_few(gpus_used, f"the server asks for {body.gpus}"))
        if nodes is None:
            return _GpuMemory()
        try:
            found = gpu_memory_on_nodes(
                nodes.list_nodes(),
                body.node_selector,
                body.tolerations,
                body.gpus,
                products=products,
            )
        except NodesUnreadableError as error:
            basis.append(f"GPU memory unknown: {error}.")
            return _GpuMemory()
        if found.smallest_bytes is None or found.largest_bytes is None:
            basis.append(f"GPU memory unknown: {found.reason}")
            return _GpuMemory()
        basis.extend(found.notes)
        nominal = " (a published size)" if found.is_nominal else ""
        return _GpuMemory(
            smallest=found.smallest_bytes * gpus_used,
            largest=found.largest_bytes * gpus_used,
            source=f"{found.nodes} matching node(s), {found.source}{nominal}",
            is_nominal=found.is_nominal,
            unknown_nodes=found.unknown_nodes,
        )
    if not body.host_id:
        return _GpuMemory()
    host = hosts.get(body.host_id)
    cards = host.hardware.gpus if host.hardware else []
    if not cards:
        return _GpuMemory()
    if gpus_used > len(cards):
        return _GpuMemory(
            source=host.name, problem=_too_few(gpus_used, f"{host.name} has {len(cards)}")
        )
    # Which cards the server takes is not known: the smallest bounds each one's share.
    memory = min(card.memory_bytes for card in cards) * gpus_used
    return _GpuMemory(smallest=memory, largest=memory, source=host.name)


def _too_few(gpus_used: int, available: str) -> str:
    return f"Tensor parallel {gpus_used} needs {gpus_used} GPUs; {available}."


_gib = format_gib
