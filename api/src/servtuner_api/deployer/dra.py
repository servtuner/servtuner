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
    "servtuner may not read the cluster's DeviceClasses and ResourceSlices: set the chart's"
    " rbac.api.readDRA (on by default), or upgrade a chart that predates it"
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
    """What the cluster's DRA offers a sidecar: the DeviceClasses that give it vLLM's whole GPUs
    (``device_classes``), and ``reason``, why there are none (None when there are some).
    ``known_classes`` are every DeviceClass the cluster has, ``unevaluated`` those whose selectors
    servtuner cannot read; ``dra_missing`` says there is no DRA at all (the cluster serves none,
    or there is no cluster), ``unread`` that servtuner could not read it (no access, a failing API
    server)."""

    device_classes: tuple[str, ...] = ()
    reason: str | None = None
    known_classes: tuple[str, ...] = ()
    unevaluated: tuple[str, ...] = ()
    gpus_published: bool = False
    dra_missing: bool = False
    unread: bool = False

    @property
    def refusal(self) -> str | None:
        """Why every sidecar is refused: there is no DRA. Only this refuses them all."""
        return self.reason if self.dra_missing else None

    @property
    def warning(self) -> str | None:
        """Why a sidecar may not be allocated now, though it would be saved (``reason`` when it
        does not refuse)."""
        return None if self.dra_missing else self.reason

    @property
    def suggested_classes(self) -> tuple[str, ...] | None:
        """The classes a sidecar's claim may name: those that give whole GPUs when there are any,
        else every class the cluster has; None when its DRA is missing or unread."""
        if self.dra_missing or self.unread:
            return None
        return self.device_classes or self.known_classes

    def class_check(self, device_class: str) -> tuple[str | None, str | None]:
        """Saving a sidecar on this class: why it is refused (``refusal``, or no such class), or
        a warning (it may not be allocated now), or neither. What can change without servtuner
        (a GPU pool scaled to zero, a restarting driver, a read that failed) only warns: the
        deploy says so again if it still holds."""
        if self.refusal is not None:
            return self.refusal, None
        if self.unread:
            return None, self.reason
        if device_class not in self.known_classes:
            known = ", ".join(self.known_classes) or "none"
            return f"the cluster has no DeviceClass {device_class} (it has: {known})", None
        if device_class in self.device_classes:
            return None, None
        if not self.gpus_published:
            return None, NO_DRIVER_GPUS
        if device_class in self.unevaluated:
            return None, (
                f"device class {device_class}'s selectors could not be evaluated, so servtuner"
                " cannot say whether it gives whole GPUs from the NVIDIA DRA driver"
            )
        return None, (
            f"device class {device_class} selects none of the whole GPUs the NVIDIA DRA driver"
            f" publishes now; the classes that do: {', '.join(self.device_classes) or 'none'}"
        )


# One clause of the CEL selectors the driver's classes use: the driver's name, or a string
# attribute of the driver's domain ('...' or "...").
_DRIVER_CLAUSE = re.compile(r"""device\.driver\s*==\s*(['"])(?P<driver>[^'"]+)\1""")
_ATTRIBUTE_CLAUSE = re.compile(
    r"""device\.attributes\[(['"])(?P<domain>[^'"]+)\1\]\.(?P<name>\w+)"""
    r"""\s*==\s*(['"])(?P<value>[^'"]*)\4"""
)


# A parsed clause: the driver's name, or (domain, attribute, value).
Clause = str | tuple[str, str, str]


def _attribute(device: Mapping[str, Any], driver: str, domain: str, name: str) -> Any:
    """A device attribute's string value: a slice names its driver's own attributes bare
    (``type``), others qualified (``<domain>/type``)."""
    attributes = device.get("attributes") or {}
    found = attributes.get(f"{domain}/{name}")
    if found is None and domain == driver:
        found = attributes.get(name)
    return (found or {}).get("string")


def _clauses(expression: str) -> list[Clause] | None:
    """A CEL selector as its clauses, when it is only a conjunction of the clauses above; None
    for any other expression, which servtuner does not evaluate."""
    clauses: list[Clause] = []
    for clause in expression.split("&&"):
        clause = clause.strip().strip("()").strip()
        if matched := _DRIVER_CLAUSE.fullmatch(clause):
            clauses.append(matched["driver"])
        elif matched := _ATTRIBUTE_CLAUSE.fullmatch(clause):
            clauses.append((matched["domain"], matched["name"], matched["value"]))
        else:
            return None
    return clauses


def _class_clauses(device_class: Mapping[str, Any]) -> list[Clause] | None:
    """Every clause of a class's selectors (all must hold), or None when one is unreadable."""
    clauses: list[Clause] = []
    for selector in (device_class.get("spec") or {}).get("selectors") or []:
        parsed = _clauses(str((selector.get("cel") or {}).get("expression", "")))
        if parsed is None:
            return None
        clauses += parsed
    return clauses


def _holds(clause: Clause, driver: str, device: Mapping[str, Any]) -> bool:
    if isinstance(clause, str):
        return clause == driver
    domain, name, value = clause
    return _attribute(device, driver, domain, name) == value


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
    parsed = {str(item["metadata"]["name"]): _class_clauses(item) for item in device_classes}
    usable = tuple(
        sorted(
            name
            for name, clauses in parsed.items()
            if clauses is not None
            and any(all(_holds(c, NVIDIA_GPU_DRIVER, gpu) for c in clauses) for gpu in gpus)
        )
    )
    reason = None if usable else NO_GPU_CLASS if gpus else NO_DRIVER_GPUS
    return SidecarSharing(
        usable,
        reason,
        known_classes=tuple(sorted(parsed)),
        unevaluated=tuple(sorted(name for name, clauses in parsed.items() if clauses is None)),
        gpus_published=bool(gpus),
    )


def read_sidecar_sharing(cluster: ManagedCluster) -> SidecarSharing:
    """sidecar_sharing over the cluster's DeviceClasses and ResourceSlices (both cluster-wide)."""
    try:
        classes = cluster.cluster_wide(DRA_API_VERSION, "DeviceClass")
        slices = cluster.cluster_wide(DRA_API_VERSION, "ResourceSlice")
    except ResourceTypeMissingError:
        return SidecarSharing(reason=NO_DRA, dra_missing=True)
    except ForbiddenError:
        return SidecarSharing(reason=NO_DRA_ACCESS, unread=True)
    except Exception as error:  # noqa: BLE001 - an API server that fails: say so, never fail
        reason = f"the cluster's DRA devices could not be read: {error}"
        return SidecarSharing(reason=reason, unread=True)
    return sidecar_sharing(classes, slices)
