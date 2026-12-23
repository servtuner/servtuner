"""Runs of one server take turns (run_queue.py)."""

import json
from pathlib import Path
from typing import Any

import pytest
from fastapi.testclient import TestClient
from sqlalchemy.engine import Engine

from servtuner_api.app import create_app
from servtuner_api.database import RunRow
from servtuner_api.run_queue import runs_ahead, server_of
from servtuner_api.runner import RunnerState
from tests.conftest import build_service
from tests.support.fake_runner import FakeRunner
from tests.support.specs import OPEN_TARGET, run_spec_bytes
from tests.support.waiting import wait_until
from tests.test_followup_api import analysed_run

ELSEWHERE = {**OPEN_TARGET, "endpoint": "http://other.example:8000/v1"}


def create(client: TestClient, name: str, target: dict[str, Any] = OPEN_TARGET) -> dict[str, Any]:
    response = client.post("/runs", content=run_spec_bytes(name=name, target=target))
    assert response.status_code == 201, response.text
    run: dict[str, Any] = response.json()
    return run


def status_of(client: TestClient, run_id: str) -> str:
    return str(client.get(f"/runs/{run_id}").json()["status"])


@pytest.mark.parametrize(
    "endpoint, server",
    [
        ("http://vllm.example:8000/v1", ("vllm.example", 8000)),
        ("http://VLLM.example.:8000", ("vllm.example", 8000)),
        ("https://api.example/v1", ("api.example", 443)),
        ("http://api.example/v1", ("api.example", 80)),
        ("http://[::1]:8000/v1", ("::1", 8000)),
        ("nonsense", None),
        ("http://vllm.example:port/v1", None),
    ],
)
def test_a_server_is_a_host_and_a_port(endpoint: str, server: tuple[str, int] | None) -> None:
    assert server_of(json.dumps({"target": {"endpoint": endpoint}}).encode()) == server


def test_runs_of_one_server_take_turns_in_order(
    client: TestClient, fake_runner: FakeRunner
) -> None:
    first, second, third = (create(client, name) for name in ("first", "second", "third"))
    elsewhere = create(client, "elsewhere", ELSEWHERE)
    assert set(fake_runner.requests) == {first["id"], elsewhere["id"]}
    waiting = client.get(f"/runs/{second['id']}").json()
    assert waiting["status"] == "pending"
    assert waiting["waits_for"] == {"id": first["id"], "name": "first"}
    assert "waits_for" not in client.get(f"/runs/{first['id']}").json()

    fake_runner.finish(first["id"], RunnerState.SUCCEEDED, exit_code=0)
    wait_until(lambda: second["id"] in fake_runner.requests, "the second run to launch")
    assert third["id"] not in fake_runner.requests
    listed = {run["id"]: run for run in client.get("/runs").json()}
    assert listed[third["id"]]["waits_for"] == {"id": second["id"], "name": "second"}


@pytest.mark.parametrize("how", ["failed", "cancelled"])
def test_a_run_that_does_not_succeed_lets_the_next_one_start(
    client: TestClient, fake_runner: FakeRunner, how: str
) -> None:
    first, second = create(client, "first"), create(client, "second")
    if how == "failed":
        fake_runner.finish(first["id"], RunnerState.FAILED, exit_code=1)
    else:
        client.post(f"/runs/{first['id']}/cancel")
    wait_until(lambda: second["id"] in fake_runner.requests, "the second run to launch")


def test_a_cancelled_waiting_run_never_launches(
    client: TestClient, fake_runner: FakeRunner
) -> None:
    first, second, third = (create(client, name) for name in ("first", "second", "third"))
    assert client.post(f"/runs/{second['id']}/cancel").json()["status"] == "cancelled"
    fake_runner.finish(first["id"], RunnerState.SUCCEEDED, exit_code=0)
    wait_until(lambda: third["id"] in fake_runner.requests, "the third run to launch")
    assert second["id"] not in fake_runner.requests


def test_a_launch_that_fails_does_not_hold_up_the_queue(
    client: TestClient, fake_runner: FakeRunner
) -> None:
    fake_runner.launch_error = RuntimeError("no such image")
    failed = create(client, "first")
    assert status_of(client, failed["id"]) == "failed"
    fake_runner.launch_error = None
    second = create(client, "second")
    assert second["id"] in fake_runner.requests


def test_followups_confirmed_together_run_one_at_a_time(
    client: TestClient, data_dir: Path, fake_runner: FakeRunner
) -> None:
    source = analysed_run(client, data_dir)
    body = {"recommendation_id": "B1/target", "repeats": 3}
    repeats = client.post(f"/runs/{source}/followup", json=body).json()["runs"]
    fake_runner.finish(source, RunnerState.SUCCEEDED, exit_code=0)
    wait_until(lambda: status_of(client, source) == "succeeded", "the source run to end")
    for run in repeats:
        assert client.post(f"/runs/{run['id']}/confirm-applied").status_code == 200
    for position, run in enumerate(repeats):
        wait_until(lambda run=run: run["id"] in fake_runner.requests, "the repeat to launch")
        assert not any(later["id"] in fake_runner.requests for later in repeats[position + 1 :])
        fake_runner.finish(run["id"], RunnerState.SUCCEEDED, exit_code=0)


def test_a_restarted_api_launches_the_runs_left_waiting(
    client: TestClient, engine: Engine, data_dir: Path
) -> None:
    first, second = create(client, "first"), create(client, "second")
    restarted = FakeRunner()
    restarted.finish(first["id"], RunnerState.FAILED)  # its bench ended with the old process
    with TestClient(create_app(lambda: build_service(engine, restarted, data_dir))) as again:
        wait_until(lambda: second["id"] in restarted.requests, "the waiting run to launch")
        assert status_of(again, first["id"]) == "failed"


def test_a_waiting_run_names_the_head_of_its_line() -> None:
    runs = [
        RunRow(id=f"{number:026}", status=status, spec_raw=run_spec_bytes(target=OPEN_TARGET))
        for number, status in enumerate(["pending", "running", "pending", "pending"])
    ]
    ahead = runs_ahead(runs)
    assert {run_id: run.id for run_id, run in ahead.items()} == {
        run.id: runs[1].id for run in (runs[0], runs[2], runs[3])
    }
    assert set(runs_ahead([run for run in runs if run.status == "pending"])) == {
        runs[2].id,
        runs[3].id,
    }
