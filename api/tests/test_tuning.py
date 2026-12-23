"""Tuning sessions: the loop of propose, deploy, boot, run, one transition per tick.

servtuner propose and the deployer are scripted stand-ins; the runs are real rows
created through RunService (so every RunSpec the session builds is validated)
and finished through the fake runner.
"""

import copy
import json
from collections.abc import Iterator, Mapping
from datetime import UTC, datetime, timedelta
from pathlib import Path
from typing import Any
from unittest.mock import Mock

import pytest
from fastapi.testclient import TestClient
from sqlalchemy import Engine

from servtuner_api.app import create_app
from servtuner_api.auth.attribution import acting_user_id
from servtuner_api.auth.principal import Role
from servtuner_api.database import TuningSessionRow
from servtuner_api.managed_targets.service import ManagedTargetService
from servtuner_api.managed_targets.views import BootFailureView, BootProbeView, ReadinessView
from servtuner_api.models import Comparison
from servtuner_api.models.generated.boot_results_schema import TuningBootResult
from servtuner_api.resources.experiments import ExperimentAnalysisResource, ExperimentAnalyze
from servtuner_api.runner import RunnerState
from servtuner_api.schedules import SCHEDULE_LABEL
from servtuner_api.service import RunService
from servtuner_api.specs import SpecValidator
from servtuner_api.targets.common import TargetInputError
from servtuner_api.tuning.models import (
    SESSION_LABEL,
    SessionConflictError,
    SessionCreate,
    checked_space,
)
from servtuner_api.tuning.pool import pool_phrase
from servtuner_api.tuning.service import TuningService
from tests.conftest import build_service
from tests.support.auth import auth_app, auth_settings
from tests.support.fake_runner import FakeRunner
from tests.support.specs import OPEN_TARGET, example_bytes, run_spec_bytes
from tests.support.waiting import wait_until

PRESET = {
    "name": "chat-short",
    "version": 1,
    "description": "chat",
    "engines": ["loadgen"],
    "workload": {
        "api": "chat",
        "dataset": {
            "type": "synthetic",
            "input_tokens": {"mean": 256, "stddev": 64},
            "output_tokens": {"mean": 256, "stddev": 64},
        },
    },
    "slos": {"ttft_p95": "500ms"},
    "rps_hint": [{"gpu_class": "a100-80gb", "start_rps": 10}],
}
# A sized preset: bench sizes its shared-prefix pool from the KV capacity the session gives it.
SIZED_PRESET = PRESET | {
    "name": "prefix-overflow",
    "pool_sizing": {"overflow_factor": 3},
}
TARGET = {
    "name": "qwen",
    "namespace": "servtuner-tune-qwen",
    "spec": {
        "image": "vllm/vllm-openai:v0.34.0",
        "model": "Qwen/Qwen3-32B",
        "gpus": 2,
        "cpu": "16",
        "memory": "128Gi",
        "model_cache": {"size": "200Gi"},
    },
}
# A host target run by servtuner launcher (its token is set later, so none is needed here).
HOST_TARGET = {
    "name": "rtx",
    "namespace": "servtuner-external",
    "spec": {
        "placement": "host",
        "launcher_url": "http://vllm-host.example:9123",
        "endpoint": "http://vllm-host.example:8080/v1",
        "model": "Qwen/Qwen2.5-0.5B-Instruct",
        "metrics": {"job": "servtuner-external", "pod": "rtx"},
    },
}
HOST_SPACE: dict[str, Any] = {
    "knobs": [{"name": "vllm.max_num_seqs", "tier": "scheduler", "min": 16, "max": 64}]
}
SPACE: dict[str, Any] = {
    "knobs": [{"name": "vllm.tensor_parallel_size", "tier": "feasibility", "values": [1, 2]}]
}
BOOT = {
    "config_id": "c-0000aaaa",
    "action": "boot_probe",
    "knobs": {"vllm.tensor_parallel_size": 2},
    "rationale": {"kind": "feasibility", "text": "boot"},
}
RUN = {
    "config_id": "c-0000bbbb",
    "action": "run",
    "knobs": {"vllm.tensor_parallel_size": 2, "vllm.max_num_seqs": 128},
    "ladder": {"kind": "probe", "rps": [1, 2, 4]},
    "repeats": 2,
    "labels": {"servtuner.dev/tuning-config": "c-0000bbbb", "servtuner.dev/tuning-ladder": "probe"},
    "rationale": {"kind": "baseline", "text": "first run"},
}
WINNER = {
    "config_id": "c-0000bbbb",
    "knobs": RUN["knobs"],
    "objective_value": 6.5,
    "is_significant": True,
    "confidence": "high",
    "run_ids": ["r1", "r2"],
}
DONE = {
    "status": "done",
    "phase": "done",
    "done": {"outcome": "converged", "reason": "no step left", "winner": WINNER},
}


def propose(*proposed: dict[str, Any]) -> dict[str, Any]:
    return {"status": "propose", "phase": "search", "proposals": list(proposed)}


class ScriptedProposer:
    """servtuner propose: the next scripted answer per call (the first is create's dry run)."""

    def __init__(self, *answers: dict[str, Any]) -> None:
        self.answers = list(answers)
        self.calls: list[tuple[list[str], list[dict[str, Any]]]] = []

    def propose(
        self, space: Any, bundle_keys: list[str], boot_results: list[dict[str, Any]]
    ) -> dict[str, Any]:
        self.calls.append((bundle_keys, copy.deepcopy(boot_results)))
        return self.answers.pop(0)


class ScriptedManaged:
    """The managed target service with a scripted cluster: storage is real, deploys are not."""

    def __init__(self, real: ManagedTargetService) -> None:
        self.real = real
        self.readiness_state = "pending"
        self.readiness_reason = "loading"
        self.boot_result: dict[str, Any] | None = None
        self.readiness_failure: BootFailureView | None = None
        self.deployed: list[dict[str, Any]] = []
        self.restarts: list[bool] = []
        self.scaled_down = 0
        self.deploy_error: Exception | None = None
        # What a host's launcher reports for `vllm --version` (None: it cannot say).
        self.vllm_version: str | None = "0.34.0"
        # Why this install cannot deploy (None: it can).
        self.unavailable: str | None = None

    def get(self, target_id: str) -> Any:
        return self.real.get(target_id)

    def deploy_unavailable(self, spec: Any) -> str | None:
        return self.unavailable

    def resource(self, row: Any) -> Any:
        return self.real.resource(row)

    def run_target_now(self, row: Any) -> dict[str, Any]:
        return self.real.run_target_now(row)

    def installed_vllm_version(self, target_id: str) -> str | None:
        return self.vllm_version

    def deploy(self, target_id: str, raw: bytes, restart: bool = False) -> Any:
        if self.deploy_error is not None:
            raise self.deploy_error
        self.deployed.append(json.loads(raw)["knobs"])
        self.restarts.append(restart)
        return self.real.get(target_id)

    def readiness(self, target_id: str) -> ReadinessView:
        return ReadinessView(
            state=self.readiness_state,  # type: ignore[arg-type]
            reason=self.readiness_reason,
            failure=self.readiness_failure,
        )

    def boot_probe(self, target_id: str, raw: bytes) -> BootProbeView:
        assert json.loads(raw) == {"tokens_per_request": 512.0}  # chat-short: 256 in + 256 out
        result = (
            None if self.boot_result is None else TuningBootResult.model_validate(self.boot_result)
        )
        return BootProbeView(readiness=self.readiness(target_id), result=result)

    def scale_down(self, target_id: str) -> None:
        self.scaled_down += 1

    def knob_args(self, target_id: str, knobs: Mapping[str, Any]) -> list[str]:
        """As servtuner vllm-args spells these two knobs."""
        spelled = {
            "vllm.tensor_parallel_size": "--tensor-parallel-size",
            "vllm.max_num_seqs": "--max-num-seqs",
        }
        return [f"{spelled[name]}={value}" for name, value in sorted(knobs.items())]


class Clock:
    def __init__(self) -> None:
        self.now = datetime(2026, 11, 23, 12, 0, tzinfo=UTC)

    def __call__(self) -> datetime:
        return self.now


@pytest.fixture
def runner() -> FakeRunner:
    return FakeRunner()


@pytest.fixture
def service(engine: Engine, runner: FakeRunner, data_dir: Path) -> Iterator[RunService]:
    run_service = build_service(engine, runner, data_dir)
    run_service.managed_targets = ManagedTargetService(
        run_service._repository,  # noqa: SLF001 - the test assembles the service by hand
        "servtuner-tune-qwen",
    )
    yield run_service
    run_service.stop()


def tuning(
    service: RunService,
    proposer: ScriptedProposer,
    clock: Clock | None = None,
    checks_users: bool = False,
) -> tuple[TuningService, ScriptedManaged]:
    managed = ScriptedManaged(service.managed_targets)
    service.tuning = TuningService(
        service._repository,  # noqa: SLF001
        service,
        managed,
        proposer,  # type: ignore[arg-type]
        lambda: [PRESET, SIZED_PRESET],
        None,
        clock or Clock(),
        checks_users=checks_users,
    )
    return service.tuning, managed


def new_session(service: RunService, **changes: Any) -> SessionCreate:
    target = service.managed_targets.create(json.dumps(TARGET).encode())
    body = {
        "managed_target_id": target.id,
        "preset": "chat-short@1",
        "slos": {"ttft_p95": "500ms"},
        "space": SPACE,
        "budget": {"max_runs": 20, "max_hours": 8},
    } | changes
    return SessionCreate.model_validate(body)


def finish_current(
    service: RunService, runner: FakeRunner, session_id: str, state: RunnerState
) -> str:
    run_id = service.tuning.get(session_id).step["current"]  # type: ignore[index]
    runner.finish(run_id, state, exit_code=0 if state is RunnerState.SUCCEEDED else 1)
    wait_until(lambda: service.get_run(run_id).status in ("succeeded", "failed"), "the run to end")  # type: ignore[union-attr]
    return str(run_id)


def test_a_session_boots_runs_with_a_retry_and_converges(
    service: RunService, runner: FakeRunner
) -> None:
    proposer = ScriptedProposer(propose(BOOT), propose(BOOT), propose(RUN), DONE)
    engine, managed = tuning(service, proposer)
    session = engine.create(new_session(service), any_knob=True)
    assert session.status == "running" and session.experiment.startswith("tune-qwen-")
    assert session.managed_target_name == "qwen"  # kept, so the session names it once it is deleted

    assert engine.tick(session.id).step["phase"] == "deploy"  # type: ignore[index]
    assert engine.tick(session.id).step["phase"] == "booting"  # type: ignore[index]
    assert managed.deployed == [{"vllm.tensor_parallel_size": 2}]
    assert engine.tick(session.id).step["waiting"] == "loading"  # type: ignore[index]
    managed.boot_result = {
        "knobs": BOOT["knobs"],
        "outcome": "feasible",
        "num_gpu_blocks": 8192,
        "c_kv": 256.0,
    }
    managed.readiness_state = "ready"
    row = engine.tick(session.id)
    assert row.step == {"phase": "propose"}
    assert row.boot_results == [managed.boot_result]

    assert engine.tick(session.id).step["proposed"]["config_id"] == "c-0000bbbb"  # type: ignore[index]
    assert proposer.calls[2] == ([], [managed.boot_result])
    engine.tick(session.id)  # deploy
    assert engine.tick(session.id).step["phase"] == "running"  # type: ignore[index]

    row = engine.tick(session.id)  # repeat 0 starts
    first = service.get_run(row.step["current"])  # type: ignore[index]
    spec = json.loads(first.spec_raw)  # type: ignore[union-attr]
    assert spec["labels"][SESSION_LABEL] == session.id.lower()
    assert spec["labels"]["servtuner.dev/tuning-ladder"] == "probe"
    # The target's page lists the session's runs by this label (ManagedTargetResource.run_labels).
    assert spec["labels"]["servtuner.managed-target"] == session.managed_target_id.lower()
    assert spec["knobs"] == RUN["knobs"]
    assert spec["workload"] == {"preset": "chat-short@1", "streaming": True}
    assert [stage["rate"] for stage in spec["load"]["stages"]] == [1, 2, 4]
    assert spec["target"]["endpoint"] == "http://qwen.servtuner-tune-qwen.svc:8000/v1"
    assert engine.tick(session.id).step["current"] == first.id  # type: ignore[index,union-attr]  # still running

    finish_current(service, runner, session.id, RunnerState.SUCCEEDED)
    assert engine.tick(session.id).step["repeat"] == 1  # type: ignore[index]
    engine.tick(session.id)  # repeat 1 starts
    failed = finish_current(service, runner, session.id, RunnerState.FAILED)
    assert engine.tick(session.id).step["retried"] is True  # type: ignore[index]
    engine.tick(session.id)  # the retry starts
    finish_current(service, runner, session.id, RunnerState.SUCCEEDED)
    row = engine.tick(session.id)
    assert row.step == {"phase": "propose"}
    assert row.runs_started == 3
    assert failed in row.history[-1]["run_ids"]
    # A retry, or a later step on the same configuration, never reuses a run's name.
    runs = [service.get_run(run_id) for run_id in row.history[-1]["run_ids"]]
    names = [json.loads(run.spec_raw)["name"] for run in runs if run is not None]
    assert len(set(names)) == 3, names

    row = engine.tick(session.id)
    assert row.status == "done"
    assert row.outcome["outcome"] == "converged"  # type: ignore[index]
    recommendation = row.outcome["recommendation"]  # type: ignore[index]
    assert recommendation["command"] == (
        "vllm serve Qwen/Qwen3-32B --max-num-seqs=128 --tensor-parallel-size=2"
    )
    assert recommendation["confirmed"] is True
    assert recommendation["evidence"]["confidence"] == "high"
    assert recommendation["measured_for"]["preset"] == "chat-short@1"
    assert [step["action"] for step in recommendation["winner_steps"]] == ["run"]
    assert recommendation["winner_steps"][0]["rationale"]["kind"] == "baseline"
    containers = recommendation["deployment_patch"]["spec"]["template"]["spec"]["containers"]
    assert containers[0]["args"] == recommendation["args"]
    # The scripted winner's runs (r1, r2) do not exist, so nothing is sized, and it says so.
    assert recommendation["resources"]["gpus"] == 2
    assert recommendation["resources"]["reason"].startswith("No run")
    assert recommendation["summary_markdown"].startswith("## Tuned configuration")
    assert len(proposer.calls[3][0]) == 2  # the two succeeded runs' bundles
    assert managed.scaled_down == 1
    # No bench binary here: the comparison cannot run, and the outcome says so.
    assert "pareto_error" in row.outcome  # type: ignore[operator]


def test_a_deploy_waits_for_a_run_someone_else_has_on_the_server(
    service: RunService, runner: FakeRunner
) -> None:
    engine, managed = tuning(service, ScriptedProposer(propose(BOOT), propose(BOOT)))
    session = engine.create(new_session(service), any_knob=True)
    endpoint = "http://qwen.servtuner-tune-qwen.svc:8000/v1"
    body = run_spec_bytes(name="theirs", target={**OPEN_TARGET, "endpoint": endpoint})
    theirs = service.create_run(body, any_secret=True)
    engine.tick(session.id)  # propose
    step = engine.tick(session.id).step
    assert step is not None and step["phase"] == "deploy" and managed.deployed == []
    assert step["waiting"] == "run theirs uses this server"
    runner.finish(theirs.id, RunnerState.SUCCEEDED, exit_code=0)
    wait_until(lambda: service.get_run(theirs.id).status == "succeeded", "their run to end")  # type: ignore[union-attr]
    assert engine.tick(session.id).step["phase"] == "booting"  # type: ignore[index]
    assert managed.deployed == [BOOT["knobs"]]


def test_one_session_at_a_time(service: RunService) -> None:
    engine, _ = tuning(service, ScriptedProposer(propose(BOOT), propose(BOOT)))
    first = engine.create(new_session(service), any_knob=True)
    with pytest.raises(SessionConflictError, match="one at a time"):
        engine.create(
            SessionCreate.model_validate(new_session_body(first.managed_target_id)), any_knob=True
        )


def test_cancel_cancels_the_running_run_before_freeing_the_gpu(
    service: RunService, runner: FakeRunner
) -> None:
    engine, managed = tuning(service, ScriptedProposer(propose(RUN), propose(RUN)))
    session = engine.create(
        new_session(service), any_knob=True
    )  # the first answer is create's dry run
    engine.tick(session.id)  # propose
    engine.tick(session.id)  # deploy
    managed.readiness_state = "ready"
    assert engine.tick(session.id).step["phase"] == "running"  # type: ignore[index]
    run_id = engine.tick(session.id).step["current"]  # type: ignore[index]
    row = engine.cancel(session.id)
    assert row.status == "cancelled"
    assert runner.cancelled == [run_id]
    assert service.get_run(run_id).status == "cancelled"  # type: ignore[union-attr]
    assert managed.scaled_down == 1


def test_manual_mode_waits_for_approval(service: RunService) -> None:
    engine, managed = tuning(service, ScriptedProposer(propose(BOOT), propose(BOOT)))
    session = engine.create(new_session(service, mode="manual"), any_knob=True)
    row = engine.tick(session.id)
    assert row.status == "awaiting_approval"
    assert (
        engine.tick(session.id).status == "awaiting_approval"
    )  # a tick does nothing while it waits
    assert managed.deployed == []
    assert engine.approve(session.id).step["phase"] == "deploy"  # type: ignore[index]
    engine.tick(session.id)
    assert managed.deployed == [BOOT["knobs"]]


def test_a_finished_session_carries_its_pareto_set(service: RunService) -> None:
    """servtuner compare over the session's experiment; its Pareto set lands in the outcome."""
    comparison = json.loads(example_bytes("comparison", "valid", "winner-with-repeats"))
    asked: list[tuple[str, ExperimentAnalyze]] = []

    def analyze(name: str, request: ExperimentAnalyze) -> ExperimentAnalysisResource:
        asked.append((name, request))
        return ExperimentAnalysisResource(
            id="01JANALYSIS000000000000000",
            experiment=name,
            created_at=datetime(2026, 11, 25, tzinfo=UTC),
            objective="slo_max_rps",
            run_ids=["r1"],
            comparison=Comparison.model_validate(comparison),
        )

    service.experiments.analyze = analyze  # type: ignore[method-assign]
    leader = {"config_id": "c-0000bbbb", "knobs": RUN["knobs"], "slo_max_rps": 12.0}
    engine, _ = tuning(service, ScriptedProposer(propose(BOOT), propose(RUN) | {"leader": leader}))
    session = engine.create(
        new_session(service, budget={"max_runs": 1, "max_hours": 8}), any_knob=True
    )
    row = engine.tick(session.id)
    assert asked == [(row.experiment, ExperimentAnalyze(objective=None))]
    assert row.outcome["comparison"] == {  # type: ignore[index]
        "analysis_id": "01JANALYSIS000000000000000",
        "objective": "slo_max_rps",
    }
    assert row.outcome["pareto"] == [  # type: ignore[index]
        {
            "knobs": {"bifrost.concurrency": 100},
            "run_ids": comparison["configurations"][0]["run_ids"],
            "objective_value": 210,
            "ttft_p95_seconds": 0.081,
        },
        {
            "knobs": {"bifrost.concurrency": 400},
            "run_ids": comparison["configurations"][1]["run_ids"],
            "objective_value": 330,
            "ttft_p95_seconds": 0.079,
        },
    ]


def test_a_session_reuses_an_earlier_sessions_evidence(service: RunService) -> None:
    """The earlier session's boots seed servtuner propose; a feasible boot must name every
    feasibility knob of the new space, an infeasible one always carries over."""
    clock = Clock()
    clock.now = datetime.now(UTC) + timedelta(hours=1)  # after the target's real creation time
    proposer = ScriptedProposer(*[propose(BOOT)] * 6)
    engine, _ = tuning(service, proposer, clock)
    first_body = new_session(service)
    first = engine.create(first_body, any_knob=True)
    engine.cancel(first.id)
    feasible = {"knobs": {"vllm.tensor_parallel_size": 2}, "outcome": "feasible", "c_kv": 40.0}
    infeasible = {"knobs": {"vllm.tensor_parallel_size": 4}, "outcome": "infeasible"}
    unnamed = {"knobs": {"vllm.max_num_seqs": 64}, "outcome": "feasible", "c_kv": 40.0}
    service._repository.update_tuning_session(  # noqa: SLF001 - the evidence a session left
        first.id, boot_results=[feasible, infeasible, unnamed]
    )
    clock.now += timedelta(minutes=5)
    reusing = first_body.model_copy(update={"reuse_from": [first.id]})
    second = engine.create(reusing, any_knob=True)
    assert second.boot_results == [feasible, infeasible]
    assert proposer.calls[-1] == ([], [feasible, infeasible]), "the dry run sees the evidence"

    other_slos = reusing.model_copy(update={"slos": {"ttft_p95": "1s"}})
    with pytest.raises(SessionConflictError, match="SLOs differ"):
        engine.create(other_slos, any_knob=True)
    engine.cancel(second.id)
    repository = service._repository  # noqa: SLF001 - the test rewrites what was stored
    repository.update_tuning_session(first.id, request=first.request | {"preset": "chat-long@1"})
    with pytest.raises(SessionConflictError, match="preset chat-long@1, not chat-short@1"):
        engine.create(reusing, any_knob=True)
    repository.update_tuning_session(first.id, request=first.request)
    repository.update_managed_target(  # an edit after the session started
        first.managed_target_id, updated_at=clock.now + timedelta(minutes=1)
    )
    with pytest.raises(SessionConflictError, match="edited since it started"):
        engine.create(reusing, any_knob=True)


def test_a_reusing_session_proposes_from_the_earlier_runs_too(
    service: RunService, runner: FakeRunner
) -> None:
    clock = Clock()
    clock.now = datetime.now(UTC) + timedelta(hours=1)
    proposer = ScriptedProposer(*[propose(BOOT)] * 4)
    engine, _ = tuning(service, proposer, clock)
    first_body = new_session(service)
    first = engine.create(first_body, any_knob=True)
    engine.cancel(first.id)
    earlier = service.create_run(
        run_spec_bytes(labels={SESSION_LABEL: first.id.lower()}), any_secret=True
    )
    runner.finish(earlier.id, RunnerState.SUCCEEDED, exit_code=0)
    wait_until(lambda: service.get_run(earlier.id).status == "succeeded", "the run to end")  # type: ignore[union-attr]
    clock.now += timedelta(minutes=5)
    second = engine.create(first_body.model_copy(update={"reuse_from": [first.id]}), any_knob=True)
    earlier_bundle = service.bundle_key(service.get_run(earlier.id))  # type: ignore[arg-type]
    assert proposer.calls[-1][0] == [earlier_bundle], "the dry run sees the earlier run"
    engine.tick(second.id)  # propose
    assert proposer.calls[-1][0] == [earlier_bundle], "and so does every proposal"


def test_a_host_session_is_reused_only_on_the_same_vllm(service: RunService) -> None:
    """A host's vLLM can change without its target changing, so the earlier boots' recorded
    version must equal what the host's launcher reports now."""
    clock = Clock()
    clock.now = datetime.now(UTC) + timedelta(hours=1)
    engine, managed = tuning(service, ScriptedProposer(*[propose(BOOT)] * 6), clock)
    host = service.managed_targets.create(json.dumps(HOST_TARGET).encode())
    body = SessionCreate.model_validate(new_session_body(host.id) | {"space": HOST_SPACE})
    first = engine.create(body, any_knob=True)
    engine.cancel(first.id)
    reusing = body.model_copy(update={"reuse_from": [first.id]})
    with pytest.raises(SessionConflictError, match="recorded no vLLM version"):
        engine.create(reusing, any_knob=True)

    boots = [
        {"knobs": {"vllm.max_num_seqs": 32}, "outcome": "feasible", "vllm_version": "0.33.0"},
        {"knobs": {"vllm.max_num_seqs": 512}, "outcome": "infeasible"},
    ]
    service._repository.update_tuning_session(first.id, boot_results=boots)  # noqa: SLF001
    with pytest.raises(SessionConflictError, match="ran vLLM 0.33.0; the host now has 0.34.0"):
        engine.create(reusing, any_knob=True)
    managed.vllm_version = None
    with pytest.raises(SessionConflictError, match="did not report its vLLM version"):
        engine.create(reusing, any_knob=True)
    managed.vllm_version = "0.33.0"
    assert engine.create(reusing, any_knob=True).boot_results == boots


def test_the_budget_ends_the_session_with_the_leader(service: RunService) -> None:
    leader = {"config_id": "c-0000bbbb", "knobs": RUN["knobs"], "slo_max_rps": 12.0}
    over = propose(RUN) | {"leader": leader}
    engine, managed = tuning(service, ScriptedProposer(propose(BOOT), over))
    session = engine.create(
        new_session(service, budget={"max_runs": 1, "max_hours": 8}), any_knob=True
    )
    row = engine.tick(session.id)
    assert row.status == "done"
    assert row.outcome["outcome"] == "budget"  # type: ignore[index]
    assert row.outcome["leader"] == leader  # type: ignore[index]
    assert row.outcome["recommendation"]["confirmed"] is False  # type: ignore[index]
    assert managed.scaled_down == 1


def test_an_infeasible_run_step_becomes_a_boot_result(service: RunService) -> None:
    engine, managed = tuning(service, ScriptedProposer(propose(BOOT), propose(RUN)))
    session = engine.create(new_session(service), any_knob=True)
    engine.tick(session.id)
    engine.tick(session.id)
    managed.readiness_state, managed.readiness_reason = "infeasible", "no-kv-blocks: no memory"
    row = engine.tick(session.id)
    assert row.boot_results == [
        {"knobs": RUN["knobs"], "outcome": "infeasible", "reason": "no-kv-blocks: no memory"}
    ]
    assert row.step == {"phase": "propose"} and row.status == "running"


def fail_the_run_twice(
    service: RunService, runner: FakeRunner, engine: TuningService, session_id: str
) -> TuningSessionRow:
    """From a new session to the tick after its first configuration's run and retry failed."""
    for _ in range(4):  # propose, deploy, boot, run
        engine.tick(session_id)
    finish_current(service, runner, session_id, RunnerState.FAILED)
    engine.tick(session_id)
    engine.tick(session_id)  # the retry
    finish_current(service, runner, session_id, RunnerState.FAILED)
    return engine.tick(session_id)


def test_a_configuration_whose_runs_all_fail_is_ruled_out_in_its_session_only(
    service: RunService, runner: FakeRunner
) -> None:
    once = {**RUN, "repeats": 1}
    clock = Clock()
    clock.now = datetime.now(UTC) + timedelta(hours=1)  # after the target's real creation time
    engine, managed = tuning(service, ScriptedProposer(*[propose(BOOT), propose(once)] * 2), clock)
    managed.readiness_state = "ready"
    body = new_session(service)
    session = engine.create(body, any_knob=True)
    row = fail_the_run_twice(service, runner, engine, session.id)
    assert row.step == {"phase": "propose"} and row.status == "running"
    (result,) = row.boot_results
    assert (result["knobs"], result["outcome"]) == (RUN["knobs"], "infeasible")
    assert result["reason"].startswith("its runs failed: ")
    assert len(row.history[-1]["run_ids"]) == 2

    engine.cancel(session.id)
    again = body.model_copy(update={"reuse_from": [session.id]})
    assert engine.create(again, any_knob=True).boot_results == []


def test_a_server_that_fails_with_no_knob_set_ends_the_session(
    service: RunService, runner: FakeRunner
) -> None:
    bare: dict[str, Any] = {**RUN, "repeats": 1, "knobs": {}}
    engine, managed = tuning(service, ScriptedProposer(propose(BOOT), propose(bare)))
    managed.readiness_state = "ready"
    session = engine.create(new_session(service), any_knob=True)
    row = fail_the_run_twice(service, runner, engine, session.id)
    assert row.status == "failed" and row.boot_results == []
    assert row.outcome["reason"].startswith("its runs failed: ")  # type: ignore[index]


@pytest.mark.parametrize("proposed", [BOOT, RUN], ids=["boot_probe", "run"])
def test_a_transient_boot_is_booted_once_more_then_recorded_infeasible(
    service: RunService, proposed: dict[str, Any]
) -> None:
    """A boot another process disturbed (an inflated CUDA graph figure) is no result: the session
    restarts the same knobs once; failing so again, it is recorded as infeasible."""
    engine, managed = tuning(service, ScriptedProposer(propose(BOOT), propose(proposed)))
    session = engine.create(new_session(service), any_knob=True)
    engine.tick(session.id)  # propose
    engine.tick(session.id)  # deploy
    reason = "cuda-graph-memory-inflated: vLLM's memory profile likely counted"
    managed.readiness_state, managed.readiness_reason = "failed", reason
    managed.readiness_failure = BootFailureView(
        kind="transient", rule="cuda-graph-memory-inflated", message=reason, excerpt=[]
    )
    row = engine.tick(session.id)
    assert row.status == "running" and row.boot_results == []
    assert managed.deployed == [proposed["knobs"]] * 2 and managed.restarts == [False, True]
    assert row.step["phase"] == "booting" and row.step["boot_retried"] is True  # type: ignore[index]
    row = engine.tick(session.id)
    assert row.boot_results == [
        {"knobs": proposed["knobs"], "outcome": "infeasible", "reason": reason}
    ]
    assert row.step == {"phase": "propose"} and row.status == "running"
    assert len(managed.deployed) == 2, "one retry only"


def test_a_transient_boot_that_boots_on_its_retry_runs(service: RunService) -> None:
    engine, managed = tuning(service, ScriptedProposer(propose(BOOT), propose(RUN)))
    session = engine.create(new_session(service), any_knob=True)
    engine.tick(session.id)
    engine.tick(session.id)
    managed.readiness_state, managed.readiness_reason = "failed", "inflated"
    managed.readiness_failure = BootFailureView(
        kind="transient", rule="cuda-graph-memory-inflated", message="inflated", excerpt=[]
    )
    engine.tick(session.id)
    managed.readiness_state, managed.readiness_failure = "ready", None
    row = engine.tick(session.id)
    assert row.boot_results == [] and row.step["phase"] == "running"  # type: ignore[index]


def test_a_failed_deploy_or_a_stuck_one_fails_the_session(service: RunService) -> None:
    clock = Clock()
    engine, managed = tuning(service, ScriptedProposer(propose(BOOT), propose(RUN)), clock)
    session = engine.create(new_session(service), any_knob=True)
    engine.tick(session.id)
    engine.tick(session.id)
    clock.now += timedelta(minutes=46)
    row = engine.tick(session.id)
    assert row.status == "failed" and "not ready after 45 min" in row.outcome["reason"]  # type: ignore[index]
    assert managed.scaled_down == 1


def test_an_install_that_cannot_deploy_refuses_the_session(service: RunService) -> None:
    engine, managed = tuning(service, ScriptedProposer(DONE))
    managed.unavailable = "This install can't deploy servers on Kubernetes"
    with pytest.raises(SessionConflictError, match="can't deploy servers on Kubernetes"):
        engine.create(new_session(service), any_knob=True)


def test_repeated_errors_fail_the_session_and_cancel_frees_the_gpu(service: RunService) -> None:
    engine, managed = tuning(service, ScriptedProposer(propose(BOOT), propose(BOOT), propose(BOOT)))
    session = engine.create(new_session(service), any_knob=True)
    engine.tick(session.id)
    managed.deploy_error = RuntimeError("the API server is down")
    for _ in range(4):
        assert engine.tick(session.id).status == "running"
    row = engine.tick(session.id)
    assert row.status == "failed" and "failed 5 times in a row" in row.outcome["reason"]  # type: ignore[index]

    second = engine.create(
        SessionCreate.model_validate(new_session_body(row.managed_target_id)), any_knob=True
    )
    cancelled = engine.cancel(second.id)
    assert cancelled.status == "cancelled" and managed.scaled_down == 2
    with pytest.raises(SessionConflictError):
        engine.cancel(second.id)


def new_session_body(target_id: str) -> dict[str, Any]:
    return {
        "managed_target_id": target_id,
        "preset": "chat-short@1",
        "slos": {"ttft_p95": "500ms"},
        "space": SPACE,
        "budget": {"max_runs": 20, "max_hours": 8},
    }


def test_the_api_starts_lists_and_cancels_sessions(service: RunService) -> None:
    engine, _ = tuning(service, ScriptedProposer(propose(BOOT), propose(BOOT)))
    target = service.managed_targets.create(json.dumps(TARGET).encode())
    with TestClient(create_app(lambda: service)) as client:
        created = client.post("/tuning-sessions", json=new_session_body(target.id))
        assert created.status_code == 201, created.text
        session = created.json()
        assert session["status"] == "running" and session["step"] == {"phase": "propose"}
        assert client.post("/tuning-sessions", json=new_session_body(target.id)).status_code == 409
        assert [s["id"] for s in client.get("/tuning-sessions").json()] == [session["id"]]
        assert (
            client.get(f"/tuning-sessions/{session['id']}").json()["experiment"]
            == session["experiment"]
        )
        assert client.post(f"/tuning-sessions/{session['id']}/approve").status_code == 409
        assert (
            client.post(f"/tuning-sessions/{session['id']}/cancel").json()["status"] == "cancelled"
        )
        assert client.get("/tuning-sessions/nope").status_code == 404
        bad = new_session_body(target.id) | {"preset": "chat-tiny"}
        assert client.post("/tuning-sessions", json=bad).status_code == 422
        # A stage duration or warmup that isn't a Go duration is refused at creation.
        for field in ("stage_duration", "warmup"):
            untimed = new_session_body(target.id) | {field: "30"}
            assert client.post("/tuning-sessions", json=untimed).status_code == 422


def test_a_users_changes_to_a_target_wait_for_its_session(service: RunService) -> None:
    """Deploy, scale-down, edit and delete would pull the target out from under the session."""
    tuning(service, ScriptedProposer(propose(BOOT)))
    target = service.managed_targets.create(json.dumps(TARGET).encode())
    route = f"/managed-targets/{target.id}"
    with TestClient(create_app(lambda: service)) as client:
        session = client.post("/tuning-sessions", json=new_session_body(target.id)).json()
        refused = [
            client.post(f"{route}/deploy", json={"knobs": {}}),
            client.post(f"{route}/scale-down"),
            client.put(route, json=TARGET),
            client.delete(route),
        ]
        assert [response.status_code for response in refused] == [409] * 4
        assert session["id"] in refused[0].json()["detail"]
        client.post(f"/tuning-sessions/{session['id']}/cancel")
        assert client.put(route, json=TARGET).status_code == 200
        assert client.delete(route).status_code == 204


def test_the_real_bench_propose_starts_with_boot_probes(bench_binary: Path, data_dir: Path) -> None:
    """The Proposer and servtuner propose agree on the inputs and the proposal's shape."""
    from servtuner_api.bundles import FileBundleStore
    from servtuner_api.tuning.proposer import Proposer

    proposal = Proposer(bench_binary, FileBundleStore(data_dir)).propose(SPACE, [], [])
    assert proposal["status"] == "propose"
    assert {p["action"] for p in proposal["proposals"]} == {"boot_probe"}
    assert {p["knobs"]["vllm.tensor_parallel_size"] for p in proposal["proposals"]} == {1, 2}


def test_a_space_ranks_by_an_objective_the_targets_runs_can_compute() -> None:
    """A host without hardware ranks by slo_max_rps; a per-GPU or cost objective it
    cannot compute is refused before the first run."""
    knobs = [{"name": "vllm.max_num_seqs", "tier": "scheduler", "min": 16, "max": 256}]
    bare_host = ["slo_max_rps", "p95_ttft_at_target_rps"]
    assert checked_space({"knobs": knobs}, bare_host) == {
        "knobs": knobs,
        "objective": "slo_max_rps",
    }
    kept = checked_space({"knobs": knobs, "objective": "p95_ttft_at_target_rps"}, bare_host)
    assert kept["objective"] == "p95_ttft_at_target_rps"
    with pytest.raises(
        SessionConflictError, match="can rank by slo_max_rps, p95_ttft_at_target_rps"
    ):
        checked_space({"knobs": knobs, "objective": "slo_rps_per_gpu"}, bare_host)


def test_the_outcome_says_how_far_tuning_moved_the_objective() -> None:
    from servtuner_api.tuning.outcome import _progress

    winner = {"config_id": "c-0000cccc", "knobs": {"vllm.max_num_seqs": 512}}
    history = [BOOT, {**RUN, "run_ids": ["01R"]}, {**RUN, **winner, "run_ids": ["01S"]}]
    row = type("Row", (), {"history": history})()

    def configuration(
        knobs: dict[str, Any], runs: list[str], value: float, lower: bool = False
    ) -> dict[str, Any]:
        estimate = {"value": value, "is_lower_bound": lower}
        return {
            "knobs": knobs,
            "run_ids": runs,
            "objectives": [{"objective": "slo_max_rps", "estimate": estimate}],
        }

    comparison = {
        "configurations": [
            # Found by the session's runs: the experiment's comparison may add knobs of its own.
            configuration({"vllm.max_num_seqs": 512.0, "kv_offload": "lmcache"}, ["01S"], 24.4),
            # A session's baseline is usually listed but not ranked (only a probe run): still read.
            configuration({**RUN["knobs"], "kv_offload": "none"}, ["01R"], 4.7, lower=True)
            | {"unranked_reason": "no run on the session's full ladder"},
        ]
    }
    progress = _progress(row, {"winner": winner}, comparison, "slo_max_rps")  # type: ignore[arg-type]
    assert progress == {
        "progress": {
            "objective": "slo_max_rps",
            "reached": {"value": 24.4, "is_lower_bound": False},
            "baseline": {"config_id": "c-0000bbbb", "value": 4.7, "is_lower_bound": True},
        }
    }
    # The answer is the baseline itself: reached, and nothing to compare it with.
    first = {"config_id": RUN["config_id"], "knobs": RUN["knobs"]}
    alone = _progress(row, {"leader": first}, comparison, "slo_max_rps")  # type: ignore[arg-type]
    assert alone == {
        "progress": {"objective": "slo_max_rps", "reached": {"value": 4.7, "is_lower_bound": True}}
    }
    # No run with runs yet, or no figure for the objective: nothing to say.
    unrun = type("Row", (), {"history": [BOOT, RUN]})()
    assert _progress(unrun, {"winner": winner}, comparison, "slo_max_rps") == {}  # type: ignore[arg-type]
    assert _progress(row, {"winner": winner}, comparison, "slo_rps_per_gpu") == {}  # type: ignore[arg-type]


def test_kv_offload_and_lmcache_knobs_go_together(service: RunService) -> None:
    engine, _ = tuning(service, ScriptedProposer(propose(BOOT), propose(BOOT)))
    offload = {"memory_tier_gb": 2, "api_key": {"name": "lmcache-key", "key": "token"}}
    with_offload = service.managed_targets.create(
        json.dumps({**TARGET, "spec": {**TARGET["spec"], "kv_offload": offload}}).encode()
    )
    lmcache_knob = {"name": "lmcache.l1_size_gb", "tier": "scheduler", "min": 4, "max": 32}
    tuning_lmcache = {**SPACE, "knobs": [*SPACE["knobs"], lmcache_knob]}
    # A Kubernetes target with kv_offload is tuned, with LMCache's knobs or without them.
    body = new_session_body(with_offload.id)
    first = engine.create(
        SessionCreate.model_validate({**body, "space": tuning_lmcache}), any_knob=True
    )
    engine.cancel(first.id)
    assert engine.create(SessionCreate.model_validate(body), any_knob=True).id  # without them
    # LMCache's knobs need a target that runs LMCache.
    plain = service.managed_targets.create(json.dumps({**TARGET, "name": "plain"}).encode())
    with pytest.raises(SessionConflictError, match=r"tunes LMCache \(lmcache.l1_size_gb\)"):
        engine.create(
            SessionCreate.model_validate({**new_session_body(plain.id), "space": tuning_lmcache}),
            any_knob=True,
        )


def test_lmcache_knobs_in_base_count_and_a_malformed_space_is_not_a_crash() -> None:
    from servtuner_api.managed_targets.kv_offload import kv_offload_session_problem
    from servtuner_api.managed_targets.spec import ManagedTargetSpec

    plain = ManagedTargetSpec.model_validate(TARGET["spec"])
    in_base = {**SPACE, "base": {"lmcache.chunk_size": 128}}
    assert "lmcache.chunk_size" in (kv_offload_session_problem(plain, in_base) or "")
    offload_ab = {
        "knobs": [{"name": "kv_offload", "tier": "structural", "values": ["lmcache", "none"]}]
    }
    assert "kv_offload" in (kv_offload_session_problem(plain, offload_ab) or "")
    # servtuner propose refuses these later, with its reason; here they are no LMCache knobs.
    for malformed in ({"base": ["x"]}, {"base": "x"}, {"knobs": 5}, {"knobs": ["x", 5]}):
        assert kv_offload_session_problem(plain, malformed) is None


def test_a_host_target_with_kv_offload_is_tuned_only_with_lmcaches_key() -> None:
    from servtuner_api.managed_targets.fields import SecretKeyRef
    from servtuner_api.managed_targets.kv_offload import (
        KV_OFFLOAD_NOT_TUNED_ON_HOST,
        kv_offload_session_problem,
    )
    from servtuner_api.managed_targets.spec import HostTargetSpec

    host = HostTargetSpec.model_validate(
        {
            "placement": "host",
            "launcher_url": "http://gpu-host.example:9123",
            "endpoint": "http://gpu-host.example:8000/v1",
            "model": "m",
            "metrics": {"job": "servtuner-external", "pod": "gpu-host"},
            "kv_offload": {"memory_tier_gb": 2},
        }
    )
    assert kv_offload_session_problem(host, SPACE) == KV_OFFLOAD_NOT_TUNED_ON_HOST
    assert kv_offload_session_problem(host.model_copy(update={"kv_offload": None}), SPACE) is None
    # With the key, the frontend opens on the host's network and the runs can read it.
    assert host.kv_offload is not None
    keyed = host.kv_offload.model_copy(
        update={"api_key": SecretKeyRef(name="servtuner-managed-01t-lmcache-api-key", key="token")}
    )
    assert kv_offload_session_problem(host.model_copy(update={"kv_offload": keyed}), SPACE) is None


def test_a_run_with_kv_offload_off_names_no_frontend() -> None:
    from servtuner_api.tuning.run_specs import _target_for

    target = {"type": "vllm", "kv_offload": {"type": "lmcache", "endpoint": "http://x:8080"}}
    assert "kv_offload" not in _target_for(target, {"knobs": {"kv_offload": "none"}})
    assert _target_for(target, {"knobs": {"kv_offload": "lmcache"}}) == target
    assert _target_for(target, {"knobs": {}}) == target


FEASIBLE_BOOT = {
    "knobs": BOOT["knobs"],
    "outcome": "feasible",
    "num_gpu_blocks": 8192,
    "c_kv": 256.0,
}


def start_run(engine: TuningService, session_id: str) -> dict[str, Any]:
    """Tick a session whose next proposal is RUN until its first run starts: its RunSpec."""
    engine.tick(session_id)  # propose
    engine.tick(session_id)  # deploy
    assert engine.tick(session_id).step["phase"] == "running"  # type: ignore[index]
    row = engine.tick(session_id)
    run = engine._runs.get_run(row.step["current"])  # type: ignore[index]  # noqa: SLF001
    return json.loads(run.spec_raw)  # type: ignore[no-any-return,union-attr]


def test_a_sized_presets_pool_is_fixed_from_the_largest_boot(
    service: RunService, runner: FakeRunner
) -> None:
    """The session's largest feasible boot measured c_kv 256 at 512 tokens a request: a GPU cache
    of 131072 tokens, so the pool overflows every configuration booted. Every run sizes the
    pool against it, and the request keeps it."""
    proposer = ScriptedProposer(propose(RUN), propose(RUN))
    engine, managed = tuning(service, proposer)
    session = engine.create(new_session(service, preset="prefix-overflow@1"), any_knob=True)
    service._repository.update_tuning_session(  # noqa: SLF001 - a boot the session already has
        session.id,
        boot_results=[
            {"knobs": {"vllm.tensor_parallel_size": 1}, "outcome": "infeasible"},
            FEASIBLE_BOOT | {"c_kv": 128.0},
            FEASIBLE_BOOT,
        ],
    )
    managed.readiness_state = "ready"
    spec = start_run(engine, session.id)
    assert spec["workload"] == {
        "preset": "prefix-overflow@1",
        "streaming": True,
        "pool": {"kv_capacity_tokens": 131072},
    }
    assert engine.get(session.id).request["pool"] == {
        "groups": None,
        "kv_capacity_tokens": 131072,
        "overflow_factor": None,
    }
    finish_current(service, runner, session.id, RunnerState.SUCCEEDED)
    engine.tick(session.id)
    row = engine.tick(session.id)  # the second repeat starts
    second = service.get_run(row.step["current"])  # type: ignore[index]
    assert json.loads(second.spec_raw)["workload"] == spec["workload"]  # type: ignore[union-attr]


def test_without_a_boot_the_pool_comes_from_probing_the_first_run(service: RunService) -> None:
    proposer = ScriptedProposer(propose(RUN), propose(RUN))
    engine, managed = tuning(service, proposer)
    session = engine.create(new_session(service, preset="prefix-overflow@1"), any_knob=True)
    managed.readiness_state = "ready"
    managed.boot_result = FEASIBLE_BOOT | {"c_kv": 64.0}
    spec = start_run(engine, session.id)
    assert spec["workload"]["pool"] == {"kv_capacity_tokens": 32768}
    assert engine.get(session.id).boot_results == [], "the probe sized the pool, it is no boot"


def test_a_sized_preset_without_a_capacity_fails_the_session(service: RunService) -> None:
    proposer = ScriptedProposer(propose(RUN), propose(RUN))
    engine, managed = tuning(service, proposer)
    session = engine.create(new_session(service, preset="prefix-overflow@1"), any_knob=True)
    managed.readiness_state = "ready"
    managed.boot_result = {"knobs": BOOT["knobs"], "outcome": "feasible"}  # no c_kv
    engine.tick(session.id)
    engine.tick(session.id)
    row = engine.tick(session.id)
    assert row.status == "failed"
    assert "no boot measured one" in row.outcome["reason"]  # type: ignore[index]


def test_an_unsized_session_names_no_pool(service: RunService) -> None:
    proposer = ScriptedProposer(propose(RUN), propose(RUN))
    engine, managed = tuning(service, proposer)
    session = engine.create(new_session(service), any_knob=True)
    managed.readiness_state = "ready"
    assert "pool" not in start_run(engine, session.id)["workload"]
    engine.cancel(session.id)
    named = SessionCreate.model_validate(session.request | {"pool": {"kv_capacity_tokens": 1000}})
    with pytest.raises(SessionConflictError, match="sizes its pool itself"):
        engine.create(named, any_knob=True)


def test_a_probe_that_finds_the_target_not_ready_waits(service: RunService) -> None:
    """readiness said ready, then the probe's own poll did not (a restart between them): the
    session waits for the next tick instead of failing."""
    proposer = ScriptedProposer(propose(RUN), propose(RUN))
    engine, managed = tuning(service, proposer)
    session = engine.create(new_session(service, preset="prefix-overflow@1"), any_knob=True)
    managed.readiness_state = "ready"
    engine.tick(session.id)
    engine.tick(session.id)
    row = engine.tick(session.id)  # boot_result is None: the probe saw no finished boot
    assert row.status == "running" and row.step["waiting"] == "sizing the pool"  # type: ignore[index]
    managed.boot_result = FEASIBLE_BOOT
    assert engine.tick(session.id).step["phase"] == "running"  # type: ignore[index]


def test_a_reusing_session_runs_the_pool_the_reused_runs_measured(service: RunService) -> None:
    """A session reusing others takes the pool they fixed (one that never ran fixed none);
    sessions that fixed different pools cannot both be reused."""
    clock = Clock()
    clock.now = datetime.now(UTC) + timedelta(hours=1)
    engine, _ = tuning(service, ScriptedProposer(*[propose(RUN)] * 8), clock)
    body = new_session(service, preset="prefix-overflow@1")
    sessions = []
    for pool in (None, {"kv_capacity_tokens": 5000}, {"kv_capacity_tokens": 6000}):
        session = engine.create(body, any_knob=True)
        engine.cancel(session.id)
        service._repository.update_tuning_session(  # noqa: SLF001 - the pool its runs fixed
            session.id, request=session.request | {"pool": pool}
        )
        sessions.append(session.id)
    never_ran, sized, other = sessions
    clock.now += timedelta(minutes=5)
    reusing = engine.create(
        body.model_copy(update={"reuse_from": [never_ran, sized]}), any_knob=True
    )
    assert reusing.request["pool"]["kv_capacity_tokens"] == 5000
    engine.cancel(reusing.id)
    with pytest.raises(SessionConflictError, match=f"cannot reuse session {other}: .*differently"):
        engine.create(body.model_copy(update={"reuse_from": [sized, other]}), any_knob=True)


def test_the_answer_names_the_pool_it_measured() -> None:
    assert pool_phrase({"kv_capacity_tokens": 131072, "groups": None}) == (
        "pool sized to a 131,072-token KV cache"
    )
    assert pool_phrase({"groups": 64}) == "64 prefix groups"


def cancel_during(engine: TuningService, session_id: str, owner: Any, method: str) -> None:
    """Make the next call of ``owner.method`` find the session cancelled, as a request on another
    thread does while a tick is in that call."""
    real = getattr(owner, method)

    def cancelled_first(*args: Any, **kwargs: Any) -> Any:
        setattr(owner, method, real)
        assert engine.cancel(session_id).status == "cancelled"
        return real(*args, **kwargs)

    setattr(owner, method, cancelled_first)


def test_a_cancel_while_a_tick_proposes_stands(service: RunService) -> None:
    proposer = ScriptedProposer(propose(RUN), propose(RUN))
    engine, managed = tuning(service, proposer)
    session = engine.create(new_session(service), any_knob=True)
    cancel_during(engine, session.id, proposer, "propose")
    row = engine.tick(session.id)
    assert (row.status, row.step) == ("cancelled", None)
    assert engine.tick(session.id).status == "cancelled"
    assert managed.deployed == []


def test_a_cancel_while_a_tick_deploys_frees_the_gpu(service: RunService) -> None:
    engine, managed = tuning(service, ScriptedProposer(propose(RUN), propose(RUN)))
    session = engine.create(new_session(service), any_knob=True)
    engine.tick(session.id)  # propose
    cancel_during(engine, session.id, managed, "deploy")
    row = engine.tick(session.id)
    assert (row.status, row.step) == ("cancelled", None)
    assert len(managed.deployed) == 1
    assert managed.scaled_down == 2  # by the cancel, and again after the deploy it overlapped


def test_a_cancel_while_a_tick_starts_a_run_cancels_that_run(
    service: RunService, runner: FakeRunner
) -> None:
    engine, managed = tuning(service, ScriptedProposer(propose(RUN), propose(RUN)))
    session = engine.create(new_session(service), any_knob=True)
    engine.tick(session.id)  # propose
    engine.tick(session.id)  # deploy
    managed.readiness_state = "ready"
    engine.tick(session.id)
    cancel_during(engine, session.id, service, "create_run")
    assert engine.tick(session.id).status == "cancelled"
    (run_id,) = runner.requests
    assert service.get_run(run_id).status == "cancelled"  # type: ignore[union-attr]


def test_a_cancelled_session_says_when_its_server_could_not_be_stopped(
    service: RunService, monkeypatch: pytest.MonkeyPatch
) -> None:
    engine, managed = tuning(service, ScriptedProposer(propose(RUN)))
    session = engine.create(new_session(service), any_knob=True)

    def refuse(target_id: str) -> None:
        raise RuntimeError("the API server is down")

    monkeypatch.setattr(managed, "scale_down", refuse)
    row = engine.cancel(session.id)
    assert row.status == "cancelled"
    assert row.outcome == {"reason": "cancelled", "scale_down_error": "the API server is down"}


def test_a_tick_that_outlasts_its_cancel_leaves_a_newer_sessions_server(
    service: RunService,
) -> None:
    engine, managed = tuning(service, ScriptedProposer(*[propose(RUN)] * 4))
    first = engine.create(new_session(service), any_knob=True)
    engine.tick(first.id)  # propose
    deploy = managed.deploy

    def overtaken(*args: Any, **kwargs: Any) -> Any:
        managed.deploy = deploy  # type: ignore[method-assign]
        engine.cancel(first.id)
        engine.create(
            SessionCreate.model_validate(new_session_body(first.managed_target_id)), any_knob=True
        )
        return deploy(*args, **kwargs)

    managed.deploy = overtaken  # type: ignore[method-assign]
    assert engine.tick(first.id).status == "cancelled"
    assert managed.scaled_down == 1  # by the cancel, before the newer session


def test_an_ended_session_frees_the_gpu_when_a_run_cannot_be_cancelled(
    service: RunService, monkeypatch: pytest.MonkeyPatch
) -> None:
    engine, managed = tuning(service, ScriptedProposer(propose(RUN), propose(RUN)))
    session = engine.create(new_session(service), any_knob=True)
    engine.tick(session.id)  # propose
    engine.tick(session.id)  # deploy
    managed.readiness_state = "ready"
    engine.tick(session.id)
    cancel_during(engine, session.id, service, "create_run")
    down = Mock(side_effect=RuntimeError("the API server is down"))
    monkeypatch.setattr(service, "cancel_run", down)
    with pytest.raises(RuntimeError):
        engine.tick(session.id)
    assert managed.scaled_down == 2  # by the cancel, and after the run it could not stop


def test_an_operators_session_is_held_to_performance_knobs(
    service: RunService, bench_binary: Path
) -> None:
    service._validator = SpecValidator(bench_binary)  # noqa: SLF001 - the real knob catalog
    engine, managed = tuning(service, ScriptedProposer(propose(BOOT), propose(BOOT)))
    body = new_session(service)
    plugin = {**SPACE, "base": {"vllm.tool_parser_plugin": "/tmp/plugin.py"}}
    with pytest.raises(TargetInputError, match="only an admin can set vllm.tool_parser_plugin"):
        engine.create(body.model_copy(update={"space": plugin}), any_knob=False)
    assert service.tuning.list_sessions() == [] and managed.deployed == []
    assert engine.create(body, any_knob=False).status == "running"


def test_a_deploy_checks_the_knobs_again(service: RunService, bench_binary: Path) -> None:
    """A proposal takes knobs from its evidence too, so what the space names is not all of them."""
    service._validator = SpecValidator(bench_binary)  # noqa: SLF001 - the real knob catalog
    loaded = {**BOOT, "knobs": {**BOOT["knobs"], "vllm.tokenizer": "other/repo"}}
    proposer = ScriptedProposer(propose(BOOT), propose(loaded))
    engine, managed = tuning(service, proposer, checks_users=True)
    session = engine.create(new_session(service), any_knob=False)
    engine.tick(session.id)  # propose
    ended = engine.tick(session.id)  # deploy
    assert ended.status == "failed" and managed.deployed == []
    assert "only an admin can set vllm.tokenizer" in ended.outcome["reason"]  # type: ignore[index]


@pytest.mark.parametrize("forged", [{"author": "op"}, {"labels": {SCHEDULE_LABEL: "s"}}])
def test_a_run_with_a_sessions_label_is_no_evidence(
    service: RunService, runner: FakeRunner, forged: dict[str, Any]
) -> None:
    """Anyone who may create a run or a schedule can write the label."""
    proposer = ScriptedProposer(*[propose(BOOT)] * 2)
    engine, _ = tuning(service, proposer)
    body = new_session(service)
    session = engine.create(body, any_knob=True)
    labels = {SESSION_LABEL: session.id.lower(), **forged.get("labels", {})}
    token = acting_user_id.set(forged.get("author"))
    try:
        run = service.create_run(run_spec_bytes(labels=labels), any_secret=True)
    finally:
        acting_user_id.reset(token)
    runner.finish(run.id, RunnerState.SUCCEEDED, exit_code=0)
    wait_until(lambda: service.get_run(run.id).status == "succeeded", "the run to end")  # type: ignore[union-attr]
    engine.tick(session.id)  # propose
    assert proposer.calls[-1][0] == []


@pytest.mark.parametrize(("role", "any_knob"), [(Role.OPERATOR, False), (Role.ADMIN, True)])
def test_only_an_admin_starts_a_session_with_any_knob(
    engine: Engine,
    data_dir: Path,
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    role: Role,
    any_knob: bool,
) -> None:
    create = Mock(side_effect=SessionConflictError("seen"))
    monkeypatch.setattr(TuningService, "create", create)
    with auth_app(engine, data_dir, auth_settings(tmp_path)) as app:
        app.add_user("root", Role.ADMIN)  # setup is over once there is an admin
        app.add_user("someone", role)
        client = app.login("someone")
        assert client.post("/tuning-sessions", json=new_session_body("x")).status_code == 409
    assert create.call_args.kwargs == {"any_knob": any_knob}
