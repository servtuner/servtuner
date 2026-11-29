"""What a finished session carries: the recommended command line and the Pareto set."""

from __future__ import annotations

import logging
from collections.abc import Mapping
from typing import Any

from servtuner_api.database import TuningSessionRow
from servtuner_api.managed_targets.spec import parse_spec
from servtuner_api.models import Recommendations
from servtuner_api.recommendation import recommend, summary_markdown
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
            "objective_value": next(
                (
                    estimate["estimate"].get("value")
                    for estimate in configuration.get("objectives", [])
                    if estimate["objective"] == objective_name
                ),
                None,
            ),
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
        **_baseline(row, comparison, objective_name),
    }


def _baseline(
    row: TuningSessionRow, comparison: Mapping[str, Any], objective: str
) -> dict[str, Any]:
    """Where the session started: its first run's configuration and what it reached on the
    objective, from the same comparison, so the result card can say how far tuning moved it."""
    first = next((entry for entry in row.history if entry.get("action") == "run"), None)
    if first is None:
        return {}
    for configuration in comparison.get("configurations", []):
        if configuration.get("knobs") != first.get("knobs"):
            continue
        value = next(
            (
                estimate["estimate"].get("value")
                for estimate in configuration.get("objectives", [])
                if estimate["objective"] == objective
            ),
            None,
        )
        if value is not None:
            return {
                "baseline": {
                    "config_id": first["config_id"],
                    "objective": objective,
                    "value": value,
                }
            }
    return {}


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
        )
        recommendation["summary_markdown"] = summary_markdown(
            recommendation, row.id, row.experiment
        )
    except Exception as error:  # the session's result stands without its command line
        logger.exception("tuning session %s: no recommendation", row.id)
        return {**outcome, "recommendation_error": str(error)}
    return {**outcome, "recommendation": recommendation}
