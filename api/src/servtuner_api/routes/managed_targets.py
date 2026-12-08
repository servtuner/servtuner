"""Managed targets: vLLMs servtuner deploys itself."""

import logging
import subprocess
from typing import Annotated

from fastapi import APIRouter, Query, Request, Response, status
from pydantic import ValidationError
from starlette.concurrency import run_in_threadpool

from servtuner_api.deployer.boot import LOG_TAIL_LINES, MAX_LOG_TAIL_LINES
from servtuner_api.managed_targets.estimate import EstimateRequest, EstimateView, estimate_fit
from servtuner_api.managed_targets.node_gpus import product_memory
from servtuner_api.managed_targets.views import (
    BootProbeRequest,
    BootProbeView,
    DeployRequest,
    LauncherCheckView,
    LogContainer,
    LogView,
    ManagedTargetCreate,
    ManagedTargetResource,
    ReadinessView,
)
from servtuner_api.models.generated.runspec_schema import Target
from servtuner_api.resources.targets import CredentialInput
from servtuner_api.routes.common import (
    Service,
    deploy_errors,
    json_body_schema,
    session_errors,
    target_errors,
)
from servtuner_api.service import RunService
from servtuner_api.specs import ValidatorUnavailableError
from servtuner_api.targets.common import parse_body

logger = logging.getLogger(__name__)
router = APIRouter()


def _refuse_while_tuning(service: RunService, target_id: str) -> None:
    """409 while an active session uses the managed target: a user's change would break it."""
    with session_errors():
        service.tuning.refuse_if_tuning(target_id)


@router.get("/managed-targets", response_model_exclude_none=True)
def list_managed_targets(service: Service) -> list[ManagedTargetResource]:
    return [service.managed_targets.resource(row) for row in service.managed_targets.list_targets()]


@router.post(
    "/managed-targets",
    status_code=status.HTTP_201_CREATED,
    response_model_exclude_none=True,
    openapi_extra=json_body_schema(ManagedTargetCreate),
)
async def create_managed_target(request: Request, service: Service) -> ManagedTargetResource:
    """Store a managed server; a Kubernetes one goes in the managed namespace
    (the chart's managedServers.namespace)."""
    body = await request.body()
    warnings: list[str] = []
    with target_errors():
        # A sidecar asks the cluster's DRA: off the event loop.
        row = await run_in_threadpool(service.managed_targets.create, body, warnings)
    return service.managed_targets.resource(row, warnings)


@router.post(
    "/managed-targets/estimate",
    response_model_exclude_none=True,
    openapi_extra=json_body_schema(EstimateRequest),
)
async def estimate_managed_target(request: Request, service: Service) -> EstimateView:
    """Whether a model fits a managed server's GPUs, before it is saved or deployed: a lower
    bound read with servtuner model-size from where its weights come from. Nothing is stored."""
    raw = await request.body()
    with target_errors():
        body = parse_body(raw, EstimateRequest)
        return await run_in_threadpool(_estimate, body, service)


def _estimate(body: EstimateRequest, service: RunService) -> EstimateView:
    """The estimate, in the threadpool: it runs servtuner model-size, and the GPU catalog's
    first read runs servtuner gpus."""
    return estimate_fit(
        body,
        service.targets.checker,
        service.hosts,
        offline=service.offline,
        nodes=service.managed_targets.node_lister,
        products=_gpu_products(service),
    )


def _gpu_products(service: RunService) -> dict[str, int]:
    """The GPU catalog's product names for the estimate's node matching. Without a bench to read
    it from, names that state their size and GPU Feature Discovery's measured memory still
    answer, so the estimate goes on without it."""
    try:
        return product_memory(service.gpu_catalog())
    except (
        ValidatorUnavailableError,
        OSError,
        subprocess.SubprocessError,
        ValidationError,
    ) as error:
        logger.warning(
            "the GPU catalog is unreadable, so node product names are not matched: %s", error
        )
        return {}


@router.get("/managed-targets/{target_id}", response_model_exclude_none=True)
def get_managed_target(target_id: str, service: Service) -> ManagedTargetResource:
    with target_errors():
        return service.managed_targets.resource(service.managed_targets.get(target_id))


@router.put(
    "/managed-targets/{target_id}",
    response_model_exclude_none=True,
    openapi_extra=json_body_schema(ManagedTargetCreate),
)
async def update_managed_target(
    target_id: str, request: Request, service: Service
) -> ManagedTargetResource:
    """Replace the target. A host target's credential slots (spec.launcher_token, spec.auth and
    spec.kv_offload.api_key) are the exception: one the body leaves out keeps its stored
    credential, and an explicit null removes it (with a Secret servtuner made for it). Leaving
    out kv_offload altogether removes LMCache's key with it: the slot lives inside kv_offload.

    The new spec is only stored, except one change: a body that moves LMCache
    (spec.kv_offload.placement) on a deployed, not scaled-down target redeploys it first with the
    knobs it runs and the whole new spec, so the body's other changes deploy too (the same changes
    without a move are only stored). The redeploy restarts the pod, and LMCache's cache starts
    empty. A redeploy that is refused answers 422 and changes nothing."""
    body = await request.body()
    _refuse_while_tuning(service, target_id)
    warnings: list[str] = []
    # A change of LMCache's placement redeploys a running target, so deploy's errors too.
    with target_errors(), deploy_errors():
        row = await run_in_threadpool(service.managed_targets.update, target_id, body, warnings)
    return service.managed_targets.resource(row, warnings)


@router.delete("/managed-targets/{target_id}", status_code=status.HTTP_204_NO_CONTENT)
def delete_managed_target(target_id: str, service: Service) -> Response:
    """Tear down what servtuner deployed for it (the model cache stays), then forget it."""
    _refuse_while_tuning(service, target_id)
    with target_errors(), deploy_errors():
        service.managed_targets.delete(target_id)
    return Response(status_code=status.HTTP_204_NO_CONTENT)


@router.put(
    "/managed-targets/{target_id}/credentials/{slot}",
    status_code=status.HTTP_204_NO_CONTENT,
    openapi_extra=json_body_schema(CredentialInput),
)
async def set_managed_target_credential(
    target_id: str, slot: str, request: Request, service: Service
) -> Response:
    """A host target's launcher_token, api_key, or (with kv_offload) lmcache_api_key, a copy of
    the key its launcher gives LMCache, which opens LMCache's frontend on the host's network at the
    next deploy: a pasted value servtuner keeps in a Secret it owns, or a Secret you name.
    Write-only: no route ever returns the value."""
    body = await request.body()
    _refuse_while_tuning(service, target_id)
    with target_errors():
        service.managed_targets.set_credential(target_id, slot, body)
    return Response(status_code=status.HTTP_204_NO_CONTENT)


@router.delete(
    "/managed-targets/{target_id}/credentials/{slot}", status_code=status.HTTP_204_NO_CONTENT
)
def clear_managed_target_credential(target_id: str, slot: str, service: Service) -> Response:
    _refuse_while_tuning(service, target_id)
    with target_errors():
        service.managed_targets.clear_credential(target_id, slot)
    return Response(status_code=status.HTTP_204_NO_CONTENT)


@router.post(
    "/managed-targets/{target_id}/deploy",
    status_code=status.HTTP_202_ACCEPTED,
    response_model_exclude_none=True,
    openapi_extra=json_body_schema(DeployRequest),
)
async def deploy_managed_target(
    target_id: str, request: Request, service: Service
) -> ManagedTargetResource:
    """Apply the target with these vLLM knobs. Poll readiness before starting a run."""
    body = await request.body()
    _refuse_while_tuning(service, target_id)
    with target_errors(), deploy_errors():
        row = await run_in_threadpool(service.managed_targets.deploy, target_id, body)
    return service.managed_targets.resource(row)


@router.get("/managed-targets/{target_id}/readiness", response_model_exclude_none=True)
async def managed_target_readiness(target_id: str, service: Service) -> ReadinessView:
    """One readiness poll: pending, ready, infeasible (a configuration result) or failed."""
    with target_errors(), deploy_errors():
        return await run_in_threadpool(service.managed_targets.readiness, target_id)


@router.post("/managed-targets/{target_id}/check-launcher", response_model_exclude_none=True)
async def check_managed_target_launcher(target_id: str, service: Service) -> LauncherCheckView:
    """A host target's launcher: reached, token accepted, and what vLLM is doing there.
    Read-only, so it is allowed while a session tunes the target."""
    with target_errors(), deploy_errors():
        return await run_in_threadpool(service.managed_targets.check_launcher, target_id)


@router.get("/managed-targets/{target_id}/run-target", response_model_exclude_none=True)
async def managed_target_run_target(target_id: str, service: Service) -> Target:
    """The RunSpec target of a run starting now (New run): the resource's run_target, and a host
    target's with the args its launcher reports (target.launcher, secrets redacted)."""

    def read() -> Target:
        managed = service.managed_targets
        return Target.model_validate(managed.run_target_now(managed.get(target_id)))

    with target_errors(), deploy_errors():
        return await run_in_threadpool(read)


@router.get("/managed-targets/{target_id}/logs", response_model_exclude_none=True)
async def managed_target_logs(
    target_id: str,
    service: Service,
    tail_lines: Annotated[int, Query(ge=1, le=MAX_LOG_TAIL_LINES)] = LOG_TAIL_LINES,
    container: LogContainer = LogContainer.vllm,
) -> LogView:
    """The end of vLLM's log: the newest pod's (a crash-looping one's last exit), or the host
    launcher's; with container lmcache, LMCache's sidecar's. Read-only, so it is allowed while a
    session tunes the target."""
    with target_errors(), deploy_errors():
        return await run_in_threadpool(
            service.managed_targets.logs,
            target_id,
            tail_lines,
            None if container is LogContainer.vllm else container.value,
        )


@router.post(
    "/managed-targets/{target_id}/boot-probe",
    response_model_exclude_none=True,
    openapi_extra=json_body_schema(BootProbeRequest),
)
async def boot_probe_managed_target(
    target_id: str, request: Request, service: Service
) -> BootProbeView:
    """Poll the deployed configuration as a boot probe: its KV capacity, or why it did not
    boot (a tuningBootResult for servtuner propose). No result while it is still starting."""
    body = await request.body()
    with target_errors(), deploy_errors():
        return await run_in_threadpool(service.managed_targets.boot_probe, target_id, body)


@router.post("/managed-targets/{target_id}/scale-down", status_code=status.HTTP_204_NO_CONTENT)
def scale_down_managed_target(target_id: str, service: Service) -> Response:
    """Free the GPU: the Deployment goes to 0 replicas; the objects and cache stay."""
    _refuse_while_tuning(service, target_id)
    with target_errors(), deploy_errors():
        service.managed_targets.scale_down(target_id)
    return Response(status_code=status.HTTP_204_NO_CONTENT)
