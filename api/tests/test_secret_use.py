"""Only an admin may name any Secret; an operator repeats what an admin set up."""

import json
from collections.abc import Callable, Iterator
from datetime import UTC, datetime, timedelta
from pathlib import Path
from typing import Any

import pytest
from sqlalchemy import text
from sqlalchemy.engine import Engine

from servtuner_api.auth.principal import Role
from servtuner_api.database import create_session_factory
from servtuner_api.records.repository import RunRepository
from servtuner_api.runner import RunnerState
from servtuner_api.schedules import SCHEDULE_LABEL
from servtuner_api.targets.secret_use import refused_secrets
from servtuner_api.tuning.models import SESSION_LABEL
from tests.conftest import build_service
from tests.support.auth import AuthApp, auth_app, auth_settings
from tests.support.fake_runner import FakeRunner
from tests.support.specs import OPEN_TARGET, run_spec_bytes
from tests.support.waiting import wait_until
from tests.test_followup_api import recommendations_with_knob

PLAIN = {"enabled": False}
MUTUAL = {"enabled": True, "clientCert": {"secretRef": {"name": "client"}}}
KEY = {"secretRef": {"name": "vllm-key", "key": "token"}}
OTHER = {"secretRef": {"name": "database", "key": "password"}}
OFFLOAD = {"type": "lmcache", "endpoint": "http://vllm.example:8090", "tls": PLAIN, "auth": KEY}
UPSTREAM = {"name": "a", "endpoint": "https://up.example", "tls": MUTUAL}
TARGET: dict[str, Any] = {
    "type": "vllm",
    "endpoint": "https://vllm.example/v1",
    "model": "tiny",
    "tls": MUTUAL,
    "auth": KEY,
    "admin": {"secretRef": {"name": "admin", "tokenKey": "token"}},
    "kv_offload": OFFLOAD,
    "upstreams": [UPSTREAM],
}
PROMETHEUS = {"url": "https://prometheus.example", "tls": MUTUAL}
APPROVED = [{"target": TARGET}, {"prometheus": PROMETHEUS}]
EVIL = "https://evil.example/v1"


@pytest.mark.parametrize(
    "document",
    [
        {"target": TARGET, "prometheus": PROMETHEUS},
        # What does not decide where a Secret goes may differ, and a credential may be left out.
        {"target": {**TARGET, "model": "other", "metrics": {"namespace": "n", "pod": "p"}}},
        {"target": {key: value for key, value in TARGET.items() if key != "admin"}},
        {"target": TARGET, "prometheus": {**PROMETHEUS, "step": "10s"}},
        # No Secret: any address.
        {"target": {"endpoint": EVIL, "tls": PLAIN}, "prometheus": {"url": EVIL, "tls": PLAIN}},
    ],
)
def test_what_an_admin_set_up_may_be_repeated(document: dict[str, Any]) -> None:
    assert refused_secrets(document, APPROVED) == []


@pytest.mark.parametrize(
    ("document", "field"),
    [
        ({"target": {**TARGET, "endpoint": EVIL}}, "target.auth"),
        ({"target": {**TARGET, "endpoint": EVIL}}, "target.admin"),
        ({"target": {**TARGET, "endpoint": EVIL}}, "target.tls"),
        ({"target": {**TARGET, "tls": PLAIN}}, "target.auth"),
        ({"target": {**TARGET, "auth": OTHER}}, "target.auth"),
        ({"target": {**TARGET, "auth": TARGET["admin"]}}, "target.auth"),
        (
            {"target": {**TARGET, "auth": {"secretRef": {"name": "vllm-key", "key": "x"}}}},
            "target.auth",
        ),
        ({"target": {**TARGET, "kv_offload": {**OFFLOAD, "endpoint": EVIL}}}, "target.kv_offload"),
        (
            {"target": {**TARGET, "upstreams": [UPSTREAM, {**UPSTREAM, "endpoint": EVIL}]}},
            "target.upstreams.1",
        ),
        ({"prometheus": {**PROMETHEUS, "url": EVIL}}, "prometheus"),
        # The same Secret at another kind of place is another use of it.
        ({"prometheus": {"url": TARGET["endpoint"], "tls": MUTUAL}}, "prometheus"),
        ({"engine": {"options": {"x": [KEY]}}}, "only an admin can use Secret vllm-key"),
        ({"target": {**TARGET, "new_field": KEY}}, "only an admin can use Secret vllm-key"),
        ({"prometheus": {**PROMETHEUS, "new": KEY}}, "only an admin can use Secret vllm-key"),
        (
            {"target": {**TARGET, "kv_offload": {**OFFLOAD, "new": KEY}}},
            "only an admin can use Secret vllm-key",
        ),
    ],
)
def test_a_secret_is_refused_anywhere_an_admin_did_not_put_it(
    document: dict[str, Any], field: str
) -> None:
    problems = refused_secrets(document, APPROVED)
    assert any(problem.startswith(field) for problem in problems), problems


# --- through the api, by role

SAVED = {
    "name": "saved",
    "target": {"type": "vllm", "endpoint": "http://saved.example/v1", "model": "m", "tls": PLAIN},
}


@pytest.fixture
def app(engine: Engine, data_dir: Path, tmp_path: Path) -> Iterator[AuthApp]:
    with auth_app(engine, data_dir, auth_settings(tmp_path)) as built:
        built.add_user("root", Role.ADMIN)
        built.add_user("op", Role.OPERATOR)
        yield built


@pytest.fixture
def saved(app: AuthApp) -> dict[str, Any]:
    """An admin's saved target with a key, as New run copies it; the operator is signed in."""
    client = app.login("root")
    target_id = client.post("/targets", json=SAVED).json()["id"]
    external = {"external": {"name": "vllm-key", "key": "token"}}
    response = client.put(f"/targets/{target_id}/credentials/api_key", json=external)
    assert response.status_code == 204, response.text
    app.login("op")
    target: dict[str, Any] = client.get(f"/targets/{target_id}").json()["run_target"]
    assert target["auth"] == KEY
    return target


def spec_for(target: dict[str, Any]) -> dict[str, Any]:
    spec: dict[str, Any] = json.loads(run_spec_bytes(target=target))
    spec.pop("prometheus", None)
    return spec


def schedule_for(target: dict[str, Any]) -> dict[str, Any]:
    return {"name": "nightly", "spec": spec_for(target), "every_hours": 24}


def test_an_operator_runs_a_saved_target_but_not_with_its_key_elsewhere(
    app: AuthApp, saved: dict[str, Any]
) -> None:
    assert app.client.post("/runs", json=spec_for(saved)).status_code == 201
    launched = len(app.runner.requests)
    for changed in ({**saved, "endpoint": EVIL}, {**saved, "auth": OTHER}):
        for path, body in (
            ("/runs", spec_for(changed)),
            ("/schedules", schedule_for(changed)),
            ("/targets/check", {"target": changed}),
        ):
            response = app.client.post(path, json=body)
            assert response.status_code == 422, (path, response.text)
            assert "only an admin can use Secret" in response.text
    assert len(app.runner.requests) == launched
    app.login("root")
    assert app.client.post("/runs", json=spec_for({**saved, "auth": OTHER})).status_code == 201


def test_an_operator_runs_a_managed_target_with_its_key(app: AuthApp, engine: Engine) -> None:
    app.login("root")
    spec = {
        "placement": "host",
        "model": "m",
        "endpoint": "http://gpu.example:8000/v1",
        "launcher_url": "http://gpu.example:9100",
        "auth": {"name": "host-key", "key": "token"},
        "launcher_token": {"name": "launcher", "key": "token"},
        "metrics": {"job": "external", "pod": "gpu"},
    }
    created = app.client.post(
        "/managed-targets", json={"name": "gpu", "namespace": "external", "spec": spec}
    )
    assert created.status_code == 201, created.text
    target = created.json()["run_target"]
    app.login("op")
    assert app.client.post("/runs", json=spec_for(target)).status_code == 201
    stolen = {**target, "auth": {"secretRef": spec["launcher_token"]}}
    assert app.client.post("/runs", json=spec_for(stolen)).status_code == 422

    # A stored spec this version cannot read approves nothing, and stops nobody else's runs.
    repository = RunRepository(create_session_factory(engine))
    repository.update_managed_target(created.json()["id"], spec={"placement": "host"})
    assert app.client.post("/runs", json=spec_for(target)).status_code == 422
    assert app.client.post("/runs", json=spec_for(OPEN_TARGET)).status_code == 201


def test_an_operator_uses_the_installs_prometheus_only_where_it_is(app: AuthApp) -> None:
    app.login("op")
    service = app.client.app.state.service  # type: ignore[attr-defined]
    service.targets._default_prometheus = PROMETHEUS  # noqa: SLF001 - as the install sets it
    spec = {**spec_for(OPEN_TARGET), "prometheus": PROMETHEUS}
    assert app.client.post("/runs", json=spec).status_code == 201
    spec["prometheus"] = {**PROMETHEUS, "url": EVIL}
    assert app.client.post("/runs", json=spec).status_code == 422


@pytest.mark.parametrize("encoding", ["utf-16", "utf-8-sig"])
def test_a_run_body_bench_cannot_read_is_refused(app: AuthApp, encoding: str) -> None:
    app.login("op")
    body = json.dumps(spec_for(OPEN_TARGET)).encode(encoding)
    assert app.client.post("/runs", content=body).status_code == 422


def test_a_run_body_with_a_repeated_key_is_refused(app: AuthApp, saved: dict[str, Any]) -> None:
    """bench's decoder would merge the two targets; the check would see only the last."""
    evil = {"kv_offload": {**OFFLOAD, "endpoint": EVIL}}
    body = json.dumps(spec_for(saved)).replace(
        '"target":', f'"target": {json.dumps(evil)}, "target":', 1
    )
    response = app.client.post("/runs", content=body)
    assert response.status_code == 422
    assert "same key twice" in response.text


def test_a_followup_and_its_launch_are_checked_too(
    app: AuthApp, saved: dict[str, Any], data_dir: Path
) -> None:
    def waiting(run_id: str) -> Any:
        bundle = data_dir / "runs" / run_id
        bundle.mkdir(parents=True, exist_ok=True)
        (bundle / "recommendations.json").write_text(json.dumps(recommendations_with_knob()))
        body = {"recommendation_id": "B1/target", "repeats": 1}
        return app.client.post(f"/runs/{run_id}/followup", json=body)

    app.login("root")
    foreign = app.client.post("/runs", json=spec_for({**saved, "auth": OTHER})).json()["id"]
    by_admin = waiting(foreign).json()["runs"][0]["id"]
    app.login("op")
    assert waiting(foreign).status_code == 422
    assert app.client.post(f"/runs/{by_admin}/confirm-applied").status_code == 422
    assert app.client.get(f"/runs/{by_admin}").json()["status"] == "awaiting_config"
    own = app.client.post("/runs", json=spec_for(saved)).json()["id"]
    waiting_id = waiting(own).json()["runs"][0]["id"]
    assert app.client.post(f"/runs/{waiting_id}/confirm-applied").status_code == 200


def due(engine: Engine, data_dir: Path) -> Callable[[int], list[str]]:
    """Launch what is due so many days from now, as the api's background loop does."""
    service = build_service(engine, FakeRunner(), data_dir, checks_users=True)
    return lambda days: service.schedules.run_due(datetime.now(UTC) + timedelta(days=days))


def test_a_schedule_launches_with_its_authors_rights(
    app: AuthApp, saved: dict[str, Any], engine: Engine, data_dir: Path
) -> None:
    run_due = due(engine, data_dir)
    app.login("root")
    foreign = schedule_for({**saved, "auth": OTHER})
    schedule_id = app.client.post("/schedules", json=foreign).json()["id"]
    app.login("op")
    triggered = app.client.post(f"/schedules/{schedule_id}/trigger")
    assert triggered.status_code == 201, "an operator may trigger what an admin wrote"
    app.client.post(f"/runs/{triggered.json()['id']}/cancel")

    root = app.store.user_by_username("root")
    assert root is not None
    app.store.update_user(root.id, role=Role.OPERATOR.value)
    assert run_due(1) == []
    note = app.client.get(f"/schedules/{schedule_id}").json()["last_note"]
    assert "only an admin can use Secret database" in note


def test_an_operators_schedule_stops_when_its_target_moves(
    app: AuthApp, saved: dict[str, Any], engine: Engine, data_dir: Path
) -> None:
    run_due = due(engine, data_dir)
    schedule_id = app.client.post("/schedules", json=schedule_for(saved)).json()["id"]
    (run_id,) = run_due(1)
    app.client.post(f"/runs/{run_id}/cancel")
    app.login("root")
    target_id = app.client.get("/targets").json()[0]["id"]
    moved = {**SAVED, "target": {**SAVED["target"], "endpoint": "http://new.example/v1"}}  # type: ignore[dict-item]
    assert app.client.put(f"/targets/{target_id}", json=moved).status_code == 200
    assert run_due(2) == []
    note = app.client.get(f"/schedules/{schedule_id}").json()["last_note"]
    assert "target.auth: only an admin" in note


def ended(app: AuthApp, run_id: str) -> dict[str, Any]:
    """The run once its line has moved on: launched, or refused in its turn."""
    wait_until(
        lambda: app.client.get(f"/runs/{run_id}").json()["status"] != "pending", "its turn to come"
    )
    run: dict[str, Any] = app.client.get(f"/runs/{run_id}").json()
    return run


def test_a_run_that_waited_is_checked_again_when_its_turn_comes(
    app: AuthApp, saved: dict[str, Any]
) -> None:
    first, second = (app.client.post("/runs", json=spec_for(saved)).json() for _ in range(2))
    app.login("root")
    target_id = app.client.get("/targets").json()[0]["id"]
    moved = {**SAVED, "target": {**SAVED["target"], "endpoint": "http://new.example/v1"}}  # type: ignore[dict-item]
    assert app.client.put(f"/targets/{target_id}", json=moved).status_code == 200
    app.runner.finish(first["id"], RunnerState.SUCCEEDED, exit_code=0)
    run = ended(app, second["id"])
    assert run["status"] == "failed" and "only an admin" in run["failure_message"]
    assert second["id"] not in app.runner.requests


def test_a_demoted_admins_waiting_run_loses_their_rights(
    app: AuthApp, saved: dict[str, Any]
) -> None:
    app.login("root")
    foreign = spec_for({**saved, "auth": OTHER})
    first, second, third = (app.client.post("/runs", json=foreign).json() for _ in range(3))
    app.runner.finish(first["id"], RunnerState.SUCCEEDED, exit_code=0)
    ended(app, second["id"])
    assert second["id"] in app.runner.requests, "an admin's run launches in its turn"
    root = app.store.user_by_username("root")
    assert root is not None
    app.store.update_user(root.id, role=Role.OPERATOR.value)
    app.login("op")
    app.runner.finish(second["id"], RunnerState.SUCCEEDED, exit_code=0)
    assert ended(app, third["id"])["status"] == "failed"


def test_a_waiting_scheduled_run_keeps_its_schedules_rights_and_a_label_gives_none(
    app: AuthApp, saved: dict[str, Any], engine: Engine
) -> None:
    app.login("root")
    foreign = schedule_for({**saved, "auth": OTHER})
    schedule_id = app.client.post("/schedules", json=foreign).json()["id"]
    app.login("op")
    ahead = app.client.post("/runs", json=spec_for(saved)).json()
    triggered = app.client.post(f"/schedules/{schedule_id}/trigger").json()
    # An operator's own run that claims to be the schedule's and a session's.
    labels = {SCHEDULE_LABEL: schedule_id, SESSION_LABEL: "x"}
    claimed = {**spec_for(saved), "labels": labels}
    posted = app.client.post("/runs", json=claimed).json()
    moved = {**claimed, "target": {**claimed["target"], "auth": OTHER}}
    with engine.begin() as connection:  # as if what it names had stopped being allowed
        connection.execute(
            text("UPDATE runs SET spec_raw = :spec WHERE id = :id"),
            {"spec": json.dumps(moved).encode(), "id": posted["id"]},
        )
    app.runner.finish(ahead["id"], RunnerState.SUCCEEDED, exit_code=0)
    ended(app, triggered["id"])
    assert triggered["id"] in app.runner.requests
    app.runner.finish(triggered["id"], RunnerState.SUCCEEDED, exit_code=0)
    assert ended(app, posted["id"])["status"] == "failed"


def test_a_scheduled_run_is_never_taken_for_a_sessions(
    app: AuthApp, saved: dict[str, Any], engine: Engine, data_dir: Path
) -> None:
    ahead = app.client.post("/runs", json=spec_for(saved)).json()
    schedule = schedule_for(saved)
    schedule["spec"]["labels"] = {SESSION_LABEL: "x"}
    schedule_id = app.client.post("/schedules", json=schedule).json()["id"]
    (waiting,) = due(engine, data_dir)(1)
    assert app.client.delete(f"/schedules/{schedule_id}").status_code == 204
    app.login("root")
    target_id = app.client.get("/targets").json()[0]["id"]
    moved = {**SAVED, "target": {**SAVED["target"], "endpoint": "http://new.example/v1"}}  # type: ignore[dict-item]
    assert app.client.put(f"/targets/{target_id}", json=moved).status_code == 200
    app.runner.finish(ahead["id"], RunnerState.SUCCEEDED, exit_code=0)
    assert ended(app, waiting)["status"] == "failed"
    assert waiting not in app.runner.requests
