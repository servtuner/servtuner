"""Host targets: a vLLM outside Kubernetes run by ``servtuner launcher``.

The launcher is faked with an httpx2 MockTransport that answers as bench's launcher does
(bench/internal/launcher), so the deployer's requests and its readings of the answers are tested.
"""

import copy
import dataclasses
import json
from collections.abc import Iterator
from pathlib import Path
from typing import Any

import httpx2
import pytest
from fastapi.testclient import TestClient
from sqlalchemy import Engine

from servtuner_api.app import create_app
from servtuner_api.deployer.base import DeployInputError, bench_redact_args
from servtuner_api.deployer.launcher import (
    CONNECT_TIMEOUT_SECONDS,
    LauncherDeployer,
    LauncherError,
)
from servtuner_api.managed_targets.runs import run_target
from servtuner_api.managed_targets.service import ManagedTargetService
from servtuner_api.managed_targets.spec import HostTargetSpec
from servtuner_api.models.generated.runspec_schema import Target
from servtuner_api.secret_store import FileSecretStore
from tests.conftest import build_service
from tests.support.deployments import deployment
from tests.support.fake_runner import FakeRunner
from tests.support.managed import FakeChecker, check_view, fake_lmcache_args

TOKEN = "launcher-token-0123456789"
LAUNCHER_PORT = 9123  # HOST's launcher_url port; the fake answers any other port as LMCache
LMCACHE_KEY = "lmcache-key-7f3a"
HOST: dict[str, Any] = {
    "name": "rtx3070",
    "namespace": "servtuner-external",
    "spec": {
        "placement": "host",
        "launcher_url": "http://vllm-host.example:9123",
        "launcher_token": {"name": "launcher-token", "key": "token"},
        "endpoint": "http://vllm-host.example:8080/v1",
        "model": "Qwen/Qwen2.5-0.5B-Instruct",
        "served_model_name": "tiny",
        "base_flags": ["--max-model-len=4096"],
        "auth": {"name": "vllm-key", "key": "token"},
        "metrics": {"job": "servtuner-external", "pod": "vllm-lan", "node": "vllm-lan-gpu"},
    },
}
SPEC = HostTargetSpec.model_validate(HOST["spec"])
# GET /machine as servtuner launcher answers it (schema/examples/host-machine/valid/rtx3070.json).
MACHINE: dict[str, Any] = json.loads(
    (Path(__file__).parents[2] / "schema/examples/host-machine/valid/rtx3070.json").read_text()
)


class FakeLauncher:
    """Answers as servtuner launcher does, and records what it was asked."""

    def __init__(self) -> None:
        self.status: dict[str, Any] = {"state": "none"}
        self.log = ""
        self.version: str | None = "0.34.0"
        self.requests: list[tuple[str, str, Any]] = []
        self.log_tails: list[str | None] = []
        self.refuse: str | None = None
        self.machine: dict[str, Any] | None = MACHINE
        # A launcher from before servtuner 0.2: the token works, but it has no /server routes.
        self.legacy = False
        # LMCache's frontend on the host (any port but the launcher's): its key, and whether the
        # host's network lets servtuner reach it.
        self.lmcache_key = LMCACHE_KEY
        self.lmcache_reachable = True
        # A port the host's firewall filters: the connection neither opens nor is refused, so it
        # ends when the client's connect timeout does (recorded here).
        self.lmcache_filtered = False
        self.lmcache_connect_timeouts: list[float] = []

    def handle(self, request: httpx2.Request) -> httpx2.Response:
        if request.url.port != LAUNCHER_PORT:
            return self.handle_lmcache(request)
        if request.headers.get("Authorization") != f"Bearer {TOKEN}":
            return httpx2.Response(401, json={"error": "bad token"})
        body = json.loads(request.content) if request.content else None
        self.requests.append((request.method, request.url.path, body))
        self.log_tails.append(request.url.params.get("tail"))
        if self.legacy and request.url.path.startswith("/server"):
            return httpx2.Response(404, text="404 page not found")
        if request.method == "PUT":
            if self.refuse:
                return httpx2.Response(400, json={"error": self.refuse})
            assert body is not None
            self.status = {"state": "running", "pid": 42, "args": body["args"]}
            if body.get("kv_offload"):
                self.status["kv_offload"] = {"state": "running", "args": body["kv_offload"]["args"]}
            return httpx2.Response(200, json=self.status)
        if request.method == "DELETE":
            self.status = {**self.status, "state": "stopped"}
            return httpx2.Response(200, json=self.status)
        if request.url.path == "/machine":
            if self.machine is None:  # a launcher older than the endpoint
                return httpx2.Response(404, text="404 page not found")
            return httpx2.Response(200, json=self.machine)
        if request.url.path == "/server/log":
            return httpx2.Response(200, text=self.log)
        if request.url.path == "/server/version":
            if self.version is None:  # a launcher older than the endpoint
                return httpx2.Response(404, text="404 page not found")
            return httpx2.Response(200, json={"version": self.version})
        return httpx2.Response(200, json=self.status)

    def handle_lmcache(self, request: httpx2.Request) -> httpx2.Response:
        if not self.lmcache_reachable:
            raise httpx2.ConnectError("connection refused", request=request)
        if self.lmcache_filtered:
            self.lmcache_connect_timeouts.append(request.extensions["timeout"]["connect"])
            raise httpx2.ConnectTimeout("timed out", request=request)
        self.requests.append(
            (request.method, f"lmcache:{request.url.port}{request.url.path}", None)
        )
        if request.headers.get("Authorization") != f"Bearer {self.lmcache_key}":
            return httpx2.Response(401, json={"detail": "Unauthorized"})
        return httpx2.Response(200, json={"version": "0.5.8"})


def redacted(args: list[str]) -> list[str]:
    """In place of ``servtuner redact-args``, whose own rules bench tests."""
    return [argument.replace("sk-sentinel", "[REDACTED]") for argument in args]


def deployer(
    tmp_path: Path, launcher: FakeLauncher, view: Any = None, render_lmcache: Any = None
) -> LauncherDeployer:
    store = FileSecretStore(tmp_path / "store")
    store.put("launcher-token", {"token": TOKEN}, "target")
    store.put("lmcache-key", {"token": LMCACHE_KEY}, "target")
    return LauncherDeployer(
        render_knobs=lambda knobs, server: (
            [f"--max-num-seqs={knobs['vllm.max_num_seqs']}"] if knobs else []
        ),
        redact_args=redacted,
        checker=FakeChecker(view or check_view("ok")),
        store=store,
        prometheus={
            "url": "http://kps-prometheus.monitoring.svc:9090",
            "tls": {"enabled": False},
        },
        transport=httpx2.MockTransport(launcher.handle),
        render_lmcache=render_lmcache,
    )


def test_the_run_target_selects_the_hosts_series_and_names_its_key() -> None:
    assert run_target("rtx3070", "servtuner-external", SPEC) == {
        "type": "vllm",
        "endpoint": "http://vllm-host.example:8080/v1",
        "model": "tiny",
        "metrics": {
            "job": "servtuner-external",
            "namespace": "servtuner-external",
            "pod": "vllm-lan",
            "node": "vllm-lan-gpu",
        },
        "tls": {"enabled": False},
        "auth": {"secretRef": {"name": "vllm-key", "key": "token"}},
    }


def test_deploy_starts_vllm_with_the_rendered_args(tmp_path: Path) -> None:
    launcher = FakeLauncher()
    args = deployer(tmp_path, launcher).deploy(
        "rtx3070", "servtuner-external", SPEC, {"vllm.max_num_seqs": 64}
    )
    assert args == [
        "Qwen/Qwen2.5-0.5B-Instruct",
        "--host=0.0.0.0",
        "--port=8000",
        "--enable-prompt-tokens-details",
        "--served-model-name=tiny",
        "--max-model-len=4096",
        "--max-num-seqs=64",
    ]
    assert launcher.requests == [("PUT", "/server", {"server": "vllm", "args": args, "env": {}})]


SGLANG_SPEC = SPEC.model_copy(update={"server": "sglang", "base_flags": ["--schedule-policy=lpm"]})


def test_an_sglang_host_target_starts_sglang(tmp_path: Path) -> None:
    launcher = FakeLauncher()
    args = deployer(tmp_path, launcher).deploy("rtx3070", "servtuner-external", SGLANG_SPEC, {})
    assert args == [
        "--model-path=Qwen/Qwen2.5-0.5B-Instruct",
        "--host=0.0.0.0",
        "--port=8000",
        "--enable-metrics",
        "--served-model-name=tiny",
        "--schedule-policy=lpm",
    ]
    assert launcher.requests == [("PUT", "/server", {"server": "sglang", "args": args, "env": {}})]
    assert run_target("rtx3070", "servtuner-external", SGLANG_SPEC)["type"] == "sglang"


def test_an_sglang_host_boot_failure_reads_with_sglangs_rules(tmp_path: Path) -> None:
    launcher = FakeLauncher()
    launcher.status = {"state": "exited", "exit_code": 137}
    # SGLang 0.5.23's words, recorded live (bench/internal/target/testdata/sglang/).
    launcher.log = (
        "ValueError: Loaded weights leave no GPU memory for the KV cache under"
        " --mem-fraction-static=0.05.\n"
    )
    readiness = deployer(tmp_path, launcher).poll(
        "t", "rtx3070", "servtuner-external", SGLANG_SPEC, deployment([])
    )
    assert readiness.state == "infeasible"
    assert readiness.reason.startswith("kv-pool-empty")


def test_an_sglang_host_target_refuses_the_flags_servtuner_sets() -> None:
    with pytest.raises(ValueError, match="--model-path"):
        HostTargetSpec.model_validate(
            {**SPEC.model_dump(), "server": "sglang", "base_flags": ["--model-path=other"]}
        )


def test_an_offline_install_never_lets_flashinfer_download_on_a_host(tmp_path: Path) -> None:
    launcher = FakeLauncher()
    offline = dataclasses.replace(deployer(tmp_path, launcher), offline=True)
    args = offline.deploy("rtx3070", "servtuner-external", SPEC, {})
    assert launcher.requests == [
        ("PUT", "/server", {"server": "vllm", "args": args, "env": {"FLASHINFER_NO_DOWNLOAD": "1"}})
    ]


def test_poll_reads_the_launcher(tmp_path: Path) -> None:
    launcher = FakeLauncher()
    deployed = deployer(tmp_path, launcher)
    assert (
        deployed.poll("t", "rtx3070", "servtuner-external", SPEC, deployment([])).state == "failed"
    )  # nothing started
    args = deployed.deploy("rtx3070", "servtuner-external", SPEC, {"vllm.max_num_seqs": 64})
    ready = deployed.poll("t", "rtx3070", "servtuner-external", SPEC, deployment(args))
    assert ready.state == "ready"
    assert deployed.checker.requests[-1]["target"]["metrics"]["pod"] == "vllm-lan"  # type: ignore[attr-defined]
    assert (
        "other args"
        in deployed.poll("t", "rtx3070", "servtuner-external", SPEC, deployment(args[:-1])).reason
    )
    launcher.status = {"state": "exited", "exit_code": 1, "args": args}
    launcher.log = (
        "loading\nValueError: Free memory on device cuda:0 (5.1/8.0 GiB) on startup is less "
        "than desired GPU memory utilization (0.9, 7.2 GiB)."
    )
    infeasible = deployed.poll("t", "rtx3070", "servtuner-external", SPEC, deployment(args))
    assert (infeasible.state, infeasible.failure.rule) == ("infeasible", "not-enough-free-memory")  # type: ignore[union-attr]
    assert ("GET", "/server/log", None) in launcher.requests


def test_metrics_not_yet_visible_keep_it_pending(tmp_path: Path) -> None:
    launcher = FakeLauncher()
    deployed = deployer(tmp_path, launcher, check_view("failed", failed="metrics"))
    args = deployed.deploy("rtx3070", "servtuner-external", SPEC, {})
    assert (
        deployed.poll("t", "rtx3070", "servtuner-external", SPEC, deployment(args)).state
        == "pending"
    )


def test_scale_to_zero_stops_vllm(tmp_path: Path) -> None:
    launcher = FakeLauncher()
    deployed = deployer(tmp_path, launcher)
    deployed.deploy("rtx3070", "servtuner-external", SPEC, {})
    deployed.scale_to_zero("rtx3070", "servtuner-external", SPEC)
    assert launcher.requests[-1][:2] == ("DELETE", "/server")


def test_refusals_and_failures(tmp_path: Path) -> None:
    launcher = FakeLauncher()
    launcher.refuse = "HF_TOKEN is a secret: the launcher reads it on the host"
    with pytest.raises(DeployInputError, match="refused"):
        deployer(tmp_path, launcher).deploy("rtx3070", "servtuner-external", SPEC, {})
    no_token = deployer(tmp_path, launcher)
    no_token.store = FileSecretStore(tmp_path / "empty")
    with pytest.raises(DeployInputError, match="launcher_token"):
        no_token.deploy("rtx3070", "servtuner-external", SPEC, {})

    def unreachable(request: httpx2.Request) -> httpx2.Response:
        raise httpx2.ConnectError("connection refused", request=request)

    down = deployer(tmp_path, launcher)
    down.transport = httpx2.MockTransport(unreachable)
    with pytest.raises(LauncherError, match="unreachable"):
        down.poll("t", "rtx3070", "servtuner-external", SPEC, deployment([]))

    # A filtered launcher port never refuses: the short connect timeout ends the wait and names
    # the launcher, before the gateway in front of the api answers 504.
    connect_timeouts: list[float] = []

    def filtered(request: httpx2.Request) -> httpx2.Response:
        connect_timeouts.append(request.extensions["timeout"]["connect"])
        raise httpx2.ConnectTimeout("timed out", request=request)

    down.transport = httpx2.MockTransport(filtered)
    with pytest.raises(LauncherError, match="the launcher at .* is unreachable"):
        down.poll("t", "rtx3070", "servtuner-external", SPEC, deployment([]))
    assert connect_timeouts == [CONNECT_TIMEOUT_SECONDS]


# --- through the api


@pytest.fixture
def client(
    engine: Engine, data_dir: Path, tmp_path: Path
) -> Iterator[tuple[TestClient, FakeLauncher]]:
    launcher = FakeLauncher()

    def service_with_hosts():  # type: ignore[no-untyped-def]
        service = build_service(engine, FakeRunner(), data_dir)
        host_deployer = deployer(tmp_path, launcher, render_lmcache=fake_lmcache_args)
        service.managed_targets = ManagedTargetService(
            service._repository,  # noqa: SLF001 - the test assembles the service by hand
            None,  # no managed namespace: host targets need none
            host_deployer=host_deployer,
            secret_store=host_deployer.store,
        )
        return service

    with TestClient(create_app(service_with_hosts)) as test_client:
        yield test_client, launcher


def test_a_host_target_through_the_api(client: tuple[TestClient, FakeLauncher]) -> None:
    api, launcher = client
    created = api.post("/managed-targets", json=HOST)
    assert created.status_code == 201, created.text
    target = created.json()
    assert target["run_target"]["metrics"]["job"] == "servtuner-external"
    deployed = api.post(
        f"/managed-targets/{target['id']}/deploy", json={"knobs": {"vllm.max_num_seqs": 32}}
    )
    assert deployed.status_code == 202, deployed.text
    assert api.get(f"/managed-targets/{target['id']}/readiness").json()["state"] == "ready"
    assert api.post(f"/managed-targets/{target['id']}/scale-down").status_code == 204
    assert api.delete(f"/managed-targets/{target['id']}").status_code == 204
    assert [request[0] for request in launcher.requests] == ["PUT", "GET", "DELETE", "DELETE"]


def test_a_host_targets_log_comes_from_its_launcher(
    client: tuple[TestClient, FakeLauncher],
) -> None:
    api, launcher = client
    target = api.post("/managed-targets", json=HOST).json()
    launcher.log = "INFO starting\nINFO Uvicorn running\n"
    response = api.get(f"/managed-targets/{target['id']}/logs", params={"tail_lines": 50})
    assert response.status_code == 200, response.text
    assert response.json() == {
        "source": f"launcher {HOST['spec']['launcher_url']}",
        "lines": ["INFO starting", "INFO Uvicorn running"],
    }
    assert launcher.log_tails[-1] == "50"
    too_many = api.get(f"/managed-targets/{target['id']}/logs", params={"tail_lines": 1001})
    assert too_many.status_code == 422


def test_pasted_credentials_are_kept_write_only(
    client: tuple[TestClient, FakeLauncher], tmp_path: Path
) -> None:
    """The form pastes the launcher token and vLLM's key; servtuner keeps them in its own
    Secrets."""
    api, launcher = client
    without = copy.deepcopy(HOST)
    del without["spec"]["launcher_token"], without["spec"]["auth"]
    target = api.post("/managed-targets", json=without).json()
    route = f"/managed-targets/{target['id']}"
    assert target["credentials"] == {
        "launcher_token": {"is_set": False},
        "api_key": {"is_set": False},
    }
    refused = api.post(f"{route}/deploy", json={"knobs": {}})
    assert refused.status_code == 422 and "launcher token" in refused.text

    for slot, value in (("launcher_token", TOKEN), ("api_key", "vllm-key-value")):
        response = api.put(f"{route}/credentials/{slot}", json={"value": value})
        assert response.status_code == 204 and response.content == b""
    saved = api.get(route).json()
    assert value not in json.dumps(saved) and TOKEN not in json.dumps(saved)
    token_secret = f"servtuner-managed-{target['id'].lower()}-launcher-token"
    key_secret = f"servtuner-managed-{target['id'].lower()}-api-key"
    assert saved["credentials"]["launcher_token"] == {
        "is_set": True,
        "source": "managed",
        "secret_name": token_secret,
    }
    assert saved["run_target"]["auth"] == {"secretRef": {"name": key_secret, "key": "token"}}
    assert api.post(f"{route}/deploy", json={"knobs": {}}).status_code == 202
    assert launcher.requests[-1][0] == "PUT", "the pasted token opened the launcher"

    # A Secret the user names replaces servtuner's, which is deleted; theirs is never deleted.
    store = FileSecretStore(tmp_path / "store")
    store.put("vllm-key", {"token": "theirs"}, "user")
    external = api.put(f"{route}/credentials/api_key", json={"external": {"name": "vllm-key"}})
    assert external.status_code == 204
    assert api.get(route).json()["credentials"]["api_key"]["source"] == "external"
    assert store.read(key_secret) is None
    assert api.delete(f"{route}/credentials/api_key").status_code == 204
    assert "auth" not in api.get(route).json()["run_target"]
    assert store.read("vllm-key") == {"token": "theirs"}, "a Secret servtuner did not make stays"

    assert api.delete(route).status_code == 204
    assert store.read(token_secret) is None, "deleting the target deletes servtuner's Secrets"


def test_a_host_keeps_lmcaches_key_and_its_runs_read_the_frontend(
    client: tuple[TestClient, FakeLauncher], tmp_path: Path
) -> None:
    """lmcache_api_key is a copy of the key the launcher gives LMCache: with it the host's runs
    name LMCache's frontend on the host, with the key; without it they name none."""
    api, _ = client
    offloading = copy.deepcopy(HOST)
    offloading["spec"]["kv_offload"] = {"memory_tier_gb": 2, "http_port": 8090}
    target = api.post("/managed-targets", json=offloading).json()
    route = f"/managed-targets/{target['id']}"
    assert target["credentials"]["lmcache_api_key"] == {"is_set": False}
    assert "kv_offload" not in target["run_target"], "no key: the frontend is on loopback"

    pasted = api.put(f"{route}/credentials/lmcache_api_key", json={"value": "lmcache-key-7f3a"})
    assert pasted.status_code == 204
    saved = api.get(route).json()
    secret = f"servtuner-managed-{target['id'].lower()}-lmcache-api-key"
    assert "lmcache-key-7f3a" not in json.dumps(saved)
    assert saved["credentials"]["lmcache_api_key"] == {
        "is_set": True,
        "source": "managed",
        "secret_name": secret,
    }
    assert saved["run_target"]["kv_offload"] == {
        "type": "lmcache",
        "endpoint": "http://vllm-host.example:8090",
        "auth": {"secretRef": {"name": secret, "key": "token"}},
        "tls": {"enabled": False},
    }
    assert saved["spec"]["kv_offload"]["memory_tier_gb"] == 2, "the rest of kv_offload is kept"

    assert api.delete(f"{route}/credentials/lmcache_api_key").status_code == 204
    assert "kv_offload" not in api.get(route).json()["run_target"]
    assert FileSecretStore(tmp_path / "store").read(secret) is None

    # A deploy without the key keeps the frontend on loopback; a key given afterwards opens it only
    # at the next deploy, so until then the runs name no frontend.
    assert api.post(f"{route}/deploy", json={"knobs": {}}).status_code == 202
    api.put(f"{route}/credentials/lmcache_api_key", json={"value": "lmcache-key-7f3a"})
    assert "kv_offload" not in api.get(route).json()["run_target"]
    assert api.post(f"{route}/deploy", json={"knobs": {}}).status_code == 202
    redeployed = api.get(route).json()
    assert redeployed["deployment"]["lmcache_frontend_open"] is True
    assert redeployed["run_target"]["kv_offload"]["endpoint"] == "http://vllm-host.example:8090"

    # A PUT whose spec drops kv_offload deletes the Secret servtuner made for its key.
    assert FileSecretStore(tmp_path / "store").read(secret) is not None
    dropped = copy.deepcopy(offloading)
    del dropped["spec"]["kv_offload"]
    assert api.put(route, json=dropped).status_code == 200
    assert FileSecretStore(tmp_path / "store").read(secret) is None
    assert "lmcache_api_key" not in api.get(route).json()["credentials"]

    # Without kv_offload there is no LMCache key to keep.
    plain = api.post("/managed-targets", json=HOST | {"name": "plain"}).json()
    assert "lmcache_api_key" not in plain["credentials"]
    refused = api.put(
        f"/managed-targets/{plain['id']}/credentials/lmcache_api_key", json={"value": "x"}
    )
    assert refused.status_code == 422 and "give the target kv_offload first" in refused.text


def test_an_update_keeps_each_credential_it_leaves_out_and_null_removes_it(
    client: tuple[TestClient, FakeLauncher], tmp_path: Path
) -> None:
    """A PUT that leaves out a credential slot keeps its credential (a spec saved before the key
    was set, sent back with a small change); an explicit null removes it; a reference replaces it.
    """
    api, _ = client
    store = FileSecretStore(tmp_path / "store")
    body = copy.deepcopy(HOST)
    del body["spec"]["launcher_token"], body["spec"]["auth"]
    body["spec"]["kv_offload"] = {"memory_tier_gb": 2}
    target = api.post("/managed-targets", json=body).json()
    route = f"/managed-targets/{target['id']}"
    for slot in ("launcher_token", "lmcache_api_key"):
        api.put(f"{route}/credentials/{slot}", json={"value": f"{slot}-value"})
    api.put(f"{route}/credentials/api_key", json={"external": {"name": "vllm-key"}})
    secret = {
        slot: f"servtuner-managed-{target['id'].lower()}-{slot.replace('_', '-')}"
        for slot in ("launcher_token", "lmcache_api_key")
    }
    every_slot_set = {
        "launcher_token": {
            "is_set": True,
            "source": "managed",
            "secret_name": secret["launcher_token"],
        },
        "api_key": {"is_set": True, "source": "external", "secret_name": "vllm-key"},
        "lmcache_api_key": {
            "is_set": True,
            "source": "managed",
            "secret_name": secret["lmcache_api_key"],
        },
    }

    # Left out: every credential is kept, Secrets and all.
    edited = copy.deepcopy(body)
    edited["spec"]["base_flags"] = ["--max-model-len=8192"]
    kept = api.put(route, json=edited)
    assert kept.status_code == 200, kept.text
    assert kept.json()["credentials"] == every_slot_set
    assert kept.json()["spec"]["base_flags"] == ["--max-model-len=8192"]
    assert all(store.read(name) is not None for name in secret.values())

    # A reference replaces one; servtuner's Secret for it goes.
    edited["spec"]["launcher_token"] = {"name": "launcher-token", "key": "token"}
    replaced = api.put(route, json=edited).json()["credentials"]
    assert replaced["launcher_token"] == {
        "is_set": True,
        "source": "external",
        "secret_name": "launcher-token",
    }
    assert store.read(secret["launcher_token"]) is None

    # null removes each kind of slot: a top-level one and kv_offload's.
    edited["spec"]["auth"] = None
    edited["spec"]["kv_offload"]["api_key"] = None
    removed = api.put(route, json=edited)
    assert removed.status_code == 200, removed.text
    credentials = removed.json()["credentials"]
    assert credentials["api_key"] == {"is_set": False}
    assert credentials["lmcache_api_key"] == {"is_set": False}
    assert credentials["launcher_token"]["is_set"] is True, "still in the body, so kept"
    assert store.read(secret["lmcache_api_key"]) is None
    assert api.get(route).json()["credentials"] == credentials

    edited["spec"]["launcher_token"] = None
    no_token = api.put(route, json=edited)
    assert no_token.status_code == 200, no_token.text
    assert no_token.json()["credentials"]["launcher_token"] == {"is_set": False}


def test_a_hosts_run_target_names_lmcache_only_when_it_runs_with_its_key() -> None:
    key = {"name": "lm", "key": "token"}
    keyed = HostTargetSpec.model_validate(
        {**SPEC.model_dump(), "kv_offload": {"memory_tier_gb": 2, "api_key": key}}
    )
    assert run_target("rtx3070", "servtuner-external", keyed)["kv_offload"]["endpoint"] == (
        "http://vllm-host.example:8080"
    )
    # A deploy with the kv_offload knob off runs plain vLLM: no frontend to read.
    plain_args = ["Qwen/Qwen2.5-0.5B-Instruct", "--port=8000"]
    assert "kv_offload" not in run_target("rtx3070", "servtuner-external", keyed, None, plain_args)
    ipv6 = keyed.model_copy(update={"endpoint": "http://[2001:db8::5]:8000/v1"})
    assert run_target("rtx3070", "servtuner-external", ipv6)["kv_offload"]["endpoint"] == (
        "http://[2001:db8::5]:8080"
    )


def test_check_launcher_explains_what_is_wrong(
    client: tuple[TestClient, FakeLauncher], tmp_path: Path
) -> None:
    api, launcher = client
    target = api.post("/managed-targets", json=HOST).json()
    check = f"/managed-targets/{target['id']}/check-launcher"
    launcher.status = {"state": "running", "args": ["Qwen/Qwen2.5-0.5B-Instruct"]}
    assert api.post(check).json() == {
        "status": "ok",
        "message": "token accepted; vLLM is running",
        "vllm_state": "running",
        "vllm_args": ["Qwen/Qwen2.5-0.5B-Instruct"],
    }
    FileSecretStore(tmp_path / "store").put("launcher-token", {"token": "wrong"}, "target")
    assert api.post(check).json()["status"] == "refused"
    without = copy.deepcopy(HOST) | {"name": "no-token", "namespace": "servtuner-external-2"}
    del without["spec"]["launcher_token"]
    tokenless = api.post("/managed-targets", json=without).json()
    no_token = api.post(f"/managed-targets/{tokenless['id']}/check-launcher").json()
    assert no_token["status"] == "no_token" and "launcher token" in no_token["message"]


def test_an_outdated_launcher_says_how_to_upgrade(tmp_path: Path) -> None:
    launcher = FakeLauncher()
    launcher.legacy = True
    check = deployer(tmp_path, launcher).check(SPEC)
    assert check.status == "outdated"
    assert "tls_mode" in check.message and "upgrade-the-launcher" in check.message
    with pytest.raises(LauncherError, match="older than this api"):
        deployer(tmp_path, launcher).poll(
            "t", "rtx3070", "servtuner-external", SPEC, deployment([])
        )


def test_the_launcher_reports_the_installed_vllm_version(tmp_path: Path) -> None:
    launcher = FakeLauncher()
    assert deployer(tmp_path, launcher).installed_vllm_version(SPEC) == "0.34.0"
    launcher.version = None
    assert deployer(tmp_path, launcher).installed_vllm_version(SPEC) is None


def test_an_unreachable_launcher_is_named(tmp_path: Path) -> None:
    def refuse(request: httpx2.Request) -> httpx2.Response:
        raise httpx2.ConnectError("connection refused", request=request)

    unreachable = deployer(tmp_path, FakeLauncher())
    unreachable.transport = httpx2.MockTransport(refuse)
    result = unreachable.check(SPEC)
    assert result.status == "unreachable" and "http://vllm-host.example:9123" in result.message


def test_a_host_credential_may_name_any_kubernetes_secret(
    client: tuple[TestClient, FakeLauncher],
) -> None:
    api, _ = client
    route = f"/managed-targets/{api.post('/managed-targets', json=HOST).json()['id']}"
    dotted = {"external": {"name": "my.secret"}}
    assert api.put(f"{route}/credentials/api_key", json=dotted).status_code == 204
    auth = api.get(route).json()["run_target"]["auth"]
    assert auth == {"secretRef": {"name": "my.secret", "key": "token"}}


def test_a_deployed_host_server_keeps_its_launcher(
    client: tuple[TestClient, FakeLauncher],
) -> None:
    """Another launcher could never stop the server this one started."""
    api, _ = client
    route = f"/managed-targets/{api.post('/managed-targets', json=HOST).json()['id']}"
    moved = {**HOST, "spec": {**HOST["spec"], "launcher_url": "http://other-host.example:9123"}}
    assert api.put(route, json=moved).status_code == 200
    assert api.post(f"{route}/deploy", json={"knobs": {}}).status_code == 202
    refused = api.put(route, json=HOST)
    assert refused.status_code == 409 and "so its launcher_url" in refused.json()["detail"]


def test_a_deployed_host_server_can_be_renamed(client: tuple[TestClient, FakeLauncher]) -> None:
    """Its launcher finds the server; the name and the series' namespace label only describe it."""
    api, launcher = client
    route = f"/managed-targets/{api.post('/managed-targets', json=HOST).json()['id']}"
    assert api.post(f"{route}/deploy", json={"knobs": {}}).status_code == 202
    same_launcher = {**HOST["spec"], "launcher_url": f"{HOST['spec']['launcher_url']}/"}
    renamed = api.put(
        route,
        json={"name": "rtx3070-new", "namespace": "other-label", "spec": same_launcher},
    )
    assert renamed.status_code == 200, renamed.text
    assert renamed.json()["run_target"]["metrics"]["namespace"] == "other-label"
    assert api.get(f"{route}/readiness").json()["state"] == "ready"
    assert api.delete(route).status_code == 204
    assert launcher.requests[-1][:2] == ("DELETE", "/server")


def test_a_launchers_broken_answer_is_not_blamed_on_kubernetes(
    engine: Engine, data_dir: Path, tmp_path: Path
) -> None:
    def garbled(request: httpx2.Request) -> httpx2.Response:
        raise httpx2.DecodingError("incorrect header check", request=request)

    def service_with_hosts():  # type: ignore[no-untyped-def]
        service = build_service(engine, FakeRunner(), data_dir)
        host_deployer = deployer(tmp_path, FakeLauncher())
        host_deployer.transport = httpx2.MockTransport(garbled)
        service.managed_targets = ManagedTargetService(
            service._repository,  # noqa: SLF001 - the test assembles the service by hand
            None,
            host_deployer=host_deployer,
        )
        return service

    with TestClient(create_app(service_with_hosts)) as api:
        target = api.post("/managed-targets", json=HOST).json()
        response = api.post(f"/managed-targets/{target['id']}/deploy", json={"knobs": {}})
    assert response.status_code == 503
    assert response.json()["detail"].startswith("the launcher at http://vllm-host.example:9123")


def test_unknown_targets_and_slots_are_refused(client: tuple[TestClient, FakeLauncher]) -> None:
    api, _ = client
    bad = api.put(
        "/managed-targets/01JNOTATARGET0000000000000/credentials/api_key", json={"value": "x"}
    )
    assert bad.status_code == 404
    target = api.post("/managed-targets", json=HOST).json()
    unknown = api.put(f"/managed-targets/{target['id']}/credentials/admin", json={"value": "x"})
    assert unknown.status_code == 422 and "launcher_token, api_key" in unknown.text


@pytest.mark.parametrize(
    ("change", "reason"),
    [
        ({"endpoint": "https://vllm-host.example:8443/v1"}, "endpoint"),
        ({"base_flags": ["--port=9000"]}, "servtuner sets --port"),
        ({"env": {"HF_TOKEN": "x"}}, "HF_TOKEN"),
        ({"launcher_url": "ftp://x"}, "launcher_url"),
    ],
)
def test_host_targets_refuse_what_they_cannot_run(
    client: tuple[TestClient, FakeLauncher], change: dict[str, Any], reason: str
) -> None:
    body = copy.deepcopy(HOST)
    body["spec"].update(change)
    response = client[0].post("/managed-targets", json=body)
    assert response.status_code == 422
    assert reason in response.text


def test_a_host_record_is_priced_read_from_its_launcher_and_kept_while_used(
    client: tuple[TestClient, FakeLauncher],
) -> None:
    api, launcher = client
    owned = {
        "kind": "owned",
        "purchase_usd": 500,
        "amortization_hours": 8760,
        "watts": 220,
        "usd_per_kwh": 0.087,
    }
    created = api.post("/hosts", json={"name": "gpu-box", "price": owned})
    assert created.status_code == 201, created.text
    host = created.json()
    # The owned RTX 3070 of bench's pricing test (pricing_test.go), by the same formula.
    assert host["usd_per_hour"] == pytest.approx(500 / 8760 + 220 / 1000 * 0.087)
    assert host["price_basis"].startswith("500 USD ÷ 8760 h + 220 W ÷ 1000 × 0.087 USD/kWh")
    assert host["hardware"] == {"gpus": [], "source": "manual"}
    assert api.post("/hosts", json={"name": "gpu-box"}).status_code == 409

    route = f"/hosts/{host['id']}"
    nobody = api.post(f"{route}/read-machine")
    assert nobody.status_code == 422, "no target on it, so no launcher to read it"

    target = api.post(
        "/managed-targets", json={**HOST, "spec": {**HOST["spec"], "host_id": host["id"]}}
    ).json()
    assert api.get(route).json()["target_ids"] == [target["id"]]
    read = api.post(f"{route}/read-machine")
    assert read.status_code == 200, read.text
    hardware = read.json()["hardware"]
    assert hardware["source"] == "launcher"
    assert hardware["gpus"][0]["model"] == "NVIDIA GeForce RTX 3070"
    assert hardware["cpu_cores"] == MACHINE["cpu_cores"]
    assert ("GET", "/machine", None) in launcher.requests

    # Its runs carry the host's hardware and its price shared over its GPUs.
    resource = api.get(f"/managed-targets/{target['id']}").json()
    assert resource["run_target"]["hardware"] == {
        "host": "gpu-box",
        "accelerator": "NVIDIA GeForce RTX 3070",
        "gpu_count": 1,
        "gpu_memory_bytes": MACHINE["gpus"][0]["memory_bytes"],
        "driver_version": MACHINE["gpus"][0]["driver_version"],
        "cpu_model": MACHINE["cpu_model"],
        "cpu_cores": MACHINE["cpu_cores"],
    }
    # A priced host with known hardware can rank by GPU and cost objectives.
    assert resource["session_objectives"] == [
        "slo_max_rps",
        "p95_ttft_at_target_rps",
        "slo_rps_per_gpu",
        "slo_rps_per_replica",
        "tokens_per_s_per_gpu",
        "infra_cost_per_1k_requests",
        "infra_cost_per_1m_output_tokens",
    ]
    assert resource["run_analysis"] == {
        "infra_pricing": {
            "source": "static",
            "static": {
                "gpus": {"NVIDIA GeForce RTX 3070": {k: v for k, v in owned.items() if k != "kind"}}
            },
        }
    }

    launcher.machine = None
    old = api.post(f"{route}/read-machine")
    assert old.status_code == 422
    assert "too old" in old.text

    in_use = api.delete(route)
    assert in_use.status_code == 409
    assert HOST["name"] in in_use.json()["detail"]
    assert api.delete(f"/managed-targets/{target['id']}").status_code == 204
    assert api.delete(route).status_code == 204
    assert api.get(route).status_code == 404


def test_a_new_host_is_read_through_a_launcher_no_target_names_yet(
    client: tuple[TestClient, FakeLauncher],
) -> None:
    api, launcher = client
    body = {
        "name": "gpu-box",
        "launcher_url": HOST["spec"]["launcher_url"],
        "launcher_token": TOKEN,
    }
    created = api.post("/hosts/read-machine", json=body)
    assert created.status_code == 201, created.text
    host = created.json()
    assert host["name"] == "gpu-box"
    assert host["hardware"]["source"] == "launcher"
    assert host["hardware"]["gpus"][0]["model"] == "NVIDIA GeForce RTX 3070"
    assert host["target_ids"] == []
    assert ("GET", "/machine", None) in launcher.requests
    # The token was used for the call only: nothing the api serves carries it.
    assert TOKEN not in api.get(f"/hosts/{host['id']}").text
    assert TOKEN not in api.get("/hosts").text

    # A taken name is refused before the launcher is asked.
    asked = len(launcher.requests)
    taken = api.post("/hosts/read-machine", json=body)
    assert taken.status_code == 409
    assert len(launcher.requests) == asked

    wrong = api.post(
        "/hosts/read-machine", json={**body, "name": "other", "launcher_token": "nope"}
    )
    assert wrong.status_code == 422
    assert "refused the token" in wrong.text
    assert (
        api.post(
            "/hosts/read-machine", json={**body, "name": "x", "launcher_token": ""}
        ).status_code
        == 422
    )
    assert (
        api.post(
            "/hosts/read-machine", json={**body, "name": "x", "launcher_url": "vllm-host:9123"}
        ).status_code
        == 422
    )

    launcher.machine = None
    old = api.post("/hosts/read-machine", json={**body, "name": "old-box"})
    assert old.status_code == 422
    assert "too old" in old.text
    assert [h["name"] for h in api.get("/hosts").json()] == ["gpu-box"]


def test_a_host_target_names_a_host_that_exists(client: tuple[TestClient, FakeLauncher]) -> None:
    api, _ = client
    # The install's price book prices Kubernetes nodes, never a host.
    book = {"source": "static", "gpus": {"NVIDIA GeForce RTX 3070": {"usd_per_hour": 0.1}}}
    assert api.put("/price-book", json=book).status_code == 200
    bare = api.post("/managed-targets", json=HOST).json()
    assert bare["session_objectives"] == ["slo_max_rps", "p95_ttft_at_target_rps"]
    assert bare.get("run_analysis") is None
    assert api.delete(f"/managed-targets/{bare['id']}").status_code == 204
    missing = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
    rejected = api.post(
        "/managed-targets", json={**HOST, "spec": {**HOST["spec"], "host_id": missing}}
    )
    assert rejected.status_code == 422
    assert f"no host {missing}" in rejected.text


def test_a_cpu_vllm_ranks_by_slo_max_rps_and_never_per_gpu() -> None:
    from servtuner_api.managed_targets.runs import session_objectives
    from servtuner_api.managed_targets.spec import ManagedTargetSpec

    base = {
        "placement": "kubernetes",
        "image": "vllm/vllm-openai:v0.34.0",
        "model": "Qwen/Qwen2.5-0.5B-Instruct",
        "cpu": "4",
        "memory": "8Gi",
        "model_cache": {"size": "10Gi"},
    }
    cpu = session_objectives(ManagedTargetSpec.model_validate({**base, "gpus": 0}), None, False)
    assert cpu[0] == "slo_max_rps"
    assert "slo_rps_per_gpu" not in cpu and "tokens_per_s_per_gpu" not in cpu
    gpu = session_objectives(ManagedTargetSpec.model_validate({**base, "gpus": 1}), None, False)
    assert gpu[0] == "slo_rps_per_gpu"


def test_the_launcher_check_says_what_its_server_is_doing() -> None:
    from servtuner_api.deployer.launcher import _server_state

    assert _server_state("vLLM", "running") == "vLLM is running"
    assert _server_state("vLLM", "stopped") == "vLLM is stopped"
    assert _server_state("SGLang", "none") == "no SGLang started yet"
    assert _server_state("vLLM", "exited") == "vLLM exited on its own"


def offloaded(**kv_offload: Any) -> HostTargetSpec:
    return HostTargetSpec.model_validate(
        {**SPEC.model_dump(), "kv_offload": {"memory_tier_gb": 2, **kv_offload}}
    )


def test_a_host_target_with_kv_offload_starts_lmcache_through_the_launcher(tmp_path: Path) -> None:
    launcher = FakeLauncher()
    host = deployer(tmp_path, launcher, render_lmcache=fake_lmcache_args)
    knobs = {"vllm.max_num_seqs": 64, "lmcache.chunk_size": 128, "lmcache.mp.lazy_offload": True}
    args = host.deploy("rtx3070", "servtuner-external", offloaded(), knobs)
    _, _, body = launcher.requests[-1]
    # LMCache on the host's loopback, the spec's tier and LRU, the knobs; no key: the launcher
    # keeps its own.
    assert body["kv_offload"] == {
        "args": [
            "--host=127.0.0.1",
            "--port=5555",
            "--http-host=127.0.0.1",
            "--http-port=8080",
            "--chunk-size=128",
            "--eviction-policy=LRU",
            "--l1-size-gb=2",
        ],
        "env": {},
    }
    # vLLM's knobs only, then its connector to LMCache's request port.
    assert "--max-num-seqs=64" in args and body["args"] == args
    connector = json.loads(args[-1].removeprefix("--kv-transfer-config="))
    assert connector["kv_connector_extra_config"] == {
        "lmcache.mp.lazy_offload": True,
        "lmcache.mp.server_urls": "tcp://127.0.0.1:5555",
    }
    assert not any(arg.startswith("--chunk-size") for arg in args)
    # Readiness waits on both processes.
    assert (
        host.poll("01T", "rtx3070", "servtuner-external", offloaded(), deployment(args)).state
        == "ready"
    )
    launcher.status["kv_offload"] = {"state": "exited", "exit_code": 1}
    failed = host.poll("01T", "rtx3070", "servtuner-external", offloaded(), deployment(args))
    assert failed.state == "failed"
    assert "LMCache is exited on the host (exit code 1)" in failed.reason


def test_a_hosts_lmcache_ports_can_move(tmp_path: Path) -> None:
    launcher = FakeLauncher()
    host = deployer(tmp_path, launcher, render_lmcache=fake_lmcache_args)
    args = host.deploy("rtx3070", "servtuner-external", offloaded(port=6555, http_port=8090), {})
    _, _, body = launcher.requests[-1]
    assert body["kv_offload"]["args"][:4] == [
        "--host=127.0.0.1",
        "--port=6555",
        "--http-host=127.0.0.1",
        "--http-port=8090",
    ]
    assert args[-1].startswith("--kv-transfer-config=") and "tcp://127.0.0.1:6555" in args[-1]


def test_a_hosts_disk_tier_is_the_launchers_to_place(tmp_path: Path) -> None:
    # The request carries the disk tier's size only: the launcher keeps it in a directory of its
    # own and adds the adapter itself, so no path on the host comes from servtuner.
    launcher = FakeLauncher()
    host = deployer(tmp_path, launcher, render_lmcache=fake_lmcache_args)
    host.deploy("rtx3070", "servtuner-external", offloaded(disk_tier_gb=20), {})
    _, _, body = launcher.requests[-1]
    assert body["kv_offload"]["disk_tier_gb"] == 20
    assert not any(arg.startswith("--l2-adapter") for arg in body["kv_offload"]["args"])
    host.deploy("rtx3070", "servtuner-external", offloaded(), {})
    _, _, body = launcher.requests[-1]
    assert "disk_tier_gb" not in body["kv_offload"]


def test_a_keyed_hosts_lmcache_frontend_opens_on_the_hosts_network(tmp_path: Path) -> None:
    # servtuner has the key the launcher gives LMCache: the frontend listens on every address, so
    # bench and Prometheus read it from off the host. The request port stays on loopback.
    launcher = FakeLauncher()
    host = deployer(tmp_path, launcher, render_lmcache=fake_lmcache_args)
    keyed = offloaded(api_key={"name": "servtuner-managed-01t-lmcache-api-key", "key": "token"})
    host.deploy("rtx3070", "servtuner-external", keyed, {})
    _, _, body = launcher.requests[-1]
    assert body["kv_offload"]["args"][:4] == [
        "--host=127.0.0.1",
        "--port=5555",
        "--http-host=0.0.0.0",
        "--http-port=8080",
    ]
    assert not any("api-key" in arg for arg in body["kv_offload"]["args"])  # the launcher's own


def test_a_keyed_hosts_readiness_reads_lmcaches_frontend_with_the_key(tmp_path: Path) -> None:
    # The deploy opened the frontend: readiness reads it with servtuner's copy of the key, so a
    # key the launcher's file does not match, or a port the network does not reach, fails the
    # deploy instead of leaving every run without LMCache.
    launcher = FakeLauncher()
    host = deployer(tmp_path, launcher, render_lmcache=fake_lmcache_args)
    keyed = offloaded(api_key={"name": "lmcache-key", "key": "token"}, http_port=8090)
    args = host.deploy("rtx3070", "servtuner-external", keyed, {})
    opened = deployment(args, frontend_open=True)
    assert host.poll("01T", "rtx3070", "servtuner-external", keyed, opened).state == "ready"
    assert ("GET", "lmcache:8090/version", None) in launcher.requests

    launcher.lmcache_key = "the-launchers-other-key"
    refused = host.poll("01T", "rtx3070", "servtuner-external", keyed, opened)
    assert refused.state == "failed"
    assert "http://vllm-host.example:8090 refused servtuner's key (401)" in refused.reason
    assert "--lmcache-api-key-file" in refused.reason

    launcher.lmcache_key, launcher.lmcache_reachable = LMCACHE_KEY, False
    unreachable = host.poll("01T", "rtx3070", "servtuner-external", keyed, opened)
    assert unreachable.state == "failed" and "is not reachable from servtuner" in unreachable.reason

    # Without the key the frontend stays on loopback, and readiness never asks it.
    launcher.requests.clear()
    keyless_args = host.deploy("rtx3070", "servtuner-external", offloaded(), {})
    assert host.poll(
        "01T", "rtx3070", "servtuner-external", offloaded(), deployment(keyless_args)
    ).state == ("ready")
    assert not any(path.startswith("lmcache:") for _, path, _ in launcher.requests)

    # A key given after a keyless deploy opens nothing until the next deploy: readiness does not
    # read a frontend still on the host's loopback.
    assert host.poll("01T", "rtx3070", "servtuner-external", keyed, deployment(args)).state == (
        "ready"
    )
    assert not any(path.startswith("lmcache:") for _, path, _ in launcher.requests)


def test_a_filtered_lmcache_frontend_port_is_not_reachable_before_the_gateway_gives_up(
    tmp_path: Path,
) -> None:
    # A firewall that drops packets to kv_offload.http_port (a WSL2 host without its port proxy)
    # never refuses the connection: readiness gives up after a short connect timeout and says why,
    # before the gateway in front of the api answers 504.
    launcher = FakeLauncher()
    host = deployer(tmp_path, launcher, render_lmcache=fake_lmcache_args)
    keyed = offloaded(api_key={"name": "lmcache-key", "key": "token"}, http_port=8090)
    opened = deployment(host.deploy("rtx3070", "servtuner-external", keyed, {}), frontend_open=True)
    launcher.lmcache_filtered = True
    filtered = host.poll("01T", "rtx3070", "servtuner-external", keyed, opened)
    assert filtered.state == "failed"
    assert "http://vllm-host.example:8090 is not reachable from servtuner" in filtered.reason
    assert launcher.lmcache_connect_timeouts == [CONNECT_TIMEOUT_SECONDS]


def test_lmcache_on_a_host_is_refused_without_its_parts(tmp_path: Path) -> None:
    launcher = FakeLauncher()
    with pytest.raises(DeployInputError, match="LMCache knobs need kv_offload"):
        deployer(tmp_path, launcher, render_lmcache=fake_lmcache_args).deploy(
            "rtx3070", "servtuner-external", SPEC, {"lmcache.chunk_size": 128}
        )
    with pytest.raises(DeployInputError, match="no bench binary"):
        deployer(tmp_path, launcher).deploy("rtx3070", "servtuner-external", offloaded(), {})
    assert launcher.requests == []  # nothing reached the launcher


def test_a_hosts_lmcache_ports_must_not_clash(tmp_path: Path) -> None:
    for clashing in (offloaded(http_port=8000), offloaded(port=8080)):  # vLLM's, the frontend's
        with pytest.raises(DeployInputError, match="must differ"):
            deployer(tmp_path, FakeLauncher(), render_lmcache=fake_lmcache_args).deploy(
                "rtx3070", "servtuner-external", clashing, {}
            )
    # A stored target that clashes still parses: reads, lists and deletes keep working.
    assert offloaded(port=8000).kv_offload is not None


def test_launcher_calls_that_stop_or_boot_wait_long_enough(tmp_path: Path) -> None:
    from servtuner_api.deployer.launcher import (
        LAUNCHER_KV_OFFLOAD_TIMEOUT_SECONDS,
        LAUNCHER_STOP_TIMEOUT_SECONDS,
    )

    timeouts: list[Any] = []
    launcher = FakeLauncher()

    def handle(request: httpx2.Request) -> httpx2.Response:
        timeouts.append(request.extensions["timeout"]["read"])
        return launcher.handle(request)

    host = deployer(tmp_path, launcher, render_lmcache=fake_lmcache_args)
    host.transport = httpx2.MockTransport(handle)
    host.deploy("rtx3070", "servtuner-external", offloaded(), {})
    host.deploy("rtx3070", "servtuner-external", SPEC, {})
    host.scale_to_zero("rtx3070", "servtuner-external", SPEC)
    assert timeouts == [
        LAUNCHER_KV_OFFLOAD_TIMEOUT_SECONDS,
        LAUNCHER_STOP_TIMEOUT_SECONDS,
        LAUNCHER_STOP_TIMEOUT_SECONDS,
    ]
    # Stopping vLLM and LMCache (30 s each at most), then LMCache's boot (3 min) and, when it
    # fails, stopping it again, all before the launcher answers.
    assert LAUNCHER_STOP_TIMEOUT_SECONDS > 30 + 30
    assert LAUNCHER_KV_OFFLOAD_TIMEOUT_SECONDS > 30 + 30 + 180 + 30


def test_saving_a_host_target_whose_lmcache_ports_clash_is_refused(
    client: tuple[TestClient, FakeLauncher],
) -> None:
    api, _ = client
    spec = {**HOST["spec"], "kv_offload": {"memory_tier_gb": 2, "http_port": 8000}}
    refused = api.post("/managed-targets", json={**HOST, "spec": spec})
    assert refused.status_code == 422
    assert "must differ" in refused.text
    moved = {**HOST["spec"], "kv_offload": {"memory_tier_gb": 2, "http_port": 8090}}
    assert api.post("/managed-targets", json={**HOST, "spec": moved}).status_code == 201


def test_a_host_target_with_kv_offload_none_runs_plain_vllm(tmp_path: Path) -> None:
    launcher = FakeLauncher()
    host = deployer(tmp_path, launcher, render_lmcache=fake_lmcache_args)
    args = host.deploy("rtx3070", "servtuner-external", offloaded(), {"kv_offload": "none"})
    _, _, body = launcher.requests[-1]
    assert "kv_offload" not in body
    assert not any(arg.startswith("--kv-transfer-config") for arg in args)
    # Readiness asks nothing of an LMCache that was not started.
    assert (
        host.poll("01T", "rtx3070", "servtuner-external", offloaded(), deployment(args)).state
        == "ready"
    )


def test_a_target_with_its_own_connector_and_no_kv_offload_is_not_waited_on(
    tmp_path: Path,
) -> None:
    # A user's own --kv-transfer-config in base flags, with no kv_offload in the spec: servtuner
    # started no LMCache, so readiness asks nothing of one.
    launcher = FakeLauncher()
    own = HostTargetSpec.model_validate(
        {**SPEC.model_dump(), "base_flags": ['--kv-transfer-config={"kv_connector":"X"}']}
    )
    host = deployer(tmp_path, launcher, render_lmcache=fake_lmcache_args)
    args = host.deploy("rtx3070", "servtuner-external", own, {})
    assert host.poll("01T", "rtx3070", "servtuner-external", own, deployment(args)).state == "ready"


def test_the_winners_command_line_has_vllms_flags_only(
    engine: Engine, data_dir: Path, tmp_path: Path
) -> None:
    service = build_service(engine, FakeRunner(), data_dir)
    host_deployer = deployer(tmp_path, FakeLauncher())
    managed = ManagedTargetService(
        service._repository,  # noqa: SLF001 - the test assembles the service by hand
        None,
        host_deployer=host_deployer,
        secret_store=host_deployer.store,
    )
    spec = {**HOST["spec"], "kv_offload": {"memory_tier_gb": 2}}
    target = managed.create(json.dumps({**HOST, "spec": spec}).encode())
    knobs = {"kv_offload": "none", "vllm.max_num_seqs": 64, "lmcache.chunk_size": 128}
    assert managed.knob_args(target.id, knobs) == ["--max-num-seqs=64"]


def test_a_run_starting_now_carries_the_args_the_launcher_reports(
    engine: Engine, data_dir: Path, tmp_path: Path
) -> None:
    """The api reads GET /server as a run starts and passes vLLM's args in target.launcher, a
    secret flag's value redacted, so the run's snapshot verifies vLLM's knobs; the token that
    read them stays out of the RunSpec."""
    launcher = FakeLauncher()
    host_deployer = deployer(tmp_path, launcher)
    managed = ManagedTargetService(
        build_service(engine, FakeRunner(), data_dir)._repository,  # noqa: SLF001
        None,
        host_deployer=host_deployer,
        secret_store=host_deployer.store,
    )
    row = managed.create(json.dumps(HOST).encode())
    assert "launcher" not in managed.run_target_now(row)  # nothing runs yet

    args = ["Qwen/Qwen2.5-0.5B-Instruct", "--port=8000", "--max-num-seqs=64"]
    launcher.status = {"state": "running", "pid": 42, "args": [*args, "--api-key", "sk-sentinel"]}
    target = managed.run_target_now(row)
    assert target["launcher"] == {"args": [*args, "--api-key", "[REDACTED]"]}
    assert "sk-sentinel" not in json.dumps(target) and TOKEN not in json.dumps(target)
    assert Target.model_validate(target).launcher is not None

    launcher.status = {**launcher.status, "state": "exited", "exit_code": 1}
    assert "launcher" not in managed.run_target_now(row)  # what ran is not what will run


def test_new_run_reads_the_run_target_with_the_launchers_args(
    client: tuple[TestClient, FakeLauncher],
) -> None:
    """GET /managed-targets/{id}/run-target: what New run copies, read as the run starts."""
    api, launcher = client
    target = api.post("/managed-targets", json=HOST).json()
    path = f"/managed-targets/{target['id']}/run-target"
    assert api.get(path).json() == target["run_target"]  # nothing runs: the view's
    launcher.status = {
        "state": "running",
        "args": ["Qwen/Qwen2.5-0.5B-Instruct", "--api-key=sk-sentinel"],
    }
    read = api.get(path).json()
    assert read["launcher"] == {"args": ["Qwen/Qwen2.5-0.5B-Instruct", "--api-key=[REDACTED]"]}
    assert api.get("/managed-targets/01JNOTATARGET0000000000000/run-target").status_code == 404


def test_a_launchers_args_go_through_benchs_redaction(bench_binary: Path) -> None:
    args = ["m", "--max-num-seqs=64", "--api-key", "abc", "vllm serve m --api-key abc --port 1"]
    assert bench_redact_args(bench_binary)(args) == [
        "m",
        "--max-num-seqs=64",
        "--api-key",
        "[REDACTED]",
        "vllm serve m --api-key [REDACTED] --port 1",
    ]


@pytest.mark.parametrize("before_the_token", [0, 990])
def test_a_launchers_answer_never_shows_the_token(tmp_path: Path, before_the_token: int) -> None:
    """A proxy in front of the launcher may repeat what it was sent, also where the quote ends."""

    def echo(request: httpx2.Request) -> httpx2.Response:
        sent = request.headers["Authorization"].removeprefix("Bearer ")
        return httpx2.Response(500, text="x" * before_the_token + sent)

    host = deployer(tmp_path, FakeLauncher())
    host.transport = httpx2.MockTransport(echo)
    check = host.check(HostTargetSpec.model_validate(HOST["spec"]))
    assert check.status == "error"
    assert TOKEN[:10] not in check.message


def test_args_that_cannot_be_redacted_are_left_out(tmp_path: Path, bench_binary: Path) -> None:
    launcher = FakeLauncher()
    launcher.status = {"state": "running", "args": ["m", 8000]}  # not a list of strings
    host = deployer(tmp_path, launcher)
    spec = HostTargetSpec.model_validate(HOST["spec"])
    for bench in (bench_binary, tmp_path / "no-bench"):
        host.redact_args = bench_redact_args(bench)
        assert host.running_args(spec) is None


def test_a_refused_token_is_said_in_words(tmp_path: Path) -> None:
    host = deployer(tmp_path, FakeLauncher())
    assert host.store is not None
    host.store.put("launcher-token", {"token": "another-token-0123456789"}, "target")
    with pytest.raises(LauncherError, match="refused the token.*Edit the server"):
        host.scale_to_zero("vllm-host", "servtuner-external", SPEC)
    assert "refused the token" in host.check(SPEC).message
