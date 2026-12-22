"""POST/GET /runs against real Postgres, with a fake Runner."""

import hashlib
import inspect
import json
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from threading import Event
from typing import Any
from unittest.mock import Mock

import pytest
from fastapi.routing import APIRoute
from fastapi.testclient import TestClient
from sqlalchemy import text
from sqlalchemy.engine import Engine

from servtuner_api.app import ROUTERS, create_app
from servtuner_api.database import RunRow
from servtuner_api.routes import planning
from servtuner_api.runner import LaunchRequest, RunHandle, RunnerState
from servtuner_api.service import RunService
from servtuner_api.version import DEV_VERSION, BuildInfo
from tests.conftest import build_service
from tests.support.fake_runner import FakeRunner
from tests.support.specs import example_bytes, example_paths, run_spec_bytes
from tests.support.waiting import wait_until


def create(client: TestClient, body: bytes) -> dict[str, object]:
    response = client.post("/runs", content=body, headers={"Content-Type": "application/json"})
    assert response.status_code == 201, response.text
    created: dict[str, object] = response.json()
    return created


def status_of(client: TestClient, run_id: object) -> str:
    status: str = client.get(f"/runs/{run_id}").json()["status"]
    return status


def test_healthz(client: TestClient) -> None:
    assert client.get("/healthz").json() == {"status": "ok"}


def test_create_run_stores_submitted_bytes_verbatim(client: TestClient, engine: Engine) -> None:
    # Odd whitespace and key order would be lost by any parse-and-reserialize.
    body = json.dumps(json.loads(run_spec_bytes()), indent=3, sort_keys=True).encode()
    run = create(client, body)
    with engine.connect() as connection:
        stored = connection.execute(
            text("SELECT spec_raw, spec_hash FROM runs WHERE id = :id"), {"id": run["id"]}
        ).one()
    assert bytes(stored.spec_raw) == body
    assert stored.spec_hash == hashlib.sha256(body).hexdigest() == run["spec_hash"]


def test_create_run_allocates_ulid_and_launches(
    client: TestClient, fake_runner: FakeRunner
) -> None:
    run = create(client, run_spec_bytes())
    assert len(str(run["id"])) == 26
    assert run["target_type"] == "vllm"
    assert fake_runner.requests[str(run["id"])].spec_raw == run_spec_bytes()
    assert run["bundle_store"] == "default"
    assert run["bundle_key"] == f"runs/{run['id']}/"
    assert str(run["bundle_uri"]).startswith("file:///")
    assert str(run["bundle_uri"]).endswith(f"/runs/{run['id']}/")
    wait_until(lambda: status_of(client, run["id"]) == "running", "run to be running")


def test_every_run_says_which_model_it_tested(client: TestClient) -> None:
    run = create(client, run_spec_bytes())
    assert run["model"] == "example/model-8b"
    assert client.get(f"/runs/{run['id']}").json()["model"] == "example/model-8b"
    assert [listed["model"] for listed in client.get("/runs").json()] == ["example/model-8b"]


def test_a_run_names_its_workload_preset(client: TestClient) -> None:
    preset_run = create(
        client, run_spec_bytes(workload={"preset": "chat-short@1", "streaming": True})
    )
    assert preset_run["workload_preset"] == "chat-short@1"
    assert client.get(f"/runs/{preset_run['id']}").json()["workload_preset"] == "chat-short@1"
    assert "workload_preset" not in create(client, run_spec_bytes())


def test_a_run_in_a_store_the_api_lacks_keeps_its_metadata(
    client: TestClient, engine: Engine
) -> None:
    """The row names its store; a store this api lacks is never guessed at."""
    run = create(client, run_spec_bytes())
    with engine.begin() as connection:
        connection.execute(
            text("UPDATE runs SET bundle_store = 'archive' WHERE id = :id"), {"id": run["id"]}
        )
    detail = client.get(f"/runs/{run['id']}")
    assert detail.status_code == 200
    assert detail.json()["bundle_store"] == "archive" and "summary" not in detail.json()


def test_invalid_specs_are_rejected_with_violations(client: TestClient) -> None:
    explicit_null = json.loads(run_spec_bytes())
    explicit_null["experiment"] = None  # pydantic accepts this; the schema forbids it
    for body in (json.dumps(explicit_null).encode(), b"{not json", b"[]"):
        response = client.post("/runs", content=body)
        assert response.status_code == 422, body
        assert response.json()["detail"]["violations"]


def test_every_invalid_example_is_rejected(client: TestClient) -> None:
    for path in example_paths("runspec", "invalid"):
        assert client.post("/runs", content=path.read_bytes()).status_code == 422, path.name


def test_valid_examples_are_accepted(client: TestClient) -> None:
    for name in ("minimal-vllm-client-cert", "full-vllm-client-cert", "router-bifrost-tls-off"):
        create(client, example_bytes("runspec", "valid", name))


def test_get_unknown_run_is_404(client: TestClient) -> None:
    assert client.get("/runs/01ARZ3NDEKTSV4RRFFQ69G5FAV").status_code == 404
    assert client.get("/runs/not-a-ulid").status_code == 404


def test_list_filters(client: TestClient) -> None:
    create(client, run_spec_bytes(name="a", experiment="exp-1", labels={"team": "red"}))
    create(client, run_spec_bytes(name="b", experiment="exp-2", labels={"team": "blue"}))
    router = json.loads(example_bytes("runspec", "valid", "router-bifrost-tls-off"))
    create(client, json.dumps(router).encode())

    def names(query: str) -> list[str]:
        return sorted(run["name"] for run in client.get(f"/runs?{query}").json())

    assert len(names("")) == 3
    assert names("experiment=exp-1") == ["a"]
    assert names("label=team=blue") == ["b"]
    assert names("target_type=vllm") == ["a", "b"]
    assert names(f"target_type={router['target']['type']}") == [router["name"]]
    assert names("status=succeeded") == []
    assert client.get("/runs?status=bogus").status_code == 422
    assert client.get("/runs?label=nokey").status_code == 422


def test_runner_final_status_is_authoritative(client: TestClient, fake_runner: FakeRunner) -> None:
    run = create(client, run_spec_bytes())
    fake_runner.finish(str(run["id"]), RunnerState.FAILED, exit_code=137)
    wait_until(lambda: status_of(client, run["id"]) == "failed", "run to be failed")
    detail = client.get(f"/runs/{run['id']}").json()
    assert detail["exit_code"] == 137
    assert detail["finished_at"] is not None


def test_launch_failure_fails_the_run(client: TestClient, fake_runner: FakeRunner) -> None:
    fake_runner.launch_error = OSError("no such binary")
    run = create(client, run_spec_bytes())
    assert run["status"] == "failed"
    assert "no such binary" in str(client.get(f"/runs/{run['id']}").json()["failure_message"])


def test_run_detail_includes_bundle_summary(client: TestClient, data_dir: Path) -> None:
    run = create(client, run_spec_bytes())
    assert "summary" not in client.get(f"/runs/{run['id']}").json()
    bundle = data_dir / "runs" / str(run["id"])
    bundle.mkdir(parents=True)
    (bundle / "summary.json").write_bytes(example_bytes("summary", "valid", "two-stages"))
    assert len(client.get(f"/runs/{run['id']}").json()["summary"]["stages"]) == 2


def test_cancel_stops_the_run_and_leaves_a_finished_one(
    client: TestClient, fake_runner: FakeRunner
) -> None:
    run = create(client, run_spec_bytes())
    wait_until(lambda: status_of(client, run["id"]) == "running", "run to be running")
    cancelled = client.post(f"/runs/{run['id']}/cancel")
    assert cancelled.status_code == 200, cancelled.text
    assert cancelled.json()["status"] == "cancelled"
    assert fake_runner.cancelled == [run["id"]]
    # The runner's later report does not undo it, and a second cancel changes nothing.
    fake_runner.finish(str(run["id"]), RunnerState.FAILED, exit_code=143)
    assert client.post(f"/runs/{run['id']}/cancel").json()["status"] == "cancelled"
    assert fake_runner.cancelled == [run["id"]]
    assert client.post("/runs/01ARZ3NDEKTSV4RRFFQ69G5FAV/cancel").status_code == 404


def test_a_restarted_api_watches_runs_left_running(
    client: TestClient, engine: Engine, data_dir: Path
) -> None:
    run = create(client, run_spec_bytes())
    wait_until(lambda: status_of(client, run["id"]) == "running", "run to be running")
    # A new api process: its runner never launched the run, and says how it ended.
    restarted_runner = FakeRunner()
    restarted_runner.finish(str(run["id"]), RunnerState.FAILED)
    with TestClient(create_app(lambda: build_service(engine, restarted_runner, data_dir))) as again:
        wait_until(lambda: status_of(again, run["id"]) == "failed", "the orphaned run to fail")


def test_run_defaults_name_the_installs_prometheus(engine: Engine, data_dir: Path) -> None:
    """New run fills these in, so its runs collect what tuning sessions' runs do."""
    prometheus = {"url": "http://prometheus.example:9090", "tls": {"enabled": False}}
    service = build_service(engine, FakeRunner(), data_dir)
    service.default_prometheus = prometheus
    with TestClient(create_app(lambda: service)) as client:
        defaults = client.get("/run-defaults").json()
    assert defaults["prometheus"] == prometheus and defaults["offline"] is False
    assert "prometheus" not in defaults["capabilities"]  # available: no reason
    service.default_prometheus = None
    with TestClient(create_app(lambda: service)) as client:
        defaults = client.get("/run-defaults").json()
    assert "prometheus" not in defaults
    assert defaults["capabilities"]["prometheus"].startswith("no Prometheus")


def test_run_defaults_name_the_releases_lmcache_image(
    engine: Engine, data_dir: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """A managed server with KV offload runs servtuner's vLLM with LMCache image, the one this
    release published, from the install's registry when it has one; a dev build has none. A
    sidecar's default LMCache image is under the registry too."""
    service = build_service(engine, FakeRunner(), data_dir)
    monkeypatch.setattr(planning, "build_info", lambda: BuildInfo(version="0.4.0", commit="c"))
    with TestClient(create_app(lambda: service)) as client:
        assert (
            client.get("/run-defaults").json()["lmcache_image"]
            == "ghcr.io/servtuner/servtuner-vllm-lmcache:0.4.0"
        )
        assert client.get("/run-defaults").json()["sidecar_image"] == "lmcache/standalone:v0.5.8"
        service.image_registry = "registry.localtest.me/"
        defaults = client.get("/run-defaults").json()
        assert (
            defaults["lmcache_image"]
            == "registry.localtest.me/servtuner/servtuner-vllm-lmcache:0.4.0"
        )
        # A sidecar's LMCache image too, as the deployer runs it.
        assert defaults["sidecar_image"] == "registry.localtest.me/lmcache/standalone:v0.5.8"
    monkeypatch.setattr(planning, "build_info", lambda: BuildInfo(version=DEV_VERSION, commit="c"))
    with TestClient(create_app(lambda: service)) as client:
        assert "lmcache_image" not in client.get("/run-defaults").json()


def test_run_defaults_say_what_this_install_cannot_do(engine: Engine, data_dir: Path) -> None:
    """A plain install has no deployer, so the UI can say so before anyone clicks Deploy."""
    with TestClient(create_app(lambda: build_service(engine, FakeRunner(), data_dir))) as client:
        capabilities = client.get("/run-defaults").json()["capabilities"]
    assert capabilities["deploy_kubernetes"].startswith(
        "This install can't deploy servers on Kubernetes"
    )
    assert capabilities["deploy_hosts"].startswith("This install can't deploy servers on hosts")
    assert capabilities["pricing"].startswith("no prices")


def test_a_runs_log_comes_from_its_runner(client: TestClient) -> None:
    run = create(client, run_spec_bytes())
    wait_until(lambda: status_of(client, run["id"]) == "running", "run to be running")
    log = client.get(f"/runs/{run['id']}/logs")
    assert log.status_code == 200, log.text
    assert log.json() == {"source": "bench", "lines": [f"log of {run['id']}"]}
    assert client.get(f"/runs/{run['id']}/logs?tail_lines=0").status_code == 422
    assert client.get("/runs/01ARZ3NDEKTSV4RRFFQ69G5FAV/logs").status_code == 404


def test_a_run_cancelled_while_it_launches_is_stopped(
    service: RunService, fake_runner: FakeRunner, monkeypatch: pytest.MonkeyPatch
) -> None:
    """The runner knows nothing to stop when the cancel comes, then starts bench."""
    launch = fake_runner.launch

    def cancelled_first(request: LaunchRequest) -> RunHandle:
        with monkeypatch.context() as unknown:
            unknown.setattr(fake_runner, "cancel", Mock())
            service.cancel_run(request.run_id)
        return launch(request)

    monkeypatch.setattr(fake_runner, "launch", cancelled_first)
    run = service.create_run(run_spec_bytes(), any_secret=True)
    wait_until(lambda: fake_runner.cancelled == [run.id], "bench to be stopped")
    assert service.get_run(run.id).status == "cancelled"  # type: ignore[union-attr]


def test_a_run_cancelled_before_it_launches_never_starts(
    service: RunService, fake_runner: FakeRunner, monkeypatch: pytest.MonkeyPatch
) -> None:
    repository = service._repository  # noqa: SLF001 - the cancel lands between insert and launch
    insert = repository.insert

    def then_cancelled(run: RunRow) -> None:
        insert(run)
        service.cancel_run(run.id)

    monkeypatch.setattr(repository, "insert", then_cancelled)
    assert service.create_run(run_spec_bytes(), any_secret=True).status == "cancelled"
    assert fake_runner.requests == {}


def test_the_api_answers_while_a_run_launches(
    client: TestClient, fake_runner: FakeRunner, monkeypatch: pytest.MonkeyPatch
) -> None:
    launching, answered = Event(), Event()
    launch = fake_runner.launch

    def held(request: LaunchRequest) -> RunHandle:
        launching.set()
        assert answered.wait(10), "GET /healthz waited for the launch"
        return launch(request)

    monkeypatch.setattr(fake_runner, "launch", held)
    with ThreadPoolExecutor(1) as pool:
        created = pool.submit(create, client, run_spec_bytes())
        assert launching.wait(10)
        assert client.get("/healthz").status_code == 200
        answered.set()
        assert status_of(client, created.result()["id"]) != "failed"


def test_no_route_runs_on_the_event_loop() -> None:
    """Services block, so a route is a plain function, run in a worker thread (common.RawBody)."""
    routes = [route for router in ROUTERS for route in router.routes]
    assert [
        route.path
        for route in routes
        if isinstance(route, APIRoute) and inspect.iscoroutinefunction(route.endpoint)
    ] == []


@pytest.mark.parametrize("text", ["\ud800", "\0"])
def test_text_the_database_cannot_store_is_refused(client: TestClient, text: str) -> None:
    spec = json.loads(run_spec_bytes())
    bodies: list[tuple[str, dict[str, Any]]] = [
        ("/runs", {**spec, "labels": {"a": text}}),
        ("/runs", {**spec, "labels": {text: "a"}}),
        ("/schedules", {"name": text, "spec": spec, "every_hours": 24}),
        ("/schedules", {"name": "s", "spec": {**spec, "labels": {"a": text}}, "every_hours": 24}),
        ("/scenarios", {"name": "s", "scenario": {"request": {}, "run_ids": [text]}}),
    ]
    for path, body in bodies:
        response = client.post(path, content=json.dumps(body))
        assert response.status_code == 422, (path, response.text)
        assert "cannot be stored" in response.text
    # An escape that is text after all: a whole pair, and a backslash before "u0000".
    whole = {**spec, "labels": {"a": "\U0001f600", "b": "\\u0000"}}
    assert client.post("/runs", content=json.dumps(whole)).status_code == 201


@pytest.mark.parametrize("encoding", ["utf-16", "utf-16-le", "utf-32"])
def test_another_encoding_hides_no_unstorable_text(client: TestClient, encoding: str) -> None:
    schedule = {"name": "a\0b", "spec": json.loads(run_spec_bytes()), "every_hours": 24}
    response = client.post("/schedules", content=json.dumps(schedule).encode(encoding))
    assert response.status_code == 422, response.text


def test_a_refused_body_is_not_echoed(client: TestClient) -> None:
    """With no JSON content type FastAPI hands over the raw bytes, which may be no text at all."""
    response = client.post("/schedules", content=b'{"name": "\xff"}')
    assert response.status_code == 422
    assert [sorted(issue) for issue in response.json()["detail"]] == [["loc", "msg", "type"]]
