"""Line runs up for GET /compare and GET /experiments/{name} (api/CLAUDE.md).

This is a view over run_metrics and the runs' declared knobs, plus the
kv_offload knob each run's RunSpec implies (its target's kv_offload type, or
none): it aligns values, it does not judge them. Which configuration wins, with CIs across
repeats, is experiment analysis, and all analysis lives in bench.

Stages are aligned by index. That is only meaningful when every run offered
the same load at each index, so the comparison says whether the ladders match.
"""

import math
from collections.abc import Sequence
from dataclasses import dataclass

from servtuner_api.database import RunMetricRow, RunRow
from servtuner_api.indexing import RUN_STAGE, VALUE
from servtuner_api.managed_targets.kv_offload import KV_OFFLOAD_KNOB, KV_OFFLOAD_OFF
from servtuner_api.resources.runs import spec_string

KnobValue = str | int | float | bool
OFFERED_RPS = "offered_rps"
# Offered rates are equal when they differ by less than this fraction: a
# ladder written as 50 and one computed as 49.99999 offer the same load.
LADDER_RELATIVE_TOLERANCE = 1e-6


@dataclass(frozen=True)
class AlignedKnob:
    name: str
    values: list[KnobValue | None]
    differs: bool


@dataclass(frozen=True)
class AlignedMetric:
    stage: str
    metric: str
    stat: str
    values: list[float | None]


@dataclass(frozen=True)
class Alignment:
    knobs: list[AlignedKnob]
    metrics: list[AlignedMetric]
    unindexed_run_ids: list[str]
    ladders_match: bool


def align(runs: Sequence[RunRow], rows: Sequence[RunMetricRow]) -> Alignment:
    """Align the runs' knobs and metrics; each list of values is in the runs' order."""
    position = {run.id: index for index, run in enumerate(runs)}
    cells: dict[tuple[str, str, str], list[float | None]] = {}
    for row in rows:
        empty: list[float | None] = [None] * len(runs)
        values = cells.setdefault((row.stage, row.metric, row.stat), empty)
        values[position[row.run_id]] = row.value
    indexed = {row.run_id for row in rows}
    unindexed = [run.id for run in runs if run.id not in indexed]
    metrics = [
        AlignedMetric(stage, metric, stat, values)
        for (stage, metric, stat), values in sorted(cells.items(), key=_cell_order)
    ]
    return Alignment(
        knobs=align_knobs(runs),
        metrics=metrics,
        unindexed_run_ids=unindexed,
        ladders_match=_ladders_match(cells, [position[run_id] for run_id in sorted(indexed)]),
    )


def align_knobs(runs: Sequence[RunRow]) -> list[AlignedKnob]:
    """Every knob any run declares; a knob a run does not declare is None for it.

    kv_offload is aligned too when a run declares it or it differs: a run that does not declare
    it has the layer its RunSpec's target.kv_offload names, or none."""
    declared = {name for run in runs for name in run.knobs}
    knobs = [
        _aligned(name, [run.knobs.get(name) for run in runs])
        for name in declared - {KV_OFFLOAD_KNOB}
    ]
    kv_offload = _aligned(KV_OFFLOAD_KNOB, [_kv_offload(run) for run in runs])
    if KV_OFFLOAD_KNOB in declared or kv_offload.differs:
        knobs.append(kv_offload)
    return sorted(knobs, key=lambda knob: knob.name)


def _aligned(name: str, values: list[KnobValue | None]) -> AlignedKnob:
    return AlignedKnob(name, values, differs=len({repr(value) for value in values}) > 1)


def _kv_offload(run: RunRow) -> KnobValue:
    """The run's declared kv_offload, else its RunSpec's target.kv_offload type, else none."""
    declared: KnobValue | None = run.knobs.get(KV_OFFLOAD_KNOB)
    if declared is not None:
        return declared
    return spec_string(run.spec_raw, "target", "kv_offload", "type") or KV_OFFLOAD_OFF


def _cell_order(item: tuple[tuple[str, str, str], object]) -> tuple[int, int, str, str]:
    """Run-level values first, then stages in numeric order, then metric and stat."""
    stage, metric, stat = item[0]
    if stage == RUN_STAGE:
        return (0, 0, metric, stat)
    return (1, int(stage), metric, stat)


def _ladders_match(
    cells: dict[tuple[str, str, str], list[float | None]], indexed_positions: list[int]
) -> bool:
    """True when every indexed run has the same stages, offering the same RPS at each."""
    for (_, metric, stat), values in cells.items():
        if metric != OFFERED_RPS or stat != VALUE:
            continue
        offered = [values[position] for position in indexed_positions]
        present = [value for value in offered if value is not None]
        if len(present) != len(offered):
            return False
        if any(
            not math.isclose(value, present[0], rel_tol=LADDER_RELATIVE_TOLERANCE)
            for value in present
        ):
            return False
    return True
