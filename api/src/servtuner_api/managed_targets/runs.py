"""What a managed target's runs and sessions derive from it: the RunSpec target block, labels,
credentials, and the objectives they can rank by."""

from __future__ import annotations

from collections.abc import Mapping, Sequence
from typing import Any
from urllib.parse import urlsplit

from pydantic import BaseModel

from servtuner_api.managed_targets.fields import SecretKeyRef
from servtuner_api.managed_targets.kv_offload import LMCACHE_HTTP_PORT, deployed_with_offload
from servtuner_api.managed_targets.spec import (
    MANAGED_TARGET_LABEL,
    MANAGED_TARGET_NAME_LABEL,
    MANAGED_TARGET_RUN_LABEL,
    SERVING_PORT,
    HostTargetSpec,
    ManagedTargetSpec,
    TlsTransport,
)
from servtuner_api.resources.targets import CredentialStatus
from servtuner_api.targets.common import Slot

# What a tuning session may rank by, by what the target's runs will know. Token
# cost needs a router in front of priced providers, never a vLLM. Infrastructure cost needs the
# runs to carry prices (a priced host). A host's runs know their replicas and GPUs
# only from their host's declared hardware; no host run has a sized CPU request.
KUBERNETES_OBJECTIVES = (
    "slo_rps_per_gpu",  # servtuner propose's default
    "slo_max_rps",
    "slo_rps_per_replica",
    "slo_rps_per_core",
    "tokens_per_s_per_gpu",
    "p95_ttft_at_target_rps",
)


HOST_OBJECTIVES = ("slo_max_rps", "p95_ttft_at_target_rps")


HOST_HARDWARE_OBJECTIVES = ("slo_rps_per_gpu", "slo_rps_per_replica", "tokens_per_s_per_gpu")


INFRA_COST_OBJECTIVES = ("infra_cost_per_1k_requests", "infra_cost_per_1m_output_tokens")


def session_objectives(
    spec: ManagedTargetSpec | HostTargetSpec,
    hardware: Mapping[str, object] | None,
    is_priced: bool,
) -> list[str]:
    """The objectives a session on this target can rank by, the default first."""
    if isinstance(spec, HostTargetSpec):
        # A host keeps slo_max_rps as its default, so its sessions rank as they always have.
        objectives = list(HOST_OBJECTIVES) + (list(HOST_HARDWARE_OBJECTIVES) if hardware else [])
    elif spec.gpus == 0:
        # A CPU vLLM: nothing to divide by GPUs, so it ranks by its SLO-max like a bare host.
        per_gpu = {"slo_rps_per_gpu", "tokens_per_s_per_gpu"}
        objectives = ["slo_max_rps"] + [
            name for name in KUBERNETES_OBJECTIVES if name not in per_gpu | {"slo_max_rps"}
        ]
    else:
        objectives = list(KUBERNETES_OBJECTIVES)
    return objectives + (list(INFRA_COST_OBJECTIVES) if is_priced else [])


def ca_secret_name(name: str) -> str:
    """The runs-namespace Secret holding a tls target's ca.crt.

    bench Jobs run in the runs namespace and cannot mount a Secret from the
    managed one, so the deployer copies ca.crt here.
    """
    return f"servtuner-managed-{name}-ca"


def lmcache_key_secret_name(name: str) -> str:
    """The runs-namespace Secret holding a target's LMCache frontend key (key ``token``), copied
    from the managed namespace as the CA is, so bench can read the frontend."""
    return f"servtuner-managed-{name}-lmcache"


# The key of the copied LMCache key Secret.
LMCACHE_KEY_FIELD = "token"


def host_kv_offload(
    spec: HostTargetSpec, deployed_args: Sequence[str] | None, frontend_open: bool | None = None
) -> dict[str, Any] | None:
    """A host target's RunSpec kv_offload: LMCache's frontend on the vLLM endpoint's host, with
    the key, when LMCache runs and its frontend is open. Without the key the deploy keeps the
    frontend on the host's loopback (render_host_kv_offload), where bench cannot reach it.

    ``frontend_open`` is what the current deployment opened (its lmcache_frontend_open): a key
    given after a keyless deploy opens nothing until the next deploy. None, with no deployment
    recorded: what a deploy of this spec would open."""
    offloaded = deployed_args is None or deployed_with_offload(deployed_args)
    if spec.kv_offload is None or spec.kv_offload.api_key is None or not offloaded:
        return None
    if frontend_open is False:
        return None
    host = urlsplit(spec.endpoint).hostname
    if not host:
        return None
    address = f"[{host}]" if ":" in host else host
    key = spec.kv_offload.api_key
    return {
        "type": spec.kv_offload.kind,
        # Plain HTTP, as LMCache serves it: the launcher's TLS does not cover it.
        "endpoint": f"http://{address}:{spec.kv_offload.http_port or LMCACHE_HTTP_PORT}",
        "auth": {"secretRef": {"name": key.name, "key": key.key}},
        "tls": {"enabled": False},
    }


def run_target(
    name: str,
    namespace: str,
    spec: ManagedTargetSpec | HostTargetSpec,
    hardware: Mapping[str, object] | None = None,
    deployed_args: Sequence[str] | None = None,
    frontend_open: bool | None = None,
) -> dict[str, Any]:
    """The RunSpec target block of a managed target's runs; a host target's carries its host's
    hardware (``hardware``) when the host's is known.

    The mode is written out, never left to a default. ``deployed_args`` are the current
    deployment's vLLM args, when there is one: they say whether LMCache runs. ``frontend_open``
    is whether a host's deployment opened LMCache's frontend (host_kv_offload).
    """
    if isinstance(spec, HostTargetSpec):
        # Off-cluster: Prometheus finds it by its scrape job's labels (RunSpec target.metrics).
        metrics: dict[str, Any] = {
            "job": spec.metrics.job,
            "namespace": namespace,
            "pod": spec.metrics.pod,
        }
        if spec.metrics.node:
            metrics["node"] = spec.metrics.node
        target: dict[str, Any] = {
            "type": spec.server,
            "endpoint": spec.endpoint,
            "model": spec.served_model_name or spec.model,
            "metrics": metrics,
            "tls": {"enabled": False},  # endpoint is http:// (plain by default)
        }
        if spec.auth:
            target["auth"] = {"secretRef": {"name": spec.auth.name, "key": spec.auth.key}}
        if hardware is not None:
            target["hardware"] = dict(hardware)
        offload = host_kv_offload(spec, deployed_args, frontend_open)
        if offload is not None:
            target["kv_offload"] = offload
        return target
    is_tls = isinstance(spec.transport, TlsTransport)
    scheme = "https" if is_tls else "http"
    tls: dict[str, Any] = (
        {"enabled": True, "caSecretRef": {"name": ca_secret_name(name)}}
        if is_tls
        else {"enabled": False}
    )
    target = {
        "type": spec.server,
        "endpoint": f"{scheme}://{name}.{namespace}.svc:{SERVING_PORT}/v1",
        "model": spec.served_model_name or spec.model,
        "workload": {"namespace": namespace, "selector": {MANAGED_TARGET_LABEL: name}},
        "tls": tls,
    }
    # The frontend only when LMCache runs: a deploy with the kv_offload knob off (deployed_args
    # without vLLM's connector) runs plain vLLM whatever the spec says.
    offloaded = deployed_args is None or deployed_with_offload(deployed_args)
    if spec.kv_offload is not None and offloaded:
        # LMCache's frontend is plain HTTP on the pod's network, with its key: vLLM's TLS does not
        # cover it.
        target["kv_offload"] = {
            "type": spec.kv_offload.kind,
            "placement": spec.kv_offload.placement,
            "endpoint": f"http://{name}.{namespace}.svc:{LMCACHE_HTTP_PORT}",
            "auth": {
                "secretRef": {"name": lmcache_key_secret_name(name), "key": LMCACHE_KEY_FIELD}
            },
            "tls": {"enabled": False},
        }
    return target


def deployed_run_target(
    name: str,
    namespace: str,
    spec: ManagedTargetSpec | HostTargetSpec,
    deployment: Mapping[str, Any] | None,
    hardware: Mapping[str, object] | None = None,
) -> dict[str, Any]:
    """The run target of what is deployed now: its vLLM args say whether LMCache runs, and a host's
    deployment says whether it opened LMCache's frontend. Without a deployment, what a deploy of
    this spec would give. The resource, readiness and boot probes all read the target this way."""
    if deployment is None:
        return run_target(name, namespace, spec, hardware)
    return run_target(
        name,
        namespace,
        spec,
        hardware,
        deployed_args=deployment["args"],
        frontend_open=bool(deployment.get("lmcache_frontend_open")),
    )


# A host target's write-only credentials (as saved targets keep keys), by
# slot, and the spec field each one fills: lmcache_api_key is kv_offload's api_key, a copy of the
# key the host's launcher gives LMCache (--lmcache-api-key-file).
LMCACHE_KEY_SLOT = Slot.LMCACHE_API_KEY.value
HOST_CREDENTIAL_FIELDS = {
    "launcher_token": "launcher_token",
    "api_key": "auth",
    LMCACHE_KEY_SLOT: "kv_offload.api_key",
}


def host_has_slot(spec: HostTargetSpec, slot: str) -> bool:
    """Whether a host target has this credential slot: LMCache's key only with kv_offload."""
    return slot in HOST_CREDENTIAL_FIELDS and (
        slot != LMCACHE_KEY_SLOT or spec.kv_offload is not None
    )


def host_credential(spec: HostTargetSpec, slot: str) -> SecretKeyRef | None:
    """The Secret a host credential slot points at, if any."""
    holder: object = spec
    for part in HOST_CREDENTIAL_FIELDS[slot].split("."):
        holder = getattr(holder, part, None)
        if holder is None:
            return None
    assert isinstance(holder, SecretKeyRef)
    return holder


def with_host_credential(
    spec: HostTargetSpec, slot: str, ref: SecretKeyRef | None
) -> HostTargetSpec:
    """The spec with a host credential slot pointing at ``ref`` (None clears it)."""
    if slot == LMCACHE_KEY_SLOT:
        if spec.kv_offload is None:
            raise ValueError("lmcache_api_key is for a host target with kv_offload")
        offload = spec.kv_offload.model_copy(update={"api_key": ref})
        return spec.model_copy(update={"kv_offload": offload})
    return spec.model_copy(update={HOST_CREDENTIAL_FIELDS[slot]: ref})


def mentions_host_credential(spec: HostTargetSpec, slot: str) -> bool:
    """Whether the request that gave this spec named the slot at all, a null included (pydantic's
    fields set): an update that leaves a slot out keeps its credential."""
    *parents, field = HOST_CREDENTIAL_FIELDS[slot].split(".")
    holder: BaseModel = spec
    for part in parents:
        holder = getattr(holder, part)
    return field in holder.model_fields_set


def with_kept_credentials(
    stored: ManagedTargetSpec | HostTargetSpec, new: ManagedTargetSpec | HostTargetSpec
) -> ManagedTargetSpec | HostTargetSpec:
    """The updated spec, with each credential slot it leaves out pointing where the stored spec's
    does; removing a credential takes an explicit null. A slot the new spec no longer has (no
    kv_offload, or a Kubernetes spec) has nothing to keep."""
    if not isinstance(stored, HostTargetSpec) or not isinstance(new, HostTargetSpec):
        return new
    for slot in HOST_CREDENTIAL_FIELDS:
        if host_has_slot(new, slot) and not mentions_host_credential(new, slot):
            new = with_host_credential(new, slot, host_credential(stored, slot))
    return new


def managed_credential_name(target_id: str, slot: str) -> str:
    """The Secret servtuner owns for a pasted credential (the secret store's namespace: runs)."""
    return f"servtuner-managed-{target_id.lower()}-{slot.replace('_', '-')}"


def credential_statuses(
    target_id: str, spec: ManagedTargetSpec | HostTargetSpec
) -> dict[str, CredentialStatus]:
    """Where each host credential lives, never its value: servtuner's Secret or one the user
    names."""
    if not isinstance(spec, HostTargetSpec):
        return {}
    statuses: dict[str, CredentialStatus] = {}
    for slot in HOST_CREDENTIAL_FIELDS:
        if not host_has_slot(spec, slot):
            continue
        ref = host_credential(spec, slot)
        if ref is None:
            statuses[slot] = CredentialStatus(is_set=False)
            continue
        is_managed = ref.name == managed_credential_name(target_id, slot)
        statuses[slot] = CredentialStatus(
            is_set=True, source="managed" if is_managed else "external", secret_name=ref.name
        )
    return statuses


def run_labels(target_id: str, name: str) -> dict[str, str]:
    """The labels every run of a managed target carries: its id, and its name for after it is
    deleted."""
    return {MANAGED_TARGET_RUN_LABEL: target_id.lower(), MANAGED_TARGET_NAME_LABEL: name}
