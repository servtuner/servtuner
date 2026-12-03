"""What a finished session carries: the recommended command line and the Pareto set."""

from __future__ import annotations

import logging
from collections.abc import Mapping
from typing import Any

from servtuner_api.database import TuningSessionRow
from servtuner_api.managed_targets.spec import parse_spec
from servtuner_api.models import Recommendations
from servtuner_api.models.generated.knob_catalog_schema import KnobCatalogServer as KnobServer
from servtuner_api.recommendation import PARALLEL_KNOBS, recommend, summary_markdown
from servtuner_api.resources.experiments import ExperimentAnalyze
from servtuner_api.tuning.ports import ExperimentAnalyzer, ManagedOps, RunOps

logger = logging.getLogger(__name__)


def with_pareto(
    row: TuningSessionRow, outcome: dict[str, Any], experiments: ExperimentAnalyzer
) -> dict[str, Any]:
    """servtuner compare over the session's runs (its experiment, kept like the experiment
    page's): the Pareto set of the objective against p95 TTFT. The recommendation
    stands without it, so a comparison that cannot run is only noted."""
    objective = (row.request.get("space") or {}).get("objective")
    try:
        analysis = experiments.analyze(row.experiment, ExperimentAnalyze(objective=objective))
    except Exception as error:  # noqa: BLE001 - any failure leaves the outcome as it was
        logger.warning("tuning session %s: no comparison: %s", row.id, error)
        return {**outcome, "pareto_error": str(error)}
    if analysis is None:
        return outcome
    # JSON throughout: the outcome is stored as a JSON column.
    compared = analysis.model_dump(mode="json", exclude_none=True)
    comparison, objective_name = compared["comparison"], compared["objective"]
    pareto = [
        {
            "knobs": configuration["knobs"],
            "run_ids": configuration["run_ids"],
            "objective_value": (_objective_of(configuration, objective_name) or {}).get("value"),
            # p95 TTFT at the comparison's reference stage, the Pareto set's other axis.
            "ttft_p95_seconds": (configuration.get("reference_ttft_p95_seconds") or {}).get(
                "value"
            ),
        }
        for configuration in comparison.get("configurations", [])
        if configuration.get("is_pareto")
    ]
    return {
        **outcome,
        "pareto": pareto,
        "comparison": {"analysis_id": analysis.id, "objective": objective_name},
        **_progress(row, outcome, comparison, objective_name),
    }


def _objective_of(configuration: Mapping[str, Any], objective: str) -> dict[str, Any] | None:
    """A compared configuration's estimate on the objective ({value, is_lower_bound, ...})."""
    return next(
        (
            estimate["estimate"]
            for estimate in configuration.get("objectives", [])
            if estimate["objective"] == objective
        ),
        None,
    )


def _progress(
    row: TuningSessionRow,
    outcome: Mapping[str, Any],
    comparison: Mapping[str, Any],
    objective: str,
) -> dict[str, Any]:
    """How far tuning moved the objective: the answer's figure and the first run's (always the
    baseline: the base knobs with each tuned knob at its default), both from this comparison so
    one estimator gives both. A lower bound says so: the ladder never found the limit."""
    best = outcome.get("winner") or outcome.get("leader")
    first = next(
        (entry for entry in row.history if entry.get("action") == "run" and entry.get("run_ids")),
        None,
    )
    if not best or first is None:
        return {}
    configurations = comparison.get("configurations", [])

    def figure(config_id: Any) -> dict[str, Any] | None:
        # By the runs the session made for the configuration, not by knobs: the experiment's
        # comparison adds knobs of its own (kv_offload when a run's KV offload layer differs).
        runs = {
            run_id
            for entry in row.history
            if entry.get("action") == "run" and entry.get("config_id") == config_id
            for run_id in entry.get("run_ids") or []
        }
        found = next((each for each in configurations if runs & set(each.get("run_ids", []))), {})
        estimate = _objective_of(found, objective)
        if not estimate or estimate.get("value") is None:
            return None
        return {"value": estimate["value"], "is_lower_bound": bool(estimate.get("is_lower_bound"))}

    reached, baseline = figure(best.get("config_id")), figure(first.get("config_id"))
    if reached is None:
        return {}
    progress: dict[str, Any] = {"objective": objective, "reached": reached}
    # The answer may be the baseline itself: nothing to compare it with.
    if baseline is not None and first.get("config_id") != best.get("config_id"):
        progress["baseline"] = {"config_id": first["config_id"], **baseline}
    return {"progress": progress}


def sized_runs(runs: RunOps, run_ids: list[str]) -> list[tuple[str, dict[str, Any]]]:
    """Each run's recommendations.json, by run id; a run that is gone or unanalysed is left out."""
    documents = []
    for run_id in run_ids:
        run = runs.get_run(run_id)
        if run is None:
            continue
        try:
            document = runs.read_document(
                run, "recommendations.json", "recommendations", Recommendations
            )
        except Exception:  # noqa: BLE001 - one unreadable run leaves the others' sizes
            logger.warning("run %s: unreadable recommendations.json", run_id, exc_info=True)
            continue
        if document is not None:
            documents.append((run_id, document.model_dump(mode="json")))
    return documents


def parallel_flags(runs: RunOps, spec: Mapping[str, Any]) -> list[list[str]]:
    """Each parallel knob's spellings (long flag and aliases) from the server's knob catalog; none
    when the catalog cannot be read, so the GPU count is left unsaid rather than guessed."""
    server = str(spec.get("server") or "vllm")
    try:
        catalog = runs.knob_catalog(KnobServer(server))
    except Exception:  # noqa: BLE001 - without spellings the card says no GPU count, nothing breaks
        logger.warning(
            "no %s knob catalog for the tuning result's GPU count", server, exc_info=True
        )
        return []
    by_name = {knob.name: knob for knob in catalog.knobs}
    return [
        [by_name[name].flag, *by_name[name].aliases]
        for name in PARALLEL_KNOBS.get(server, ())
        if name in by_name and by_name[name].flag
    ]


def host_gpus(runs: RunOps, spec: Mapping[str, Any]) -> list[tuple[str, int]]:
    """A host server's cards from its host record (model, memory in bytes); none otherwise."""
    host_id = spec.get("host_id") if spec.get("placement") == "host" else None
    if not host_id:
        return []
    try:
        hardware = runs.hosts.get(host_id).hardware
    except Exception:  # noqa: BLE001 - a missing host leaves the card without GPUs, not broken
        logger.warning("host %s: not readable for the tuning result", host_id, exc_info=True)
        return []
    return [(gpu.model, gpu.memory_bytes) for gpu in (hardware.gpus if hardware else [])]


def with_recommendation(
    row: TuningSessionRow, outcome: dict[str, Any], managed: ManagedOps, runs: RunOps
) -> dict[str, Any]:
    """Attach the recommended command line: the winner, else the unconfirmed leader."""
    best = outcome.get("winner") or outcome.get("leader")
    if not best:
        return outcome
    try:
        target = managed.get(row.managed_target_id)
        recommendation = recommend(
            parse_spec(target.spec),
            row.request,
            best,
            confirmed="winner" in outcome,
            knob_args=managed.knob_args(row.managed_target_id, best["knobs"]),
            history=row.history,
            boot_results=row.boot_results,
            notes=outcome.get("notes", []),
            sized_runs=sized_runs(runs, list(best.get("run_ids", []))),
            host_gpus=host_gpus(runs, target.spec),
            parallel_flags=parallel_flags(runs, target.spec),
            progress=outcome.get("progress"),
        )
        recommendation["summary_markdown"] = summary_markdown(
            recommendation, row.id, row.experiment
        )
    except Exception as error:  # the session's result stands without its command line
        logger.exception("tuning session %s: no recommendation", row.id)
        return {**outcome, "recommendation_error": str(error)}
    return {**outcome, "recommendation": recommendation}
