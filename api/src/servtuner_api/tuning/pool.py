"""A sized preset's pool in a tuning session: fixed once, from the KV capacity a boot measured.

A sized preset (one with pool_sizing, such as prefix-overflow) has bench size its shared-prefix
pool from the server's KV capacity. Every run
of a session must measure the same workload (servtuner propose refuses bundles whose workload
hashes differ), so the session fixes the capacity once, at its first run, and writes it into
its request.
"""

from __future__ import annotations

from collections.abc import Mapping, Sequence
from typing import Any

from servtuner_api.models.generated.runspec_schema import WorkloadPool


def is_sized(preset: Mapping[str, Any]) -> bool:
    """Whether bench sizes this preset's pool from a KV capacity (it has pool_sizing)."""
    return preset.get("pool_sizing") is not None


def pool_from_boot(boot: Mapping[str, Any], tokens_per_request: float) -> WorkloadPool | None:
    """The pool of a feasible boot's KV cache: c_kv requests of tokens_per_request tokens each,
    the GPU cache in tokens. None for a boot that measured no capacity."""
    c_kv = boot.get("c_kv")
    if boot.get("outcome") != "feasible" or not c_kv:
        return None
    tokens = round(float(c_kv) * tokens_per_request)
    return WorkloadPool(kv_capacity_tokens=tokens) if tokens >= 1 else None


def pool_from_boots(
    boot_results: Sequence[Mapping[str, Any]], tokens_per_request: float
) -> WorkloadPool | None:
    """The pool of the largest KV cache the session's boots measured: sized against it, the
    pool overflows every configuration booted so far, not only the first."""
    pools = [pool_from_boot(boot, tokens_per_request) for boot in boot_results]
    sized = [pool for pool in pools if pool is not None]
    return max(sized, key=lambda pool: pool.kv_capacity_tokens or 0, default=None)


def pool_problem(pool: WorkloadPool) -> str | None:
    """Why bench would refuse this pool (spec.sizePool's rules), said at session create."""
    if (pool.groups is None) == (pool.kv_capacity_tokens is None):
        return "a pool gives exactly one of groups and kv_capacity_tokens"
    if pool.overflow_factor is not None and pool.kv_capacity_tokens is None:
        return "a pool's overflow_factor goes only with kv_capacity_tokens"
    return None


def pool_phrase(pool: WorkloadPool | None) -> str:
    """How an answer says which pool it measured: one phrase, for the Markdown and the card."""
    if pool is None:
        return ""
    if pool.kv_capacity_tokens is not None:
        return f"pool sized to a {pool.kv_capacity_tokens:,}-token KV cache"
    return f"{pool.groups:,} prefix groups"
