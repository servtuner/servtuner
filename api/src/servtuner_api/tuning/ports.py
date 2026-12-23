"""What a tuning session needs of the rest of the api, as protocols (the service passes itself
and its sub-services).
"""

from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Protocol

from pydantic import BaseModel

from servtuner_api.database import ManagedTargetRow, RunRow
from servtuner_api.hosts import HostResource
from servtuner_api.managed_targets.views import ManagedTargetResource
from servtuner_api.models import KnobCatalog
from servtuner_api.models.generated.knob_catalog_schema import KnobCatalogServer as KnobServer
from servtuner_api.records.base import RunFilters
from servtuner_api.resources.experiments import ExperimentAnalysisResource, ExperimentAnalyze

if TYPE_CHECKING:  # managed_targets imports from tuning
    from servtuner_api.managed_targets.spec import HostTargetSpec, ManagedTargetSpec
    from servtuner_api.managed_targets.views import BootProbeView, ReadinessView


class ManagedOps(Protocol):
    """What a session needs of the managed targets (managed_targets.ManagedTargetService)."""

    def get(self, target_id: str) -> ManagedTargetRow: ...

    def deploy_unavailable(self, spec: ManagedTargetSpec | HostTargetSpec) -> str | None: ...

    def deploy(self, target_id: str, raw: bytes, restart: bool = False) -> ManagedTargetRow: ...

    def readiness(self, target_id: str) -> ReadinessView: ...

    def boot_probe(self, target_id: str, raw: bytes) -> BootProbeView: ...

    def scale_down(self, target_id: str) -> None: ...

    def knob_args(self, target_id: str, knobs: Mapping[str, Any]) -> list[str]: ...

    def installed_vllm_version(self, target_id: str) -> str | None: ...

    def resource(self, row: ManagedTargetRow) -> ManagedTargetResource: ...

    def run_target_now(self, row: ManagedTargetRow) -> dict[str, Any]: ...


class ExperimentAnalyzer(Protocol):
    """What a session needs of the experiments (experiments.ExperimentService)."""

    def analyze(
        self, name: str, request: ExperimentAnalyze
    ) -> ExperimentAnalysisResource | None: ...


class HostReader(Protocol):
    """What a session's result needs of the hosts (hosts.HostService)."""

    def get(self, host_id: str) -> HostResource: ...


class RunOps(Protocol):
    """What a session needs of the runs (service.RunService)."""

    @property
    def experiments(self) -> ExperimentAnalyzer: ...

    @property
    def hosts(self) -> HostReader: ...

    def knob_catalog(self, server: KnobServer = ...) -> KnobCatalog: ...

    def create_run(self, spec_raw: bytes, *, any_secret: bool) -> RunRow: ...

    def get_run(self, run_id: str) -> RunRow | None: ...

    def unfinished_on(self, endpoint: str) -> list[RunRow]: ...

    def bundle_key(self, run: RunRow) -> str: ...

    def list_runs(self, filters: RunFilters, limit: int) -> list[RunRow]: ...

    def cancel_run(self, run_id: str) -> RunRow | None: ...

    def read_document[T: BaseModel](
        self, run: RunRow, path: str, schema_name: str, model: type[T]
    ) -> T | None: ...
