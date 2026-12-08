"""LMCache in a sidecar: how its boots fail, what readiness says while it does, and its log.

The log lines are the recordings of the sidecar layout (bench's
testdata/lmcache-sidecar/logs): vLLM 0.34 and LMCache 0.5.8 in two containers that model the pod.
"""

from __future__ import annotations

from pathlib import Path
from typing import Any

import pytest

from servtuner_api.deployer.boot import (
    SCHEDULING_RULES,
    SIDECAR_RUNNING_RULES,
    classify_boot_failure,
    match_rules,
)
from servtuner_api.deployer.sidecar import SIDECAR_CONTAINER
from servtuner_api.managed_targets.runs import run_target
from tests.support.deployments import deployment
from tests.support.managed import NAME, NAMESPACE, FakeCluster
from tests.test_deployer import TARGET_ID, pod, rolled_out
from tests.test_deployer_lmcache import deployer
from tests.test_lmcache_sidecar import SIDECAR

LOGS = (
    Path(__file__).resolve().parents[2]
    / "bench"
    / "internal"
    / "target"
    / "testdata"
    / "lmcache-sidecar"
    / "logs"
)


def sections(name: str) -> dict[str, str]:
    """A recording's sections, by their ``## `` heading (the first word of it)."""
    found: dict[str, list[str]] = {}
    current = ""
    for line in (LOGS / name).read_text().splitlines():
        if line.startswith("## "):
            current = line.removeprefix("## ").split()[0]
            found[current] = []
        elif current:
            found[current].append(line)
    return {heading: "\n".join(lines) for heading, lines in found.items()}


# --- the rules, on the recorded lines


def test_no_shared_dev_shm_is_the_fd_channel() -> None:
    log = (LOGS / "fd-channel-missing.txt").read_text()
    failure = classify_boot_failure(log, 1, "Error")
    assert (failure.rule, failure.kind) == ("lmcache-fd-channel-missing", "deploy_defect")
    assert "both containers mount the pod's shm volume" in failure.message


def test_a_server_without_the_gpu_is_named_from_its_own_log() -> None:
    recorded = sections("server-without-gpu.txt")
    # vLLM's log alone says only that the server never registered its KV cache.
    alone = classify_boot_failure(recorded["vLLM"], 1, "Error")
    assert (alone.rule, alone.kind) == ("lmcache-register-timeout", "deploy_defect")
    assert "container lmcache" in alone.message
    # Read with LMCache's, the server's own line is the root cause.
    both = classify_boot_failure(recorded["vLLM"], 1, "Error", sidecar_log=recorded["LMCache"])
    assert (both.rule, both.kind) == ("lmcache-gpu-not-visible", "deploy_defect")
    assert "GPU claim" in both.message
    assert any("Device UUID" in line for line in both.excerpt)


@pytest.mark.parametrize("heading", ["LMCache", "vLLM"])
def test_different_users_break_cuda_ipc_in_either_log(heading: str) -> None:
    log = sections("uid-mismatch-store.txt")[heading]
    failure = match_rules(SIDECAR_RUNNING_RULES, log)
    assert failure is not None
    assert (failure.rule, failure.kind) == ("lmcache-cuda-ipc-failed", "deploy_defect")
    assert "same user" in failure.message
    assert classify_boot_failure(log, 1, "Error").rule == "lmcache-cuda-ipc-failed"


def test_an_unallocatable_claim_is_named_from_the_scheduler() -> None:
    event = sections("dra-claim-unallocatable.txt")["the"]
    message = event.split("default-scheduler", 1)[1].splitlines()[0].strip()
    failure = match_rules(SCHEDULING_RULES, message)
    assert failure is not None
    assert (failure.rule, failure.kind) == ("gpu-claim-unallocatable", "deploy_defect")
    assert failure.excerpt == [message]
    assert match_rules(SCHEDULING_RULES, "0/1 nodes are available: 1 Insufficient memory.") is None


def test_lmcaches_own_exit_is_classified_with_the_shared_rules() -> None:
    assert (
        classify_boot_failure("RuntimeError: cudaHostAlloc failed: 2", 1, "Error", "lmcache").rule
        == "lmcache-memory-tier-unpinnable"
    )
    unknown = classify_boot_failure("Starting LMCache server", 143, "Error", "lmcache")
    assert (unknown.rule, unknown.kind) == ("lmcache-unhealthy", "deploy_defect")
    assert "/healthcheck" in unknown.message
    assert classify_boot_failure("", 137, "OOMKilled", "lmcache").message.startswith(
        "the kernel killed LMCache"
    )
    # A server it has no name for reads as vLLM, as before.
    assert classify_boot_failure("", 137, "OOMKilled", "other").message.startswith(
        "the kernel killed vLLM"
    )


# --- readiness of a sidecar pod


def sidecar_pod(
    name: str,
    lmcache: dict[str, Any],
    vllm: dict[str, Any] | None = None,
    *,
    ready: bool = False,
    args: list[str] | None = None,
) -> dict[str, Any]:
    """A pod with LMCache's sidecar status (``lmcache``: its status fields) and vLLM's state."""
    item = pod(name, vllm or {"waiting": {"reason": "PodInitializing"}}, ready=ready, args=args)
    item["status"]["initContainerStatuses"] = [{"name": SIDECAR_CONTAINER, **lmcache}]
    return item


def deployed_sidecar(tmp_path: Path) -> tuple[Any, FakeCluster, list[str]]:
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    return deployed, cluster, deployed.deploy(NAME, NAMESPACE, SIDECAR, {})


def poll(deployed: Any, args: list[str]) -> Any:
    return deployed.poll(TARGET_ID, NAME, NAMESPACE, SIDECAR, deployment(args))


def test_a_sidecar_still_booting_is_not_the_model_loading(tmp_path: Path) -> None:
    deployed, cluster, args = deployed_sidecar(tmp_path)
    cluster.pod_list = [sidecar_pod("qwen-1", {"state": {"running": {}}, "started": False})]
    readiness = poll(deployed, args)
    assert (readiness.state, readiness.reason) == (
        "pending",
        "waiting for LMCache's container to answer its health check",
    )
    cluster.pod_list = [sidecar_pod("qwen-1", {"state": {"running": {}}, "started": True})]
    assert poll(deployed, args).reason == "rolling out: the model is loading"


def test_an_unallocatable_claim_stays_pending_with_its_classification(tmp_path: Path) -> None:
    deployed, cluster, args = deployed_sidecar(tmp_path)
    message = "0/1 nodes are available: 1 cannot allocate all claims."
    unplaced = pod("qwen-1", {"waiting": {"reason": "Pending"}})
    unplaced["status"]["conditions"] = [
        {"type": "PodScheduled", "status": "False", "reason": "Unschedulable", "message": message}
    ]
    cluster.pod_list = [unplaced]
    readiness = poll(deployed, args)
    assert readiness.state == "pending"
    assert readiness.reason.startswith("gpu-claim-unallocatable: no node can give")
    assert readiness.failure is not None and readiness.failure.excerpt == [message]


@pytest.mark.parametrize(
    ("log", "exit_code", "state", "rule"),
    [
        # Killed by its failed startup probe, nothing in its log: say where to look.
        ("Starting LMCache server on 0.0.0.0:8080", 143, "failed", "lmcache-unhealthy"),
        # A sidecar should never stop: even a clean exit is a failure.
        ("bye", 0, "failed", "lmcache-unhealthy"),
        # The memory tier is a knob: a result about the configuration.
        (
            "RuntimeError: cudaHostAlloc failed: 2",
            1,
            "infeasible",
            "lmcache-memory-tier-unpinnable",
        ),
    ],
)
def test_a_sidecar_that_never_gets_healthy_says_why(
    tmp_path: Path, log: str, exit_code: int, state: str, rule: str
) -> None:
    deployed, cluster, args = deployed_sidecar(tmp_path)
    cluster.pod_list = [
        sidecar_pod(
            "qwen-1",
            {
                "state": {"waiting": {"reason": "CrashLoopBackOff"}},
                "lastState": {"terminated": {"exitCode": exit_code, "reason": "Error"}},
                "started": False,
            },
        )
    ]
    cluster.container_logs[("qwen-1", SIDECAR_CONTAINER)] = log
    readiness = poll(deployed, args)
    assert readiness.state == state
    assert readiness.failure is not None and readiness.failure.rule == rule


@pytest.mark.parametrize("deleting", [True, False])
def test_an_old_pods_sidecar_exiting_while_deleted_is_not_this_boots(
    tmp_path: Path, deleting: bool
) -> None:
    """A spec change (LMCache moving into the sidecar, a knob, an image) rolls out a new pod; the
    old pod's sidecar, which counts any exit, may stop on SIGTERM while that pod terminates."""
    deployed, cluster, args = deployed_sidecar(tmp_path)
    stopped = {"terminated": {"exitCode": 0, "reason": "Completed"}}
    old = sidecar_pod("qwen-1", {"state": stopped, "started": False}, {"running": {}})
    if deleting:
        old["metadata"]["deletionTimestamp"] = "2026-12-08T10:00:00Z"
    new = sidecar_pod("qwen-2", {"state": {"running": {}}, "started": True}, {"running": {}})
    cluster.pod_list = [old, new]
    readiness = poll(deployed, args)
    assert readiness.state == ("pending" if deleting else "failed")
    if deleting:
        # Not the old pod's sidecar, which never answers again: the new pod is loading.
        assert readiness.reason == "rolling out: the model is loading"
        rolled_out(cluster, args)
        new = sidecar_pod(
            "qwen-2",
            {"state": {"running": {}}, "started": True},
            {"running": {}},
            ready=True,
            args=args,
        )
        cluster.pod_list = [old, new]
        assert poll(deployed, args).state == "ready"


def test_a_sidecar_image_that_cannot_be_pulled_says_whose(tmp_path: Path) -> None:
    deployed, cluster, args = deployed_sidecar(tmp_path)
    waiting = {"waiting": {"reason": "ImagePullBackOff", "message": "not found"}}
    cluster.pod_list = [sidecar_pod("qwen-1", {"state": waiting})]
    readiness = poll(deployed, args)
    assert (readiness.state, readiness.reason) == ("failed", "lmcache: ImagePullBackOff: not found")


def test_vllms_failure_is_read_with_lmcaches_log(tmp_path: Path) -> None:
    deployed, cluster, args = deployed_sidecar(tmp_path)
    recorded = sections("server-without-gpu.txt")
    cluster.pod_list = [
        sidecar_pod(
            "qwen-1",
            {"state": {"running": {}}, "started": True},
            {"terminated": {"exitCode": 1, "reason": "Error"}},
        )
    ]
    cluster.logs["qwen-1"] = recorded["vLLM"]
    cluster.container_logs[("qwen-1", SIDECAR_CONTAINER)] = recorded["LMCache"]
    readiness = poll(deployed, args)
    assert readiness.state == "failed"
    assert readiness.failure is not None and readiness.failure.rule == "lmcache-gpu-not-visible"


def test_a_ready_pod_whose_sidecar_cannot_store_is_not_ready(tmp_path: Path) -> None:
    deployed, cluster, args = deployed_sidecar(tmp_path)
    rolled_out(cluster, args)
    cluster.pod_list = [
        sidecar_pod(
            "qwen-1",
            {"state": {"running": {}}, "started": True},
            {"running": {}},
            ready=True,
            args=args,
        )
    ]
    assert poll(deployed, args).state == "ready"
    cluster.container_logs[("qwen-1", SIDECAR_CONTAINER)] = sections("uid-mismatch-store.txt")[
        "LMCache"
    ]
    readiness = poll(deployed, args)
    assert readiness.state == "failed"
    assert readiness.failure is not None and readiness.failure.rule == "lmcache-cuda-ipc-failed"


def test_the_sidecars_log_is_reachable(tmp_path: Path) -> None:
    deployed, cluster, _ = deployed_sidecar(tmp_path)
    cluster.pod_list = [
        sidecar_pod(
            "qwen-1",
            {
                "state": {"waiting": {"reason": "CrashLoopBackOff"}},
                "lastState": {"terminated": {"exitCode": 1}},
            },
        )
    ]
    cluster.container_logs[("qwen-1", SIDECAR_CONTAINER)] = "LMCache ERROR: boom\n"
    log = deployed.recent_log(NAME, NAMESPACE, SIDECAR, 50, SIDECAR_CONTAINER)
    assert (log.source, log.text) == ("pod qwen-1", "LMCache ERROR: boom\n")
    # vLLM's container never started: kubelet has no log for it.
    vllm = deployed.recent_log(NAME, NAMESPACE, SIDECAR, 50)
    assert (vllm.source, vllm.text) == ("pod qwen-1 (PodInitializing)", "")


# --- the boot probe


def test_the_boot_probe_reads_the_sidecars_frontend_through_the_service(tmp_path: Path) -> None:
    """The probe asks the run target's kv_offload endpoint: a Service port whose target is the
    port name only LMCache's container declares, so the Service reaches the sidecar as it reached
    vLLM's container with LMCache inside it."""
    deployed, cluster, args = deployed_sidecar(tmp_path)
    service = next(item for item in cluster.objects.values() if item["kind"] == "Service")
    template = next(item for item in cluster.objects.values() if item["kind"] == "Deployment")
    pod_spec = template["spec"]["template"]["spec"]
    endpoint = run_target(NAME, NAMESPACE, SIDECAR, deployed_args=args)["kv_offload"]["endpoint"]
    host, port = endpoint.removeprefix("http://").rsplit(":", 1)
    assert host == f"{NAME}.{NAMESPACE}.svc"
    (service_port,) = [item for item in service["spec"]["ports"] if item["port"] == int(port)]
    named = service_port["targetPort"]
    declaring = [
        container["name"]
        for container in pod_spec["containers"] + pod_spec["initContainers"]
        if any(item["name"] == named for item in container.get("ports") or [])
    ]
    assert declaring == [SIDECAR_CONTAINER]
    # The probe sends that endpoint to servtuner boot-probe, as for LMCache in vLLM's container.
    rolled_out(cluster, args)
    cluster.pod_list = [
        sidecar_pod(
            "qwen-1",
            {"state": {"running": {}}, "started": True},
            {"running": {}},
            ready=True,
            args=args,
        )
    ]
    readiness, result = deployed.boot_result(
        TARGET_ID, NAME, NAMESPACE, SIDECAR, deployment(args), 4096
    )
    assert readiness.state == "ready" and result is not None
    request = deployed.checker.requests[-1]
    assert request["target"]["kv_offload"]["endpoint"] == endpoint
