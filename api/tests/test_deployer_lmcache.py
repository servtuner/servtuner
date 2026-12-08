"""LMCache beside vLLM on Kubernetes: the second process in vLLM's container, its key, its
scrape, its memory, and the entrypoint that runs the pair."""

from __future__ import annotations

import os
import subprocess
import sys
import threading
from collections.abc import Mapping
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from typing import Any, override

import pytest

from servtuner_api.deployer import lmcache
from servtuner_api.deployer.base import DeployInputError
from servtuner_api.deployer.kubernetes import Deployer
from servtuner_api.deployer.lmcache import ENTRYPOINT_NAME, HEALTH_CHECK, KvOffloadPod
from servtuner_api.managed_targets.fields import SecretKeyRef
from servtuner_api.managed_targets.runs import lmcache_key_secret_name, run_target
from servtuner_api.managed_targets.spec import ManagedTargetSpec
from servtuner_api.secret_store import FileSecretStore
from tests.support.deployments import deployment
from tests.support.managed import (
    NAME,
    NAMESPACE,
    FakeChecker,
    FakeCluster,
    check_view,
    fake_lmcache_args,
)
from tests.test_deployer import BASE, TARGET_ID, by_kind, rolled_out

KEY = {"name": "lmcache-key", "key": "token"}
OFFLOADED = ManagedTargetSpec.model_validate(
    BASE | {"memory": "16Gi", "kv_offload": {"memory_tier_gb": 4, "api_key": KEY}}
)


class RecordingRenderer:
    """vLLM's knob table, recording what it was given."""

    def __init__(self) -> None:
        self.calls: list[dict[str, Any]] = []

    def __call__(self, knobs: Mapping[str, Any], server: str = "vllm") -> list[str]:
        self.calls.append(dict(knobs))
        return [f"--max-num-seqs={knobs['vllm.max_num_seqs']}"] if knobs else []


def deployer(
    cluster: FakeCluster, tmp_path: Path, *, monitor: str = "podmonitor"
) -> tuple[Deployer, RecordingRenderer]:
    cluster.secrets[(NAMESPACE, "lmcache-key")] = {"token": "s3cret"}
    renderer = RecordingRenderer()
    deployed = Deployer(
        cluster=cluster,
        render_knobs=renderer,
        render_lmcache=fake_lmcache_args,
        checker=FakeChecker(check_view("ok")),
        store=FileSecretStore(tmp_path / "store"),
        prometheus={"url": "http://prometheus.example:9090", "tls": {"enabled": False}},
        monitor=monitor,  # type: ignore[arg-type]
    )
    return deployed, renderer


def applied(cluster: FakeCluster) -> dict[str, dict[str, Any]]:
    return by_kind([cluster.objects[ref] for ref in cluster.applied])


def test_lmcache_runs_in_vllms_container_with_its_key_scrape_and_memory(tmp_path: Path) -> None:
    cluster = FakeCluster()
    deployed, renderer = deployer(cluster, tmp_path)
    args = deployed.deploy(NAME, NAMESPACE, OFFLOADED, {"vllm.max_num_seqs": 64})
    manifests = applied(cluster)
    pod = manifests["Deployment"]["spec"]["template"]["spec"]
    (container,) = pod["containers"]  # one container: the server shares vLLM's GPU and /dev/shm
    command = container["command"]
    assert command[:2] == ["bash", "-c"] and command[3] == ENTRYPOINT_NAME
    assert (
        "lmcache server --host=127.0.0.1 --port=5555 --http-host=0.0.0.0 --http-port=8080"
        " --api-key-file=/etc/servtuner/lmcache/api-key --eviction-policy=LRU --l1-size-gb=4"
    ) in command[2]
    # vLLM's args: its own, its knobs, then the connector to the server on the pod's loopback.
    assert container["args"] == args
    assert args[-2] == "--max-num-seqs=64"
    assert args[-1].startswith("--kv-transfer-config=")
    assert '"lmcache.mp.server_urls": "tcp://127.0.0.1:5555"' in args[-1]
    assert renderer.calls == [{"vllm.max_num_seqs": 64}]  # vLLM never sees LMCache's knobs
    # 16Gi for vLLM, the 4 GiB tier and 2 GiB for the server.
    assert container["resources"]["requests"]["memory"] == "22Gi"
    assert container["resources"]["limits"]["memory"] == "22Gi"
    assert {"name": "DO_NOT_TRACK", "value": "1"} in container["env"]
    # vLLM's connector sends the key the server's --api-key-file reads (the mounted Secret), or
    # LMCache refuses it on the request port.
    assert {"name": "LMCACHE_API_KEY_FILE", "value": "/etc/servtuner/lmcache/api-key"} in container[
        "env"
    ]
    assert {
        "name": "lmcache-key",
        "mountPath": "/etc/servtuner/lmcache",
        "readOnly": True,
    } in container["volumeMounts"]
    assert {"name": "lmcache", "containerPort": 8080} in container["ports"]
    assert {
        "name": "lmcache-key",
        "secret": {"secretName": "lmcache-key", "items": [{"key": "token", "path": "api-key"}]},
    } in pod["volumes"]
    assert "securityContext" not in container and "hostIPC" not in pod  # nothing privileged
    assert {"name": "lmcache", "port": 8080, "targetPort": "lmcache"} in manifests["Service"][
        "spec"
    ]["ports"]
    vllm_scrape, lmcache_scrape = manifests["PodMonitor"]["spec"]["podMetricsEndpoints"]
    assert vllm_scrape["port"] == "http"
    assert lmcache_scrape == {
        "port": "lmcache",
        "path": "/metrics",
        "interval": "5s",
        "scheme": "http",
        "authorization": {"type": "Bearer", "credentials": KEY},
    }


def test_a_tier_knob_sizes_the_memory_and_connector_knobs_reach_vllm(tmp_path: Path) -> None:
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    knobs = {"lmcache.l1_size_gb": 8, "lmcache.mp.lazy_offload": True}
    args = deployed.deploy(NAME, NAMESPACE, OFFLOADED, knobs)
    (container,) = applied(cluster)["Deployment"]["spec"]["template"]["spec"]["containers"]
    assert container["resources"]["limits"]["memory"] == "26Gi"
    assert "--l1-size-gb=8" in container["command"][2]
    assert '"lmcache.mp.lazy_offload": true' in args[-1]


def test_a_disk_tier_is_an_emptydir_with_headroom(tmp_path: Path) -> None:
    # The disk tier lives in an emptyDir, so every pod starts with it empty; its limit leaves room
    # over the cap LMCache evicts at, since a volume past its limit evicts the pod.
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    disk = ManagedTargetSpec.model_validate(
        BASE
        | {"memory": "16Gi", "kv_offload": {"memory_tier_gb": 4, "api_key": KEY, "disk_tier_gb": 8}}
    )
    deployed.deploy(NAME, NAMESPACE, disk, {})
    pod = applied(cluster)["Deployment"]["spec"]["template"]["spec"]
    (container,) = pod["containers"]
    assert container["command"][2].count("--l2-adapter=fs_native:/var/cache/lmcache:8") == 1
    assert {"name": "lmcache-disk", "mountPath": "/var/cache/lmcache"} in container["volumeMounts"]
    assert {"name": "lmcache-disk", "emptyDir": {"sizeLimit": "10Gi"}} in pod["volumes"]
    # The disk is no memory: the container's stays vLLM's, the memory tier and the overhead.
    assert container["resources"]["limits"]["memory"] == "22Gi"
    deployed.deploy(NAME, NAMESPACE, OFFLOADED, {})
    pod = applied(cluster)["Deployment"]["spec"]["template"]["spec"]
    assert not any(volume["name"] == "lmcache-disk" for volume in pod["volumes"])


@pytest.mark.parametrize(
    ("spec", "knobs", "monitor", "secrets", "reason"),
    [
        (BASE, {"lmcache.l1_size_gb": 8}, "podmonitor", True, "add kv_offload to its spec"),
        (OFFLOADED, {}, "scrape-annotations", True, "needs the podmonitor monitor"),
        (OFFLOADED, {}, "podmonitor", False, r"has no key token \(kv_offload.api_key\)"),
    ],
)
def test_lmcache_deploys_are_refused_before_anything_is_applied(
    tmp_path: Path,
    spec: dict[str, Any] | ManagedTargetSpec,
    knobs: dict[str, Any],
    monitor: str,
    secrets: bool,
    reason: str,
) -> None:
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path, monitor=monitor)
    if not secrets:
        del cluster.secrets[(NAMESPACE, "lmcache-key")]
    parsed = spec if isinstance(spec, ManagedTargetSpec) else ManagedTargetSpec.model_validate(spec)
    with pytest.raises(DeployInputError, match=reason):
        deployed.deploy(NAME, NAMESPACE, parsed, knobs)
    assert cluster.applied == []


def test_ready_copies_the_key_for_bench_and_runs_read_the_frontend(tmp_path: Path) -> None:
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    args = deployed.deploy(NAME, NAMESPACE, OFFLOADED, {})
    rolled_out(cluster, args)
    assert deployed.poll(TARGET_ID, NAME, NAMESPACE, OFFLOADED, deployment(args)).state == "ready"
    assert deployed.store is not None
    assert deployed.store.read(lmcache_key_secret_name(NAME)) == {"token": "s3cret"}
    target = deployed.checker.requests[-1]["target"]  # type: ignore[attr-defined]
    assert target["kv_offload"] == {
        "type": "lmcache",
        "placement": "container",
        "endpoint": "http://qwen.servtuner-tune-qwen.svc:8080",
        "auth": {"secretRef": {"name": "servtuner-managed-qwen-lmcache", "key": "token"}},
        "tls": {"enabled": False},
    }
    assert "kv_offload" not in run_target(NAME, NAMESPACE, ManagedTargetSpec.model_validate(BASE))
    deployed.teardown(NAME, NAMESPACE, OFFLOADED)
    assert deployed.store.read(lmcache_key_secret_name(NAME)) is None


def test_the_key_copy_goes_when_the_spec_drops_kv_offload(tmp_path: Path) -> None:
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    assert deployed.store is not None
    args = deployed.deploy(NAME, NAMESPACE, OFFLOADED, {})
    rolled_out(cluster, args)
    deployed.poll(TARGET_ID, NAME, NAMESPACE, OFFLOADED, deployment(args))
    plain = ManagedTargetSpec.model_validate(BASE)
    # Redeployed without it: the next ready poll removes the copy.
    args = deployed.deploy(NAME, NAMESPACE, plain, {})
    rolled_out(cluster, args)
    assert deployed.poll(TARGET_ID, NAME, NAMESPACE, plain, deployment(args)).state == "ready"
    assert deployed.store.read(lmcache_key_secret_name(NAME)) is None
    # Torn down after the spec dropped it: the copy goes too.
    deployed.store.put(lmcache_key_secret_name(NAME), {"token": "s3cret"}, TARGET_ID)
    deployed.teardown(NAME, NAMESPACE, plain)
    assert deployed.store.read(lmcache_key_secret_name(NAME)) is None


# --- the entrypoint, run by bash against stand-ins for lmcache, vllm and python3


def run_entrypoint(tmp_path: Path, *, lmcache: str, health: str, vllm: str) -> tuple[int, str]:
    """Run the container's command with stand-in executables first on PATH; returns the exit
    status and what was logged. A body's {log} is the log's path."""
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    log = tmp_path / "log"
    for name, body in (("lmcache", lmcache), ("python3", health), ("vllm", vllm)):
        stub = bin_dir / name
        stub.write_text(f'#!/bin/bash\necho {name} "$@" >> {log}\n{body.format(log=log)}\n')
        stub.chmod(0o755)
    pod = KvOffloadPod(["--l1-size-gb=4"], "22Gi", SecretKeyRef.model_validate(KEY))
    completed = subprocess.run(  # noqa: S603 - the test's own script
        [*pod.command(), "Qwen/Qwen3-32B", "--port=8000"],
        env={**os.environ, "PATH": f"{bin_dir}:{os.environ['PATH']}"},
        capture_output=True,
        text=True,
        timeout=60,
        check=False,
    )
    return completed.returncode, log.read_text() + completed.stderr


def test_the_entrypoint_starts_vllm_after_lmcache_and_ends_with_it(tmp_path: Path) -> None:
    # vLLM exits 3 while the server runs: the container ends with vLLM's status, server stopped.
    # The frontend answers once the server has started, as LMCache's does.
    started = "grep -q '^lmcache server' {log}"
    status, log = run_entrypoint(tmp_path, lmcache="exec sleep 600", health=started, vllm="exit 3")
    assert status == 3
    lines = log.splitlines()
    vllm = lines.index("vllm serve Qwen/Qwen3-32B --port=8000")
    assert lines.index("lmcache server --l1-size-gb=4") < vllm
    # vLLM starts after the health check that passed, the last one.
    checks = [i for i, line in enumerate(lines) if line.startswith("python3 -c")]
    assert checks and checks[-1] < vllm
    assert "http://127.0.0.1:8080/healthcheck" in lines[checks[-1]]


def test_the_entrypoint_gives_up_on_a_frontend_that_never_answers(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setattr(lmcache, "LMCACHE_BOOT_SECONDS", 0)
    status, log = run_entrypoint(
        tmp_path, lmcache="exec sleep 600", health="echo refused >&2; exit 1", vllm="exit 0"
    )
    assert status == 1
    assert "vllm serve" not in log
    assert "LMCache's frontend did not answer within 0 s: refused" in log


def test_the_health_check_ignores_a_proxy_in_the_environment() -> None:
    """A target's env may set a proxy for Hugging Face; the frontend is on the pod's loopback."""

    class Healthy(BaseHTTPRequestHandler):
        def do_GET(self) -> None:  # noqa: N802 - http.server's name
            self.send_response(200)
            self.end_headers()

        @override
        def log_message(self, format: str, *args: Any) -> None:  # noqa: A002 - http.server's name
            pass

    frontend = HTTPServer(("127.0.0.1", 0), Healthy)
    threading.Thread(target=frontend.serve_forever, daemon=True).start()
    try:
        url = f"http://127.0.0.1:{frontend.server_port}/healthcheck"
        nowhere = "http://127.0.0.1:9"  # the discard port: nothing answers there
        completed = subprocess.run(  # noqa: S603 - the deployer's own check
            [sys.executable, "-c", HEALTH_CHECK, url],
            env={**os.environ, "http_proxy": nowhere, "HTTP_PROXY": nowhere, "no_proxy": ""},
            capture_output=True,
            text=True,
            timeout=30,
            check=False,
        )
    finally:
        frontend.shutdown()
    assert completed.returncode == 0, completed.stderr


def test_the_entrypoint_stops_vllm_when_lmcache_exits_while_it_runs(tmp_path: Path) -> None:
    # The server exits 9 once vLLM has started, and vLLM would run on: the container ends with 9.
    status, log = run_entrypoint(
        tmp_path,
        lmcache="until grep -q '^vllm serve' {log}; do sleep 0.1; done; exit 9",
        health="grep -q '^lmcache server' {log}",
        vllm="exec sleep 600",
    )
    assert status == 9
    assert "the LMCache server exited while vLLM ran; stopping vLLM" in log


def test_the_entrypoint_passes_sigterm_to_both(tmp_path: Path) -> None:
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    log = tmp_path / "log"
    for name, body in (
        ("lmcache", "exec sleep 600"),
        ("python3", f"grep -q '^lmcache server' {log}"),
        ("vllm", "exec sleep 600"),
    ):
        stub = bin_dir / name
        stub.write_text(f'#!/bin/bash\necho {name} "$@" >> {log}\n{body}\n')
        stub.chmod(0o755)
    pod = KvOffloadPod(["--l1-size-gb=4"], "22Gi", SecretKeyRef.model_validate(KEY))
    container = subprocess.Popen(  # noqa: S603 - the test's own script
        [*pod.command(), "Qwen/Qwen3-32B"],
        env={**os.environ, "PATH": f"{bin_dir}:{os.environ['PATH']}"},
    )
    try:
        # Both running: vLLM starts only after the server, so its line is the sign.
        for _ in range(600):
            if log.exists() and "vllm serve" in log.read_text():
                break
            if container.poll() is not None:
                break
            threading.Event().wait(0.1)
        assert "vllm serve" in log.read_text()
        container.terminate()
        assert container.wait(timeout=60) == 143
    finally:
        container.kill()


def test_kv_offload_needs_a_secret_store(tmp_path: Path) -> None:
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    deployed.store = None
    with pytest.raises(DeployInputError, match="no secret store"):
        deployed.deploy(NAME, NAMESPACE, OFFLOADED, {})
    assert cluster.applied == []


def test_the_entrypoint_never_starts_vllm_when_lmcache_fails_to_boot(tmp_path: Path) -> None:
    status, log = run_entrypoint(tmp_path, lmcache="exit 7", health="exit 1", vllm="exit 0")
    assert status == 7
    assert "vllm serve" not in log
    assert "the LMCache server exited (status 7) before its frontend answered" in log


def test_a_tier_no_node_can_hold_is_an_infeasible_boot(tmp_path: Path) -> None:
    from servtuner_api.deployer.boot import LMCACHE_TIER_UNSCHEDULABLE
    from servtuner_api.tuning.service import infeasible_knobs

    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    args = deployed.deploy(NAME, NAMESPACE, OFFLOADED, {"lmcache.l1_size_gb": 64})
    from servtuner_api.deployer.kubernetes import ObjectRef

    ref = ObjectRef("apps/v1", "Deployment", NAMESPACE, NAME)
    cluster.objects[ref] = {"metadata": {"name": NAME, "generation": 2}, "status": {}}
    unschedulable = "0/3 nodes are available: 3 Insufficient memory."
    cluster.pod_list = [
        {
            "metadata": {"name": "qwen-1"},
            "status": {
                "phase": "Pending",
                "conditions": [
                    {"type": "PodScheduled", "status": "False", "message": unschedulable}
                ],
            },
        }
    ]
    readiness = deployed.poll(TARGET_ID, NAME, NAMESPACE, OFFLOADED, deployment(args))
    assert readiness.state == "infeasible" and unschedulable in readiness.reason
    assert readiness.failure is not None and readiness.failure.rule == LMCACHE_TIER_UNSCHEDULABLE
    # The tuning loop records it against the tier alone, ruling out that tier and larger ones.
    knobs = {"vllm.max_num_seqs": 128, "lmcache.l1_size_gb": 64}
    assert infeasible_knobs(knobs, readiness.failure) == {"lmcache.l1_size_gb": 64}
    assert infeasible_knobs(knobs, None) == knobs
    # Deployed without LMCache, a pod short of memory is still pending: no tier is the cause.
    plain_args = [arg for arg in args if not arg.startswith("--kv-transfer-config")]
    assert (
        deployed.poll(TARGET_ID, NAME, NAMESPACE, OFFLOADED, deployment(plain_args)).state
        == "pending"
    )


def test_kv_offload_none_deploys_the_server_without_lmcache(tmp_path: Path) -> None:
    from servtuner_api.deployer.lmcache import with_offload_choice

    cluster = FakeCluster()
    deployed, renderer = deployer(cluster, tmp_path)
    knobs = {"kv_offload": "none", "vllm.max_num_seqs": 64, "lmcache.chunk_size": 128}
    args = deployed.deploy(NAME, NAMESPACE, OFFLOADED, knobs)
    container = applied(cluster)["Deployment"]["spec"]["template"]["spec"]["containers"][0]
    # Plain vLLM: no LMCache process, no connector, vLLM's own memory, and only vLLM's knobs.
    assert "command" not in container or "lmcache server" not in " ".join(container["command"])
    assert not any(arg.startswith("--kv-transfer-config") for arg in args)
    assert container["resources"]["limits"]["memory"] == "16Gi"
    assert renderer.calls == [{"vllm.max_num_seqs": 64}]
    # On as the spec has it, or refused on a target without kv_offload.
    spec, rest = with_offload_choice(OFFLOADED, {"kv_offload": "lmcache", "lmcache.chunk_size": 64})
    assert spec.kv_offload is not None and rest == {"lmcache.chunk_size": 64}
    plain = ManagedTargetSpec.model_validate(BASE | {"memory": "16Gi"})
    with pytest.raises(DeployInputError, match="has no kv_offload"):
        with_offload_choice(plain, {"kv_offload": "lmcache"})
    with pytest.raises(DeployInputError, match="lmcache or none"):
        with_offload_choice(OFFLOADED, {"kv_offload": "mooncake"})


def test_runs_name_the_frontend_only_while_lmcache_runs() -> None:
    connected = ["m", "--kv-transfer-config={}"]
    with_block = run_target(NAME, NAMESPACE, OFFLOADED, deployed_args=connected)
    assert with_block["kv_offload"]["type"] == "lmcache"
    assert "kv_offload" not in run_target(NAME, NAMESPACE, OFFLOADED, deployed_args=["m"])
    # Not deployed yet: as the spec has it.
    assert "kv_offload" in run_target(NAME, NAMESPACE, OFFLOADED)
