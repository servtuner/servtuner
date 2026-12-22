"""What a pod that has not started says (deployer/pods.py)."""

from typing import Any

from servtuner_api.deployer.pods import pending_reason


def unscheduled(message: str) -> list[dict[str, Any]]:
    condition = {"type": "PodScheduled", "status": "False", "message": message}
    return [{"status": {"conditions": [condition]}}]


def test_a_cluster_without_a_free_gpu_is_said_in_words() -> None:
    no_gpu = "0/1 nodes are available: 1 Insufficient nvidia.com/gpu."
    assert pending_reason(unscheduled(no_gpu)) == (
        "not scheduled, no node has enough free GPUs: "
        "0/1 nodes are available: 1 Insufficient nvidia.com/gpu"
    )
    assert pending_reason(unscheduled("0/1 nodes are available: 1 node(s) had a taint.")) == (
        "not scheduled: 0/1 nodes are available: 1 node(s) had a taint"
    )
