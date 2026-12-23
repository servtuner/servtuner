"""The tuning state machine: one transition per tick, stored, so a restarted api resumes."""

from __future__ import annotations

import json
import logging
from collections.abc import Callable, Mapping
from datetime import UTC, datetime
from typing import Any

from servtuner_api.auth.authorship import author_may
from servtuner_api.auth.principal import Action
from servtuner_api.database import RunRow, TuningSessionRow
from servtuner_api.deployer.boot import LMCACHE_TIER_RULES
from servtuner_api.deployer.lmcache import MEMORY_TIER_KNOB
from servtuner_api.ids import new_ulid
from servtuner_api.managed_targets.kv_offload import kv_offload_session_problem, space_knob_names
from servtuner_api.managed_targets.spec import parse_spec
from servtuner_api.models.generated.knob_catalog_schema import KnobCatalogServer as KnobServer
from servtuner_api.records.base import (
    ACTIVE_SESSION_STATUSES,
    FINAL_STATUSES,
    REWATCH_LIMIT,
    UNFINISHED_LAUNCHED,
    RunFilters,
    RunStatus,
)
from servtuner_api.records.repository import RunRepository
from servtuner_api.targets.common import TargetInputError
from servtuner_api.tuning.evidence import reused_evidence, reused_pool, session_bundles
from servtuner_api.tuning.knob_use import admin_knobs
from servtuner_api.tuning.models import (
    SESSION_LABEL,
    SessionConflictError,
    SessionCreate,
    SessionEndedError,
    SessionNotFoundError,
    Status,
    checked_space,
)
from servtuner_api.tuning.outcome import with_pareto, with_recommendation
from servtuner_api.tuning.pool import (
    is_sized,
    pool_from_boot,
    pool_from_boots,
)
from servtuner_api.tuning.ports import ManagedOps, RunOps
from servtuner_api.tuning.proposer import ProposeError, Proposer
from servtuner_api.tuning.run_specs import build_run_spec, tokens_per_request

logger = logging.getLogger(__name__)


# A deploy that is neither ready nor failed after this long is stuck (an
# unschedulable pod, a hung download): 45 min covers a 30 min model load.
DEPLOY_TIMEOUT_SECONDS = 45 * 60


# Consecutive tick errors (a cluster or database hiccup) before the session gives up.
MAX_TICK_ERRORS = 5


class TuningService:
    """Creates sessions and advances them one transition per tick."""

    def __init__(
        self,
        repository: RunRepository,
        runs: RunOps,
        managed: ManagedOps,
        proposer: Proposer,
        presets: Callable[[], list[Any]],
        prometheus: Mapping[str, Any] | None = None,
        clock: Callable[[], datetime] = lambda: datetime.now(UTC),
        *,
        checks_users: bool,
    ) -> None:
        self._checks_users = checks_users
        self._repository = repository
        self._runs = runs
        self._managed = managed
        self._proposer = proposer
        self._presets = presets
        self._prometheus = prometheus
        self._clock = clock

    # --- the api

    def create(self, body: SessionCreate, *, any_knob: bool) -> TuningSessionRow:
        """Start a session. Without ``any_knob`` it may set only performance knobs (knob_use.py)."""
        target = self._managed.get(body.managed_target_id)
        spec = parse_spec(target.spec)
        # Said now, not after the session's ticks fail.
        if problem := self._managed.deploy_unavailable(spec):
            raise SessionConflictError(problem)
        if problem := kv_offload_session_problem(spec, body.space):
            raise SessionConflictError(problem)
        if not any_knob:
            catalog = self._runs.knob_catalog(KnobServer(spec.server))
            if refused := admin_knobs(space_knob_names(body.space), catalog):
                raise TargetInputError([f"space: {_only_an_admin(refused)}"])
        objectives = self._managed.resource(target).session_objectives
        body = body.model_copy(update={"space": checked_space(body.space, objectives)})
        self._preset(body.preset)  # an unknown preset fails now, not at the first run
        if body.pool is not None:
            raise SessionConflictError("a session sizes its pool itself: leave pool out")
        body = reused_pool(body, self._repository)
        reused_boots, reused_bundles = reused_evidence(
            body, target, self._repository, self._managed, self._runs.bundle_key
        )
        # A space servtuner propose refuses fails now too, with the reused evidence: the first
        # proposal is a dry run.
        try:
            self._proposer.propose(body.space, reused_bundles, reused_boots)
        except ProposeError as error:
            if error.is_invalid_input:
                raise SessionConflictError(f"the search space is invalid: {error}") from None
            raise
        now = self._clock()
        session_id = new_ulid()
        row = TuningSessionRow(
            id=session_id,
            managed_target_id=target.id,
            managed_target_name=target.name,
            status="running",
            request=body.model_dump(mode="json"),
            experiment=body.experiment or f"tune-{target.name}-{session_id[-6:].lower()}",
            step={"phase": "propose"},
            proposal=None,
            boot_results=reused_boots,
            history=[],
            outcome=None,
            runs_started=0,
            created_at=now,
            updated_at=now,
            finished_at=None,
        )
        if not self._repository.insert_tuning_session(row):
            raise SessionConflictError(
                "another tuning session is active: one at a time (they share the GPU)"
            )
        return row

    def get(self, session_id: str) -> TuningSessionRow:
        row = self._repository.get_tuning_session(session_id)
        if row is None:
            raise SessionNotFoundError(f"no tuning session {session_id}")
        return row

    def list_sessions(self) -> list[TuningSessionRow]:
        return self._repository.list_tuning_sessions()

    def refuse_if_tuning(self, managed_target_id: str) -> None:
        """A user's deploy, scale-down, edit or delete would pull the target out from under an
        active session (the session's own steps call the managed targets directly)."""
        for row in self._repository.list_tuning_sessions(active_only=True):
            if row.managed_target_id == managed_target_id:
                raise SessionConflictError(
                    f"tuning session {row.id} is using this target: cancel it first"
                )

    def approve(self, session_id: str) -> TuningSessionRow:
        """Manual mode: run the pending proposal."""
        row = self.get(session_id)
        if row.status != "awaiting_approval" or row.step is None:
            raise SessionConflictError(
                f"session {session_id} is {row.status}, not awaiting approval"
            )
        return self._save(row, status="running", step={**row.step, "phase": "deploy"})

    def cancel(self, session_id: str) -> TuningSessionRow:
        """Stop issuing steps, cancel the session's unfinished runs, and free the GPU.

        The runs go first: once vLLM is stopped they could only fail against it. The session ends
        before the clean-up, so a tick in progress either saved what it started, which the
        clean-up then stops, or finds the session ended and stops it itself.
        """
        row = self.get(session_id)
        if row.status not in ACTIVE_SESSION_STATUSES:
            raise SessionConflictError(f"session {session_id} is already {row.status}")
        self._cancel_runs(row)  # an error here leaves the session active, to cancel again
        ended = self._save(
            row,
            status="cancelled",
            outcome={"reason": "cancelled"},
            step=None,
            finished_at=self._clock(),
        )
        return self._stop_ended(ended)

    # --- the loop

    def tick_all(self) -> None:
        for row in self._repository.list_tuning_sessions(active_only=True):
            if row.status == "running":
                self.tick(row.id)

    def tick(self, session_id: str) -> TuningSessionRow:
        row = self.get(session_id)
        if row.status != "running":
            return row
        try:
            return self._advance(row)
        except SessionEndedError:
            return self._stop_ended(self.get(session_id))

    def _advance(self, row: TuningSessionRow) -> TuningSessionRow:
        """One transition. SessionEndedError when the session was cancelled meanwhile."""
        step = dict(row.step or {"phase": "propose"})
        try:
            handler = {
                "propose": self._propose,
                "deploy": self._deploy,
                "booting": self._booting,
                "running": self._running,
            }[step["phase"]]
            return handler(row, step)
        except SessionEndedError:
            raise
        except ProposeError as error:
            return self._finish(row, "failed", {"reason": f"servtuner propose: {error}"})
        except Exception as error:  # a transient cluster or database error: retry, then give up
            logger.exception("tuning session %s: tick failed", row.id)
            errors = int(step.get("errors", 0)) + 1
            if errors >= MAX_TICK_ERRORS:
                return self._finish(
                    row,
                    "failed",
                    {"reason": f"The session failed {errors} times in a row: {error}"},
                )
            return self._save(row, step={**step, "errors": errors})

    def _propose(self, row: TuningSessionRow, step: dict[str, Any]) -> TuningSessionRow:
        request = SessionCreate.model_validate(row.request)
        proposal = self._proposer.propose(request.space, self._bundle_keys(row), row.boot_results)
        if proposal["status"] == "done":
            return self._finish(
                row, "done", {**proposal["done"], "proposal_phase": proposal.get("phase")}, proposal
            )
        proposed = proposal["proposals"][0]
        if proposed["action"] == "run":
            repeats = int(proposed.get("repeats", 1))
            if row.runs_started + repeats > request.budget.max_runs:
                return self._out_of_budget(row, proposal, f"{request.budget.max_runs} runs")
        if self._elapsed_hours(row) > request.budget.max_hours:
            return self._out_of_budget(row, proposal, f"{request.budget.max_hours} h")
        status: Status = "awaiting_approval" if request.mode == "manual" else "running"
        phase = "approval" if request.mode == "manual" else "deploy"
        return self._save(
            row, status=status, proposal=proposal, step={"phase": phase, "proposed": proposed}
        )

    def _deploy(
        self, row: TuningSessionRow, step: dict[str, Any], restart: bool = False
    ) -> TuningSessionRow:
        knobs = step["proposed"]["knobs"]
        # Again here, whatever the proposal was made from: this is where knobs become flags.
        if not author_may(
            self._repository,
            row.created_by,
            Action.TARGETS_WRITE,
            checks_users=self._checks_users,
        ):
            server = parse_spec(self._managed.get(row.managed_target_id).spec).server
            if refused := admin_knobs(knobs, self._runs.knob_catalog(KnobServer(server))):
                return self._finish(row, "failed", {"reason": _only_an_admin(refused)})
        if (other := self._other_run(row)) is not None:
            return self._save(row, step={**step, "waiting": f"run {other.name} uses this server"})
        body = json.dumps({"knobs": knobs}).encode()
        self._managed.deploy(row.managed_target_id, body, restart=restart)
        started = self._clock().isoformat()
        booting = {"phase": "booting", "proposed": step["proposed"], "deployed_at": started}
        return self._save(row, step={**booting, "boot_retried": restart})

    def _other_run(self, row: TuningSessionRow) -> RunRow | None:
        """A run someone else has on this session's server: a deploy would restart the server
        under it. It gets its turn between two of the session's runs (run_queue.py)."""
        endpoint = self._managed.run_target_now(self._managed.get(row.managed_target_id))[
            "endpoint"
        ]
        for run in self._runs.unfinished_on(endpoint):
            if run.labels.get(SESSION_LABEL) != row.id.lower():
                return run
        return None

    def _booting(self, row: TuningSessionRow, step: dict[str, Any]) -> TuningSessionRow:
        proposed = step["proposed"]
        request = SessionCreate.model_validate(row.request)
        if proposed["action"] == "boot_probe":
            tokens = tokens_per_request(self._preset(request.preset))
            view = self._managed.boot_probe(
                row.managed_target_id, json.dumps({"tokens_per_request": tokens}).encode()
            )
            readiness = view.readiness
            if view.result is not None:
                result = view.result.model_dump(mode="json", exclude_none=True)
                return self._step_done(row, step, boot_result=result)
        else:
            readiness = self._managed.readiness(row.managed_target_id)
            if readiness.state == "ready":
                try:
                    sized = self._with_pool(row, request)
                except SessionConflictError as error:
                    return self._finish(row, "failed", {"reason": str(error)})
                if sized is None:  # the probe saw the target not ready after all: next tick
                    return self._save(row, step={**step, "waiting": "sizing the pool"})
                return self._save(
                    row,
                    request=sized.model_dump(mode="json"),
                    step={**step, "phase": "running", "repeat": 0, "run_ids": [], "retried": False},
                )
            if readiness.state == "infeasible":
                return self._step_done(
                    row, step, boot_result=infeasible_result(proposed, readiness)
                )
        failure = readiness.failure
        if readiness.state == "failed" and failure is not None and failure.kind == "transient":
            # One retry: a boot another process disturbed (boot.CUDA_GRAPHS_INFLATED) is no result
            # about the configuration, but one that fails so twice is recorded as infeasible.
            if not step.get("boot_retried"):
                return self._deploy(row, step, restart=True)
            return self._step_done(row, step, boot_result=infeasible_result(proposed, readiness))
        if readiness.state == "failed":
            return self._finish(row, "failed", {"reason": f"deploy failed: {readiness.reason}"})
        deployed_at = datetime.fromisoformat(step["deployed_at"])
        if (self._clock() - deployed_at).total_seconds() > DEPLOY_TIMEOUT_SECONDS:
            minutes = DEPLOY_TIMEOUT_SECONDS // 60
            reason = f"not ready after {minutes} min: {readiness.reason}"
            return self._finish(row, "failed", {"reason": reason})
        return self._save(row, step={**step, "waiting": readiness.reason})

    def _running(self, row: TuningSessionRow, step: dict[str, Any]) -> TuningSessionRow:
        proposed = step["proposed"]
        repeats = int(proposed.get("repeats", 1))
        current = step.get("current")
        if current is not None:
            run = self._runs.get_run(current)
            if run is None or RunStatus(run.status) not in FINAL_STATUSES:
                return row
            run_ids = [*step["run_ids"], current]
            if RunStatus(run.status) != RunStatus.SUCCEEDED and not step["retried"]:
                # One retry: a run that dies mid-ladder leaves the confirmation without a winner.
                return self._save(
                    row, step={**step, "current": None, "run_ids": run_ids, "retried": True}
                )
            repeat = int(step["repeat"]) + 1
            if repeat >= repeats:
                step = {**step, "run_ids": run_ids}
                ruled_out = self._no_run_finished(row, step)
                if ruled_out is not None and not proposed["knobs"]:
                    # Nothing to rule out: the server fails with no knob set.
                    return self._finish(row, "failed", {"reason": ruled_out["reason"]})
                return self._step_done(row, step, boot_result=ruled_out)
            return self._save(
                row,
                step={
                    **step,
                    "current": None,
                    "run_ids": run_ids,
                    "repeat": repeat,
                    "retried": False,
                },
            )
        request = SessionCreate.model_validate(row.request)
        target = self._managed.get(row.managed_target_id)
        resource = self._managed.resource(target)
        run_target = self._managed.run_target_now(target)
        spec = build_run_spec(
            row.id,
            request,
            row.experiment,
            run_target,
            target.name,
            proposed,
            row.runs_started,
            self._prometheus,
            resource.run_analysis,
        )
        # servtuner wrote this RunSpec, from the managed target an admin saved.
        created = self._runs.create_run(json.dumps(spec).encode(), any_secret=True)
        return self._save(
            row, step={**step, "current": created.id}, runs_started=row.runs_started + 1
        )

    def _no_run_finished(
        self, row: TuningSessionRow, step: dict[str, Any]
    ) -> dict[str, Any] | None:
        """The result of a configuration none of whose runs succeeded, now or earlier in the
        session: infeasible. propose reads only the runs that succeeded, so it would otherwise
        propose the same one again until the budget is spent."""
        proposed = step["proposed"]
        earlier = [
            run_id
            for entry in row.history
            if entry["config_id"] == proposed["config_id"]
            for run_id in entry.get("run_ids", [])
        ]
        runs = [self._runs.get_run(run_id) for run_id in [*earlier, *step["run_ids"]]]
        if any(run is not None and run.status == RunStatus.SUCCEEDED for run in runs):
            return None
        reason = next((run.failure_message for run in reversed(runs) if run is not None), None)
        return {
            "knobs": proposed["knobs"],
            "outcome": "infeasible",
            "reason": f"its runs failed: {reason or 'no reason was given'}",
        }

    # --- helpers

    def _with_pool(self, row: TuningSessionRow, request: SessionCreate) -> SessionCreate | None:
        """request with its sized preset's pool fixed: against the largest KV cache the
        session's boots measured, else a probe of the configuration that just booted. None
        while that probe finds the target not ready (a restart between two polls). Raises
        when no boot measured a capacity."""
        preset = self._preset(request.preset)
        if request.pool is not None or not is_sized(preset):
            return request
        tokens = tokens_per_request(preset)
        pool = pool_from_boots(row.boot_results, tokens)
        if pool is None:
            view = self._managed.boot_probe(
                row.managed_target_id, json.dumps({"tokens_per_request": tokens}).encode()
            )
            if view.result is None:
                return None
            pool = pool_from_boot(view.result.model_dump(mode="json", exclude_none=True), tokens)
        if pool is None:
            raise SessionConflictError(
                f"preset {request.preset} sizes its pool from the KV cache, and no boot "
                "measured one (c_kv)"
            )
        return request.model_copy(update={"pool": pool})

    def _step_done(
        self, row: TuningSessionRow, step: dict[str, Any], boot_result: dict[str, Any] | None = None
    ) -> TuningSessionRow:
        proposed = step["proposed"]
        entry: dict[str, Any] = {
            "action": proposed["action"],
            "config_id": proposed["config_id"],
            "knobs": proposed["knobs"],
            "finished_at": self._clock().isoformat(),
        }
        if "rationale" in proposed:
            entry["rationale"] = proposed["rationale"]
        boot_results = row.boot_results
        if boot_result is not None:
            entry["boot_result"] = boot_result
            boot_results = [*row.boot_results, boot_result]
        if step.get("run_ids"):
            entry["run_ids"] = step["run_ids"]
        return self._save(
            row, step={"phase": "propose"}, boot_results=boot_results, history=[*row.history, entry]
        )

    def _out_of_budget(
        self, row: TuningSessionRow, proposal: dict[str, Any], limit: str
    ) -> TuningSessionRow:
        outcome: dict[str, Any] = {"outcome": "budget", "reason": f"the budget of {limit} is spent"}
        if proposal.get("leader"):
            outcome["leader"] = proposal["leader"]
        return self._finish(row, "done", outcome, proposal)

    def _finish(
        self,
        row: TuningSessionRow,
        status: Status,
        outcome: dict[str, Any],
        proposal: dict[str, Any] | None = None,
    ) -> TuningSessionRow:
        outcome = {**outcome, **self._scale_down(row)}
        if proposal is not None and proposal.get("notes"):
            # What servtuner propose found about the inputs, such as knob values that booted the
            # same configuration, stays with the outcome.
            outcome = {**outcome, "notes": list(proposal["notes"])}
        if status == "done":
            # The comparison first: the recommendation's Markdown says what it reached.
            outcome = with_recommendation(
                row,
                with_pareto(row, outcome, self._runs.experiments),
                self._managed,
                self._runs,
            )
        return self._save(
            row,
            status=status,
            outcome=outcome,
            step=None,
            finished_at=self._clock(),
            **({"proposal": proposal} if proposal is not None else {}),
        )

    def _scale_down(self, row: TuningSessionRow) -> dict[str, str]:
        """Free the GPU; what to add to the outcome when that failed."""
        try:
            self._managed.scale_down(row.managed_target_id)
        except Exception as error:  # the outcome stands; say the GPU may still be held
            logger.exception("tuning session %s: scale-down failed", row.id)
            return {"scale_down_error": str(error)}
        return {}

    def _cancel_runs(self, row: TuningSessionRow) -> None:
        for status in UNFINISHED_LAUNCHED:
            for run in self._runs.list_runs(
                RunFilters(label=(SESSION_LABEL, row.id.lower()), status=status), REWATCH_LIMIT
            ):
                self._runs.cancel_run(run.id)

    def _stop_ended(self, row: TuningSessionRow) -> TuningSessionRow:
        """Stop what an ended session still has going: its runs, then its server, even when a run
        could not be cancelled. The server is left to a newer session that already holds the target:
        a tick can outlast the cancel by long enough for one to start."""
        try:
            self._cancel_runs(row)
        finally:
            active = self._repository.list_tuning_sessions(active_only=True)
            is_taken = any(other.managed_target_id == row.managed_target_id for other in active)
            if not is_taken and (failed := self._scale_down(row)):
                outcome = {**(row.outcome or {}), **failed}
                row = self._repository.update_tuning_session(row.id, outcome=outcome) or row
        return row

    def _save(self, row: TuningSessionRow, **fields: Any) -> TuningSessionRow:
        """Write to a session that is still active; SessionEndedError once it is not, so nothing
        computed from an older read undoes a cancel."""
        updated = self._repository.update_tuning_session(
            row.id, only_active=True, updated_at=self._clock(), **fields
        )
        if updated is None:
            raise SessionEndedError(f"session {row.id} has ended")
        return updated

    def _bundle_keys(self, row: TuningSessionRow) -> list[str]:
        """This session's succeeded runs, after those of the sessions it reuses."""
        reused = list(row.request.get("reuse_from") or [])
        return [
            key
            for session_id in [*reused, row.id]
            for key in session_bundles(self._repository, self._runs.bundle_key, session_id)
        ]

    def _preset(self, reference: str) -> dict[str, Any]:
        for preset in self._presets():
            document = (
                preset.model_dump(mode="json") if hasattr(preset, "model_dump") else dict(preset)
            )
            if f"{document['name']}@{document['version']}" == reference:
                return document
        raise SessionConflictError(f"unknown workload preset {reference}")

    def _elapsed_hours(self, row: TuningSessionRow) -> float:
        return (self._clock() - row.created_at).total_seconds() / 3600


def _only_an_admin(knobs: list[str]) -> str:
    return (
        f"only an admin can set {', '.join(knobs)}: ask an admin to start this session, or to add "
        "it to the server's base flags"
    )


def infeasible_result(proposed: dict[str, Any], readiness: Any) -> dict[str, Any]:
    """The boot result of a configuration that did not boot, from its readiness."""
    return {
        "knobs": infeasible_knobs(proposed["knobs"], readiness.failure),
        "outcome": "infeasible",
        "reason": readiness.reason,
    }


def infeasible_knobs(knobs: dict[str, Any], failure: Any) -> dict[str, Any]:
    """The knobs an infeasible boot is recorded against: all of them, or, when it failed on
    LMCache's memory tier, the tier alone, so propose rules out that tier and larger ones whatever
    the other knobs (it would otherwise propose the same tier again beside a new leader)."""
    if failure is not None and failure.rule in LMCACHE_TIER_RULES and MEMORY_TIER_KNOB in knobs:
        return {MEMORY_TIER_KNOB: knobs[MEMORY_TIER_KNOB]}
    return knobs
