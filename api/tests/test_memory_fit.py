"""A Kubernetes managed server's container memory, the KV offload memory tier in it, against
the allocatable memory of the nodes it could land on."""

from typing import Any

import pytest
from pydantic import ValidationError

from servtuner_api.deployer.lmcache import LMCACHE_OVERHEAD_BYTES
from servtuner_api.managed_targets.estimate import estimate_fit
from servtuner_api.managed_targets.node_gpus import GIB, memory_on_nodes
from tests.test_estimate import SIZE, Hosts, Sizer, body
from tests.test_node_gpus import A100, PRODUCTS, Nodes, node

# The 8B model's KV cache: 147,456 bytes a token.
KV_BYTES_PER_TOKEN = 147456


def sized(memory: str, labels: dict[str, str] = A100, **fields: Any) -> dict[str, Any]:
    """A GPU node with ``memory`` allocatable."""
    one = node(labels, **fields)
    one["status"]["allocatable"]["memory"] = memory
    return one


def fit(nodes: Nodes | None, **fields: Any) -> Any:
    return estimate_fit(
        body(**fields), Sizer(SIZE), Hosts(), offline=False, nodes=nodes, products=PRODUCTS
    )


def test_the_container_without_kv_offload_against_the_nodes() -> None:
    fits = fit(Nodes(sized("64Gi")), memory="48Gi")
    assert (fits.container_memory_bytes, fits.node_memory_bytes) == (48 * GIB, 64 * GIB)
    assert fits.memory_verdict == "fits" and fits.memory_reason is None
    assert fits.memory_tier_bytes is None and fits.memory_tier_tokens is None
    too_big = fit(Nodes(sized("32Gi")), memory="48Gi")
    assert too_big.memory_verdict == "does_not_fit"
    assert too_big.memory_reason is not None and "no matching node" in too_big.memory_reason
    # The GPU verdict is its own: the weights fit the A100 either way.
    assert too_big.verdict == "fits"


def test_the_memory_tier_and_lmcaches_overhead_count() -> None:
    # 48 GiB for vLLM, a 16 GiB tier and 2 GiB for the server: 66 GiB, more than 64.
    tier = fit(Nodes(sized("64Gi")), memory="48Gi", kv_offload_memory_tier_gb=16)
    assert tier.container_memory_bytes == 48 * GIB + 16 * GIB + LMCACHE_OVERHEAD_BYTES
    assert tier.memory_verdict == "does_not_fit"
    assert tier.memory_tier_bytes == 16 * GIB
    # The tier holds 16 GiB x 0.8 before it evicts: 93,206 tokens at 147,456 bytes, two
    # 40,960-token requests.
    assert tier.memory_tier_tokens == int(16 * GIB * 0.8) // KV_BYTES_PER_TOKEN
    assert any("about 93,206 tokens" in line and "2 40,960-token" in line for line in tier.basis)
    assert fit(
        Nodes(sized("80Gi")), memory="48Gi", kv_offload_memory_tier_gb=16
    ).memory_verdict == ("fits")


def test_a_mixed_pool_or_an_unknown_node_may_not_fit() -> None:
    mixed = fit(Nodes(sized("64Gi"), sized("128Gi")), memory="96Gi")
    assert mixed.memory_verdict == "may_not_fit" and mixed.node_memory_bytes == 64 * GIB
    assert mixed.memory_reason is not None and "fits the larger" in mixed.memory_reason
    # Every node known and all too small: certain, mixed or not.
    over_all = fit(Nodes(sized("64Gi"), sized("80Gi")), memory="96Gi")
    assert over_all.memory_verdict == "does_not_fit"
    unknown = fit(Nodes(sized("128Gi"), node(A100)), memory="96Gi")
    assert unknown.memory_verdict == "may_not_fit"
    assert unknown.memory_reason is not None and "1 do(es) not" in unknown.memory_reason
    over_every_known = fit(Nodes(sized("64Gi"), node(A100)), memory="96Gi")
    assert over_every_known.memory_verdict == "may_not_fit"
    assert over_every_known.memory_reason is not None
    assert "no matching node can give more than 64.0 GiB, though" in over_every_known.memory_reason


def test_kubelet_quantities_are_read_as_bytes() -> None:
    for quantity, size in (
        ("65730312Ki", 65730312 * 1024),
        ("68719476736", 64 * GIB),
        ("64G", 64e9),
    ):
        assert memory_on_nodes([sized(quantity)], {}, [], 1).smallest_bytes == size
    assert memory_on_nodes([sized("64Gi\n")], {}, [], 1).unknown_nodes == 1
    assert memory_on_nodes([sized("0")], {}, [], 1).smallest_bytes == 0


def test_no_matching_node_says_so() -> None:
    view = fit(Nodes(sized("64Gi", {"pool": "a"})), memory="8Gi", node_selector={"pool": "b"})
    assert view.memory_verdict is None
    assert any("Node memory unknown: No node with 1 GPU(s)" in line for line in view.basis)


def test_the_memory_check_runs_when_the_model_cannot_be_read() -> None:
    offline = estimate_fit(
        body(memory="96Gi"),
        Sizer(SIZE),
        Hosts(),
        offline=True,
        nodes=Nodes(sized("64Gi")),
        products=PRODUCTS,
    )
    assert not offline.readable and offline.memory_verdict == "does_not_fit"
    unreadable = estimate_fit(
        body(memory="8Gi"),
        Sizer({**SIZE, "readable": False, "reason": "gated", "weights_bytes": None}),
        Hosts(),
        offline=False,
        nodes=Nodes(sized("64Gi")),
        products=PRODUCTS,
    )
    assert not unreadable.readable and unreadable.memory_verdict == "fits"


def test_a_tier_without_memory_still_says_what_it_holds() -> None:
    view = fit(None, kv_offload_memory_tier_gb=16)
    assert view.memory_tier_bytes == 16 * GIB and view.memory_tier_tokens is not None
    assert view.container_memory_bytes is None and view.memory_verdict is None


def test_the_gpu_verdicts_reason_stays_the_last_line() -> None:
    # The UI shows the basis's last line as the GPU verdict's reason.
    t4 = {"nvidia.com/gpu.memory": "15360"}
    view = fit(Nodes(sized("64Gi", t4)), memory="48Gi", kv_offload_memory_tier_gb=4)
    assert view.verdict == "does_not_fit"
    assert "weights alone" in view.basis[-1]


def test_without_memory_or_nodes_there_is_no_memory_verdict() -> None:
    assert fit(Nodes(sized("64Gi"))).memory_verdict is None
    unread = fit(Nodes(error="the api may not read nodes (403)"), memory="48Gi")
    assert unread.memory_verdict is None and unread.container_memory_bytes == 48 * GIB
    assert any("Node memory unknown" in line for line in unread.basis)
    # No node access at all still states the container and the tier.
    bare = fit(None, memory="8Gi", kv_offload_memory_tier_gb=1)
    assert bare.memory_verdict is None and bare.memory_tier_tokens is not None


def test_memory_on_nodes_matches_as_the_gpu_check_does() -> None:
    found = memory_on_nodes([sized("64Gi"), sized("512Gi", gpus=0)], {}, [], 1)
    assert (found.smallest_bytes, found.largest_bytes, found.nodes) == (64 * GIB, 64 * GIB, 1)
    assert memory_on_nodes([sized("garbage")], {}, [], 1).unknown_nodes == 1


def test_kv_offload_is_for_vllm_only() -> None:
    with pytest.raises(ValidationError):
        body(kv_offload_memory_tier_gb=0)
    with pytest.raises(ValidationError):
        body(server="sglang", kv_offload_memory_tier_gb=4)


def test_a_milli_memory_is_a_typo() -> None:
    with pytest.raises(ValidationError):
        body(memory="64m")
    with pytest.raises(ValidationError):
        body(memory="0")


def test_a_hosts_tier_says_what_it_holds_without_a_node_check() -> None:
    host = estimate_fit(
        body(placement="host", host_id="01HOST", kv_offload_memory_tier_gb=16),
        Sizer(SIZE),
        Hosts(24),
        offline=False,
        products=PRODUCTS,
    )
    assert host.memory_tier_tokens == int(16 * GIB * 0.8) // KV_BYTES_PER_TOKEN
    assert host.memory_verdict is None and host.container_memory_bytes is None


def test_a_sidecar_asks_for_the_tier_in_its_own_container() -> None:
    # vLLM's container keeps its 48 GiB; LMCache's asks for the 16 GiB tier and its 2 GiB: the pod
    # asks for 66 GiB, as the container does with LMCache in it.
    sidecar = fit(
        Nodes(sized("64Gi")),
        memory="48Gi",
        kv_offload_memory_tier_gb=16,
        kv_offload_placement="sidecar",
    )
    assert sidecar.container_memory_bytes == 48 * GIB
    assert sidecar.sidecar_memory_bytes == 16 * GIB + LMCACHE_OVERHEAD_BYTES
    assert sidecar.memory_verdict == "does_not_fit"
    assert sidecar.memory_reason is not None and sidecar.memory_reason.startswith(
        "The pod asks for 66.0 GiB"
    )
    assert any(
        line.startswith("Pod memory 66.0 GiB: vLLM's container 48Gi") for line in sidecar.basis
    )
    fits = fit(
        Nodes(sized("80Gi")),
        memory="48Gi",
        kv_offload_memory_tier_gb=16,
        kv_offload_placement="sidecar",
    )
    assert fits.memory_verdict == "fits"
    # In vLLM's container (the default), there is no sidecar.
    assert fit(Nodes(sized("80Gi")), memory="48Gi").sidecar_memory_bytes is None
    with pytest.raises(ValidationError):
        body(placement="host", host_id="01HOST", kv_offload_placement="sidecar")
