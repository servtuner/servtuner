"""The GPU memory of the Kubernetes nodes a managed server would land on, from their labels."""

from collections.abc import Sequence
from pathlib import Path
from typing import Any

import pytest

from servtuner_api.managed_targets.estimate import EstimateRequest, estimate_fit
from servtuner_api.managed_targets.fields import Toleration
from servtuner_api.managed_targets.node_gpus import (
    GIB,
    MIB,
    NODE_CACHE_SECONDS,
    LightkubeNodeLister,
    NodesUnreadableError,
    gpu_memory_on_nodes,
    product_memory,
)
from servtuner_api.specs import SpecValidator
from tests.test_estimate import SIZE, Hosts, Sizer

GPU_TAINT = {"key": "nvidia.com/gpu", "effect": "NoSchedule"}
# An excerpt of the GPU catalog's product names (product_memory's shape); the real catalog is
# checked against the real bench below.
PRODUCTS = {
    "nvidia-l4": 24 * GIB,
    "nvidia-l40s": 48 * GIB,
    "nvidia-a10": 24 * GIB,
    "tesla-t4": 16 * GIB,
    "nvidia-gh200-480gb": 96 * GIB,
}


def node(
    labels: dict[str, str],
    gpus: int = 1,
    taints: list[dict[str, str]] | None = None,
    resource: str = "nvidia.com/gpu",
) -> dict[str, Any]:
    return {
        "metadata": {"name": "n", "labels": labels},
        "spec": {"taints": taints or []},
        "status": {"allocatable": {resource: str(gpus), "cpu": "16"}},
    }


def tolerate(**fields: Any) -> list[Toleration]:
    return [Toleration.model_validate(fields)]


def smallest(nodes: list[dict[str, Any]], gpus: int = 1, **matching: Any) -> int | None:
    found = gpu_memory_on_nodes(
        nodes,
        matching.get("selector", {}),
        matching.get("tolerations", []),
        gpus,
        products=PRODUCTS,
    )
    return found.smallest_bytes


def test_each_label_a_node_may_carry() -> None:
    cases = {
        "GPU Feature Discovery (MiB)": ({"nvidia.com/gpu.memory": "81559"}, 81559 * MIB, False),
        "Karpenter (MiB, EC2's published size)": (
            {"karpenter.k8s.aws/instance-gpu-memory": "24576"},
            24 * GIB,
            True,
        ),
        "EKS Auto Mode (MiB, EC2's published size)": (
            {"eks.amazonaws.com/instance-gpu-memory": "23028"},
            23028 * MIB,
            True,
        ),
        "a product name with its size": (
            {"nvidia.com/gpu.product": "NVIDIA-A100-SXM4-80GB"},
            80 * GIB,
            True,
        ),
        "a product in the GPU catalog": ({"nvidia.com/gpu.product": "NVIDIA-L40S"}, 48 * GIB, True),
        "GKE's accelerator label": (
            {"cloud.google.com/gke-accelerator": "nvidia-l4"},
            24 * GIB,
            True,
        ),
        "a MIG profile": (
            {"nvidia.com/gpu.product": "NVIDIA-A100-SXM4-40GB-MIG-1g.5gb"},
            5 * GIB,
            True,
        ),
    }
    for name, (labels, expected, nominal) in cases.items():
        found = gpu_memory_on_nodes([node(labels)], {}, [], 1, products=PRODUCTS)
        assert (found.smallest_bytes, found.is_nominal) == (expected, nominal), name
        assert found.source is not None


def test_names_are_matched_whole_and_mig_without_a_profile_is_unknown() -> None:
    # "nvidia-a10" is in the catalog; an A100 without its size must not read as one.
    assert smallest([node({"nvidia.com/gpu.product": "NVIDIA-A100-PCIE"})]) is None
    assert smallest([node({"nvidia.com/gpu.product": "NVIDIA-A100-SXM4-MIG"})]) is None
    assert smallest([node({"nvidia.com/gpu.product": "NVIDIA-A10"})]) == 24 * GIB


def test_a_figure_that_is_not_mib_is_not_believed() -> None:
    # An old GPU Feature Discovery published bytes: out of range, so the product name answers.
    labels = {
        "nvidia.com/gpu.memory": str(80 * GIB),
        "nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3",
    }
    found = gpu_memory_on_nodes([node(labels)], {}, [], 1, products=PRODUCTS)
    assert found.smallest_bytes == 80 * GIB
    assert found.source is not None and "gpu.product" in found.source


def test_nodes_are_matched_as_the_scheduler_would() -> None:
    dedicated = [{"key": "dedicated", "value": "ml", "effect": "NoSchedule"}]
    l4 = node({"pool": "l4", "nvidia.com/gpu.memory": "23034"}, taints=dedicated)
    a100 = node({"pool": "a100", "nvidia.com/gpu.memory": "81559"})
    cpu = node({"pool": "cpu", "nvidia.com/gpu.memory": "999999"}, gpus=0)
    nodes = [l4, a100, cpu]
    # Without a toleration the tainted L4 is out, and the CPU node has no GPU allocatable.
    assert smallest(nodes) == 81559 * MIB
    tolerated = gpu_memory_on_nodes(
        nodes, {}, tolerate(key="dedicated", value="ml"), 1, products=PRODUCTS
    )
    assert (tolerated.smallest_bytes, tolerated.largest_bytes, tolerated.nodes) == (
        23034 * MIB,
        81559 * MIB,
        2,
    )
    assert any("mix GPUs" in note for note in tolerated.notes)
    assert smallest(nodes, selector={"pool": "a100"}) == 81559 * MIB
    # An empty key with Exists tolerates every taint; Equal needs the value.
    assert (
        gpu_memory_on_nodes([l4], {}, tolerate(operator="Exists"), 1, products=PRODUCTS).nodes == 1
    )
    assert (
        gpu_memory_on_nodes(
            [l4], {}, tolerate(key="dedicated", value="web"), 1, products=PRODUCTS
        ).nodes
        == 0
    )
    # PreferNoSchedule never keeps a pod off.
    soft = node(
        {"nvidia.com/gpu.memory": "23034"}, taints=[{"key": "x", "effect": "PreferNoSchedule"}]
    )
    assert gpu_memory_on_nodes([soft], {}, [], 1, products=PRODUCTS).nodes == 1


def test_the_gpu_taint_is_tolerated_for_a_pod_that_requests_gpus() -> None:
    # GKE and EKS GPU pools carry nvidia.com/gpu:NoSchedule; ExtendedResourceToleration adds the
    # toleration to every pod that requests the resource.
    gke = node({"cloud.google.com/gke-accelerator": "nvidia-l4"}, taints=[GPU_TAINT])
    assert gpu_memory_on_nodes([gke], {}, [], 1, products=PRODUCTS).nodes == 1
    assert (
        gpu_memory_on_nodes([gke], {}, [], 0, products=PRODUCTS).nodes == 0
    )  # no GPU asked for: no toleration


def test_only_nodes_with_enough_gpus_count() -> None:
    t4s = node({"nvidia.com/gpu.memory": "15360"}, gpus=1)
    a100s = node({"nvidia.com/gpu.memory": "81559"}, gpus=4)
    found = gpu_memory_on_nodes([t4s, a100s], {}, [], 2, products=PRODUCTS)
    assert (found.smallest_bytes, found.nodes) == (81559 * MIB, 1)
    assert gpu_memory_on_nodes([t4s], {}, [], 2, products=PRODUCTS).reason is not None


def test_only_nvidia_gpus_count_as_the_deployer_requests_them() -> None:
    amd = node({"amd.com/gpu.vram": "192G"}, resource="amd.com/gpu")
    assert gpu_memory_on_nodes([amd], {}, [], 1, products=PRODUCTS).nodes == 0


def test_what_the_nodes_cannot_say() -> None:
    none = gpu_memory_on_nodes([node({"pool": "a"}, gpus=0)], {}, [], 1, products=PRODUCTS)
    assert none.smallest_bytes is None and none.reason is not None and "No node" in none.reason
    unlabelled = gpu_memory_on_nodes([node({"pool": "a"})], {}, [], 1, products=PRODUCTS)
    assert unlabelled.smallest_bytes is None and unlabelled.unknown_nodes == 1
    labelled = node({"nvidia.com/gpu.memory": "15360"})
    mixed = gpu_memory_on_nodes([node({"pool": "a"}), labelled], {}, [], 1, products=PRODUCTS)
    assert mixed.unknown_nodes == 1 and any("do not say" in note for note in mixed.notes)


def test_mig_and_shared_gpus_are_noted() -> None:
    mig = node(
        {
            "nvidia.com/gpu.memory": "4864",
            "nvidia.com/gpu.product": "NVIDIA-A100-SXM4-40GB-MIG-1g.5gb",
        }
    )
    shared = node(
        {
            "nvidia.com/gpu.memory": "15360",
            "nvidia.com/gpu.count": "1",
            "nvidia.com/gpu.replicas": "4",
        }
    )
    assert any(
        "MIG" in note for note in gpu_memory_on_nodes([mig], {}, [], 1, products=PRODUCTS).notes
    )
    assert any(
        "shares its GPUs" in note
        for note in gpu_memory_on_nodes([shared], {}, [], 1, products=PRODUCTS).notes
    )


class Nodes:
    def __init__(self, *nodes: dict[str, Any], error: str | None = None) -> None:
        self.nodes, self.error = list(nodes), error

    def list_nodes(self) -> list[dict[str, Any]]:
        if self.error:
            raise NodesUnreadableError(self.error)
        return self.nodes


def body(**fields: Any) -> EstimateRequest:
    return EstimateRequest.model_validate({"model": "Qwen/Qwen3-8B", **fields})


def fit(nodes: Nodes, **fields: Any) -> Any:
    return estimate_fit(
        body(**fields), Sizer(SIZE), Hosts(), offline=False, nodes=nodes, products=PRODUCTS
    )


T4 = {"nvidia.com/gpu.memory": "15360"}
A100 = {"nvidia.com/gpu.memory": "81559"}


def test_the_estimate_on_matching_nodes() -> None:
    # 16 GiB of weights and 5.6 GiB for one 40,960-token request.
    fits = fit(Nodes(node(A100)))
    assert fits.verdict == "fits" and fits.gpu_memory_bytes == 81559 * MIB
    assert fits.gpu_memory_source is not None and "1 matching node" in fits.gpu_memory_source
    assert fit(Nodes(node(T4))).verdict == "does_not_fit"
    two = fit(Nodes(node(T4, gpus=2)), gpus=2, tensor_parallel_size=2)
    assert two.gpu_memory_bytes == 2 * 15360 * MIB and two.verdict == "fits"


def test_a_mixed_pool_or_unknown_nodes_may_not_fit_rather_than_certainly_not() -> None:
    mixed = fit(Nodes(node(T4), node(A100)))
    assert mixed.verdict == "may_not_fit"
    assert any("fits the larger matching nodes" in line for line in mixed.basis)
    # The weights alone are over the T4, and another node does not say its memory: maybe.
    assert fit(Nodes(node(T4), node({"pool": "x"}))).verdict == "may_not_fit"
    # Both cards too small: certain.
    assert fit(Nodes(node(T4), node({"nvidia.com/gpu.memory": "16384"}))).verdict == "does_not_fit"


def test_a_published_size_with_a_thin_margin_may_not_fit() -> None:
    # 22.8 GiB of weights and a 1,024-token request (0.14 GiB) on an L4 sold as 24 GB: it fits
    # the published size with 1.06 GiB to spare, but the card reports about 22.5 GiB.
    big = {**SIZE, "weights_bytes": int(22.8 * GIB), "max_context": 1024}
    l4 = estimate_fit(
        body(),
        Sizer(big),
        Hosts(),
        offline=False,
        nodes=Nodes(node({"nvidia.com/gpu.product": "NVIDIA-L4"})),
        products=PRODUCTS,
    )
    assert l4.verdict == "may_not_fit"
    assert any("published size" in line for line in l4.basis)
    assert l4.gpu_memory_source is not None and "published size" in l4.gpu_memory_source
    # The usual 8B need (21.6 GiB) has room on the L4's published size: it fits.
    assert fit(Nodes(node({"nvidia.com/gpu.product": "NVIDIA-L4"}))).verdict == "fits"


def test_without_node_access_the_estimate_states_the_need_and_why() -> None:
    view = fit(Nodes(error="the api may not read nodes (403): set rbac.api.readNodes"))
    assert view.verdict is None and view.gpu_memory_bytes is None
    assert any("rbac.api.readNodes" in line for line in view.basis)
    no_match = fit(Nodes(node({"pool": "l4"})), node_selector={"pool": "h100"})
    assert no_match.verdict is None
    assert any("No node with 1 GPU(s) allocatable matches" in line for line in no_match.basis)


def test_tolerations_are_validated() -> None:
    with pytest.raises(ValueError):
        body(tolerations=[{"operator": "Sometimes"}])


class Client:
    def __init__(self, error: Exception | None = None) -> None:
        self.calls, self.error = 0, error

    def list(self, _: object) -> Sequence[object]:
        self.calls += 1
        if self.error:
            raise self.error
        return []


def test_the_lister_reuses_its_client_and_the_list_for_a_while() -> None:
    clock = [0.0]
    client = Client()
    lister = LightkubeNodeLister(client, clock=lambda: clock[0])
    lister.list_nodes()
    lister.list_nodes()
    assert client.calls == 1
    clock[0] += NODE_CACHE_SECONDS + 1
    lister.list_nodes()
    assert client.calls == 2


def test_the_lister_says_what_failed() -> None:
    from lightkube import ApiError
    from lightkube.models.meta_v1 import Status

    def api_error(code: int) -> ApiError:
        error = ApiError.__new__(ApiError)
        error.status = Status(code=code)
        return error

    with pytest.raises(NodesUnreadableError, match="set rbac.api.readNodes"):
        LightkubeNodeLister(Client(api_error(403))).list_nodes()
    with pytest.raises(NodesUnreadableError, match="failed to list nodes \\(500\\)"):
        LightkubeNodeLister(Client(api_error(500))).list_nodes()
    with pytest.raises(NodesUnreadableError, match="no in-cluster config"):
        LightkubeNodeLister(Client(RuntimeError("no in-cluster config"))).list_nodes()


def test_unknown_nodes_weaken_a_fit_too() -> None:
    # A 60 GiB model on one labelled 80 GiB node and one GPU node that says nothing.
    big = {**SIZE, "weights_bytes": 60 * GIB, "max_context": 1024}
    view = estimate_fit(
        body(), Sizer(big), Hosts(), offline=False, nodes=Nodes(node(A100), node({"pool": "x"}))
    )
    assert view.verdict == "may_not_fit"
    assert any("might have a smaller card" in line for line in view.basis)


def test_ec2_published_sizes_get_the_published_size_rule() -> None:
    # A Karpenter g5 says 24,576 MiB; its A10G exposes about 23,028: 23.5 GiB is not certain.
    g5 = node({"karpenter.k8s.aws/instance-gpu-memory": "24576"})
    need = {**SIZE, "weights_bytes": int(23.4 * GIB), "max_context": 1024}
    view = estimate_fit(body(), Sizer(need), Hosts(), offline=False, nodes=Nodes(g5))
    assert view.verdict == "may_not_fit"
    # GPU Feature Discovery's figure is measured: the same need on a card that reports 24,576 fits.
    measured = node({"nvidia.com/gpu.memory": "24576"})
    assert (
        estimate_fit(body(), Sizer(need), Hosts(), offline=False, nodes=Nodes(measured)).verdict
        == "fits"
    )


def test_the_published_size_rule_follows_the_smallest_card() -> None:
    # The smallest card is measured; a larger one's size is published: the fit is judged exactly.
    measured = node({"nvidia.com/gpu.memory": "24576"})
    published = node({"nvidia.com/gpu.product": "NVIDIA-L40S"})
    found = gpu_memory_on_nodes([measured, published], {}, [], 1, products=PRODUCTS)
    assert (found.smallest_bytes, found.is_nominal) == (24576 * MIB, False)


def test_a_failed_node_read_is_reused_for_a_while() -> None:
    from lightkube import ApiError
    from lightkube.models.meta_v1 import Status

    error = ApiError.__new__(ApiError)
    error.status = Status(code=403)
    clock = [0.0]
    client = Client(error)
    lister = LightkubeNodeLister(client, clock=lambda: clock[0])
    for _ in range(3):
        with pytest.raises(NodesUnreadableError, match="rbac.api.readNodes"):
            lister.list_nodes()
    assert client.calls == 1


def test_a_published_size_just_above_a_measured_card_is_the_smaller() -> None:
    # A measured 24,564 MiB card and a GKE L4 (published 24 GB, really about 22.5): the L4 counts.
    measured = node({"nvidia.com/gpu.memory": "24564"})
    l4 = node({"cloud.google.com/gke-accelerator": "nvidia-l4"})
    found = gpu_memory_on_nodes([measured, l4], {}, [], 1, products=PRODUCTS)
    assert (found.smallest_bytes, found.is_nominal) == (24 * GIB, True)
    # 23.5 GiB needed: not certain on the L4.
    need = {**SIZE, "weights_bytes": int(23.4 * GIB), "max_context": 1024}
    view = estimate_fit(body(), Sizer(need), Hosts(), offline=False, nodes=Nodes(measured, l4))
    assert view.verdict == "may_not_fit"


def test_a_tie_takes_the_published_size_whatever_the_order() -> None:
    measured = node({"nvidia.com/gpu.memory": "24576"})
    published = node({"karpenter.k8s.aws/instance-gpu-memory": "24576"})
    for nodes in ([measured, published], [published, measured]):
        assert gpu_memory_on_nodes(nodes, {}, [], 1, products=PRODUCTS).is_nominal is True


def test_weights_over_every_known_card_with_an_unknown_node_say_why_maybe() -> None:
    view = fit(Nodes(node(T4), node({"pool": "x"})))
    assert view.verdict == "may_not_fit"
    assert view.basis[-1].endswith("might be larger.")


def test_tight_is_judged_on_what_a_published_size_may_really_leave() -> None:
    # 21.6 GiB needed on an L40S published as 48 GB: plenty either way, not tight.
    roomy = fit(Nodes(node({"nvidia.com/gpu.product": "NVIDIA-L40S"})))
    assert (roomy.verdict, roomy.is_tight) == ("fits", None)
    # 21.6 GiB on a published 24 GB L4: 2.4 GiB on paper, but less the 7.5% shortfall (1.8 GiB) only
    # 0.6 GiB, under vLLM's 0.87 GiB floor: tight.
    l4 = fit(Nodes(node({"nvidia.com/gpu.product": "NVIDIA-L4"})))
    assert (l4.verdict, l4.is_tight) == ("fits", True)


def test_a_may_not_fit_is_never_also_tight() -> None:
    view = fit(Nodes(node(A100), node({"pool": "x"})), max_model_len=1024)
    assert view.verdict == "may_not_fit" and view.is_tight is None
    assert view.basis[-1].startswith("It fits every matching node")


def test_the_catalog_answers_before_a_stated_size_and_a_shared_gpu_is_the_same_card() -> None:
    # A GH200's name states the superchip's 480 GB; its GPU has 96.
    assert smallest([node({"nvidia.com/gpu.product": "NVIDIA-GH200-480GB"})]) == 96 * GIB
    # Time-slicing with renameByDefault adds -SHARED to the name.
    assert smallest([node({"nvidia.com/gpu.product": "Tesla-T4-SHARED"})]) == 16 * GIB
    # Without the catalog, only a stated size answers.
    unnamed = [node({"nvidia.com/gpu.product": "NVIDIA-L4"})]
    assert gpu_memory_on_nodes(unnamed, {}, [], 1, products={}).smallest_bytes is None


def test_the_real_gpu_catalog_names_the_cards_nodes_report(bench_binary: Path) -> None:
    products = product_memory(SpecValidator(bench_binary).gpu_catalog())

    def size(product: str) -> int | None:
        found = gpu_memory_on_nodes(
            [node({"nvidia.com/gpu.product": product})], {}, [], 1, products=products
        )
        return found.smallest_bytes

    # Names that do not state their memory, from GPU Feature Discovery and GKE.
    for product, gib in {
        "Tesla-T4": 16,
        "nvidia-tesla-t4": 16,
        "NVIDIA-L4": 24,
        "nvidia-l4": 24,
        "NVIDIA-A10G": 24,
        "NVIDIA-A10": 24,
        "NVIDIA-L40S": 48,
        "NVIDIA-H100-NVL": 94,
        "NVIDIA-H200": 141,
        "nvidia-tesla-a100": 40,
        "nvidia-tesla-v100": 16,
        "Tesla-P4": 8,
        "NVIDIA-GeForce-RTX-3070": 8,
        "NVIDIA-GH200-480GB": 96,
    }.items():
        assert size(product) == gib * GIB, product
    assert size("NVIDIA-A100-PCIE") is None
