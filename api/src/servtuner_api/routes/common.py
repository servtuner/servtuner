"""What the routers share: the service dependency, request-body docs and error mappings."""

import logging
from collections.abc import Iterator
from contextlib import contextmanager
from typing import Annotated, Any

import httpx2
from fastapi import Depends, HTTPException, Request, status
from lightkube import ApiError
from pydantic import BaseModel

from servtuner_api.auth.principal import Action
from servtuner_api.database import RunRow
from servtuner_api.deletion import DeleteBlockedError
from servtuner_api.deployer.base import DeployInputError, OwnershipError
from servtuner_api.deployer.launcher import LauncherError
from servtuner_api.documents import check_storable
from servtuner_api.errors import InvalidDocumentError
from servtuner_api.ids import ULID_PATTERN
from servtuner_api.managed_targets.service import DeployerUnavailableError
from servtuner_api.service import RunService
from servtuner_api.specs import ValidatorUnavailableError
from servtuner_api.targets.common import (
    CheckUnavailableError,
    SecretStoreUnavailableError,
    TargetConflictError,
    TargetInputError,
    TargetNotFoundError,
)
from servtuner_api.tuning.models import SessionConflictError, SessionNotFoundError
from servtuner_api.tuning.proposer import ProposeError

logger = logging.getLogger(__name__)

# 4xx answers of the API server that are no verdict on the request: servtuner's own token was not
# accepted, a timeout, and throttling.
NOT_A_REFUSAL = frozenset(
    {httpx2.codes.UNAUTHORIZED, httpx2.codes.REQUEST_TIMEOUT, httpx2.codes.TOO_MANY_REQUESTS}
)

JSON_CONTENT_TYPE = "application/json"


def json_body_schema(model: type[BaseModel]) -> dict[str, Any]:
    """Document a raw-bytes request body in OpenAPI.

    POST /runs and POST /runs/{id}/events read the raw body, so FastAPI cannot
    infer it. The bytes must reach schema validation untouched: pydantic alone
    accepts the explicit nulls the schema rejects (schema/CLAUDE.md).
    """
    return {
        "requestBody": {
            "required": True,
            "content": {
                JSON_CONTENT_TYPE: {"schema": {"$ref": f"#/components/schemas/{model.__name__}"}}
            },
        }
    }


def service_of(request: Request) -> RunService:
    service: RunService = request.app.state.service
    return service


Service = Annotated[RunService, Depends(service_of)]


def may_use_any_secret(request: Request) -> bool:
    allowed: bool = request.state.principal.can(Action.SECRETS_WRITE)
    return allowed


# Whether the caller may name any Secret in a RunSpec, or only as a saved target does
# (targets/secret_use.py).
AnySecret = Annotated[bool, Depends(may_use_any_secret)]


def may_write_targets(request: Request) -> bool:
    allowed: bool = request.state.principal.can(Action.TARGETS_WRITE)
    return allowed


# Whether the caller may set any flag of a managed server, or only performance knobs
# (tuning/knob_use.py).
AnyKnob = Annotated[bool, Depends(may_write_targets)]


async def raw_body(request: Request) -> bytes:
    return await request.body()


async def storable_body(request: Request) -> None:
    """App-wide, so no route or model has to know what Postgres cannot store."""
    try:
        check_storable(await request.body())
    except InvalidDocumentError as error:
        raise unprocessable(error) from error


# The untouched request body. Only reading it needs the event loop, so a route that takes it stays a
# plain function, which FastAPI runs in a worker thread: a service call blocks, and on the event
# loop it would stop every other request.
RawBody = Annotated[bytes, Depends(raw_body)]


def unprocessable(error: InvalidDocumentError) -> HTTPException:
    return HTTPException(
        status.HTTP_422_UNPROCESSABLE_CONTENT,
        detail={"message": "document rejected", "violations": error.violations},
    )


def run_not_found(run_id: str) -> HTTPException:
    return HTTPException(status.HTTP_404_NOT_FOUND, f"run {run_id} not found")


def run_or_404(service: RunService, run_id: str) -> RunRow:
    run = service.get_run(run_id) if ULID_PATTERN.match(run_id) else None
    if run is None:
        raise run_not_found(run_id)
    return run


def blocked(message: str, error: DeleteBlockedError) -> HTTPException:
    return HTTPException(status.HTTP_409_CONFLICT, {"message": message, "blocks": error.blocks})


def experiment_or_404(service: RunService, name: str) -> None:
    if service.experiments.get_row(name) is None:
        raise HTTPException(status.HTTP_404_NOT_FOUND, f"experiment {name} not found")


@contextmanager
def target_errors() -> Iterator[None]:
    """Map the saved-target errors to HTTP. Messages never carry a key."""
    try:
        yield
    except TargetInputError as error:
        raise HTTPException(
            status.HTTP_422_UNPROCESSABLE_CONTENT,
            detail={"message": "rejected", "violations": error.violations},
        ) from None
    except TargetNotFoundError as error:
        raise HTTPException(status.HTTP_404_NOT_FOUND, str(error)) from None
    except TargetConflictError as error:
        raise HTTPException(status.HTTP_409_CONFLICT, str(error)) from None
    except (SecretStoreUnavailableError, CheckUnavailableError) as error:
        raise HTTPException(status.HTTP_503_SERVICE_UNAVAILABLE, str(error)) from None


@contextmanager
def session_errors() -> Iterator[None]:
    """Map the tuning session errors to HTTP."""
    try:
        yield
    except SessionNotFoundError as error:
        raise HTTPException(status.HTTP_404_NOT_FOUND, str(error)) from None
    except SessionConflictError as error:
        raise HTTPException(status.HTTP_409_CONFLICT, str(error)) from None
    except (ProposeError, ValidatorUnavailableError) as error:
        raise HTTPException(status.HTTP_503_SERVICE_UNAVAILABLE, str(error)) from None


def _cannot_deploy(problems: list[str]) -> HTTPException:
    return HTTPException(
        status.HTTP_422_UNPROCESSABLE_CONTENT,
        detail={"message": "cannot deploy", "violations": problems},
    )


@contextmanager
def deploy_errors() -> Iterator[None]:
    """Map the deployer's errors to HTTP, and the Kubernetes client's: what the API server refuses
    (a quota, an admission webhook, missing RBAC, an immutable field) is said in its own words."""
    try:
        yield
    except DeployInputError as error:
        raise _cannot_deploy(error.problems) from None
    except OwnershipError as error:
        raise HTTPException(status.HTTP_409_CONFLICT, str(error)) from None
    except (DeployerUnavailableError, LauncherError) as error:
        raise HTTPException(status.HTTP_503_SERVICE_UNAVAILABLE, str(error)) from None
    except httpx2.HTTPError as error:  # lightkube's errors: its ApiError is one
        code = (error.status.code or 0) if isinstance(error, ApiError) else 0
        logger.warning("Kubernetes call failed (status %s): %r", code or "none", error)
        if httpx2.codes.is_client_error(code) and code not in NOT_A_REFUSAL:
            raise _cannot_deploy([f"Kubernetes refused it: {error}"]) from None
        raise HTTPException(
            status.HTTP_503_SERVICE_UNAVAILABLE, f"the Kubernetes API server failed: {error}"
        ) from None
