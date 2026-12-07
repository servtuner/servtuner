"""vLLM's memory lines: which limit sized its KV cache, and whether its CUDA graph figure is
another process's allocation."""

from __future__ import annotations

import re
from dataclasses import dataclass
from typing import Any

# vLLM 0.34's sizing margin on CUDA (extensible_kv_cache.py):
# max(1 GiB, 0.75 x the allocated transient peak). ROCm's floor is 3 GiB.
KV_MARGIN_FLOOR_GIB = 1.0


KV_MARGIN_FRACTION = 0.75


# The most of vLLM's budget (gpu_memory_utilization x the GPU's memory) its CUDA graphs can
# plausibly take. vLLM's KV cache gets that budget less the weights and non-torch memory, the peak
# activation and the CUDA graphs. The graphs replay the forward pass for at most the largest
# capture size, a fraction of the tokens the activation peak is profiled with, so they take less
# than the activation peak, and never the larger part of a budget that also holds the weights
# (seen live: 0.39 GiB of a 2.4 GiB budget on an 8 GiB GPU). vLLM measures them as the drop in
# the device's free memory while it captures, so any other process allocating on the GPU then is
# counted as graphs: a boot of that same configuration logged 4.13 GiB and fit no KV block. A
# figure over half the budget is most likely that, not the configuration; at a very low
# gpu_memory_utilization (a budget under about twice the real figure) a genuine failure is
# retried once too. (Free memory less the weights, 5.69 GiB there, would let 4.13 GiB through.)
CUDA_GRAPH_BUDGET_FRACTION = 0.5


_STARTUP_FREE = re.compile(
    r"Free memory on device \((?P<free>[\d.]+)/(?P<total>[\d.]+) GiB\) on startup"
)


# gpu_worker.py's profile line, which follows the startup figures on the same line.
_PROFILE = re.compile(
    _STARTUP_FREE.pattern
    + r"\. Desired GPU memory utilization is \([\d.]+, (?P<requested>[\d.]+) GiB\)\."
    r" Actual usage is (?P<consumed>[\d.]+) GiB for consumed memory \(weights \+ non-torch\),"
    r" (?P<peak>[\d.]+) GiB for peak activation, and (?P<graphs>[\d.]+) GiB for CUDAGraph memory"
)


_AFTER_WARMUP = re.compile(
    r"Memory after warmup: (?P<free>[\d.]+) GiB free, (?P<committed>[\d.]+) GiB committed to the KV"
    r" cache, [\d.]+ GiB kept for transient activations \((?P<peak>[\d.]+) GiB allocated at peak,"
    r" (?P<growth>[\d.]+) GiB of torch reservation growth\); \d+ KV cache blocks"
    r" \((?P<kv>[\d.]+) GiB\) fit within the requested (?P<requested>[\d.]+) GiB"
)


@dataclass(frozen=True)
class CudaGraphFigure:
    """vLLM's CUDA graph figure beside its budget, in GiB."""

    graphs_gib: float
    requested_gib: float
    free_gib: float
    total_gib: float


def inflated_cuda_graphs(log: str) -> CudaGraphFigure | None:
    """vLLM's profile when its CUDA graph figure is implausible beside its budget
    (CUDA_GRAPH_BUDGET_FRACTION); None when it is plausible or the log has no profile line."""
    profiles = list(_PROFILE.finditer(log))
    if not profiles:
        return None
    profile = profiles[-1]  # the last boot's, if the log holds several
    figure = CudaGraphFigure(
        float(profile["graphs"]),
        float(profile["requested"]),
        float(profile["free"]),
        float(profile["total"]),
    )
    if figure.graphs_gib <= CUDA_GRAPH_BUDGET_FRACTION * figure.requested_gib:
        return None
    return figure


def parse_kv_sizing(log: str) -> dict[str, Any] | None:
    """Which limit sized vLLM's extensible KV cache (vLLM 0.34+), from its two sizing lines.

    The cache gets the smaller of gpu_memory_utilization x total less what vLLM uses besides
    the cache, and the memory free after warmup less a margin. None when the log lacks either
    line: an older vLLM, or the extensible cache is off.
    The figures are vLLM's, rounded to 0.01 GiB, so a boot right at the crossover may be
    named either way; its block count is what folds configurations.
    """
    startup = _STARTUP_FREE.search(log)
    warmup = _AFTER_WARMUP.search(log)
    if startup is None or warmup is None:
        return None
    free, committed = float(warmup["free"]), float(warmup["committed"])
    requested = float(warmup["requested"])
    margin = max(KV_MARGIN_FLOOR_GIB, KV_MARGIN_FRACTION * float(warmup["peak"]))
    memory_limit = free + committed - margin
    utilization_limit = requested - (float(startup["free"]) - free - committed)
    return {
        "bound": "utilization" if utilization_limit < memory_limit else "memory",
        "kv_cache_gib": float(warmup["kv"]),
        "requested_gib": requested,
        "memory_limit_gib": round(memory_limit, 2),
        "utilization_limit_gib": round(utilization_limit, 2),
    }
