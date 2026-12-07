"""A no-kv-blocks boot whose CUDA graph figure is another process's GPU allocation is transient."""

from __future__ import annotations

from servtuner_api.deployer.boot import CUDA_GRAPHS_INFLATED, classify_boot_failure
from servtuner_api.deployer.memory_lines import inflated_cuda_graphs

# vLLM 0.34 with LMCache 0.5.8 on an 8 GiB GPU at gpu_memory_utilization 0.25, as logged: the
# model, activations and CUDA graphs (1.14 + 0.52 + 0.39 GiB) leave nothing of the 2.0 GiB.
GENUINE = (
    "(EngineCore pid=104) INFO 12-07 02:40:36 [gpu_worker.py:1175] Free memory on device"
    " (6.87/8.0 GiB) on startup. Desired GPU memory utilization is (0.25, 2.0 GiB). Actual usage is"
    " 1.14 GiB for consumed memory (weights + non-torch), 0.52 GiB for peak activation, and 0.39"
    " GiB for CUDAGraph memory. Replace gpu_memory_utilization config with"
    " `--kv-cache-memory=-214020096` (-0.2 GiB) to fit into requested memory, or"
    " `--kv-cache-memory=5014343680` (4.67 GiB) to fully utilize gpu memory. Current kv cache"
    " memory in use is 0.34 GiB.\n"
    "(EngineCore pid=104) INFO 12-07 02:40:44 [extensible_kv_cache.py:693] Memory after warmup:"
    " 5.26 GiB free, 0.05 GiB committed to the KV cache, 0.52 GiB kept for transient activations"
    " (0.52 GiB allocated at peak, 0.37 GiB of torch reservation growth); 0 KV cache blocks"
    " (0.0 GiB) fit within the requested 2.0 GiB. Torch may reserve up to 6.03 GiB.\n"
    "(EngineCore pid=104) ERROR 12-07 02:40:44 [core.py:1757] ValueError: No available memory for"
    " the cache blocks. The KV cache gets what is left after the model, its activations, CUDA"
    " graphs and warmup within `gpu_memory_utilization`=0.25; increase it.\n"
    "RuntimeError: Engine core initialization failed.\n"
)


# The same model at 0.30 (a 2.4 GiB budget), where it fits with 576 blocks, in a boot whose profile
# counted another process's allocation: 4.13 GiB of CUDA graphs, against 0.39 GiB on the next boot.
# Built by putting the inflated boot's profile figures into the genuine log above, so its "Memory
# after warmup" line is the genuine boot's (only the requested 2.4 GiB is changed).
INFLATED = (
    GENUINE.replace("(0.25, 2.0 GiB)", "(0.3, 2.4 GiB)")
    .replace("1.14 GiB for consumed", "1.18 GiB for consumed")
    .replace("0.52 GiB for peak", "0.23 GiB for peak")
    .replace("0.39 GiB for CUDAGraph", "4.13 GiB for CUDAGraph")
    .replace("requested 2.0 GiB", "requested 2.4 GiB")
    .replace("=0.25;", "=0.3;")
)


def test_a_genuine_no_kv_blocks_stays_infeasible() -> None:
    assert inflated_cuda_graphs(GENUINE) is None  # 0.39 GiB is under half of 2.0 GiB
    failure = classify_boot_failure(GENUINE, 1, None)
    assert (failure.kind, failure.rule) == ("infeasible", "no-kv-blocks")


def test_an_inflated_cuda_graph_figure_is_transient() -> None:
    figure = inflated_cuda_graphs(INFLATED)
    assert figure is not None
    assert (figure.graphs_gib, figure.requested_gib, figure.free_gib, figure.total_gib) == (
        4.13,
        2.4,
        6.87,
        8.0,
    )
    failure = classify_boot_failure(INFLATED, 1, None)
    assert (failure.kind, failure.rule) == ("transient", CUDA_GRAPHS_INFLATED)
    assert "4.13 GiB of the 2.4 GiB it may use" in failure.message
    assert any("No available memory for the cache blocks" in line for line in failure.excerpt)


def test_without_a_profile_line_no_kv_blocks_stays_infeasible() -> None:
    failure = classify_boot_failure(
        "ValueError: No available memory for the cache blocks.", 1, None
    )
    assert (failure.kind, failure.rule) == ("infeasible", "no-kv-blocks")


def test_only_no_kv_blocks_is_judged_by_the_cuda_graph_figure() -> None:
    """Another failure in a boot with an inflated figure keeps its own rule."""
    log = INFLATED.split("(EngineCore pid=104) ERROR")[0] + (
        "ValueError: To serve at least one request with the model's max seq len (32768)\n"
    )
    failure = classify_boot_failure(log, 1, None)
    assert (failure.kind, failure.rule) == ("infeasible", "kv-too-small-for-max-model-len")
