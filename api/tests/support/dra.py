"""A cluster's DRA objects as the NVIDIA DRA driver for GPUs (v0.5.1) publishes them.

The gpu.nvidia.com DeviceClass's selector is the one its chart installed on a kind cluster. The
mig.nvidia.com class and the ResourceSlice are hand-written from the driver's documentation: no
node there could run the driver's kubelet plugin, so no slice was ever published to record. A
native Linux GPU node's real slice should replace it.
"""

from typing import Any

DRIVER = "gpu.nvidia.com"


def device_class(name: str, device_type: str) -> dict[str, Any]:
    return {
        "apiVersion": "resource.k8s.io/v1",
        "kind": "DeviceClass",
        "metadata": {"name": name},
        "spec": {
            "extendedResourceName": "nvidia.com/gpu" if device_type == "gpu" else None,
            "selectors": [
                {
                    "cel": {
                        "expression": f"device.driver == '{DRIVER}' &&"
                        f" device.attributes['{DRIVER}'].type == '{device_type}'"
                    }
                }
            ],
        },
    }


GPU_CLASS = device_class("gpu.nvidia.com", "gpu")
MIG_CLASS = device_class("mig.nvidia.com", "mig")


def gpu(index: int, device_type: str = "gpu") -> dict[str, Any]:
    """One device of a node's slice: the driver names its own attributes without its domain."""
    return {
        "name": f"gpu-{index}",
        "attributes": {
            "type": {"string": device_type},
            "uuid": {"string": f"GPU-00000000-0000-0000-0000-00000000000{index}"},
            "productName": {"string": "NVIDIA A100-SXM4-40GB"},
            "brand": {"string": "Nvidia"},
            "architecture": {"string": "Ampere"},
            "cudaComputeCapability": {"version": "8.0.0"},
            "driverVersion": {"version": "580.82.07"},
            "index": {"int": index},
            "minor": {"int": index},
        },
        "capacity": {"memory": {"value": "40Gi"}},
    }


def resource_slice(
    devices: list[dict[str, Any]], driver: str = DRIVER, node: str = "gpu-node-1"
) -> dict[str, Any]:
    return {
        "apiVersion": "resource.k8s.io/v1",
        "kind": "ResourceSlice",
        "metadata": {"name": f"{node}-{driver}-x7k2p"},
        "spec": {
            "driver": driver,
            "nodeName": node,
            "pool": {"name": node, "generation": 1, "resourceSliceCount": 1},
            "devices": devices,
        },
    }


# A node with two whole GPUs.
GPU_SLICE = resource_slice([gpu(0), gpu(1)])


# What the driver publishes on a working GPU node, by kind.
WORKING_DRIVER: dict[str, list[dict[str, Any]]] = {
    "DeviceClass": [GPU_CLASS, MIG_CLASS],
    "ResourceSlice": [GPU_SLICE],
}
