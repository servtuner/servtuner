"""The GPU memory of the Kubernetes nodes a managed server would land on.

Read from the nodes' labels through the Kubernetes API, so it works air-gapped. Sources, in
order, per node: NVIDIA GPU Feature Discovery's ``nvidia.com/gpu.memory`` (MiB; the GPU
Operator sets it by default), Karpenter's and EKS's ``instance-gpu-memory`` (MiB), then the
GPU's product name (``nvidia.com/gpu.product``, GKE's accelerator label): a MIG profile's slice,
the GPU catalog's class that lists the name (``servtuner gpus``), else the card's stated size
("NVIDIA-A100-SXM4-80GB"). A size from a name is nominal: cards report a little less, which the
caller allows for.
Nodes are matched as the scheduler would: enough NVIDIA GPUs allocatable (the deployer requests
nvidia.com/gpu), the server's node selector, and no NoSchedule or NoExecute taint it does not
tolerate. The smallest and the largest card among them are both kept: the scheduler picks.
"""

from __future__ import annotations

import re
import threading
import time
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass, field
from typing import Any, Protocol

from servtuner_api.deployer.manifests import GPU_RESOURCE
from servtuner_api.managed_targets.fields import QUANTITY, Toleration, quantity_value
from servtuner_api.models.generated.gpu_catalog_schema import GpuCatalog

MIB = 1024**2
GIB = 1024**3

# Labels that state one GPU's memory in MiB, most specific first, and whether the figure is
# measured: GPU Feature Discovery reads the card; Karpenter and EKS give EC2's published size (a g5
# says 24,576 MiB while its A10G exposes about 23,028).
MIB_LABELS = (
    ("nvidia.com/gpu.memory", False),  # GPU Feature Discovery
    ("karpenter.k8s.aws/instance-gpu-memory", True),  # Karpenter on AWS
    ("eks.amazonaws.com/instance-gpu-memory", True),  # EKS Auto Mode
)
PRODUCT_LABELS = ("nvidia.com/gpu.product", "cloud.google.com/gke-accelerator")
# GPU Feature Discovery's count and its time-slicing or MPS replicas.
COUNT_LABEL = "nvidia.com/gpu.count"
REPLICAS_LABEL = "nvidia.com/gpu.replicas"
# A MiB figure outside this range is not MiB (an old GPU Feature Discovery published other units).
MIB_RANGE = (1024, 2 * 1024 * 1024)
# Taint effects that keep a pod off a node unless it tolerates them.
BLOCKING_EFFECTS = ("NoSchedule", "NoExecute")

# GPU Feature Discovery's suffix for a GPU shared by time-slicing with renameByDefault: the same
# card, so its name is matched without it.
SHARED_SUFFIX = "-shared"

# How much less than its published size a card reports to the server: an L4 sold as 24 GB shows
# 23,034 MiB and a T4 sold as 16 GB 15,360 MiB (6.3% short), a Tesla P4 sold as 8 GB 7,611 MiB
# (7.1%); a fit closer than this to a published size is not certain.
NOMINAL_SHORTFALL = 0.075

# How long a node list, or a failure to read one, is reused: the form asks on every edit, and GPU
# pools (and the api's access) change rarely.
NODE_CACHE_SECONDS = 60


class NodeLister(Protocol):
    """Lists the cluster's nodes as JSON; raises NodesUnreadableError when it may not."""

    def list_nodes(self) -> list[dict[str, Any]]: ...


class NodesUnreadableError(Exception):
    """The api may not read nodes (no cluster-wide read access) or the API server failed."""


@dataclass(frozen=True)
class NodeGpuMemory:
    """One GPU's memory on the matching nodes, smallest and largest, and how it was found.

    ``is_nominal`` says the smallest card's size is a published one (a product name, or EC2's
    figure in Karpenter's and EKS's labels): cards report a little less;
    ``unknown_nodes`` counts matching nodes that do not say their memory."""

    smallest_bytes: int | None
    largest_bytes: int | None
    source: str | None
    nodes: int
    is_nominal: bool = False
    unknown_nodes: int = 0
    notes: list[str] = field(default_factory=list)
    reason: str | None = None


def product_memory(catalog: GpuCatalog) -> dict[str, int]:
    """The GPU catalog's product names, lower case, each to its class's published memory in
    bytes: what a node's product name says when the name does not state it."""
    return {
        name.root.lower(): int(gpu.memory_gib * GIB)
        for gpu in catalog.gpus
        for name in gpu.product_names or []
    }


def gpu_memory_on_nodes(
    nodes: Sequence[Mapping[str, Any]],
    node_selector: Mapping[str, str],
    tolerations: Sequence[Toleration],
    gpus: int,
    *,
    products: Mapping[str, int],
) -> NodeGpuMemory:
    """One GPU's memory on the nodes a server asking for ``gpus`` GPUs could land on;
    ``products`` is ``product_memory`` of the GPU catalog."""
    wanted = max(gpus, 1)
    matching = matching_nodes(nodes, node_selector, tolerations, gpus)
    if not matching:
        return NodeGpuMemory(
            None,
            None,
            None,
            0,
            reason=f"No node with {wanted} GPU(s) allocatable matches the server's node "
            "selector and tolerations.",
        )
    found = [(_memory_of(node, products), node) for node in matching]
    known = [(memory, source, nominal, node) for (memory, source, nominal), node in found if memory]
    if not known:
        return NodeGpuMemory(
            None,
            None,
            None,
            len(matching),
            unknown_nodes=len(matching),
            reason="The matching nodes do not say their GPUs' memory (no GPU Feature Discovery "
            "labels, and no product in servtuner's GPU catalog).",
        )
    # The smallest card is the one that may hold least: a published size counts as what it might
    # really be (less the shortfall), and on a tie the published one is the less certain.
    smallest, source, smallest_is_nominal, _ = min(
        known,
        key=lambda item: (item[0] * (1 - NOMINAL_SHORTFALL) if item[2] else item[0], not item[2]),
    )
    largest = max(memory for memory, _, _, _ in known)
    notes = []
    if largest != smallest:
        notes.append(
            f"The matching nodes mix GPUs ({smallest / GIB:.1f} to {largest / GIB:.1f} GiB): "
            "the scheduler picks one."
        )
    unknown = len(matching) - len(known)
    if unknown:
        notes.append(f"{unknown} matching node(s) do not say their GPU memory.")
    labels_of = [_labels(node) for _, _, _, node in known]
    if any("MIG" in labels.get("nvidia.com/gpu.product", "") for labels in labels_of):
        notes.append("A matching node splits its GPUs with MIG: the memory is one slice's.")
    if any(
        _int(labels.get(REPLICAS_LABEL)) > max(_int(labels.get(COUNT_LABEL)), 1)
        for labels in labels_of
    ):
        notes.append(
            "A matching node shares its GPUs (time-slicing or MPS): other pods may hold part "
            "of the memory."
        )
    return NodeGpuMemory(
        smallest,
        largest,
        source,
        len(matching),
        # The fit is judged on the smallest card, so its own figure decides.
        is_nominal=smallest_is_nominal,
        unknown_nodes=unknown,
        notes=notes,
    )


def format_gib(size: int) -> str:
    return f"{size / GIB:.1f} GiB"


def matching_nodes(
    nodes: Sequence[Mapping[str, Any]],
    node_selector: Mapping[str, str],
    tolerations: Sequence[Toleration],
    gpus: int,
) -> list[Mapping[str, Any]]:
    """The nodes a server asking for ``gpus`` GPUs could land on, as the scheduler matches them."""
    wanted = max(gpus, 1)
    return [
        node
        for node in nodes
        if _gpus_allocatable(node) >= wanted
        and _selected(node, node_selector)
        and _tolerated(node, tolerations, requests_gpus=gpus > 0)
    ]


@dataclass(frozen=True)
class NodeMemory:
    """The memory the matching nodes can give pods (``status.allocatable.memory``), smallest and
    largest, or why it is unknown."""

    smallest_bytes: int | None
    largest_bytes: int | None
    nodes: int
    unknown_nodes: int = 0
    reason: str | None = None


def memory_on_nodes(
    nodes: Sequence[Mapping[str, Any]],
    node_selector: Mapping[str, str],
    tolerations: Sequence[Toleration],
    gpus: int,
) -> NodeMemory:
    """The allocatable memory of the nodes a server asking for ``gpus`` GPUs could land on.
    Allocatable is the node's memory less what the kubelet reserves, before other pods' requests."""
    matching = matching_nodes(nodes, node_selector, tolerations, gpus)
    if not matching:
        return NodeMemory(
            None,
            None,
            0,
            reason=f"No node with {max(gpus, 1)} GPU(s) allocatable matches the server's node "
            "selector and tolerations.",
        )
    known = [memory for node in matching if (memory := _memory_allocatable(node)) is not None]
    if not known:
        return NodeMemory(
            None,
            None,
            len(matching),
            unknown_nodes=len(matching),
            reason="The matching nodes do not say their allocatable memory.",
        )
    return NodeMemory(min(known), max(known), len(matching), len(matching) - len(known))


def _memory_allocatable(node: Mapping[str, Any]) -> int | None:
    allocatable = (node.get("status") or {}).get("allocatable") or {}
    quantity = str(allocatable.get("memory", ""))
    # Exponent forms ("129e6"), legal but not used by kubelets, count as unknown: the safe side.
    return int(quantity_value(quantity)) if re.fullmatch(QUANTITY, quantity) else None


def _labels(node: Mapping[str, Any]) -> Mapping[str, str]:
    return (node.get("metadata") or {}).get("labels") or {}


def _int(value: str | None) -> int:
    return int(value) if value and value.isdigit() else 0


def _gpus_allocatable(node: Mapping[str, Any]) -> int:
    allocatable = (node.get("status") or {}).get("allocatable") or {}
    return _int(str(allocatable.get(GPU_RESOURCE, "")))


def _selected(node: Mapping[str, Any], selector: Mapping[str, str]) -> bool:
    labels = _labels(node)
    return all(labels.get(key) == value for key, value in selector.items())


def _tolerated(
    node: Mapping[str, Any], tolerations: Sequence[Toleration], *, requests_gpus: bool
) -> bool:
    taints = (node.get("spec") or {}).get("taints") or []
    return all(
        # Kubernetes' ExtendedResourceToleration admission plugin (on in GKE and EKS) adds a
        # toleration for the GPU resource's own taint to every pod that requests it.
        (requests_gpus and taint.get("key") == GPU_RESOURCE)
        or any(_tolerates(toleration, taint) for toleration in tolerations)
        for taint in taints
        if taint.get("effect") in BLOCKING_EFFECTS
    )


def _tolerates(toleration: Toleration, taint: Mapping[str, Any]) -> bool:
    """Kubernetes' rule: an empty key with Exists tolerates every taint; an empty effect, any."""
    key = toleration.key or ""
    if key and key != taint.get("key"):
        return False
    if not key and toleration.operator != "Exists":
        return False
    if toleration.operator == "Equal" and (toleration.value or "") != (taint.get("value") or ""):
        return False
    return not toleration.effect or toleration.effect == taint.get("effect")


def _memory_of(
    node: Mapping[str, Any], products: Mapping[str, int]
) -> tuple[int | None, str | None, bool]:
    """One GPU's memory on the node, the label it came from, and whether it is nominal."""
    labels = _labels(node)
    for label, published in MIB_LABELS:
        mib = _int(labels.get(label))
        if MIB_RANGE[0] <= mib <= MIB_RANGE[1]:
            return mib * MIB, label, published
    for label in PRODUCT_LABELS:
        product = labels.get(label, "")
        if product and (size := _product_bytes(product, products)):
            return size, f"{label} ({product})", True
    return None, None, False


def _product_bytes(product: str, products: Mapping[str, int]) -> int | None:
    """A product name's nominal memory: a MIG profile's slice ("…-MIG-1g.5gb"), else the GPU
    catalog's class for the whole name, else the card's stated size ("…-80GB"). The catalog comes
    before the stated size: a GH200's name states the superchip's 480 GB, not its GPU's 96."""
    if mig := re.search(r"MIG-\d+g\.(\d+)gb", product, re.IGNORECASE):
        return int(mig.group(1)) * GIB
    if "MIG" in product:
        return None  # a slice of a card whose profile is not named: not the card's size
    name = product.lower().removesuffix(SHARED_SUFFIX)
    if name in products:
        return products[name]
    if stated := re.search(r"(\d+)\s*GB", product, re.IGNORECASE):
        return int(stated.group(1)) * GIB
    return None


class LightkubeNodeLister:
    """``NodeLister`` over lightkube with the pod's in-cluster config: one client, and the node
    list reused for ``NODE_CACHE_SECONDS``. Reading nodes needs the chart's
    ``rbac.api.readNodes`` (a ClusterRole: nodes are cluster-wide)."""

    def __init__(self, client: Any | None = None, clock: Callable[[], float] = time.monotonic):
        self._client = client
        self._clock = clock
        self._lock = threading.Lock()
        self._cached: tuple[float, list[dict[str, Any]] | NodesUnreadableError] | None = None

    def list_nodes(self) -> list[dict[str, Any]]:
        from lightkube import ApiError, Client
        from lightkube.resources.core_v1 import Node

        with self._lock:
            now = self._clock()
            if self._cached and now - self._cached[0] < NODE_CACHE_SECONDS:
                if isinstance(self._cached[1], NodesUnreadableError):
                    raise self._cached[1]
                return self._cached[1]
            try:
                if self._client is None:
                    self._client = Client()
                nodes = [node.to_dict() for node in self._client.list(Node)]
            except ApiError as error:
                code = error.status.code
                failure = NodesUnreadableError(
                    f"the api may not read nodes ({code}): set rbac.api.readNodes"
                    if code in (401, 403)
                    else f"the API server failed to list nodes ({code})"
                )
                self._cached = (now, failure)
                raise failure from None
            except Exception as error:  # noqa: BLE001 - no cluster, no config: say so, never fail
                failure = NodesUnreadableError(f"nodes could not be read: {error}")
                self._cached = (now, failure)
                raise failure from None
            self._cached = (now, nodes)
            return nodes
