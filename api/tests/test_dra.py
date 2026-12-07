"""Whether a cluster can give LMCache's sidecar vLLM's GPUs: the DRA capability check."""

from __future__ import annotations

from typing import Any, override

import pytest
from lightkube import ApiError
from lightkube.models.meta_v1 import Status

from servtuner_api.deployer.base import ForbiddenError, ResourceTypeMissingError
from servtuner_api.deployer.cluster import LightkubeManagedCluster
from servtuner_api.deployer.dra import (
    NO_DRA,
    NO_DRA_ACCESS,
    NO_DRIVER_GPUS,
    NO_GPU_CLASS,
    read_sidecar_sharing,
    sidecar_sharing,
)
from tests.support.dra import (
    GPU_CLASS,
    GPU_SLICE,
    MIG_CLASS,
    device_class,
    gpu,
    resource_slice,
)
from tests.support.managed import FakeCluster
from tests.test_deployer import RaisingClient, bare_404


def test_the_drivers_gpu_class_with_a_published_gpu_shares_it() -> None:
    sharing = sidecar_sharing([GPU_CLASS, MIG_CLASS], [GPU_SLICE])
    assert (sharing.device_classes, sharing.reason) == (("gpu.nvidia.com",), None)
    assert sharing.class_problem("gpu.nvidia.com") is None
    problem = sharing.class_problem("mig.nvidia.com")
    assert problem is not None and "the classes that do: gpu.nvidia.com" in problem


def test_classes_without_a_published_gpu_are_not_enough() -> None:
    # The driver's chart installs its classes even where its kubelet plugin never starts.
    assert sidecar_sharing([GPU_CLASS, MIG_CLASS], []).reason == NO_DRIVER_GPUS
    # MIG slices only, or another driver's devices: no whole GPU from the NVIDIA driver.
    mig_only = resource_slice([gpu(0, "mig")])
    assert sidecar_sharing([GPU_CLASS, MIG_CLASS], [mig_only]).reason == NO_DRIVER_GPUS
    other = resource_slice([gpu(0)], driver="gpu.example.com")
    assert sidecar_sharing([GPU_CLASS], [other]).reason == NO_DRIVER_GPUS


def test_a_published_gpu_needs_a_class_that_selects_it() -> None:
    sharing = sidecar_sharing([MIG_CLASS], [GPU_SLICE])
    assert sharing.reason == NO_GPU_CLASS
    assert sharing.class_problem("gpu.nvidia.com") == NO_GPU_CLASS


def test_class_selectors_servtuner_can_read_and_those_it_cannot() -> None:
    # An operator's own class, with double quotes and parentheses, and one with no selector
    # (every device).
    own = device_class("whole-gpus", "gpu")
    own["spec"]["selectors"][0]["cel"][
        "expression"
    ] = '(device.driver == "gpu.nvidia.com") && (device.attributes["gpu.nvidia.com"].type == "gpu")'
    anything: dict[str, Any] = {"metadata": {"name": "anything"}, "spec": {}}
    # A selector beyond the driver and its string attributes is not evaluated, so not counted.
    clever = device_class("clever", "gpu")
    clever["spec"]["selectors"][0]["cel"]["expression"] += " && device.capacity['x'] > 1"
    sharing = sidecar_sharing([own, anything, clever], [GPU_SLICE])
    assert sharing.device_classes == ("anything", "whole-gpus")


def test_a_slice_may_qualify_its_drivers_attributes() -> None:
    device = gpu(0)
    device["attributes"] = {"gpu.nvidia.com/type": {"string": "gpu"}}
    sharing = sidecar_sharing([GPU_CLASS], [resource_slice([device])])
    assert sharing.device_classes == ("gpu.nvidia.com",)


class Unreadable(FakeCluster):
    def __init__(self, error: Exception) -> None:
        super().__init__()
        self.error = error

    @override
    def cluster_wide(self, api_version: str, kind: str) -> list[dict[str, Any]]:
        raise self.error


def test_reading_the_cluster_says_why_it_cannot() -> None:
    assert read_sidecar_sharing(FakeCluster()).device_classes == ("gpu.nvidia.com",)
    assert read_sidecar_sharing(Unreadable(ResourceTypeMissingError("DeviceClass"))).reason == (
        NO_DRA
    )
    assert read_sidecar_sharing(Unreadable(ForbiddenError("DeviceClass"))).reason == (NO_DRA_ACCESS)
    failed = read_sidecar_sharing(Unreadable(RuntimeError("connection refused"))).reason
    assert failed is not None and "connection refused" in failed


def test_the_cluster_lists_cluster_scoped_kinds_with_the_same_errors() -> None:
    forbidden = ApiError(status=Status(code=403, message="forbidden"))
    with pytest.raises(ForbiddenError, match="ResourceSlice"):
        LightkubeManagedCluster(client=RaisingClient(forbidden)).cluster_wide(
            "resource.k8s.io/v1", "ResourceSlice"
        )
    with pytest.raises(ResourceTypeMissingError, match="DeviceClass"):
        LightkubeManagedCluster(client=RaisingClient(bare_404())).cluster_wide(
            "resource.k8s.io/v1", "DeviceClass"
        )


class ListingClient:
    def __init__(self) -> None:
        self.calls: list[tuple[Any, Any]] = []

    def list(self, resource: Any, namespace: Any = None, labels: Any = None) -> list[Any]:
        self.calls.append((resource.__name__, namespace))
        return []


def test_a_cluster_scoped_list_names_no_namespace() -> None:
    client = ListingClient()
    LightkubeManagedCluster(client=client).cluster_wide("resource.k8s.io/v1", "DeviceClass")
    assert client.calls == [("DeviceClass", None)]
