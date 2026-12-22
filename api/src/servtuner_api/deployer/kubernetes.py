"""The Deployer on a cluster: render, check ownership and Secrets, apply, poll. Its lightkube
client is deployer.cluster."""

from __future__ import annotations

from collections.abc import Callable, Collection, Mapping
from dataclasses import dataclass
from typing import Any, override

from servtuner_api.deployer.base import (
    AnySpec,
    BootProbes,
    Checker,
    DeployInputError,
    ForbiddenError,
    LMCacheRenderer,
    ManagedCluster,
    ObjectRef,
    OwnershipError,
    Readiness,
    ResourceTypeMissingError,
    VllmLog,
    kubernetes_spec,
)
from servtuner_api.deployer.boot import (
    LMCACHE_TIER_UNSCHEDULABLE,
    LOG_TAIL_LINES,
    SIDECAR_RUNNING_RULES,
    SIZING_LOG_TAIL_LINES,
    BootFailure,
    classify_boot_failure,
    match_rules,
)
from servtuner_api.deployer.dra import NO_DRA, SidecarSharing, read_sidecar_sharing
from servtuner_api.deployer.lmcache import (
    KvOffloadPod,
    render_kv_offload,
    split_knobs,
    with_offload_choice,
)
from servtuner_api.deployer.manifests import (
    CERTIFICATE_API_VERSION,
    CERTIFICATE_KIND,
    MANAGED_BY,
    MANAGED_BY_LABEL,
    PODMONITOR_KIND,
    RESTARTED_AT_ANNOTATION,
    Monitor,
    is_owned,
    labels_of,
    render_manifests,
    serving_args,
    tls_secret_name,
)
from servtuner_api.deployer.pods import (
    annotations_of,
    boot_readiness,
    container_args,
    container_status,
    exit_outcome,
    has_ended,
    has_sidecar,
    is_deleting,
    is_ready,
    last_end,
    newest,
    pending_reason,
    scheduling_failure,
    server_container,
    unschedulable_for_memory,
)
from servtuner_api.deployer.sidecar import (
    CLAIM_TEMPLATE_API_VERSION,
    CLAIM_TEMPLATE_KIND,
    SIDECAR_CONTAINER,
)
from servtuner_api.managed_targets.fields import ObjectStoreModel
from servtuner_api.managed_targets.kv_offload import deployed_with_offload, sidecar_knob_problems
from servtuner_api.managed_targets.runs import (
    LMCACHE_KEY_FIELD,
    ca_secret_name,
    deployed_run_target,
    lmcache_key_secret_name,
)
from servtuner_api.managed_targets.spec import MANAGED_TARGET_LABEL, ManagedTargetSpec, TlsTransport
from servtuner_api.secret_store import SecretStore


@dataclass
class Deployer(BootProbes):
    cluster: ManagedCluster
    render_knobs: Callable[[Mapping[str, Any], str], list[str]]
    checker: Checker
    store: SecretStore | None
    prometheus: dict[str, Any] | None = None
    monitor: Monitor = "podmonitor"
    image_pull_secrets: tuple[str, ...] = ()
    offline: bool = False
    # LMCache's flags (servtuner lmcache-args), for targets with kv_offload.
    render_lmcache: LMCacheRenderer | None = None
    # Air-gapped installs: the registry a sidecar's default image comes from.
    image_registry: str | None = None

    def deploy(
        self,
        name: str,
        namespace: str,
        any_spec: AnySpec,
        knobs: Mapping[str, Any],
        restarted_at: str | None = None,
    ) -> list[str]:
        """Apply the target with these knobs; returns the container args it rendered.
        ``restarted_at`` stamps the pod template, so even unchanged knobs boot a new pod."""
        spec, knobs = with_offload_choice(kubernetes_spec(any_spec), knobs)
        server_knobs, lmcache_knobs = split_knobs(knobs)
        kv_offload: KvOffloadPod | None = None
        connector_args: list[str] = []
        if spec.kv_offload is not None:
            if spec.kv_offload.placement == "sidecar" and (
                problems := sidecar_knob_problems(lmcache_knobs)
            ):
                raise DeployInputError(problems)
            if self.monitor == "scrape-annotations":
                raise DeployInputError([KV_OFFLOAD_NEEDS_PODMONITOR])
            if self.store is None:
                # The key's copy for bench needs it: say so before the pod takes a GPU.
                raise DeployInputError(
                    ["no secret store: LMCache's key cannot reach the runs namespace"]
                )
            kv_offload, connector_args = render_kv_offload(
                spec, lmcache_knobs, self.render_lmcache, self.image_registry
            )
        elif lmcache_knobs:
            raise DeployInputError(
                [
                    f"knobs {', '.join(sorted(lmcache_knobs))} set LMCache, which this target"
                    " does not run: add kv_offload to its spec"
                ]
            )
        if self.monitor == "scrape-annotations" and tls_secret_name(name, spec) is not None:
            # The community chart's servtuner-targets job has no CA for a private certificate, so
            # the scrape would fail and the deploy would only time out.
            raise DeployInputError(
                [
                    "transport with TLS needs the podmonitor monitor (the Prometheus Operator): "
                    "the "
                    "community chart's servtuner-targets job cannot verify the target's certificate"
                ]
            )
        args = serving_args(
            name, spec, self.render_knobs(server_knobs, spec.server) + connector_args
        )
        manifests = render_manifests(
            name,
            namespace,
            spec,
            args,
            self.monitor,
            self.image_pull_secrets,
            self.offline,
            kv_offload,
        )
        if restarted_at is not None:
            for manifest in manifests:
                if manifest["kind"] == "Deployment":
                    metadata = manifest["spec"]["template"].setdefault("metadata", {})
                    metadata.setdefault("annotations", {})[RESTARTED_AT_ANNOTATION] = restarted_at
        try:
            self._check_ownership(name, manifests)
            self._check_secrets(name, namespace, spec)
            # The kinds a cluster may lack first: without the Prometheus Operator, or without DRA,
            # the deploy fails before anything else is applied.
            for manifest in sorted(manifests, key=lambda item: item["kind"] not in OPTIONAL_KINDS):
                self.cluster.apply(manifest)
        except ResourceTypeMissingError as error:
            if error.kind == PODMONITOR_KIND:
                raise DeployInputError([NO_PODMONITOR]) from error
            if error.kind == CLAIM_TEMPLATE_KIND:
                raise DeployInputError([NO_DRA]) from error
            raise
        rendered = {
            manifest["metadata"]["name"]
            for manifest in manifests
            if manifest["kind"] == CLAIM_TEMPLATE_KIND
        }
        # The claim templates the pod no longer names: LMCache moved back into vLLM's container (or
        # off), or its GPUs changed. A pod's claim is its own, so the old pod keeps its GPUs until
        # it goes.
        self._delete_labelled(
            CLAIM_TEMPLATE_API_VERSION, CLAIM_TEMPLATE_KIND, name, namespace, rendered
        )
        return args

    def _delete_labelled(
        self, api_version: str, kind: str, name: str, namespace: str, keep: Collection[str] = ()
    ) -> None:
        """Delete the target's objects of a kind, whatever its spec says now, except ``keep``. A
        cluster that does not serve the kind, or a role that does not cover it (an api newer than
        its chart), cannot hold one servtuner made."""
        try:
            found = self.cluster.labelled(api_version, kind, namespace, labels_of(name))
        except ResourceTypeMissingError, ForbiddenError:
            return
        for item in found:
            if item["metadata"]["name"] not in keep and is_owned(item, name):
                self.cluster.delete(
                    ObjectRef(api_version, kind, namespace, item["metadata"]["name"])
                )

    def _delete_if_owned(self, ref: ObjectRef, name: str) -> None:
        try:
            existing = self.cluster.get(ref)
        except ResourceTypeMissingError:
            return  # the cluster has no such kind, so servtuner cannot have made one
        if existing is not None and is_owned(existing, name):
            self.cluster.delete(ref)

    @override
    def poll(
        self,
        target_id: str,
        name: str,
        namespace: str,
        any_spec: AnySpec,
        deployment: Mapping[str, Any],
    ) -> Readiness:
        """One readiness step: boot failures first, then rollout, args, CA copy and check-target."""
        spec = kubernetes_spec(any_spec)
        args = list(deployment["args"])

        workload = self.cluster.get(ObjectRef("apps/v1", "Deployment", namespace, name))
        if workload is None:
            return Readiness("failed", "the Deployment does not exist: deploy first")
        # An old pod a rollout is deleting stays listed while it terminates, and may exit on
        # SIGTERM: it says nothing about this boot, so no step below reads it.
        listed = self.cluster.pods(namespace, {MANAGED_TARGET_LABEL: name})
        pods = [pod for pod in listed if not (is_deleting(pod) or has_ended(pod))]
        # A pod from before a restart may still be listed with its old exit: not this boot's.
        restarted_at = annotations_of((workload.get("spec") or {}).get("template") or {}).get(
            RESTARTED_AT_ANNOTATION
        )
        for pod in pods:
            if annotations_of(pod).get(RESTARTED_AT_ANNOTATION) != restarted_at:
                continue
            outcome = self._boot_outcome(namespace, pod, spec.server)
            if outcome is not None:
                return outcome
        status = workload.get("status") or {}
        generation = (workload.get("metadata") or {}).get("generation", 0)
        rolled_out = (
            status.get("observedGeneration", 0) >= generation
            and status.get("updatedReplicas") == 1
            and status.get("readyReplicas") == 1
        )
        if not rolled_out:
            offloaded = spec.kv_offload is not None and deployed_with_offload(args)
            if offloaded and (unfit := unschedulable_for_memory(pods)):
                # The pod holds LMCache's memory tier (in either container), which the tuning
                # loop moves: a tier no node can give is a result about that configuration, not a
                # defect.
                return Readiness(
                    "infeasible",
                    f"no node has the memory for the pod with its LMCache tier: {unfit}",
                    failure=BootFailure(
                        kind="infeasible",
                        rule=LMCACHE_TIER_UNSCHEDULABLE,
                        message="no node can give the pod's memory with LMCache's tier",
                        excerpt=[unfit],
                    ),
                )
            if (unplaced := scheduling_failure(pods)) is not None:
                # Pending all the same: the GPUs another pod held (the old one's, during a
                # rollout) may still come free; a session gives up at its deploy timeout.
                return Readiness(
                    "pending", f"{unplaced.rule}: {unplaced.message}", failure=unplaced
                )
            reason = pending_reason(pods)
            this_boots = [
                pod
                for pod in listed
                if container_args(pod) == args
                and annotations_of(pod).get(RESTARTED_AT_ANNOTATION) == restarted_at
            ]
            if (ended := last_end(this_boots)) is not None:
                reason += f"; last pod {ended}"
            return Readiness("pending", reason)
        running = [pod for pod in pods if is_ready(pod)]
        if len(running) != 1:
            return Readiness("pending", "waiting for the old pod to go")
        captured = container_args(running[0])
        if captured != args:
            return Readiness(
                "failed", f"the pod runs other args than rendered: {captured} != {args}"
            )
        if (problem := self._copy_ca(target_id, name, namespace, spec)) is not None:
            return Readiness("failed", problem)
        if (problem := self._copy_lmcache_key(target_id, name, namespace, spec)) is not None:
            return Readiness("failed", problem)
        request: dict[str, Any] = {"target": deployed_run_target(name, namespace, spec, deployment)}
        if self.prometheus is not None:
            request["prometheus"] = self.prometheus
        view = self.checker.check(request)
        # Only a failed check holds the run back. A warning (no GPU metrics on a node without DCGM,
        # a skipped step) is reported and the run still starts: it would never clear by waiting.
        failed = [step.name.value for step in view.result.checks if step.status.value == "failed"]
        if failed:
            return Readiness(
                "pending", f"check-target not passing yet: {', '.join(failed)}", check=view
            )
        warned = [step.name.value for step in view.result.checks if step.status.value == "warning"]
        if (broken := self._sidecar_running_failure(namespace, running[0])) is not None:
            return Readiness("failed", f"{broken.rule}: {broken.message}", failure=broken)
        reason = "rolled out, args as rendered, check-target ok"
        if warned:
            reason += f" (warnings: {', '.join(warned)})"
        return Readiness("ready", reason, check=view)

    def _pods(self, name: str, namespace: str) -> list[dict[str, Any]]:
        """The target's pods, without those that ended: they say nothing about the current boot,
        and kubelet may no longer have their logs."""
        pods = self.cluster.pods(namespace, {MANAGED_TARGET_LABEL: name})
        return [pod for pod in pods if not has_ended(pod)]

    def sidecar_sharing(self) -> SidecarSharing:
        """Whether this cluster can give a sidecar vLLM's GPUs, and through which classes."""
        return read_sidecar_sharing(self.cluster)

    def _sidecar_running_failure(self, namespace: str, pod: dict[str, Any]) -> BootFailure | None:
        """A failure LMCache's sidecar logs while vLLM serves: requests succeed, nothing is
        cached, so a run would measure no cache at all. It shows only once a request has made
        LMCache store: a target polled after traffic, not a fresh one."""
        if not has_sidecar(pod):
            return None
        log = self.cluster.log(
            namespace, pod["metadata"]["name"], SIDECAR_CONTAINER, LOG_TAIL_LINES
        )
        return match_rules(SIDECAR_RUNNING_RULES, log)

    def scale_to_zero(self, name: str, namespace: str, spec: AnySpec | None = None) -> None:
        self._require_owned(ObjectRef("apps/v1", "Deployment", namespace, name), name)
        self.cluster.scale(namespace, name, 0)

    def teardown(
        self, name: str, namespace: str, any_spec: AnySpec, *, keep_model_cache: bool = True
    ) -> None:
        """Delete what servtuner deployed for the target; the model cache stays unless asked."""
        spec = kubernetes_spec(any_spec)
        for manifest in reversed(render_manifests(name, namespace, spec, [], "podmonitor")):
            ref = ObjectRef.of(manifest)
            if ref.kind == "PersistentVolumeClaim" and keep_model_cache:
                continue
            if ref.kind == CERTIFICATE_KIND:
                continue  # below, whatever the spec says
            self._delete_if_owned(ref, name)
        # Whatever the spec says now, since it may have dropped TLS or kv_offload since a deploy:
        # the certificate, a sidecar's claim templates, and the copies made for bench.
        for api_version, kind in (
            (CERTIFICATE_API_VERSION, CERTIFICATE_KIND),
            (CLAIM_TEMPLATE_API_VERSION, CLAIM_TEMPLATE_KIND),
        ):
            self._delete_labelled(api_version, kind, name, namespace)
        if self.store is not None:
            self.store.delete(ca_secret_name(name))
            self.store.delete(lmcache_key_secret_name(name))

    def _check_ownership(self, name: str, manifests: list[dict[str, Any]]) -> None:
        for manifest in manifests:
            self._require_owned(ObjectRef.of(manifest), name)

    def _require_owned(self, ref: ObjectRef, name: str) -> None:
        existing = self.cluster.get(ref)
        if existing is not None and not is_owned(existing, name):
            raise OwnershipError(
                f"{ref.kind} {ref.namespace}/{ref.name} exists without servtuner's labels "
                f"({MANAGED_BY_LABEL}={MANAGED_BY}, {MANAGED_TARGET_LABEL}={name}): "
                "servtuner will not change it"
            )

    def _check_secrets(self, name: str, namespace: str, spec: ManagedTargetSpec) -> None:
        problems: list[str] = []
        if (
            spec.hf_token
            and self.cluster.secret_value(namespace, spec.hf_token.name, spec.hf_token.key) is None
        ):
            problems.append(
                f"Secret {namespace}/{spec.hf_token.name} has no key {spec.hf_token.key} (hf_token)"
            )
        source = spec.model_source
        if isinstance(source, ObjectStoreModel) and source.credentials:
            secret = source.credentials
            for key in (secret.access_key_id_key, secret.secret_access_key_key):
                if self.cluster.secret_value(namespace, secret.name, key) is None:
                    problems.append(
                        f"Secret {namespace}/{secret.name} has no key {key}"
                        " (model_source.credentials)"
                    )
        key_ref = spec.kv_offload.api_key if spec.kv_offload is not None else None
        if key_ref and self.cluster.secret_value(namespace, key_ref.name, key_ref.key) is None:
            problems.append(
                f"Secret {namespace}/{key_ref.name} has no key {key_ref.key} (kv_offload.api_key)"
            )
        transport = spec.transport
        if isinstance(transport, TlsTransport) and transport.secret:
            for key in ("tls.crt", "tls.key", "ca.crt"):
                if self.cluster.secret_value(namespace, transport.secret, key) is None:
                    problems.append(
                        f"Secret {namespace}/{transport.secret} has no {key} (transport.secret)"
                    )
        if problems:
            raise DeployInputError(problems)

    def _copy_ca(
        self, target_id: str, name: str, namespace: str, spec: ManagedTargetSpec
    ) -> str | None:
        """Put the server's CA where bench Jobs can mount it (the runs namespace)."""
        secret = tls_secret_name(name, spec)
        if secret is None:
            return None
        ca = self.cluster.secret_value(namespace, secret, "ca.crt")
        if ca is None:
            return f"Secret {namespace}/{secret} has no ca.crt: bench could not verify the server"
        if self.store is None:
            return "no secret store: the CA cannot reach the runs namespace"
        self.store.put(ca_secret_name(name), {"ca.crt": ca}, target_id)
        return None

    def _copy_lmcache_key(
        self, target_id: str, name: str, namespace: str, spec: ManagedTargetSpec
    ) -> str | None:
        """Put LMCache's frontend key where bench Jobs can mount it (the runs namespace)."""
        key_ref = spec.kv_offload.api_key if spec.kv_offload is not None else None
        if key_ref is None:
            if self.store is not None:
                # A copy from when the spec had kv_offload: the key goes with it.
                self.store.delete(lmcache_key_secret_name(name))
            return None
        value = self.cluster.secret_value(namespace, key_ref.name, key_ref.key)
        if value is None:
            return (
                f"Secret {namespace}/{key_ref.name} has no key {key_ref.key} (kv_offload.api_key)"
            )
        if self.store is None:
            return "no secret store: LMCache's key cannot reach the runs namespace"
        self.store.put(lmcache_key_secret_name(name), {LMCACHE_KEY_FIELD: value}, target_id)
        return None

    @override
    def boot_log(self, name: str, namespace: str, any_spec: AnySpec) -> str:
        running = [pod for pod in self._pods(name, namespace) if is_ready(pod)]
        if len(running) != 1:
            return ""
        pod = running[0]
        return self.cluster.log(
            namespace, pod["metadata"]["name"], server_container(pod), SIZING_LOG_TAIL_LINES
        )

    @override
    def recent_log(
        self,
        name: str,
        namespace: str,
        any_spec: AnySpec,
        tail_lines: int,
        container: str | None = None,
    ) -> VllmLog:
        """The newest pod's log of the model server's container, or of LMCache's sidecar
        (``container``)."""
        pods = self._pods(name, namespace)
        if not pods:
            return VllmLog(source="no pod: not deployed, or scaled to zero", text="")
        pod = newest(pods)
        pod_name = pod["metadata"]["name"]
        status = container_status(pod, container) or {}
        state = status.get("state") or {}
        has_exited_before = "terminated" in (status.get("lastState") or {})  # CrashLoopBackOff
        if not ({"running", "terminated"} & state.keys() or has_exited_before):
            # kubelet has no log for a container that never started (pulling, unschedulable).
            waiting = (state.get("waiting") or {}).get("reason") or "not started"
            return VllmLog(source=f"pod {pod_name} ({waiting})", text="")
        text = self.cluster.log(namespace, pod_name, container or server_container(pod), tail_lines)
        return VllmLog(source=f"pod {pod_name}", text=text)

    def _boot_outcome(self, namespace: str, pod: dict[str, Any], server: str) -> Readiness | None:
        """How the pod's boot ended, if it has: LMCache's sidecar first, since vLLM's container
        starts only once it is healthy, then vLLM's, read with the sidecar's log."""
        pod_name = pod["metadata"]["name"]
        sidecar = container_status(pod, SIDECAR_CONTAINER)
        if sidecar is not None:
            # A sidecar should never stop, so even a clean exit (one its failed startup probe
            # stopped) is a failure.
            outcome = exit_outcome(sidecar, any_exit=True)
            if isinstance(outcome, Readiness):
                return outcome
            if outcome is not None:
                log = self.cluster.log(namespace, pod_name, SIDECAR_CONTAINER, LOG_TAIL_LINES)
                return boot_readiness(
                    classify_boot_failure(
                        log, outcome.get("exitCode"), outcome.get("reason"), "lmcache"
                    )
                )
        status = container_status(pod)
        if status is None:
            return None
        outcome = exit_outcome(status, any_exit=False)
        if outcome is None or isinstance(outcome, Readiness):
            return outcome
        log = self.cluster.log(namespace, pod_name, server_container(pod), LOG_TAIL_LINES)
        sidecar_log = (
            self.cluster.log(namespace, pod_name, SIDECAR_CONTAINER, LOG_TAIL_LINES)
            if sidecar is not None
            else ""
        )
        return boot_readiness(
            classify_boot_failure(
                log, outcome.get("exitCode"), outcome.get("reason"), server, sidecar_log
            )
        )


KV_OFFLOAD_NEEDS_PODMONITOR = (
    "kv_offload needs the podmonitor monitor (the Prometheus Operator): LMCache's /metrics needs"
    " its key, which the community chart's servtuner-targets jobs do not send"
)


# Kinds a cluster may not serve, applied first so a deploy fails before it changes anything.
OPTIONAL_KINDS = frozenset({PODMONITOR_KIND, CLAIM_TEMPLATE_KIND})


NO_PODMONITOR = (
    "the cluster has no PodMonitor resource (the Prometheus Operator, monitoring.coreos.com/v1),"
    " which tuning.monitor: podmonitor needs: install it (the helmfile's kube-prometheus-stack),"
    " or set tuning.monitor: scrape-annotations for a Prometheus without the Operator"
)
