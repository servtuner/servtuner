"""Saved targets: keys are write-only; responses never hold one."""

from fastapi import APIRouter, Response, status

from servtuner_api.resources.targets import (
    CredentialInput,
    SavedTargetCheck,
    TargetCheckView,
    TargetCreate,
    TargetResource,
    UnsavedTargetCheck,
)
from servtuner_api.routes.common import (
    AnySecret,
    RawBody,
    Service,
    json_body_schema,
    target_errors,
)

router = APIRouter()


@router.post("/targets/check", openapi_extra=json_body_schema(UnsavedTargetCheck))
def check_unsaved_target(body: RawBody, service: Service, any_secret: AnySecret) -> TargetCheckView:
    """Check an unsaved target block, as New run's YAML has it; its secretRefs resolve
    as a run's would, and only an admin may name one no saved target uses this way."""
    with target_errors():
        return service.targets.check_unsaved(body, any_secret=any_secret)


@router.get("/targets", response_model_exclude_none=True)
def list_targets(service: Service) -> list[TargetResource]:
    """Saved targets by name, each with its credential status (never a value)."""
    return [service.targets.resource(row) for row in service.targets.list_targets()]


@router.post(
    "/targets",
    status_code=status.HTTP_201_CREATED,
    response_model_exclude_none=True,
    openapi_extra=json_body_schema(TargetCreate),
)
def create_target(body: RawBody, service: Service) -> TargetResource:
    """Save a target block under a name. Keys are set separately (credentials)."""
    with target_errors():
        return service.targets.resource(service.targets.create(body))


@router.get("/targets/{target_id}", response_model_exclude_none=True)
def get_target(target_id: str, service: Service) -> TargetResource:
    with target_errors():
        return service.targets.resource(service.targets.get(target_id))


@router.put(
    "/targets/{target_id}",
    response_model_exclude_none=True,
    openapi_extra=json_body_schema(TargetCreate),
)
def update_target(target_id: str, body: RawBody, service: Service) -> TargetResource:
    """Replace name, description and target block; the keys stay as they are."""
    with target_errors():
        return service.targets.resource(service.targets.update(target_id, body))


@router.delete("/targets/{target_id}", status_code=status.HTTP_204_NO_CONTENT)
def delete_target(target_id: str, service: Service) -> Response:
    """Delete the target and the Secrets servtuner manages for it. Past runs keep their copy."""
    with target_errors():
        service.targets.delete(target_id)
    return Response(status_code=status.HTTP_204_NO_CONTENT)


@router.put(
    "/targets/{target_id}/credentials/{slot}",
    status_code=status.HTTP_204_NO_CONTENT,
    openapi_extra=json_body_schema(CredentialInput),
)
def set_target_credential(target_id: str, slot: str, body: RawBody, service: Service) -> Response:
    """Set or replace a key. Write-only: the response has no body, and no route ever
    returns the value."""
    with target_errors():
        service.targets.set_credential(target_id, slot, body)
    return Response(status_code=status.HTTP_204_NO_CONTENT)


@router.delete("/targets/{target_id}/credentials/{slot}", status_code=status.HTTP_204_NO_CONTENT)
def clear_target_credential(target_id: str, slot: str, service: Service) -> Response:
    with target_errors():
        service.targets.clear_credential(target_id, slot)
    return Response(status_code=status.HTTP_204_NO_CONTENT)


@router.post("/targets/{target_id}/check", openapi_extra=json_body_schema(SavedTargetCheck))
def check_saved_target(target_id: str, body: RawBody, service: Service) -> TargetCheckView:
    """Check a saved target with its stored keys, or a one-time api_key that is never
    stored."""
    with target_errors():
        return service.targets.check_saved(target_id, body)
