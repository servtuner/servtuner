"""Reading a managed target's pods: their containers' states, scheduling and readiness."""

from __future__ import annotations

from collections.abc import Mapping, Sequence
from typing import Any

from servtuner_api.deployer.base import Readiness
from servtuner_api.deployer.boot import SCHEDULING_RULES, BootFailure, match_rules
from servtuner_api.deployer.sidecar import SIDECAR_CONTAINER

# Waiting reasons that never clear by waiting: the deploy itself is wrong.
DEFECT_WAITING_REASONS = frozenset(
    {"ErrImagePull", "ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError"}
)


def annotations_of(item: Mapping[str, Any]) -> Mapping[str, str]:
    return (item.get("metadata") or {}).get("annotations") or {}


def server_container(pod: Mapping[str, Any]) -> str:
    """The name of the pod's model server container: its only regular container (LMCache's
    sidecar is an init container). vllm or sglang, or vllm for any server deployed before
    containers were named after their server."""
    # A pod read back may carry only its statuses; the regular ones are the server's.
    containers = (pod.get("spec") or {}).get("containers") or (pod.get("status") or {}).get(
        "containerStatuses"
    )
    return str(containers[0]["name"]) if containers else "vllm"  # the name before SGLang


def container_status(pod: Mapping[str, Any], container: str | None = None) -> dict[str, Any] | None:
    """A container's status: the model server's (None), or LMCache's sidecar (an init container,
    so its status is among the init containers')."""
    container = container or server_container(pod)
    status = pod.get("status") or {}
    for item in (status.get("containerStatuses") or []) + (
        status.get("initContainerStatuses") or []
    ):
        if item.get("name") == container:
            return dict(item)
    return None


def has_sidecar(pod: Mapping[str, Any]) -> bool:
    return container_status(pod, SIDECAR_CONTAINER) is not None


def container_args(pod: Mapping[str, Any]) -> list[str]:
    containers = (pod.get("spec") or {}).get("containers") or []
    return list(containers[0].get("args") or []) if containers else []


def is_deleting(pod: Mapping[str, Any]) -> bool:
    """Whether the pod is terminating: an old pod a rollout replaces, for one."""
    return bool((pod.get("metadata") or {}).get("deletionTimestamp"))


def has_ended(pod: Mapping[str, Any]) -> bool:
    """Whether the pod is over for good (evicted, for one). Its containers would restart in place,
    so an exit alone never ends it. Kubernetes keeps such a pod listed beside its replacement."""
    return (pod.get("status") or {}).get("phase") in ("Failed", "Succeeded")


def newest(pods: Sequence[dict[str, Any]]) -> dict[str, Any]:
    # RFC 3339 timestamps in UTC sort as strings.
    return max(pods, key=lambda pod: pod["metadata"].get("creationTimestamp") or "")


def last_end(pods: Sequence[dict[str, Any]]) -> str | None:
    """Why the newest pod that ended did, in Kubernetes' words ("Evicted: The node was low on
    resource: memory"), or None when none has: a server evicted again and again would otherwise
    only look slow to start."""
    ended = [pod for pod in pods if has_ended(pod)]
    if not ended:
        return None
    status = newest(ended)["status"]
    parts = (status.get("reason") or status["phase"], status.get("message"))
    return ": ".join(part for part in parts if part).rstrip(".")


def is_ready(pod: Mapping[str, Any]) -> bool:
    if is_deleting(pod):
        return False
    status = container_status(pod)
    return bool(status and status.get("ready"))


def _unscheduled_messages(pods: list[dict[str, Any]]) -> list[str]:
    """The scheduler's message for each pod it could not place."""
    return [
        str(condition.get("message", ""))
        for pod in pods
        for condition in (pod.get("status") or {}).get("conditions") or []
        if condition.get("type") == "PodScheduled" and condition.get("status") == "False"
    ]


def unschedulable_for_memory(pods: list[dict[str, Any]]) -> str | None:
    """The scheduler's message when a pod cannot be placed for lack of memory, else None."""
    return next(
        (message for message in _unscheduled_messages(pods) if "Insufficient memory" in message),
        None,
    )


def scheduling_failure(pods: list[dict[str, Any]]) -> BootFailure | None:
    """What the scheduler's message says about a pod it cannot place (SCHEDULING_RULES), with
    the message as its evidence."""
    for message in _unscheduled_messages(pods):
        if (failure := match_rules(SCHEDULING_RULES, message)) is not None:
            return failure
    return None


def pending_reason(pods: list[dict[str, Any]]) -> str:
    for pod in pods:
        for condition in (pod.get("status") or {}).get("conditions") or []:
            if condition.get("type") == "PodScheduled" and condition.get("status") == "False":
                # The scheduler ends its message with a period; the UI adds its own.
                reason = condition.get("message", condition.get("reason", "")).rstrip(".")
                if "Insufficient nvidia.com/gpu" in reason:
                    return f"not scheduled, no node has enough free GPUs: {reason}"
                return f"not scheduled: {reason}"
    for pod in pods:
        sidecar = container_status(pod, SIDECAR_CONTAINER)
        if sidecar is not None and not sidecar.get("started"):
            # vLLM's container starts only once LMCache's has passed its startup probe.
            return "waiting for LMCache's container to answer its health check"
    return "rolling out: the model is loading" if pods else "waiting for a pod"


def exit_outcome(status: Mapping[str, Any], *, any_exit: bool) -> Readiness | dict[str, Any] | None:
    """A container's boot so far: a defect that waiting never clears (a Readiness), the exit to
    classify (its terminated state), or None while it runs or has not ended badly. ``any_exit``
    counts an exit code 0 too."""
    state = status.get("state") or {}
    waiting = state.get("waiting") or {}
    if waiting.get("reason") in DEFECT_WAITING_REASONS:
        prefix = f"{status.get('name')}: " if status.get("name") == SIDECAR_CONTAINER else ""
        return Readiness(
            "failed", f"{prefix}{waiting['reason']}: {waiting.get('message', '')}".strip()
        )
    # Classify only while no newer instance runs, so the log read is the one that exited.
    # A restarted instance that is running is still loading: the next poll sees how it ends.
    if "running" in state:
        return None
    terminated = state.get("terminated") or (status.get("lastState") or {}).get("terminated")
    if not terminated or (not any_exit and terminated.get("exitCode", 0) == 0):
        return None
    return dict(terminated)


def boot_readiness(failure: BootFailure) -> Readiness:
    state_name = "infeasible" if failure.kind == "infeasible" else "failed"
    return Readiness(state_name, f"{failure.rule}: {failure.message}", failure=failure)
