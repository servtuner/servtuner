"""The tuning loop on a cluster: a session tunes the mock as a managed vLLM.

Used by ``e2e/cluster.py --tuning``. The mock answers as vLLM (deploy/mocks/README.md, "As
vLLM"): it boots after a delay, fails to boot with ``--tensor-parallel-size=4`` (the KV-cache
message), caps concurrency at ``--max-num-seqs``, and reports ``cache_config_info``. The session
must:
- record the tp=4 boot as infeasible, with the deployer's rule (vllm-serving.md section 4);
- run configurations as Jobs whose runs succeed;
- end with a recommended command line and the target scaled to zero;
and deleting the managed target must remove what servtuner deployed.
"""

import json
import os
import secrets
import shutil
import subprocess
import tempfile
import time
from collections.abc import Callable
from pathlib import Path
from typing import Any

import httpx2
from common import REPOSITORY, TERMINAL_STATES, polled_json, wait_for

TARGET_NAME = "vllm-mock"
# The mock as vLLM: 2 ms per token, so chat-short's 256 output tokens take about 0.6 s and
# max_num_seqs=8 holds the mock near 13 RPS: the probe ladder's last stage (16 RPS) overloads it.
# Every stage sends at least 240 requests in 60 s: a p95 needs 200.
TARGET_ENV = {
    "VLLM_MOCK_BOOT_SECONDS": "5",
    "VLLM_MOCK_INFEASIBLE": "--tensor-parallel-size=4",
    "OPENAI_MOCK_TTFT": "100ms",
    "OPENAI_MOCK_ITL": "2ms",
}
SPACE: dict[str, Any] = {
    "objective": "slo_max_rps",  # the mock has no GPUs, so there is no per-GPU objective
    "min_concurrency": 1,
    "knobs": [
        {"name": "vllm.tensor_parallel_size", "tier": "feasibility", "values": [1, 4]},
        {
            "name": "vllm.max_num_seqs",
            "tier": "scheduler",
            "min": 4,
            "max": 64,
            "default": 8,
        },
    ],
    "ladder": {
        "probe_rps": [4, 8, 16],
        "screen_factors": [0.7, 1, 1.3],
        "full_factors": [0.7, 1, 1.3],
    },
    "confirm": {"top": 2, "repeats": 2},
}
# The same session against the mock as a managed SGLang (deploy/mocks/README.md, "As SGLang"): it
# fails to boot with --tp-size=4 (SGLang's empty-KV-pool message) and caps concurrency at
# --max-running-requests, as the vLLM session's mock does at --max-num-seqs.
SGLANG_TARGET_NAME = "sglang-mock"
SGLANG_TARGET_ENV = {
    "SGLANG_MOCK_BOOT_SECONDS": "5",
    "SGLANG_MOCK_INFEASIBLE": "--tp-size=4",
    "OPENAI_MOCK_TTFT": "100ms",
    "OPENAI_MOCK_ITL": "2ms",
}
SGLANG_SPACE: dict[str, Any] = {
    **SPACE,
    "knobs": [
        {"name": "sglang.tp_size", "tier": "feasibility", "values": [1, 4]},
        {
            "name": "sglang.max_running_requests",
            "tier": "scheduler",
            "min": 4,
            "max": 64,
            "default": 8,
        },
    ],
}


class ServerCase:
    """What differs between the vLLM and the SGLang sessions: target, space and checks."""

    def __init__(
        self,
        server: str,
        name: str,
        env: dict[str, str],
        space: dict[str, Any],
        parallel_knob: str,
        infeasible_rule: str,
        parallel_flag: str,
        command: str,
    ) -> None:
        self.server, self.name, self.env, self.space = server, name, env, space
        self.command = command
        self.parallel_knob, self.infeasible_rule, self.parallel_flag = (
            parallel_knob,
            infeasible_rule,
            parallel_flag,
        )


SERVER_CASES = {
    "vllm": ServerCase(
        "vllm",
        TARGET_NAME,
        TARGET_ENV,
        SPACE,
        "vllm.tensor_parallel_size",
        "no-kv-blocks",
        "--tensor-parallel-size=1",
        "vllm serve mock/vllm ",
    ),
    "sglang": ServerCase(
        "sglang",
        SGLANG_TARGET_NAME,
        SGLANG_TARGET_ENV,
        SGLANG_SPACE,
        "sglang.tp_size",
        "kv-pool-empty",
        "--tp-size=1",
        "python3 -m sglang.launch_server --model-path=mock/sglang ",
    ),
}

# Four runs of about four minutes, two boot probes and two deploys, with margin.
SESSION_TIMEOUT_SECONDS = 50 * 60
POLL_SECONDS = 15
FINAL = ("done", "failed", "cancelled")


class TuningCheckError(AssertionError):
    pass


def check(condition: bool, message: str) -> None:
    if not condition:
        raise TuningCheckError(message)


def exercise_tuning(
    api: httpx2.Client,
    *,
    image: str,
    target_namespace: str,
    kubectl_output: Callable[..., str],
    server: str = "vllm",
) -> str:
    """Run one session end to end against the mock as a managed vLLM (or SGLang, ``server``);
    returns a run id of the session for the UI check."""
    case = SERVER_CASES[server]
    created = api.post(
        "/managed-targets",
        json={
            "name": case.name,
            "namespace": target_namespace,
            "spec": {
                "server": case.server,
                "image": image,
                "model": f"mock/{case.server}",
                "gpus": 0,
                "cpu": "500m",
                "memory": "256Mi",
                "env": case.env,
                "model_cache": {"size": "64Mi"},
            },
        },
    )
    check(
        created.status_code == 201,
        f"managed target not created: {created.status_code} {created.text}",
    )
    target = created.json()
    started = api.post(
        "/tuning-sessions",
        json={
            "managed_target_id": target["id"],
            "preset": "chat-short@1",
            "slos": {"ttft_p95": "2s", "e2e_p95": "30s"},
            "space": case.space,
            "budget": {"max_runs": 4, "max_hours": 1},
            "stage_duration": "60s",
            "warmup": "30s",
        },
    )
    check(
        started.status_code == 201,
        f"session not started: {started.status_code} {started.text}",
    )
    session = wait_for_session(api, started.json()["id"])

    outcome = session.get("outcome") or {}
    check(session["status"] == "done", f"session ended {session['status']}: {outcome}")
    infeasible = [
        entry["boot_result"]
        for entry in session["history"]
        if entry.get("boot_result", {}).get("outcome") == "infeasible"
    ]
    check(
        any(result["knobs"].get(case.parallel_knob) == 4 for result in infeasible),
        f"the tp=4 boot is not recorded as infeasible: {session['history']}",
    )
    check(
        all(result.get("reason", "").startswith(case.infeasible_rule) for result in infeasible),
        f"an infeasible boot has another rule than {case.infeasible_rule}: {infeasible}",
    )
    run_ids = [run_id for entry in session["history"] for run_id in entry.get("run_ids", [])]
    check(bool(run_ids), f"the session ran nothing: {session['history']}")
    statuses = {run_id: api.get(f"/runs/{run_id}").json()["status"] for run_id in run_ids}
    check("succeeded" in statuses.values(), f"no run of the session succeeded: {statuses}")
    recommendation = outcome.get("recommendation") or {}
    check(
        recommendation.get("command", "").startswith(case.command),
        f"the recommendation does not start {case.server} its own way: {outcome}",
    )
    check(
        case.parallel_flag in recommendation.get("command", ""),
        f"the recommendation does not use the configuration that boots: {outcome}",
    )
    print(
        f"     recommended: {recommendation['command']} ({outcome.get('outcome')})",
        flush=True,
    )

    replicas = kubectl_output(
        "get",
        "deployment",
        case.name,
        "-n",
        target_namespace,
        "-o",
        "jsonpath={.spec.replicas}",
    )
    check(
        replicas.strip() == "0",
        f"the managed {case.server} was not scaled to zero: replicas {replicas!r}",
    )
    deleted = api.delete(f"/managed-targets/{target['id']}")
    check(
        deleted.status_code == 204,
        f"managed target not deleted: {deleted.status_code} {deleted.text}",
    )
    left = kubectl_output(
        "get",
        "deployment,service",
        "-n",
        target_namespace,
        "-l",
        f"servtuner.dev/managed-target={case.name}",
        "-o",
        "name",
    )
    check(left.strip() == "", f"teardown left objects behind: {left}")
    return run_ids[-1]


# --- the mock as a managed vLLM with LMCache (--tuning-server vllm-lmcache)

KV_OFFLOAD_TARGET_NAME = "vllm-lmcache-mock"
KV_OFFLOAD_KEY_SECRET = "vllm-lmcache-mock-key"
# The memory tier the target starts with and the most the session may give it, in GB. At
# LMCACHE_MOCK_BYTES_PER_TOKEN below, 0.25 GiB holds 16 chunks of 256 tokens, a third of
# agent-prefix's eight 1536-token prefixes (48 chunks), while each prompt's own tail is stored
# too: the tier serves about a fifth of the reuse (K2 fires below a half). 2 GiB (128 chunks)
# serves all of it. The mock's cache model gives these shares for this workload.
KV_OFFLOAD_TIER_GB, KV_OFFLOAD_MAX_TIER_GB = 0.25, 2.0
# The mock as vLLM with LMCache: vLLM's GPU cache (64 blocks of 16 tokens) holds less than one
# prefix, so only LMCache can serve the reuse; a computed token costs 200 µs of TTFT and a loaded
# one 10 µs. agent-prefix's ~2048-token prompts then take about 0.4 s to prefill without LMCache
# and about 0.1 s with the prefixes loaded, and --max-num-seqs=8 makes that time the capacity:
# about 11 RPS without offload against about 18 with it by this sum. On kind the session measured
# 9.1 against 13.9, 1.5x, which clears KV_OFFLOAD_WIDE_MARGIN with room for noise.
KV_OFFLOAD_ENV = {
    "VLLM_MOCK_BOOT_SECONDS": "5",
    "VLLM_MOCK_GPU_BLOCKS": "64",
    "OPENAI_MOCK_TTFT": "50ms",
    "OPENAI_MOCK_ITL": "2ms",
    "OPENAI_MOCK_PREFILL_PER_TOKEN": "200us",
    "LMCACHE_MOCK_BYTES_PER_TOKEN": "65536",
    "LMCACHE_MOCK_LOAD_PER_TOKEN": "10us",
}
KV_OFFLOAD_SPACE: dict[str, Any] = {
    "objective": "slo_max_rps",
    "min_concurrency": 1,
    "knobs": [
        {
            "name": "kv_offload",
            "tier": "structural",
            "values": ["lmcache", "none"],
            "default": "lmcache",
        },
        {
            "name": "lmcache.l1_size_gb",
            "tier": "scheduler",
            "min": KV_OFFLOAD_TIER_GB,
            "max": KV_OFFLOAD_MAX_TIER_GB,
            "default": KV_OFFLOAD_TIER_GB,
        },
    ],
    # Each stage sends at least 400 requests in KV_OFFLOAD_STAGE (100 s): a p95 needs 200.
    "ladder": {
        "probe_rps": [4, 8, 16],
        "screen_factors": [0.7, 1, 1.3],
        "full_factors": [0.7, 1, 1.3],
    },
    "confirm": {"top": 2, "repeats": 2},
}
# Stages long enough for the server's statistics, which LMCache's advisor reads (vLLM's prompt
# tokens by source): ten scrapes of the slowest relevant job, kind's kubelet at 10 s.
KV_OFFLOAD_STAGE = "100s"
# About eight runs of about seven minutes, their deploys, and margin.
KV_OFFLOAD_SESSION_TIMEOUT_SECONDS = 100 * 60
# The best configuration with LMCache must beat the best without by this factor: the mock's
# capacities differ by about 1.6x, so only a broken offload path misses it.
KV_OFFLOAD_WIDE_MARGIN = 1.3


def create_kv_offload_target(
    api: httpx2.Client,
    *,
    image: str,
    target_namespace: str,
    kubectl_output: Callable[..., str],
) -> dict[str, Any]:
    """The mock as a managed vLLM with LMCache in vLLM's container, and the throwaway key of
    LMCache's frontend; returns the created target."""
    kubectl_output(
        "create",
        "secret",
        "generic",
        KV_OFFLOAD_KEY_SECRET,
        "-n",
        target_namespace,
        # A throwaway key for this run's namespace, which the run deletes.
        f"--from-literal=api-key={secrets.token_hex(16)}",
    )
    created = api.post(
        "/managed-targets",
        json={
            "name": KV_OFFLOAD_TARGET_NAME,
            "namespace": target_namespace,
            "spec": {
                "image": image,
                "model": "mock/vllm",
                "gpus": 0,
                "cpu": "500m",
                "memory": "256Mi",
                "env": KV_OFFLOAD_ENV,
                "base_flags": ["--max-num-seqs=8"],
                "model_cache": {"size": "64Mi"},
                "kv_offload": {
                    "memory_tier_gb": KV_OFFLOAD_TIER_GB,
                    "api_key": {"name": KV_OFFLOAD_KEY_SECRET, "key": "api-key"},
                },
            },
        },
    )
    check(
        created.status_code == 201,
        f"managed target not created: {created.status_code} {created.text}",
    )
    return created.json()


def exercise_tuning_kv_offload(
    api: httpx2.Client,
    *,
    image: str,
    target_namespace: str,
    kubectl_output: Callable[..., str],
) -> str:
    """A session on the mock as a managed vLLM with kv_offload: the pair deploys in one container,
    runs are primed, K2 raises the memory tier, and the answer is ranked against the same server
    without LMCache; returns a run id of the session."""
    target = create_kv_offload_target(
        api, image=image, target_namespace=target_namespace, kubectl_output=kubectl_output
    )
    started = api.post(
        "/tuning-sessions",
        json={
            "managed_target_id": target["id"],
            "preset": "agent-prefix@1",
            "slos": {"ttft_p95": "2s", "e2e_p95": "30s"},
            "space": KV_OFFLOAD_SPACE,
            "budget": {"max_runs": 10, "max_hours": 2},
            "stage_duration": KV_OFFLOAD_STAGE,
            "warmup": "30s",
        },
    )
    check(
        started.status_code == 201,
        f"session not started: {started.status_code} {started.text}",
    )
    session = wait_for_session(
        api, started.json()["id"], timeout_seconds=KV_OFFLOAD_SESSION_TIMEOUT_SECONDS
    )
    outcome = session.get("outcome") or {}
    check(session["status"] == "done", f"session ended {session['status']}: {outcome}")
    runs = [entry for entry in session["history"] if entry.get("run_ids")]
    statuses = {
        run_id: api.get(f"/runs/{run_id}").json()["status"]
        for entry in runs
        for run_id in entry["run_ids"]
    }
    succeeded = [run_id for run_id, status in statuses.items() if status == "succeeded"]
    check(bool(succeeded), f"no run of the session succeeded: {statuses}")

    # The pair deployed: a configuration with LMCache ran.
    offloaded = [entry for entry in runs if entry["knobs"].get("kv_offload") != "none"]
    check(bool(offloaded), f"no configuration ran with LMCache: {session['history']}")
    # Every run was primed: each shared prefix sent once before the first stage.
    for run_id in succeeded:
        prime = api.get(f"/runs/{run_id}/files/phases.json").json().get("prime") or {}
        check(
            prime.get("groups", 0) > 0 and prime.get("primed") == prime.get("groups"),
            f"run {run_id} was not primed: {prime}",
        )
        # The deployer started vLLM with --enable-prompt-tokens-details, so the run recorded
        # cached tokens and the analysis has response time by cached share.
        stages = api.get(f"/runs/{run_id}/analysis").json().get("stages", [])
        check(
            any(stage.get("latency_by_cached_share") for stage in stages),
            f"run {run_id} has no stage with latency_by_cached_share",
        )
    # An advisor step moved LMCache's memory tier above the start.
    raised = [
        entry
        for entry in offloaded
        if float(entry["knobs"].get("lmcache.l1_size_gb", KV_OFFLOAD_TIER_GB)) > KV_OFFLOAD_TIER_GB
    ]
    check(bool(raised), f"no step raised lmcache.l1_size_gb: {session['history']}")
    print(
        f"     raised the tier: {raised[0]['knobs']} ({raised[0].get('rationale', '')})",
        flush=True,
    )

    # Ranked against the same server without LMCache, by the session's own comparison.
    best = outcome.get("winner") or outcome.get("leader") or {}
    check(bool(best), f"the session gave no answer: {outcome}")
    check(
        (best.get("knobs") or {}).get("kv_offload") != "none",
        f"the answer is the server without LMCache: {outcome}",
    )
    detail = api.get(f"/experiments/{session['experiment']}").json()
    analysis = detail.get("latest_analysis") or {}
    configurations = (analysis.get("comparison") or {}).get("configurations", [])
    objective = analysis.get("objective", "slo_max_rps")

    def capacity(configuration: dict[str, Any]) -> float:
        values = [
            each["estimate"].get("value")
            for each in configuration.get("objectives", [])
            if each["objective"] == objective
        ]
        return float(values[0] or 0) if values else 0.0

    without = [each for each in configurations if each["knobs"].get("kv_offload") == "none"]
    with_offload = [each for each in configurations if each["knobs"].get("kv_offload") != "none"]
    check(
        bool(without) and bool(with_offload),
        f"the comparison lacks one side of the A/B: {configurations}",
    )
    best_without = max(capacity(each) for each in without)
    best_with = max(capacity(each) for each in with_offload)
    check(best_without > 0, f"the server without LMCache passed no stage at its SLOs: {without}")
    check(
        best_with >= KV_OFFLOAD_WIDE_MARGIN * best_without,
        f"with LMCache {best_with:.1f} RPS against {best_without:.1f} without: want at least"
        f" {KV_OFFLOAD_WIDE_MARGIN}x",
    )
    print(
        f"     {objective}: {best_with:.1f} with LMCache, {best_without:.1f} without",
        flush=True,
    )

    replicas = kubectl_output(
        "get",
        "deployment",
        KV_OFFLOAD_TARGET_NAME,
        "-n",
        target_namespace,
        "-o",
        "jsonpath={.spec.replicas}",
    )
    check(replicas.strip() == "0", f"the managed vLLM was not scaled to zero: {replicas!r}")
    deleted = api.delete(f"/managed-targets/{target['id']}")
    check(
        deleted.status_code == 204,
        f"managed target not deleted: {deleted.status_code} {deleted.text}",
    )
    return succeeded[-1]


# --- LMCache moved between vLLM's container and a sidecar (--lmcache-placement)

# The experiment both placements' runs join, which servtuner compare lines up.
PLACEMENT_EXPERIMENT = "e2e-lmcache-placement"
# kind's DRA: the example driver's fake GPUs (`just kind-dra`), whose class the sidecar's claim
# names. Nothing reads the device: the mock never touches a GPU.
PLACEMENT_DEVICE_CLASS = "gpu.example.com"
# A sidecar shares vLLM's GPUs through its claim, so the target needs one (the api refuses gpus 0);
# in vLLM's container a GPU would be the device plugin's, which kind lacks, so that side has none.
PLACEMENT_SIDECAR_GPUS = 1
# A boot pulls nothing (the images are loaded) and the mock boots in seconds: wide margin.
PLACEMENT_READY_TIMEOUT_SECONDS = 10 * 60
# Ten requests in one stage, no warmup: the check is that each placement serves and is named, not
# how fast. A happy path, not a load test.
PLACEMENT_LOAD = {"stages": [{"rate": 1, "duration": "10s"}], "warmup": "0s"}
# The run's stage, collection and analysis, with wide margin.
PLACEMENT_RUN_TIMEOUT_SECONDS = 10 * 60


def wait_until_ready(api: httpx2.Client, target_id: str, placement: str) -> None:
    """Poll the target's readiness until its deploy has rolled out and answers, or failed."""

    def settled() -> dict[str, Any] | None:
        readiness = polled_json(api.get(f"/managed-targets/{target_id}/readiness"))
        return readiness if readiness and readiness["state"] != "pending" else None

    readiness = wait_for(
        f"the target with LMCache {placement} to be ready", settled, PLACEMENT_READY_TIMEOUT_SECONDS
    )
    check(
        readiness["state"] == "ready",
        f"the target with LMCache {placement} did not boot: {readiness}",
    )


def run_placement(api: httpx2.Client, target_id: str, placement: str) -> str:
    """A tiny run against the target as deployed now, in PLACEMENT_EXPERIMENT; returns its id."""
    target = api.get(f"/managed-targets/{target_id}/run-target").json()
    check(
        (target.get("kv_offload") or {}).get("placement") == placement,
        f"the run target does not name LMCache {placement}: {target.get('kv_offload')}",
    )
    created = api.post(
        "/runs",
        json={
            "apiVersion": "servtuner.dev/v2",
            "kind": "RunSpec",
            "name": f"lmcache-{placement}",
            "experiment": PLACEMENT_EXPERIMENT,
            "target": target,
            "engine": {"type": "loadgen"},
            "workload": {
                "streaming": True,
                "dataset": {
                    "type": "synthetic",
                    "input_tokens": {"mean": 128},
                    "output_tokens": {"mean": 8},
                },
            },
            "load": PLACEMENT_LOAD,
        },
    )
    check(created.status_code == 201, f"run not created: {created.status_code} {created.text}")
    run_id: str = created.json()["id"]

    def finished() -> dict[str, Any] | None:
        run = polled_json(api.get(f"/runs/{run_id}"))
        return run if run and run["status"] in TERMINAL_STATES else None

    run = wait_for(f"run {run_id} to finish", finished, PLACEMENT_RUN_TIMEOUT_SECONDS)
    check(run["status"] == "succeeded", f"run {run_id} with LMCache {placement}: {run['status']}")
    print(f"     LMCache {placement}: run {run_id} succeeded", flush=True)
    return run_id


def exercise_kv_offload_placement(
    api: httpx2.Client,
    *,
    image: str,
    target_namespace: str,
    kubectl_output: Callable[..., str],
) -> str:
    """The mock as a managed vLLM with LMCache in vLLM's container runs once; moved to a sidecar
    (one PUT, which redeploys it) it runs again; the experiment's comparison names the placement
    as the knob that varies, with both values. Returns the sidecar's run id."""
    target = create_kv_offload_target(
        api, image=image, target_namespace=target_namespace, kubectl_output=kubectl_output
    )
    deployed = api.post(f"/managed-targets/{target['id']}/deploy", json={})
    check(deployed.status_code == 202, f"not deployed: {deployed.status_code} {deployed.text}")
    wait_until_ready(api, target["id"], "container")
    container_run = run_placement(api, target["id"], "container")

    spec = dict(target["spec"])
    spec["gpus"] = PLACEMENT_SIDECAR_GPUS
    spec["kv_offload"] = {
        **spec["kv_offload"],
        "placement": "sidecar",
        "device_class": PLACEMENT_DEVICE_CLASS,
        # The kind image runs as `lmcache server` too (lmcache_server.go).
        "sidecar_image": image,
    }
    moved = api.put(
        f"/managed-targets/{target['id']}",
        json={"name": target["name"], "namespace": target["namespace"], "spec": spec},
    )
    check(moved.status_code == 200, f"not moved to a sidecar: {moved.status_code} {moved.text}")
    # The example driver is not NVIDIA's, so the api may warn that the class gives no whole GPU.
    print(f"     moved to a sidecar; warnings: {moved.json().get('warnings', [])}", flush=True)
    wait_until_ready(api, target["id"], "sidecar")
    containers = kubectl_output(
        "get",
        "pods",
        "-n",
        target_namespace,
        "-l",
        f"servtuner.dev/managed-target={KV_OFFLOAD_TARGET_NAME}",
        "--field-selector=status.phase=Running",
        "-o",
        "jsonpath={.items[*].spec.initContainers[*].name}",
    )
    check("lmcache" in containers.split(), f"no running pod has LMCache's sidecar: {containers!r}")
    sidecar_run = run_placement(api, target["id"], "sidecar")

    analyzed = api.post(f"/experiments/{PLACEMENT_EXPERIMENT}/analyze", json={})
    check(analyzed.status_code == 201, f"not analysed: {analyzed.status_code} {analyzed.text}")
    comparison = analyzed.json()["comparison"]
    check(
        "kv_offload.placement" in comparison.get("varied_knobs", []),
        f"the comparison does not vary kv_offload.placement: {comparison.get('varied_knobs')}",
    )
    placements = sorted(
        str(configuration["knobs"].get("kv_offload.placement"))
        for configuration in comparison.get("configurations", [])
    )
    check(
        placements == ["container", "sidecar"],
        f"the comparison's placements are {placements}, not container and sidecar",
    )
    print(
        f"     compared {container_run} (container) and {sidecar_run} (sidecar): varied"
        f" {comparison['varied_knobs']}",
        flush=True,
    )
    deleted = api.delete(f"/managed-targets/{target['id']}")
    check(
        deleted.status_code == 204,
        f"managed target not deleted: {deleted.status_code} {deleted.text}",
    )

    # The sidecar's claim template goes with the target; its claim, the pod's own, with the pod.
    def templates_gone() -> bool:
        left = kubectl_output(
            "get",
            "resourceclaimtemplates",
            "-n",
            target_namespace,
            "-l",
            f"servtuner.dev/managed-target={KV_OFFLOAD_TARGET_NAME}",
            "-o",
            "name",
        )
        return left.strip() == ""

    wait_for("the sidecar's claim templates to go", templates_gone)
    return sidecar_run


# --- the deploy path from the UI (--ui): frontend/e2e/managed.pw.ts drives the browser

UI_SPEC = "managed.pw.ts"
# Generous SLOs, as the api-driven sessions use: the question is the target's capacity.
UI_SLOS = {"TTFT p95": "2s", "E2E p95": "30s"}


# The UI session's space: the scheduler knob only, probing well below what the mock serves with
# TARGET_ENV (about 0.6 s per chat-short request, so max_num_seqs=16 already serves about 25 RPS).
# It also holds at the mock's defaults (about 5.3 s per request: 64 seqs serve about 12 RPS).
UI_MOCK_SPACE: dict[str, Any] = {
    "objective": "slo_max_rps",
    "min_concurrency": 1,
    "knobs": [
        {
            "name": "vllm.max_num_seqs",
            "tier": "scheduler",
            "min": 16,
            "max": 256,
            "default": 64,
        }
    ],
    "ladder": {
        "probe_rps": [2, 4, 8],
        "screen_factors": [0.7, 1, 1.3],
        "full_factors": [0.7, 1, 1.3],
    },
}


def kubernetes_ui_target(*, image: str) -> dict[str, Any]:
    """The mock as a managed vLLM, typed into the form (managed.pw.ts's UiTarget), with the
    api-driven session's TARGET_ENV in its Environment field. The form asks no namespace: a
    Kubernetes managed server goes in the install's managed namespace (managedServers.namespace)."""
    return {
        "name": "vllm-ui",
        "placement": "kubernetes",
        "fields": {
            "Image": image,
            "Model": "mock/vllm",
            "GPUs": "0",
            "CPU": "500m",
            "Memory": "256Mi",
            "Model cache size": "64Mi",
            "Environment": "\n".join(f"{name}={value}" for name, value in TARGET_ENV.items()),
            # Harmless on kind: every node is linux, and no node has this taint.
            "Node selector": "kubernetes.io/os=linux",
            "Tolerations": "- {key: servtuner.dev/e2e, operator: Exists, effect: NoSchedule}",
        },
        "knobs": ["vllm.max_num_seqs: 32", "vllm.max_num_seqs: 64"],
        "redeployedArg": "--max-num-seqs=64",
        "logText": "servtuner mock",
        "space": json.dumps(UI_MOCK_SPACE),
        "slos": UI_SLOS,
    }


def host_ui_target(
    *,
    launcher_url: str,
    endpoint: str,
    launcher_token_secret: str,
    vllm_key_secret: str,
) -> dict[str, Any]:
    """The GPU host's vLLM through its launcher, typed into the form (managed.pw.ts's UiTarget)."""
    return {
        "name": "rtx3070-ui",
        "placement": "host",
        "fields": {
            "Metrics namespace label": HOST_NAMESPACE,
            "Model": HOST_MODEL,
            "Served model name": "tiny",
            "Launcher URL": launcher_url,
            "Launcher token Secret": launcher_token_secret,
            "vLLM endpoint": endpoint,
            "vLLM API key Secret": vllm_key_secret,
            "Metrics job": HOST_METRICS["job"],
            "Metrics pod label": HOST_METRICS["pod"],
            "GPU exporter host label": HOST_METRICS["node"],
            "Base flags": "\n".join(HOST_BASE_FLAGS),
        },
        "knobs": [
            "vllm.gpu_memory_utilization: 0.75\nvllm.max_num_seqs: 32",
            "vllm.gpu_memory_utilization: 0.75\nvllm.max_num_seqs: 64",
        ],
        "redeployedArg": "--max-num-seqs=64",
        "logText": "Application startup complete",  # uvicorn's line once vLLM serves
        "space": json.dumps(
            {
                **HOST_SPACE,
                "knobs": [knob for knob in HOST_SPACE["knobs"] if knob["tier"] == "scheduler"],
            }
        ),
        "slos": UI_SLOS,
    }


def exercise_managed_ui(
    api: httpx2.Client,
    *,
    ui_url: str,
    target: dict[str, Any],
    target_namespace: str | None,
    kubectl_output: Callable[..., str],
) -> str:
    """Playwright adds, deploys, redeploys, benchmarks, frees, tunes and deletes the target in
    the UI; then nothing of it may be left. Returns the newest run's id for the UI check.
    """
    # Its own output folder: the smoke run clears frontend/test-results when it starts, which
    # broke a cluster run writing its traces there. Kept on failure for the trace.
    output = Path(tempfile.mkdtemp(prefix="servtuner-managed-ui-"))
    result = subprocess.run(  # noqa: S603
        ["npx", "playwright", "test", UI_SPEC, "--output", str(output)],  # noqa: S607
        cwd=REPOSITORY / "frontend",
        env={
            **os.environ,
            "SERVTUNER_SMOKE_URL": ui_url,
            "SERVTUNER_UI_TARGET": json.dumps(target),
        },
        check=False,
    )
    check(
        result.returncode == 0,
        f"the managed vLLM UI flow failed (exit {result.returncode}); traces in {output}",
    )
    shutil.rmtree(output, ignore_errors=True)
    if target_namespace is not None:
        left = kubectl_output(
            "get",
            "deployment,service,podmonitor",
            "-n",
            target_namespace,
            "-l",
            f"servtuner.dev/managed-target={target['name']}",
            "-o",
            "name",
        )
        check(left.strip() == "", f"Delete in the UI left objects behind: {left}")
    check(api.get("/managed-targets").json() == [], "the managed target is still listed")
    runs = api.get("/runs").json()
    check(bool(runs), "the UI flow created no run")
    return str(runs[0]["id"])


def wait_for_session(
    api: httpx2.Client, session_id: str, timeout_seconds: int = SESSION_TIMEOUT_SECONDS
) -> dict[str, Any]:
    """Poll until the session ends, printing each new step."""
    deadline = time.monotonic() + timeout_seconds
    last = ""
    while True:
        session: dict[str, Any] = api.get(f"/tuning-sessions/{session_id}").json()
        step = session.get("step") or {}
        proposed = step.get("proposed") or {}
        line = " ".join(
            str(part)
            for part in (
                session["status"],
                step.get("phase", "-"),
                proposed.get("config_id", ""),
            )
        )
        line += f" {proposed.get('knobs', '')}"
        if step.get("waiting"):
            line += f" ({step['waiting']})"
        if line != last:
            print(f"     session: {line} runs={session['runs_started']}", flush=True)
            last = line
        if session["status"] in FINAL:
            return session
        if time.monotonic() > deadline:
            raise TimeoutError(f"the session did not end in {timeout_seconds // 60} min: {line}")
        time.sleep(POLL_SECONDS)


# --- a real GPU host through servtuner launcher: `e2e/cluster.py --tuning-host`

# The RTX 3070 host's model. Real hardware decides whether a
# configuration boots: vLLM 0.34 started 0.95 on this card next to the desktop and sized its
# extensible KV cache the same as at 0.75 (vllm-serving.md section 6), so the checks accept either
# outcome and require only that every boot was recorded with evidence. When both boot with the
# same blocks they are one configuration: 0.75 is kept, and the outcome says so.
HOST_BASE_FLAGS = [
    "--max-model-len=4096",
    "--enable-auto-tool-choice",
    "--tool-call-parser=hermes",
]
HOST_MODEL = "Qwen/Qwen2.5-0.5B-Instruct"
HOST_NAMESPACE = "servtuner-external"  # the label the servtuner-external job gives its series
HOST_METRICS = {"job": "servtuner-external", "pod": "vllm-lan", "node": "vllm-lan-gpu"}
HOST_SPACE: dict[str, Any] = {
    "objective": "slo_max_rps",
    "min_concurrency": 1,
    "knobs": [
        {
            "name": "vllm.gpu_memory_utilization",
            "tier": "feasibility",
            "values": [0.75, 0.95],
        },
        {
            "name": "vllm.max_num_seqs",
            "tier": "scheduler",
            "min": 16,
            "max": 256,
            "default": 32,
        },
    ],
    # 300 to 1200 requests per 60 s stage: enough for every p95.
    "ladder": {
        "probe_rps": [5, 10, 20],
        "screen_factors": [0.7, 1, 1.3],
        "full_factors": [0.7, 1, 1.3],
    },
    "confirm": {"top": 2, "repeats": 2},
}
HOST_INFEASIBLE_RULES = ("not-enough-free-memory", "cuda-oom", "no-kv-blocks")


def exercise_tuning_host(
    api: httpx2.Client,
    *,
    launcher_url: str,
    endpoint: str,
    launcher_token_secret: str,
    vllm_key_secret: str,
) -> str:
    """Tune the host's vLLM; the launcher and both Secrets already exist. Returns a run id."""
    created = api.post(
        "/managed-targets",
        json={
            "name": "rtx3070",
            "namespace": HOST_NAMESPACE,
            "spec": {
                "placement": "host",
                "launcher_url": launcher_url,
                "launcher_token": {"name": launcher_token_secret, "key": "token"},
                "endpoint": endpoint,
                "model": HOST_MODEL,
                "served_model_name": "tiny",
                "base_flags": HOST_BASE_FLAGS,
                "auth": {"name": vllm_key_secret, "key": "token"},
                "metrics": HOST_METRICS,
            },
        },
    )
    check(
        created.status_code == 201,
        f"host target not created: {created.status_code} {created.text}",
    )
    target = created.json()
    started = api.post(
        "/tuning-sessions",
        json={
            "managed_target_id": target["id"],
            "preset": "chat-short@1",
            "slos": {"ttft_p95": "500ms", "itl_p95": "50ms"},
            "space": HOST_SPACE,
            "budget": {"max_runs": 4, "max_hours": 2},
            "stage_duration": "60s",
            "warmup": "30s",
        },
    )
    check(
        started.status_code == 201,
        f"session not started: {started.status_code} {started.text}",
    )
    session = wait_for_session(api, started.json()["id"])
    outcome = session.get("outcome") or {}
    check(session["status"] == "done", f"session ended {session['status']}: {outcome}")
    boots = [entry["boot_result"] for entry in session["history"] if "boot_result" in entry]
    check(
        {b["knobs"].get("vllm.gpu_memory_utilization") for b in boots} == {0.75, 0.95},
        f"not every feasibility value was boot-probed: {boots}",
    )
    for boot in boots:
        if boot["outcome"] == "feasible":
            check(
                boot.get("num_gpu_blocks", 0) > 0,
                f"a feasible boot has no KV blocks: {boot}",
            )
            check(
                "kv_sizing" in boot,
                f"a feasible boot on vLLM 0.34 has no kv_sizing: {boot}",
            )
        else:
            check(
                boot.get("reason", "").startswith(HOST_INFEASIBLE_RULES),
                f"an infeasible boot has an unexpected rule: {boot}",
            )
    run_ids = [run_id for entry in session["history"] for run_id in entry.get("run_ids", [])]
    statuses = {run_id: api.get(f"/runs/{run_id}").json()["status"] for run_id in run_ids}
    check("succeeded" in statuses.values(), f"no run of the session succeeded: {statuses}")
    recommendation = outcome.get("recommendation") or {}
    check(
        "--gpu-memory-utilization=" in recommendation.get("command", ""),
        f"the recommendation does not name the tuned utilization: {outcome}",
    )
    feasible = [b for b in boots if b["outcome"] == "feasible"]
    if len(feasible) == len(boots) == 2 and len({b.get("num_gpu_blocks") for b in feasible}) == 1:
        check(
            "--gpu-memory-utilization=0.75" in recommendation["command"]
            and any("same KV cache" in note for note in recommendation.get("notes", [])),
            f"0.75 and 0.95 booted the same KV cache but were not folded: {recommendation}",
        )
    for note in recommendation.get("notes", []):
        print(f"     note: {note}", flush=True)
    print(f"     kv_sizing: {recommendation.get('kv_sizing')}", flush=True)
    print(
        f"     recommended: {recommendation['command']} ({outcome.get('outcome')})",
        flush=True,
    )
    deleted = api.delete(f"/managed-targets/{target['id']}")
    check(deleted.status_code == 204, f"host target not deleted: {deleted.status_code}")
    return run_ids[-1]
