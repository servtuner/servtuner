"""A Kubernetes managed server's container memory against the nodes it could land on.

The container's memory request is vLLM's own, plus, with KV offload, LMCache's memory tier (host
memory it pins) and the server's overhead, as the deployer sizes it. With LMCache in a sidecar, the
tier and the overhead are the sidecar container's request instead, and the pod asks for the two
containers' sum. A pod asking for more than any matching node's allocatable memory never schedules,
so that is certain.
"""

from __future__ import annotations

import math
from collections.abc import Sequence
from dataclasses import dataclass, field
from typing import Literal

from servtuner_api.deployer.lmcache import (
    LMCACHE_EVICTION_WATERMARK,
    LMCACHE_OVERHEAD_BYTES,
    kv_offload_container_bytes,
    kv_offload_server_bytes,
)
from servtuner_api.managed_targets.fields import Toleration, quantity_value
from servtuner_api.managed_targets.node_gpus import (
    GIB,
    NodeLister,
    NodesUnreadableError,
    format_gib,
    memory_on_nodes,
)

Verdict = Literal["fits", "may_not_fit", "does_not_fit"]


@dataclass(frozen=True)
class MemoryRequest:
    """What of the estimate request the memory check reads."""

    placement: str
    memory: str | None
    memory_tier_gb: float | None
    node_selector: dict[str, str]
    tolerations: Sequence[Toleration] = field(default_factory=list)
    gpus: int = 1
    # LMCache in a container of its own (kv_offload placement sidecar), not in vLLM's.
    sidecar: bool = False


@dataclass(frozen=True)
class MemoryFit:
    """The container's memory against the nodes', and what the memory tier holds."""

    container: int | None = None
    node: int | None = None
    verdict: Verdict | None = None
    tier: int | None = None
    tier_tokens: int | None = None
    # Why it does not fit, or may not.
    reason: str | None = None
    # LMCache's own container, in a sidecar; the pod asks for it beside the container.
    sidecar: int | None = None


def node_memory_fit(
    body: MemoryRequest,
    kv_bytes_per_token: int | None,
    context: int | None,
    nodes: NodeLister | None,
    basis: list[str],
) -> MemoryFit:
    """The container's memory request against the matching nodes' allocatable memory (on
    Kubernetes), and what the KV offload memory tier holds (anywhere). A pod asking for more
    memory than any node can give never schedules, so that is certain; the scheduler may still
    pick a smaller node than the largest."""
    tier_gb = body.memory_tier_gb
    tier = math.ceil(tier_gb * GIB) if tier_gb is not None else None
    tier_tokens = None
    if tier is not None and kv_bytes_per_token:
        tier_tokens = math.floor(tier * LMCACHE_EVICTION_WATERMARK / kv_bytes_per_token)
        requests = f", {tier_tokens // context:,} {context:,}-token requests" if context else ""
        basis.append(
            f"KV offload memory tier {format_gib(tier)}: about {tier_tokens:,} tokens before "
            f"LMCache evicts at {LMCACHE_EVICTION_WATERMARK:.0%} full{requests}."
        )
    # A host has no node to check: its launcher checks the tier against the memory it has free.
    if body.placement != "kubernetes" or body.memory is None:
        return MemoryFit(tier=tier, tier_tokens=tier_tokens)
    vllm = quantity_value(body.memory)
    # Rounded up, as the deployer writes the containers' quantities.
    sidecar = math.ceil(kv_offload_server_bytes(tier_gb)) if tier_gb and body.sidecar else None
    in_container = tier_gb and sidecar is None
    container = math.ceil(kv_offload_container_bytes(vllm, tier_gb) if in_container else vllm)
    # What the scheduler fits on a node: the pod's containers together.
    pod = container + (sidecar or 0)
    subject = "The container" if sidecar is None else "The pod"
    trial = "A tuning trial that sets lmcache.l1_size_gb asks for its own tier instead."
    if sidecar is not None:
        basis.append(
            f"Pod memory {format_gib(pod)}: vLLM's container {body.memory}, and LMCache's "
            f"{format_gib(sidecar)}, the memory tier and {format_gib(LMCACHE_OVERHEAD_BYTES)} for "
            f"the LMCache server (an allowance, not measured). {trial}"
        )
    elif tier_gb is not None:
        basis.append(
            f"Container memory {format_gib(container)}: vLLM's {body.memory}, the memory tier and "
            f"{format_gib(LMCACHE_OVERHEAD_BYTES)} for the LMCache server. {trial}"
        )
    fit = MemoryFit(container=container, tier=tier, tier_tokens=tier_tokens, sidecar=sidecar)
    if nodes is None:
        return fit
    try:
        found = memory_on_nodes(nodes.list_nodes(), body.node_selector, body.tolerations, body.gpus)
    except NodesUnreadableError as error:
        basis.append(f"Node memory unknown: {error}.")
        return fit
    if found.smallest_bytes is None or found.largest_bytes is None:
        basis.append(f"Node memory unknown: {found.reason}")
        return fit
    certain = found.unknown_nodes == 0
    largest, smallest = format_gib(found.largest_bytes), format_gib(found.smallest_bytes)
    verdict: Verdict = "fits"
    reason = None
    if pod > found.largest_bytes:
        verdict = "does_not_fit" if certain else "may_not_fit"
        unsaid = "" if certain else ", though a matching node that does not say its memory might"
        reason = (
            f"{subject} asks for {format_gib(pod)} of memory; no matching node can "
            f"give more than {largest}{unsaid}."
        )
    elif pod > found.smallest_bytes:
        verdict = "may_not_fit"
        reason = (
            f"{subject}'s {format_gib(pod)} of memory fits the larger matching nodes "
            f"({largest} allocatable) but not the smaller ({smallest}): a node selector for the "
            "larger ones makes it certain."
        )
    elif not certain:
        verdict = "may_not_fit"
        reason = (
            f"{subject}'s {format_gib(pod)} of memory fits every matching node that "
            f"says its memory, but {found.unknown_nodes} do(es) not: a node selector makes it "
            "certain."
        )
    basis.append(
        reason
        or f"{subject}'s {format_gib(pod)} of memory fits the matching nodes' "
        f"{smallest} allocatable, before other pods' requests."
    )
    return MemoryFit(container, found.smallest_bytes, verdict, tier, tier_tokens, reason, sidecar)
