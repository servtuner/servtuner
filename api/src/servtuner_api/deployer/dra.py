"""Whether a cluster can give LMCache's sidecar vLLM's GPUs (kv_offload placement sidecar).

Both containers name one DRA claim, so the cluster needs DRA (resource.k8s.io/v1) and the NVIDIA
DRA driver publishing whole GPUs: a ResourceSlice from the driver with a device of type gpu. A
DeviceClass alone is not enough: the driver's chart installs its classes even on a node where its
kubelet plugin never starts, and then no slice is published and every claim stays unallocatable.
A class counts when its selectors pick such a device.
"""

from __future__ import annotations

import re
from collections.abc import Mapping, Sequence
from dataclasses import dataclass
from typing import Any

from servtuner_api.deployer.base import ForbiddenError, ManagedCluster, ResourceTypeMissingError

DRA_API_VERSION = "resource.k8s.io/v1"


# The NVIDIA DRA driver's name, which is also the domain of its device attributes, and the type
# attribute of a whole GPU (others are MIG slices and VFIO devices).
NVIDIA_GPU_DRIVER = "gpu.nvidia.com"
GPU_DEVICE_TYPE = "gpu"


NO_DRA = (
    "the cluster serves no DRA resources (resource.k8s.io/v1, Kubernetes 1.34 or later), which"
    " kv_offload placement sidecar needs to share vLLM's GPUs with LMCache's container: set"
    " placement to container, or deploy to a cluster with DRA and the NVIDIA DRA driver"
)


NO_DRA_ACCESS = (
    "servtuner may not read the cluster's DeviceClasses and ResourceSlices: upgrade the chart,"
    " whose role lets the api read them"
)


NO_DRIVER_GPUS = (
    f"no node publishes a whole GPU through the NVIDIA DRA driver (a ResourceSlice from driver"
    f" {NVIDIA_GPU_DRIVER} with a device of type {GPU_DEVICE_TYPE}), which kv_offload placement"
    " sidecar needs: run the driver with GPU allocation on the GPU nodes, or set placement to"
    " container"
)


NO_GPU_CLASS = (
    f"no DeviceClass selects the NVIDIA DRA driver's whole GPUs (driver {NVIDIA_GPU_DRIVER}, type"
    f" {GPU_DEVICE_TYPE}): create one, as the driver's chart does, or set placement to container"
)


@dataclass(frozen=True)
class SidecarSharing:
    """The DeviceClasses that give a sidecar vLLM's whole GPUs; ``reason`` says why there are
    none (None when there are some)."""

    device_classes: tuple[str, ...] = ()
    reason: str | None = None

    def class_problem(self, device_class: str) -> str | None:
        """Why a sidecar's claim on this class would not be allocated here, or None."""
        if self.reason is not None:
            return self.reason
        if device_class not in self.device_classes:
            return (
                f"device class {device_class} gives no whole GPU from the NVIDIA DRA driver on"
                f" this cluster; the classes that do: {', '.join(self.device_classes)}"
            )
        return None


# One clause of the CEL selectors the driver's classes use: the driver's name, or a string
# attribute of the driver's domain ('...' or "...").
_DRIVER_CLAUSE = re.compile(r"""device\.driver\s*==\s*(['"])(?P<driver>[^'"]+)\1""")
_ATTRIBUTE_CLAUSE = re.compile(
    r"""device\.attributes\[(['"])(?P<domain>[^'"]+)\1\]\.(?P<name>\w+)"""
    r"""\s*==\s*(['"])(?P<value>[^'"]*)\4"""
)


def _attribute(device: Mapping[str, Any], driver: str, domain: str, name: str) -> Any:
    """A device attribute's string value: a slice names its driver's own attributes bare
    (``type``), others qualified (``<domain>/type``)."""
    attributes = device.get("attributes") or {}
    found = attributes.get(f"{domain}/{name}")
    if found is None and domain == driver:
        found = attributes.get(name)
    return (found or {}).get("string")


def _selects(expression: str, driver: str, device: Mapping[str, Any]) -> bool | None:
    """Whether a CEL selector picks the device, when it is only a conjunction of the clauses
    above; None for any other expression, which servtuner does not evaluate."""
    for clause in expression.split("&&"):
        clause = clause.strip().strip("()").strip()
        if matched := _DRIVER_CLAUSE.fullmatch(clause):
            if matched["driver"] != driver:
                return False
        elif matched := _ATTRIBUTE_CLAUSE.fullmatch(clause):
            if _attribute(device, driver, matched["domain"], matched["name"]) != matched["value"]:
                return False
        else:
            return None
    return True


def _class_selects(device_class: Mapping[str, Any], driver: str, device: Mapping[str, Any]) -> bool:
    selectors = (device_class.get("spec") or {}).get("selectors") or []
    return all(
        _selects(str((selector.get("cel") or {}).get("expression", "")), driver, device) is True
        for selector in selectors
    )


def sidecar_sharing(
    device_classes: Sequence[Mapping[str, Any]], slices: Sequence[Mapping[str, Any]]
) -> SidecarSharing:
    """The classes whose selectors pick a whole GPU the NVIDIA DRA driver publishes."""
    gpus = [
        device
        for item in slices
        if (item.get("spec") or {}).get("driver") == NVIDIA_GPU_DRIVER
        for device in (item.get("spec") or {}).get("devices") or []
        if _attribute(device, NVIDIA_GPU_DRIVER, NVIDIA_GPU_DRIVER, "type") == GPU_DEVICE_TYPE
    ]
    if not gpus:
        return SidecarSharing(reason=NO_DRIVER_GPUS)
    names = sorted(
        str(device_class["metadata"]["name"])
        for device_class in device_classes
        if any(_class_selects(device_class, NVIDIA_GPU_DRIVER, gpu) for gpu in gpus)
    )
    return SidecarSharing(tuple(names)) if names else SidecarSharing(reason=NO_GPU_CLASS)


def read_sidecar_sharing(cluster: ManagedCluster) -> SidecarSharing:
    """sidecar_sharing over the cluster's DeviceClasses and ResourceSlices (both cluster-wide)."""
    try:
        classes = cluster.cluster_wide(DRA_API_VERSION, "DeviceClass")
        slices = cluster.cluster_wide(DRA_API_VERSION, "ResourceSlice")
    except ResourceTypeMissingError:
        return SidecarSharing(reason=NO_DRA)
    except ForbiddenError:
        return SidecarSharing(reason=NO_DRA_ACCESS)
    except Exception as error:  # noqa: BLE001 - an API server that fails: say so, never fail
        return SidecarSharing(reason=f"the cluster's DRA devices could not be read: {error}")
    return sidecar_sharing(classes, slices)
