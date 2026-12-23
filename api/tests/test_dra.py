"""Whether a cluster can give LMCache's sidecar vLLM's GPUs: the DRA capability check."""

from __future__ import annotations

from collections.abc import Sequence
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
    SidecarSharing,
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
    assert sharing.class_check("gpu.nvidia.com") == (None, None)
    refusal, warning = sharing.class_check("mig.nvidia.com")
    assert refusal is None and warning is not None
    assert (
        "selects none of the whole GPUs" in warning
        and "the classes that do: gpu.nvidia.com" in warning
    )


def test_only_a_missing_dra_or_class_refuses_a_save() -> None:
    assert SidecarSharing(reason=NO_DRA, dra_missing=True).class_check("gpu.nvidia.com") == (
        NO_DRA,
        None,
    )
    sharing = sidecar_sharing([GPU_CLASS, MIG_CLASS], [GPU_SLICE])
    refusal, warning = sharing.class_check("gpu.example.com")
    assert warning is None
    assert refusal == (
        "the cluster has no DeviceClass gpu.example.com (it has: gpu.nvidia.com, mig.nvidia.com)"
    )
    # What can change without servtuner only warns: no GPU published now, or a read that failed.
    assert sidecar_sharing([GPU_CLASS], []).class_check("gpu.nvidia.com") == (None, NO_DRIVER_GPUS)
    unread = SidecarSharing(reason=NO_DRA_ACCESS, unread=True)
    assert unread.class_check("gpu.nvidia.com") == (None, NO_DRA_ACCESS)


@pytest.mark.parametrize(
    "sharing",
    [
        SidecarSharing(reason=NO_DRA, dra_missing=True),
        SidecarSharing(reason=NO_DRA_ACCESS, unread=True),
        sidecar_sharing([GPU_CLASS, MIG_CLASS], [GPU_SLICE]),
        sidecar_sharing([GPU_CLASS, MIG_CLASS], []),
        sidecar_sharing([MIG_CLASS], [GPU_SLICE]),
        sidecar_sharing(
            [device_class("gpu.example.com", "gpu")],
            [resource_slice([gpu(0)], driver="gpu.example.com")],
        ),
    ],
)
def test_a_save_refuses_what_the_capability_refuses_and_unknown_classes(
    sharing: SidecarSharing,
) -> None:
    # A class the cluster has is refused only when every sidecar is (the form's capability), and
    # otherwise warned of exactly when the form warns.
    for name in sharing.suggested_classes or ("gpu.nvidia.com",):
        refusal, warning = sharing.class_check(name)
        assert refusal == sharing.refusal
        if sharing.warning is None:
            assert warning is None
        elif name not in sharing.device_classes:
            assert warning is not None
    # A class the cluster lacks is refused too, unless DRA could not be read (then it warns).
    refusal, warning = sharing.class_check("absent.example.com")
    if sharing.unread:
        assert (refusal, warning) == (None, sharing.warning)
    else:
        assert refusal is not None and warning is None


def test_suggested_classes_are_the_gpu_classes_else_every_class() -> None:
    assert sidecar_sharing([GPU_CLASS, MIG_CLASS], [GPU_SLICE]).suggested_classes == (
        "gpu.nvidia.com",
    )
    no_gpus = sidecar_sharing([GPU_CLASS, MIG_CLASS], [])
    assert no_gpus.suggested_classes == ("gpu.nvidia.com", "mig.nvidia.com")
    assert (no_gpus.refusal, no_gpus.warning) == (None, NO_DRIVER_GPUS)
    assert SidecarSharing(reason=NO_DRA, dra_missing=True).suggested_classes is None
    assert SidecarSharing(reason=NO_DRA_ACCESS, unread=True).suggested_classes is None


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
    refusal, warning = sharing.class_check("mig.nvidia.com")
    assert refusal is None and warning is not None and "selects none" in warning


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
    # Named explicitly, it is not refused for what servtuner cannot tell: it warns.
    assert sharing.unevaluated == ("clever",)
    refusal, warning = sharing.class_check("clever")
    assert refusal is None and warning is not None and "could not be evaluated" in warning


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

    def list(self, resource: Any, namespace: Any = None, labels: Any = None) -> Sequence[Any]:
        self.calls.append((resource.__name__, namespace))
        return []


def test_a_cluster_scoped_list_names_no_namespace() -> None:
    client = ListingClient()
    LightkubeManagedCluster(client=client).cluster_wide("resource.k8s.io/v1", "DeviceClass")
    assert client.calls == [("DeviceClass", None)]
