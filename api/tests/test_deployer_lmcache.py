"""LMCache beside vLLM on Kubernetes: the second process in vLLM's container, its key, its
scrape, its memory, and the entrypoint that runs the pair."""

from __future__ import annotations

import os
import subprocess
from collections.abc import Mapping
from pathlib import Path
from typing import Any

import pytest

from servtuner_api.deployer.base import DeployInputError
from servtuner_api.deployer.kubernetes import Deployer
from servtuner_api.deployer.lmcache import ENTRYPOINT_NAME, KvOffloadPod
from servtuner_api.managed_targets.runs import lmcache_key_secret_name, run_target
from servtuner_api.managed_targets.spec import ManagedTargetSpec, SecretKeyRef
from servtuner_api.secret_store import FileSecretStore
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
    assert args[-3:-2] == ["--max-num-seqs=64"]
    assert args[-2] == "--kv-transfer-config"
    assert '"lmcache.mp.server_urls": "tcp://127.0.0.1:5555"' in args[-1]
    assert renderer.calls == [{"vllm.max_num_seqs": 64}]  # vLLM never sees LMCache's knobs
    # 16Gi for vLLM, the 4 GiB tier and 2 GiB for the server.
    assert container["resources"]["requests"]["memory"] == "22Gi"
    assert container["resources"]["limits"]["memory"] == "22Gi"
    assert {"name": "DO_NOT_TRACK", "value": "1"} in container["env"]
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
    assert deployed.poll(TARGET_ID, NAME, NAMESPACE, OFFLOADED, args).state == "ready"
    assert deployed.store is not None
    assert deployed.store.read(lmcache_key_secret_name(NAME)) == {"token": "s3cret"}
    target = deployed.checker.requests[-1]["target"]  # type: ignore[attr-defined]
    assert target["kv_offload"] == {
        "type": "lmcache",
        "endpoint": "http://qwen.servtuner-tune-qwen.svc:8080",
        "auth": {"secretRef": {"name": "servtuner-managed-qwen-lmcache", "key": "token"}},
        "tls": {"enabled": False},
    }
    assert "kv_offload" not in run_target(NAME, NAMESPACE, ManagedTargetSpec.model_validate(BASE))
    deployed.teardown(NAME, NAMESPACE, OFFLOADED)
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


def test_the_entrypoint_never_starts_vllm_when_lmcache_fails_to_boot(tmp_path: Path) -> None:
    status, log = run_entrypoint(tmp_path, lmcache="exit 7", health="exit 1", vllm="exit 0")
    assert status == 7
    assert "vllm serve" not in log
    assert "the LMCache server exited (status 7) before its frontend answered" in log
