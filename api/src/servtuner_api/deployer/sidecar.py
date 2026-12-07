"""LMCache in a container of its own beside vLLM's (kv_offload placement sidecar).

The server pulls vLLM's KV cache over CUDA device handles (lmcache_driven), so its container needs
vLLM's GPUs: the device plugin gives a GPU to one container only, so both containers name one DRA
claim, made per pod from a ResourceClaimTemplate named after the target and the GPUs it asks
for. The handles pass over a
socket in /dev/shm, and CUDA's interprocess event files there must be readable by both processes:
both containers mount the pod's memory emptyDir at /dev/shm and run as the same uid (root, as
vLLM's image does; LMCache's own image defaults to another). Nothing is privileged, and the pod
keeps its own IPC, network and process namespaces.

LMCache runs as a native sidecar (an init container that restarts on its own), so vLLM starts once
its /healthcheck answers. A restarted LMCache leaves vLLM running: vLLM serves without the cache
meanwhile, then registers its KV cache with the new, empty server. The container's restartCount
says it happened.
"""

from __future__ import annotations

import hashlib
from typing import Any

from servtuner_api.deployer.lmcache import LMCACHE_BOOT_SECONDS, LMCACHE_PORT_NAME

SIDECAR_CONTAINER = "lmcache"


# The server's entry point in LMCache's image; its args are those of the in-container server.
SIDECAR_COMMAND = ["lmcache", "server"]


# The uid both containers run as: CUDA IPC between them needs one.
SIDECAR_UID = 0


# The pod's name for its GPU claim, which both containers name.
GPU_CLAIM = "gpu"


CLAIM_TEMPLATE_API_VERSION = "resource.k8s.io/v1"
CLAIM_TEMPLATE_KIND = "ResourceClaimTemplate"


# How often the startup probe asks /healthcheck; LMCACHE_BOOT_SECONDS bounds the boot, as it
# does in vLLM's container.
SIDECAR_PROBE_PERIOD_SECONDS = 2


# Hex digits of the claim's hash in its template's name.
CLAIM_HASH_LENGTH = 10


def gpu_claim_template_name(name: str, device_class: str, gpus: int) -> str:
    """The claim template's name: the target's, and a hash of what it asks for. A template's spec
    cannot change, so other GPUs make another template, and the pod template that names it
    changes too, so the Deployment rolls onto the new claim."""
    digest = hashlib.sha256(f"{device_class}/{gpus}".encode()).hexdigest()[:CLAIM_HASH_LENGTH]
    return f"{name}-gpu-{digest}"


def gpu_claim_template(metadata: dict[str, Any], device_class: str, gpus: int) -> dict[str, Any]:
    """The claim template the pod's GPU claim is made from: every GPU the target has, since
    LMCache must see the device of each of vLLM's workers."""
    return {
        "apiVersion": CLAIM_TEMPLATE_API_VERSION,
        "kind": CLAIM_TEMPLATE_KIND,
        "metadata": metadata,
        "spec": {
            "spec": {
                "devices": {
                    "requests": [
                        {
                            "name": GPU_CLAIM,
                            "exactly": {
                                "deviceClassName": device_class,
                                "allocationMode": "ExactCount",
                                "count": gpus,
                            },
                        }
                    ]
                }
            }
        },
    }


def sidecar_container(
    image: str,
    server_args: list[str],
    memory: str,
    env: list[dict[str, Any]],
    mounts: list[dict[str, Any]],
    port: dict[str, Any],
) -> dict[str, Any]:
    """LMCache's container: the server alone, with its memory tier and overhead as its memory."""
    return {
        "name": SIDECAR_CONTAINER,
        "image": image,
        "restartPolicy": "Always",
        "command": SIDECAR_COMMAND,
        "args": server_args,
        "ports": [port],
        "env": env,
        "resources": {
            "requests": {"memory": memory},
            "limits": {"memory": memory},
            "claims": [{"name": GPU_CLAIM}],
        },
        "volumeMounts": mounts,
        "securityContext": {"runAsUser": SIDECAR_UID},
        "startupProbe": {
            "httpGet": {"path": "/healthcheck", "port": LMCACHE_PORT_NAME},
            "periodSeconds": SIDECAR_PROBE_PERIOD_SECONDS,
            "failureThreshold": LMCACHE_BOOT_SECONDS // SIDECAR_PROBE_PERIOD_SECONDS,
        },
    }
