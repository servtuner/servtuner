"""Storing, deploying and tearing down managed targets."""

from __future__ import annotations

from collections.abc import Callable, Mapping
from datetime import UTC, datetime
from typing import TYPE_CHECKING, Any

from servtuner_api.database import ManagedTargetRow
from servtuner_api.deployer.dra import SidecarSharing
from servtuner_api.deployer.lmcache import split_knobs, with_offload_choice
from servtuner_api.deployer.redact import redact_secrets
from servtuner_api.deployer.sidecar import SIDECAR_CONTAINER
from servtuner_api.ids import new_ulid
from servtuner_api.managed_targets.fields import SecretKeyRef
from servtuner_api.managed_targets.kv_offload import (
    DEFAULT_SIDECAR_DEVICE_CLASS,
    deployed_with_offload,
    lmcache_port_clash,
    placement_moved,
)
from servtuner_api.managed_targets.node_gpus import NodeLister
from servtuner_api.managed_targets.runs import (
    HOST_CREDENTIAL_FIELDS,
    host_credential,
    host_has_slot,
    managed_credential_name,
    run_target,
    with_host_credential,
    with_kept_credentials,
)
from servtuner_api.managed_targets.spec import (
    HostTargetSpec,
    ManagedTargetSpec,
    parse_spec,
    spaced_flag,
)
from servtuner_api.managed_targets.views import (
    BootProbeRequest,
    BootProbeView,
    DeploymentView,
    DeployRequest,
    LauncherCheckView,
    LogView,
    ManagedTargetCreate,
    ManagedTargetResource,
    ReadinessView,
)
from servtuner_api.models.generated.boot_results_schema import TuningBootResult
from servtuner_api.models.generated.host_machine_schema import HostMachine
from servtuner_api.price_book import PriceBook, infra_pricing
from servtuner_api.records.repository import RunRepository
from servtuner_api.resources.targets import CredentialInput
from servtuner_api.secret_store import SecretStore
from servtuner_api.targets.common import (
    TOKEN_KEY,
    SecretStoreUnavailableError,
    TargetConflictError,
    TargetInputError,
    TargetNotFoundError,
    check_target_shape,
    parse_body,
)

if TYPE_CHECKING:
    from servtuner_api.deployer.kubernetes import Deployer
    from servtuner_api.deployer.launcher import LauncherDeployer


class DeployerUnavailableError(RuntimeError):
    """No deployer: managed targets are deployed only by the api running in Kubernetes."""


# Why a deploy cannot happen on this install: the deploy routes' refusal, and what /run-defaults
# tells the UI before anyone clicks.
NO_KUBERNETES_DEPLOYER = "This install can't deploy servers on Kubernetes: {why}"
# Why, by the setting that is missing (server.build_deployer).
NOT_KUBERNETES_RUNNER = (
    "it runs bench with the subprocess runner, or outside Kubernetes. An operator installs "
    "servtuner with its Helm chart and runner: kubernetes to deploy them"
)
NO_BENCH_BINARY = "its api has no servtuner binary to render the server's flags"
NO_MANAGED_NAMESPACE = (
    "it has no namespace for managed servers (the chart's managedServers.namespace)"
)
NO_HOST_DEPLOYER = (
    "This install can't deploy servers on hosts: its api has no servtuner binary or no "
    "secret store for launcher tokens. An operator sets both up"
)


class ManagedTargetService:
    """Managed targets: CRUD, with every Kubernetes one in servtuner's managed namespace, and
    deploys."""

    def __init__(
        self,
        repository: RunRepository,
        managed_namespace: str | None,
        deployer: Deployer | None = None,
        clock: Callable[[], datetime] = lambda: datetime.now(UTC),
        host_deployer: LauncherDeployer | None = None,
        secret_store: SecretStore | None = None,
        node_lister: NodeLister | None = None,
        no_deployer_reason: str | None = None,
    ) -> None:
        self._repository = repository
        self._namespace = managed_namespace
        self._deployer = deployer
        # Why deployer is None: which setting is missing, for the refusal and the UI.
        self._no_deployer = NO_KUBERNETES_DEPLOYER.format(
            why=no_deployer_reason or NOT_KUBERNETES_RUNNER
        )
        self._host_deployer = host_deployer
        self._secret_store = secret_store
        self._clock = clock
        # Reads the nodes' GPU labels for the fit estimate (Kubernetes only).
        self.node_lister = node_lister

    @property
    def managed_namespace(self) -> str | None:
        """The namespace every Kubernetes managed server runs in; None when they are off."""
        return self._namespace

    def list_targets(self) -> list[ManagedTargetRow]:
        return self._repository.list_managed_targets()

    def get(self, target_id: str) -> ManagedTargetRow:
        row = self._repository.get_managed_target(target_id)
        if row is None:
            raise TargetNotFoundError(f"no managed target {target_id}")
        return row

    def create(self, raw: bytes, warnings: list[str] | None = None) -> ManagedTargetRow:
        """Store a new target; ``warnings``, when given, receives what may still stop its deploy
        (a sidecar's GPUs the cluster does not publish now)."""
        body = self._checked(raw, current_id=None)
        found = self._sidecar_warnings(body.spec, None) + self._key_secret_warnings(body.spec, None)
        if warnings is not None:
            warnings += found
        now = self._clock()
        row = ManagedTargetRow(
            id=new_ulid(),
            name=body.name,
            description=body.description,
            namespace=body.namespace,
            spec=body.spec.model_dump(mode="json", exclude_none=True),
            created_at=now,
            updated_at=now,
        )
        self._repository.insert_managed_target(row)
        return row

    def update(
        self, target_id: str, raw: bytes, warnings: list[str] | None = None
    ) -> ManagedTargetRow:
        """Store the new spec. A running target (deployed, not scaled down) whose LMCache moves
        (kv_offload placement) is redeployed first, with the knobs it runs and the whole new spec:
        other changes in the same body deploy with it, while the same changes without a move are
        only stored until the next deploy. The redeploy restarts the pod (with LMCache in a
        sidecar, its cache starts empty). Its runs record the placement from the spec, so the pod
        must match it; a deploy the new spec cannot have leaves both unchanged. A change that would
        lose track of what is deployed is refused (``_moved``). ``warnings`` as for create."""
        row = self.get(target_id)
        body = self._checked(raw, current_id=target_id)
        stored = parse_spec(row.spec)
        if row.deployment is not None and (moved := _moved(row, stored, body)):
            raise TargetConflictError(
                f"{row.name} has a deployment, running or scaled down, so its {', '.join(moved)}"
                " cannot change: servtuner would lose track of what it deployed. Delete the server"
                " and add it again instead"
            )
        found = self._sidecar_warnings(body.spec, stored) + self._key_secret_warnings(
            body.spec, stored
        )
        if warnings is not None:
            warnings += found
        spec = with_kept_credentials(stored, body.spec)
        redeployed: dict[str, Any] = {}
        if row.deployment is not None and placement_moved(stored, spec):
            if row.deployment.get("scaled_down_at") is None:
                assert body.namespace is not None  # _checked fills or refuses it
                redeployed["deployment"] = self._deployed(
                    row.name, body.namespace, spec, row.deployment["knobs"]
                ).model_dump(mode="json")
        # A Secret servtuner made for a credential the new spec no longer points at (removed with
        # a null, or replaced by one the user names) is servtuner's to delete: nothing else would.
        self._forget_dropped_credentials(row.id, stored, spec)
        updated = self._repository.update_managed_target(
            target_id,
            name=body.name,
            description=body.description,
            namespace=body.namespace,
            spec=spec.model_dump(mode="json", exclude_none=True),
            updated_at=self._clock(),
            **redeployed,
        )
        assert updated is not None
        return updated

    def delete(self, target_id: str) -> None:
        """Tear down what was deployed (the model cache stays), then forget the target."""
        row = self.get(target_id)
        spec = parse_spec(row.spec)
        if row.deployment is not None:
            self._require_deployer(spec).teardown(row.name, row.namespace, spec)
        # Every Secret servtuner may have made for it, whether or not the spec still names it.
        if isinstance(spec, HostTargetSpec) and self._secret_store is not None:
            for slot in HOST_CREDENTIAL_FIELDS:
                self._secret_store.delete(managed_credential_name(row.id, slot))
        self._repository.delete_managed_target(target_id)

    def deploy(self, target_id: str, raw: bytes, restart: bool = False) -> ManagedTargetRow:
        """Apply the target with these knobs; readiness is polled separately. ``restart`` boots
        it again even when the knobs are those already deployed."""
        row = self.get(target_id)
        body = parse_body(raw, DeployRequest)
        deployment = self._deployed(
            row.name, row.namespace, parse_spec(row.spec), body.knobs, restart
        )
        updated = self._repository.update_managed_target(
            target_id, deployment=deployment.model_dump(mode="json")
        )
        assert updated is not None
        return updated

    def _deployed(
        self,
        name: str,
        namespace: str,
        spec: ManagedTargetSpec | HostTargetSpec,
        knobs: Mapping[str, Any],
        restart: bool = False,
    ) -> DeploymentView:
        """Apply the spec with these knobs: the deployment to record."""
        deployed_at = self._clock()
        args = self._require_deployer(spec).deploy(
            name,
            namespace,
            spec,
            knobs,
            restarted_at=deployed_at.isoformat() if restart else None,
        )
        # A host's deploy opens LMCache's frontend when servtuner has its key
        # (render_host_kv_offload).
        frontend_open = (
            isinstance(spec, HostTargetSpec)
            and spec.kv_offload is not None
            and spec.kv_offload.api_key is not None
            and deployed_with_offload(args)
        )
        return DeploymentView(
            knobs=dict(knobs),
            args=args,
            deployed_at=deployed_at,
            lmcache_frontend_open=frontend_open or None,
        )

    def readiness(self, target_id: str) -> ReadinessView:
        row = self.get(target_id)
        if row.deployment is None:
            return ReadinessView(state="failed", reason="not deployed yet")
        spec = parse_spec(row.spec)
        readiness = self._require_deployer(spec).poll(
            row.id, row.name, row.namespace, spec, row.deployment
        )
        return ReadinessView.of(readiness)

    def boot_probe(self, target_id: str, raw: bytes) -> BootProbeView:
        """Poll the deployed configuration as a boot probe: no load, only its KV capacity."""
        row = self.get(target_id)
        body = parse_body(raw, BootProbeRequest)
        if row.deployment is None:
            return BootProbeView(readiness=ReadinessView(state="failed", reason="not deployed yet"))
        spec = parse_spec(row.spec)
        readiness, result = self._require_deployer(spec).boot_result(
            row.id, row.name, row.namespace, spec, row.deployment, body.tokens_per_request
        )
        return BootProbeView(
            readiness=ReadinessView.of(readiness),
            result=None if result is None else TuningBootResult.model_validate(result),
        )

    def scale_down(self, target_id: str) -> None:
        """Free the GPU: the Deployment goes to 0 replicas (a host's vLLM stops); the rest stays."""
        row = self.get(target_id)
        spec = parse_spec(row.spec)
        self._require_deployer(spec).scale_to_zero(row.name, row.namespace, spec)
        if row.deployment is not None:
            deployment = {**row.deployment, "scaled_down_at": self._clock().isoformat()}
            self._repository.update_managed_target(target_id, deployment=deployment)

    def logs(self, target_id: str, tail_lines: int, container: str | None = None) -> LogView:
        """The newest vLLM instance's last lines (a crash-looping pod's last exit included), or
        those of LMCache's sidecar (``container``), its secrets redacted: SGLang logs its API key
        at startup."""
        row = self.get(target_id)
        spec = parse_spec(row.spec)
        if container == SIDECAR_CONTAINER:
            if not (
                isinstance(spec, ManagedTargetSpec)
                and spec.kv_offload is not None
                and spec.kv_offload.placement == "sidecar"
            ):
                raise TargetInputError(
                    [
                        "container lmcache is LMCache's sidecar (kv_offload placement sidecar):"
                        " elsewhere LMCache's lines are in vLLM's log"
                    ]
                )
            if self._deployer is None:
                raise DeployerUnavailableError(self._no_deployer)
            log = self._deployer.recent_log(
                row.name, row.namespace, spec, tail_lines, SIDECAR_CONTAINER
            )
        else:
            log = self._require_deployer(spec).recent_log(row.name, row.namespace, spec, tail_lines)
        return LogView(source=log.source, lines=redact_secrets(log.text).splitlines())

    def installed_vllm_version(self, target_id: str) -> str | None:
        """A host target's vLLM version as its launcher reports it, before any boot; None for a
        Kubernetes target (its pinned image fixes the version) or when the launcher cannot say."""
        spec = parse_spec(self.get(target_id).spec)
        if not isinstance(spec, HostTargetSpec) or self._host_deployer is None:
            return None
        return self._host_deployer.installed_vllm_version(spec)

    def check_launcher(self, target_id: str) -> LauncherCheckView:
        """Reach the host's launcher with its token, before a deploy depends on it."""
        row = self.get(target_id)
        spec = parse_spec(row.spec)
        if not isinstance(spec, HostTargetSpec):
            raise TargetInputError(["only a host target has a launcher"])
        check = self._require_host_deployer().check(spec)
        return LauncherCheckView(
            status=check.status,
            message=check.message,
            vllm_state=check.vllm_state,
            vllm_args=check.vllm_args,
        )

    def resource(
        self, row: ManagedTargetRow, warnings: list[str] | None = None
    ) -> ManagedTargetResource:
        """The resource, with a host target's host for its runs' hardware and prices, or the price
        book's prices for a Kubernetes target's runs."""
        host_id = row.spec.get("host_id")
        host = self._repository.get_host(host_id) if isinstance(host_id, str) else None
        book = self._repository.get_price_book()
        install_pricing = (
            None if book is None else infra_pricing(PriceBook.model_validate(book.book))
        )
        resource = ManagedTargetResource.from_row(row, host, install_pricing)
        return resource.model_copy(update={"warnings": warnings}) if warnings else resource

    def run_target_now(self, row: ManagedTargetRow) -> dict[str, Any]:
        """The RunSpec target of a run starting now: the resource's, and a host target's with the
        args its launcher reports the server runs with (target.launcher), so the run's snapshot
        reads vLLM's knobs and KV connector from them as from a pod's. The launcher's token is
        used here and goes nowhere else."""
        target = self.resource(row).run_target.model_dump(mode="json", exclude_none=True)
        spec = parse_spec(row.spec)
        if isinstance(spec, HostTargetSpec):
            args = self._require_host_deployer().running_args(spec)
            if args is not None:
                target["launcher"] = {"args": args}
        return target

    def machine(self, target_id: str) -> HostMachine:
        """What a host target's machine is, as its launcher reads it (GET /machine)."""
        row = self.get(target_id)
        spec = parse_spec(row.spec)
        if not isinstance(spec, HostTargetSpec):
            raise TargetInputError(["only a host target has a launcher to read its machine"])
        return self._require_host_deployer().machine(spec)

    def machine_at(self, launcher_url: str, token: str) -> HostMachine:
        """What the machine behind a launcher is, before any target names it (a pasted token)."""
        return self._require_host_deployer().machine_at(launcher_url, token)

    # --- a host target's credentials (write-only, like saved targets' keys)

    def set_credential(self, target_id: str, slot: str, raw: bytes) -> ManagedTargetRow:
        """Keep a pasted token in a Secret servtuner owns, or point at a Secret the user names."""
        row, spec = self._host_row(target_id, slot)
        body = parse_body(raw, CredentialInput)
        if body.username is not None or body.password is not None:
            raise TargetInputError(["a host credential is a token: give value or external"])
        if (body.value is None) == (body.external is None):
            raise TargetInputError(["give exactly one of value and external"])
        if body.external is not None:
            ref = SecretKeyRef(name=body.external.name, key=body.external.key or TOKEN_KEY)
        else:
            if self._secret_store is None:
                raise SecretStoreUnavailableError(
                    "no secret store is configured (SERVTUNER_SECRET_STORE), so servtuner cannot "
                    "keep the token; name a Secret you manage with external instead"
                )
            assert body.value is not None
            name = managed_credential_name(row.id, slot)
            self._secret_store.put(name, {TOKEN_KEY: body.value.get_secret_value()}, row.id)
            ref = SecretKeyRef(name=name, key=TOKEN_KEY)
        if ref.name != managed_credential_name(row.id, slot):
            self._forget_credential(row.id, slot, spec)
        return self._save_ref(row, spec, slot, ref)

    def clear_credential(self, target_id: str, slot: str) -> ManagedTargetRow:
        row, spec = self._host_row(target_id, slot)
        self._forget_credential(row.id, slot, spec)
        return self._save_ref(row, spec, slot, None)

    def _host_row(self, target_id: str, slot: str) -> tuple[ManagedTargetRow, HostTargetSpec]:
        row = self.get(target_id)
        spec = parse_spec(row.spec)
        if not isinstance(spec, HostTargetSpec):
            raise TargetInputError(
                ["only a host target keeps credentials here (Kubernetes: hf_token names a Secret)"]
            )
        if slot not in HOST_CREDENTIAL_FIELDS:
            raise TargetInputError(
                [f"a host target has the slots {', '.join(HOST_CREDENTIAL_FIELDS)}"]
            )
        if not host_has_slot(spec, slot):
            raise TargetInputError(
                ["lmcache_api_key is LMCache's key: give the target kv_offload first"]
            )
        return row, spec

    def _save_ref(
        self, row: ManagedTargetRow, spec: HostTargetSpec, slot: str, ref: SecretKeyRef | None
    ) -> ManagedTargetRow:
        changed = with_host_credential(spec, slot, ref)
        updated = self._repository.update_managed_target(
            row.id,
            spec=changed.model_dump(mode="json", exclude_none=True),
            updated_at=self._clock(),
        )
        assert updated is not None
        return updated

    def _forget_dropped_credentials(
        self,
        target_id: str,
        old: ManagedTargetSpec | HostTargetSpec,
        new: ManagedTargetSpec | HostTargetSpec,
    ) -> None:
        if not isinstance(old, HostTargetSpec):
            return
        for slot in HOST_CREDENTIAL_FIELDS:
            kept = host_credential(new, slot) if isinstance(new, HostTargetSpec) else None
            if kept is None or kept.name != managed_credential_name(target_id, slot):
                self._forget_credential(target_id, slot, old)

    def _forget_credential(
        self, target_id: str, slot: str, spec: ManagedTargetSpec | HostTargetSpec
    ) -> None:
        """Delete the Secret servtuner made for this slot, if the spec still points at it."""
        is_host_slot = isinstance(spec, HostTargetSpec) and slot in HOST_CREDENTIAL_FIELDS
        ref = host_credential(spec, slot) if is_host_slot else None
        if ref is not None and ref.name == managed_credential_name(target_id, slot):
            if self._secret_store is not None:
                self._secret_store.delete(ref.name)

    def knob_args(self, target_id: str, knobs: Mapping[str, Any]) -> list[str]:
        """The flags of a knob set, from bench's knob table (for the recommendation)."""
        row = self.get(target_id)
        spec = parse_spec(row.spec)
        # vLLM's flags only: the kv_offload knob picks whether LMCache runs, and LMCache's own
        # knobs are its server's flags, not vLLM's.
        spec, knobs = with_offload_choice(spec, knobs)
        server_knobs, _ = split_knobs(knobs)
        return self._require_deployer(spec).render_knobs(server_knobs, spec.server)

    @property
    def kubernetes_deploy_unavailable(self) -> str | None:
        """Why this install cannot deploy on Kubernetes, or None when it can."""
        return None if self._deployer is not None else self._no_deployer

    def sidecar_sharing(self) -> SidecarSharing | None:
        """Whether this install's cluster can run LMCache in a sidecar, and with which device
        classes; None without a deployer, which has no cluster to ask."""
        if self._deployer is None:
            return None
        return self._deployer.sidecar_sharing()

    @property
    def host_deploy_unavailable(self) -> str | None:
        """Why this install cannot drive a host's launcher, or None when it can."""
        return None if self._host_deployer is not None else NO_HOST_DEPLOYER

    def _require_host_deployer(self) -> LauncherDeployer:
        if self._host_deployer is None:
            raise DeployerUnavailableError(NO_HOST_DEPLOYER)
        return self._host_deployer

    def deploy_unavailable(self, spec: ManagedTargetSpec | HostTargetSpec) -> str | None:
        """Why this install cannot deploy a target placed as spec is, or None when it can."""
        if isinstance(spec, HostTargetSpec):
            return self.host_deploy_unavailable
        return self.kubernetes_deploy_unavailable

    def _require_deployer(
        self, spec: ManagedTargetSpec | HostTargetSpec
    ) -> Deployer | LauncherDeployer:
        if isinstance(spec, HostTargetSpec):
            return self._require_host_deployer()
        if self._deployer is None:
            raise DeployerUnavailableError(self._no_deployer)
        return self._deployer

    def _placed(self, body: ManagedTargetCreate) -> ManagedTargetCreate:
        """Every Kubernetes managed server lives in the one managed namespace; a host target
        names the namespace label of its series."""
        if not isinstance(body.spec, ManagedTargetSpec):
            if body.namespace is None:
                missing = "namespace: a host target needs its series' namespace label"
                raise TargetInputError([missing])
            return body
        if self._namespace is None:
            raise TargetInputError(
                ["Kubernetes managed servers are off on this install (the chart's managedServers)"]
            )
        if body.namespace not in (None, self._namespace):
            raise TargetInputError(
                [f"namespace: managed servers run in {self._namespace}, not {body.namespace}"]
            )
        return body.model_copy(update={"namespace": self._namespace})

    def _checked(self, raw: bytes, current_id: str | None) -> ManagedTargetCreate:
        body = self._placed(parse_body(raw, ManagedTargetCreate))
        assert body.namespace is not None  # _placed fills or refuses it
        other = self._repository.managed_target_named(body.name)
        if other is not None and other.id != current_id:
            raise TargetConflictError(f"managed target {other.name} already uses this name")
        host_id = getattr(body.spec, "host_id", None)
        if host_id is not None and self._repository.get_host(host_id) is None:
            raise TargetInputError([f"spec.host_id: no host {host_id}"])
        if isinstance(body.spec, HostTargetSpec) and (clash := lmcache_port_clash(body.spec)):
            raise TargetInputError([f"spec.kv_offload: {clash}"])
        if problem := spaced_flag(body.spec.base_flags):
            raise TargetInputError([f"spec.base_flags: {problem}"])
        check_target_shape(run_target(body.name, body.namespace, body.spec))
        return body

    def _key_secret_warnings(
        self,
        spec: ManagedTargetSpec | HostTargetSpec,
        stored: ManagedTargetSpec | HostTargetSpec | None,
    ) -> list[str]:
        """LMCache's key Secret checked on save, not first at Deploy: a warning, since the Secret
        may be created after the server is saved. Only a new or changed reference is checked, so
        an unrelated edit never depends on the cluster."""
        offload = spec.kv_offload if isinstance(spec, ManagedTargetSpec) else None
        key = offload.api_key if offload is not None else None
        before = stored.kv_offload if isinstance(stored, ManagedTargetSpec) else None
        if key is None or self._deployer is None or self._namespace is None:
            return []
        if before is not None and before.api_key == key:
            return []
        if self._deployer.cluster.secret_value(self._namespace, key.name, key.key) is not None:
            return []
        return [
            f"spec.kv_offload.api_key: Secret {self._namespace}/{key.name} has no key {key.key}"
            " yet: Deploy fails until it does"
        ]

    def _sidecar_warnings(
        self,
        spec: ManagedTargetSpec | HostTargetSpec,
        stored: ManagedTargetSpec | HostTargetSpec | None,
    ) -> list[str]:
        """A sidecar's claim against the cluster's DRA: refused when the cluster has no DRA or no
        such device class, warned when it may not be allocated now. Only a new sidecar, or one
        that names another class, is checked: an unrelated edit never depends on the cluster."""
        offload = spec.kv_offload if isinstance(spec, ManagedTargetSpec) else None
        # Without a deployer nothing can be deployed anyway, so there is no cluster to ask.
        if offload is None or offload.placement != "sidecar" or self._deployer is None:
            return []
        before = stored.kv_offload if isinstance(stored, ManagedTargetSpec) else None
        if (
            before is not None
            and before.placement == "sidecar"
            and before.device_class == offload.device_class
        ):
            return []
        device_class = offload.device_class or DEFAULT_SIDECAR_DEVICE_CLASS
        refusal, warning = self._deployer.sidecar_sharing().class_check(device_class)
        if refusal is not None:
            raise TargetInputError([f"spec.kv_offload.placement: {refusal}"])
        return [] if warning is None else [f"spec.kv_offload.placement: {warning}"]


def _moved(
    row: ManagedTargetRow, stored: ManagedTargetSpec | HostTargetSpec, body: ManagedTargetCreate
) -> list[str]:
    """What an update changes of how a deployment is found: a Kubernetes server's objects by name in
    the namespace, a host's server through its launcher (its name and namespace only label it). A
    deployment left behind would hold its GPU with nothing to stop it, a scaled-down one its
    objects."""
    ways: dict[str, tuple[str, str | None]] = {"placement": (stored.placement, body.spec.placement)}
    if isinstance(stored, HostTargetSpec):
        new_url = getattr(body.spec, "launcher_url", "")
        ways["launcher_url"] = (stored.launcher_url.rstrip("/"), new_url.rstrip("/"))
    else:
        ways["name"] = (row.name, body.name)
        ways["namespace"] = (row.namespace, body.namespace)
    return [way for way, (current, new) in ways.items() if current != new]
