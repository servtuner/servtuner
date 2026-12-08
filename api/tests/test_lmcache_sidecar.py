"""LMCache in a sidecar on Kubernetes (kv_offload placement sidecar): the pod's two containers,
the GPU claim they share, their memory, and switching between placements."""

from __future__ import annotations

from pathlib import Path
from typing import Any, override

import pytest
from lightkube import ApiError
from lightkube.models.meta_v1 import Status

from servtuner_api.deployer.base import (
    DeployInputError,
    ForbiddenError,
    ObjectRef,
    ResourceTypeMissingError,
)
from servtuner_api.deployer.cluster import LightkubeManagedCluster
from servtuner_api.deployer.manifests import labels_of
from servtuner_api.deployer.sidecar import gpu_claim_template_name
from servtuner_api.managed_targets.kv_offload import (
    DEFAULT_SIDECAR_DEVICE_CLASS,
    DEFAULT_SIDECAR_IMAGE,
)
from servtuner_api.managed_targets.spec import ManagedTargetSpec
from tests.support.managed import NAME, NAMESPACE, FakeCluster
from tests.test_deployer import BASE, RaisingClient, bare_404
from tests.test_deployer_lmcache import KEY, applied, deployer


def claim_template(device_class: str = DEFAULT_SIDECAR_DEVICE_CLASS, gpus: int = 2) -> ObjectRef:
    name = gpu_claim_template_name(NAME, device_class, gpus)
    return ObjectRef("resource.k8s.io/v1", "ResourceClaimTemplate", NAMESPACE, name)


CLAIM_TEMPLATE = claim_template()


def claim_templates(cluster: FakeCluster) -> list[ObjectRef]:
    return [ref for ref in cluster.objects if ref.kind == "ResourceClaimTemplate"]


def spec(gpus: int = 2, **offload: Any) -> ManagedTargetSpec:
    return ManagedTargetSpec.model_validate(
        BASE
        | {
            "gpus": gpus,
            "memory": "16Gi",
            "kv_offload": {"memory_tier_gb": 4, "api_key": KEY, **offload},
        }
    )


SIDECAR = spec(placement="sidecar")


def pod_of(cluster: FakeCluster) -> dict[str, Any]:
    deployment = cluster.objects[ObjectRef("apps/v1", "Deployment", NAMESPACE, NAME)]
    return dict(deployment["spec"]["template"]["spec"])


def test_lmcache_runs_in_its_own_container_sharing_vllms_gpus(tmp_path: Path) -> None:
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    args = deployed.deploy(NAME, NAMESPACE, SIDECAR, {"vllm.max_num_seqs": 64})
    manifests = applied(cluster)
    pod = manifests["Deployment"]["spec"]["template"]["spec"]
    (vllm,) = pod["containers"]
    (lmcache,) = pod["initContainers"]

    # vLLM runs vllm serve alone, connected to the server on the pod's loopback.
    assert vllm["command"] == ["vllm", "serve"]
    assert vllm["args"] == args
    assert '"lmcache.mp.server_urls": "tcp://127.0.0.1:5555"' in args[-1]
    # LMCache is a native sidecar from its own image: it starts first, vLLM once its frontend
    # answers, and it restarts on its own.
    assert lmcache["name"] == "lmcache"
    assert lmcache["image"] == DEFAULT_SIDECAR_IMAGE
    assert lmcache["restartPolicy"] == "Always"
    assert lmcache["command"] == ["lmcache", "server"]
    assert lmcache["args"] == [
        "--host=127.0.0.1",
        "--port=5555",
        "--http-host=0.0.0.0",
        "--http-port=8080",
        "--api-key-file=/etc/servtuner/lmcache/api-key",
        "--eviction-policy=LRU",
        "--l1-size-gb=4",
    ]
    assert lmcache["startupProbe"] == {
        "httpGet": {"path": "/healthcheck", "port": "lmcache"},
        "periodSeconds": 2,
        "failureThreshold": 300,  # 600 s, as in vLLM's container
    }
    assert lmcache["ports"] == [{"name": "lmcache", "containerPort": 8080}]
    assert all(port["name"] != "lmcache" for port in vllm["ports"])

    # One claim, from a template named after the target and what it asks for, for every GPU the
    # target has; both containers name it, and neither asks the device plugin.
    assert CLAIM_TEMPLATE.name.startswith(f"{NAME}-gpu-")
    assert pod["resourceClaims"] == [
        {"name": "gpu", "resourceClaimTemplateName": CLAIM_TEMPLATE.name}
    ]
    template = manifests["ResourceClaimTemplate"]
    assert template["metadata"] == {
        "name": CLAIM_TEMPLATE.name,
        "namespace": NAMESPACE,
        "labels": labels_of(NAME),
    }
    assert template["spec"]["spec"]["devices"]["requests"] == [
        {
            "name": "gpu",
            "exactly": {
                "deviceClassName": DEFAULT_SIDECAR_DEVICE_CLASS,
                "allocationMode": "ExactCount",
                "count": 2,
            },
        }
    ]
    for container in (vllm, lmcache):
        assert container["resources"]["claims"] == [{"name": "gpu"}]
        assert "nvidia.com/gpu" not in container["resources"]["requests"]
        assert "nvidia.com/gpu" not in container["resources"]["limits"]
        # One /dev/shm, the pod's memory emptyDir, and one uid: CUDA IPC between them needs both.
        assert {"name": "shm", "mountPath": "/dev/shm"} in container["volumeMounts"]
        assert container["securityContext"] == {"runAsUser": 0}
        assert {"name": "DO_NOT_TRACK", "value": "1"} in container["env"]
        assert {
            "name": "lmcache-key",
            "mountPath": "/etc/servtuner/lmcache",
            "readOnly": True,
        } in container["volumeMounts"]
    # vLLM's connector reads the key the server's --api-key-file does.
    assert {"name": "LMCACHE_API_KEY_FILE", "value": "/etc/servtuner/lmcache/api-key"} in vllm[
        "env"
    ]
    # LMCache's container needs none of vLLM's Hugging Face settings.
    assert all(variable["name"] != "HF_TOKEN" for variable in lmcache["env"])
    # Memory per container: vLLM's own, and the tier with the server's 2 GiB on LMCache's.
    assert vllm["resources"]["requests"] == {"cpu": "16", "memory": "16Gi"}
    assert vllm["resources"]["limits"] == {"memory": "16Gi"}
    assert lmcache["resources"]["requests"] == {"memory": "6Gi"}
    assert lmcache["resources"]["limits"] == {"memory": "6Gi"}

    # Nothing privileged, nothing of the host's, and no shared process namespace.
    assert not {"hostIPC", "hostNetwork", "hostPID", "shareProcessNamespace"} & pod.keys()
    for container in (vllm, lmcache):
        assert set(container["securityContext"]) == {"runAsUser"}

    # The frontend's Service port and scrape find the sidecar's port by name, as before.
    assert {"name": "lmcache", "port": 8080, "targetPort": "lmcache"} in manifests["Service"][
        "spec"
    ]["ports"]
    endpoints = manifests["PodMonitor"]["spec"]["podMetricsEndpoints"]
    assert [endpoint["port"] for endpoint in endpoints] == ["http", "lmcache"]
    # The claim template is applied before the pod that names it.
    kinds = [ref.kind for ref in cluster.applied]
    assert kinds.index("ResourceClaimTemplate") < kinds.index("Deployment")


def test_the_sidecars_image_device_class_tier_and_disk_come_from_the_spec(tmp_path: Path) -> None:
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    chosen = spec(
        placement="sidecar",
        sidecar_image="registry.example/lmcache/standalone:v0.6.0",
        device_class="gpu.example.com",
        disk_tier_gb=10,
    )
    deployed.deploy(NAME, NAMESPACE, chosen, {"lmcache.l1_size_gb": 8})
    pod = pod_of(cluster)
    (vllm,) = pod["containers"]
    (lmcache,) = pod["initContainers"]
    assert lmcache["image"] == "registry.example/lmcache/standalone:v0.6.0"
    template = claim_template("gpu.example.com")
    request = cluster.objects[template]["spec"]["spec"]["devices"]["requests"][0]
    assert request["exactly"]["deviceClassName"] == "gpu.example.com"
    assert pod["resourceClaims"][0]["resourceClaimTemplateName"] == template.name
    # A tier knob sizes LMCache's container only.
    assert "--l1-size-gb=8" in lmcache["args"]
    assert lmcache["resources"]["limits"]["memory"] == "10Gi"
    assert vllm["resources"]["limits"]["memory"] == "16Gi"
    # The disk tier is the server's: mounted in its container, not vLLM's.
    disk = {"name": "lmcache-disk", "mountPath": "/var/cache/lmcache"}
    assert disk in lmcache["volumeMounts"] and disk not in vllm["volumeMounts"]


def test_a_sidecar_with_no_image_runs_the_default_under_the_installs_registry(
    tmp_path: Path,
) -> None:
    """An air-gapped install's archive carries LMCache's image under its registry."""
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    deployed.image_registry = "registry.example.internal:5000"
    deployed.deploy(NAME, NAMESPACE, SIDECAR, {})
    (lmcache,) = pod_of(cluster)["initContainers"]
    assert lmcache["image"] == f"registry.example.internal:5000/{DEFAULT_SIDECAR_IMAGE}"
    # An image the spec names is its own, registry or not.
    deployed.deploy(NAME, NAMESPACE, spec(placement="sidecar", sidecar_image="team/lmcache:v1"), {})
    (lmcache,) = pod_of(cluster)["initContainers"]
    assert lmcache["image"] == "team/lmcache:v1"


def test_switching_placements_adds_and_removes_the_claim_template(tmp_path: Path) -> None:
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    deployed.deploy(NAME, NAMESPACE, spec(), {})
    assert CLAIM_TEMPLATE not in cluster.objects
    assert "initContainers" not in pod_of(cluster)
    (container,) = pod_of(cluster)["containers"]
    assert container["resources"]["limits"]["nvidia.com/gpu"] == "2"

    deployed.deploy(NAME, NAMESPACE, SIDECAR, {})
    assert CLAIM_TEMPLATE in cluster.objects
    assert pod_of(cluster)["initContainers"][0]["name"] == "lmcache"

    # Back into vLLM's container: the pod names no claim, and the template goes after it.
    deployed.deploy(NAME, NAMESPACE, spec(), {})
    assert CLAIM_TEMPLATE not in cluster.objects
    assert cluster.deleted == [CLAIM_TEMPLATE]
    assert not {"initContainers", "resourceClaims"} & pod_of(cluster).keys()
    (container,) = pod_of(cluster)["containers"]
    assert container["command"][:2] == ["bash", "-c"]
    assert "securityContext" not in container

    # Off for one deploy (the kv_offload knob) leaves no claim template either.
    deployed.deploy(NAME, NAMESPACE, SIDECAR, {})
    deployed.deploy(NAME, NAMESPACE, SIDECAR, {"kv_offload": "none"})
    assert CLAIM_TEMPLATE not in cluster.objects
    assert pod_of(cluster)["containers"][0]["resources"]["limits"]["nvidia.com/gpu"] == "2"


def test_other_gpus_make_another_claim_template_and_roll_the_pod(tmp_path: Path) -> None:
    # A template's spec cannot change: another device class or GPU count names another template,
    # so the pod template changes and the Deployment rolls onto the new claim; the old template
    # goes once nothing new names it.
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    deployed.deploy(NAME, NAMESPACE, SIDECAR, {})
    first = pod_of(cluster)
    deployed.deploy(NAME, NAMESPACE, SIDECAR, {})
    assert pod_of(cluster) == first and cluster.deleted == []

    other_class = claim_template("gpu.example.com")
    deployed.deploy(NAME, NAMESPACE, spec(placement="sidecar", device_class="gpu.example.com"), {})
    assert pod_of(cluster) != first
    assert pod_of(cluster)["resourceClaims"][0]["resourceClaimTemplateName"] == other_class.name
    assert claim_templates(cluster) == [other_class] and cluster.deleted == [CLAIM_TEMPLATE]

    one_gpu = claim_template(gpus=1)
    deployed.deploy(NAME, NAMESPACE, spec(gpus=1, placement="sidecar"), {})
    assert pod_of(cluster)["resourceClaims"][0]["resourceClaimTemplateName"] == one_gpu.name
    assert claim_templates(cluster) == [one_gpu]
    request = cluster.objects[one_gpu]["spec"]["spec"]["devices"]["requests"][0]
    assert request["exactly"]["count"] == 1


def test_teardown_removes_the_claim_template_whatever_the_spec_says(tmp_path: Path) -> None:
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    deployed.deploy(NAME, NAMESPACE, SIDECAR, {})
    deployed.teardown(NAME, NAMESPACE, spec())
    assert CLAIM_TEMPLATE in cluster.deleted
    assert not any(ref.kind in {"Deployment", "ResourceClaimTemplate"} for ref in cluster.objects)


def test_a_claim_template_servtuner_did_not_make_is_left_alone(tmp_path: Path) -> None:
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    # Labelled for the target but not by servtuner.
    cluster.objects[CLAIM_TEMPLATE] = {
        "metadata": {"name": CLAIM_TEMPLATE.name, "labels": {"servtuner.dev/managed-target": NAME}}
    }
    deployed.deploy(NAME, NAMESPACE, spec(), {})
    deployed.teardown(NAME, NAMESPACE, spec())
    assert CLAIM_TEMPLATE in cluster.objects


def test_the_cluster_says_when_it_may_not_or_cannot_list_claim_templates() -> None:
    args = ("resource.k8s.io/v1", "ResourceClaimTemplate", NAMESPACE, labels_of(NAME))
    forbidden = ApiError(status=Status(code=403, message="forbidden"))
    with pytest.raises(ForbiddenError, match="ResourceClaimTemplate"):
        LightkubeManagedCluster(client=RaisingClient(forbidden)).labelled(*args)
    with pytest.raises(ResourceTypeMissingError, match="ResourceClaimTemplate"):
        LightkubeManagedCluster(client=RaisingClient(bare_404())).labelled(*args)


class NoClaimTemplateRole(FakeCluster):
    """An api newer than its chart: its role does not cover claim templates."""

    @override
    def labelled(
        self, api_version: str, kind: str, namespace: str, labels: Any
    ) -> list[dict[str, Any]]:
        if kind == "ResourceClaimTemplate":
            raise ForbiddenError(kind)
        return super().labelled(api_version, kind, namespace, labels)


def test_a_role_without_claim_templates_still_deploys_lmcache_in_vllms_container(
    tmp_path: Path,
) -> None:
    cluster = NoClaimTemplateRole()
    deployed, _ = deployer(cluster, tmp_path)
    deployed.deploy(NAME, NAMESPACE, spec(), {})
    deployed.deploy(NAME, NAMESPACE, spec(), {"kv_offload": "none"})
    deployed.teardown(NAME, NAMESPACE, spec())
    assert not any(ref.kind == "ResourceClaimTemplate" for ref in cluster.deleted)


class NoDraCluster(FakeCluster):
    """A cluster that serves no resource.k8s.io/v1 (before Kubernetes 1.34)."""

    @override
    def get(self, ref: ObjectRef) -> dict[str, Any] | None:
        if ref.kind == "ResourceClaimTemplate":
            raise ResourceTypeMissingError(ref.kind)
        return super().get(ref)

    @override
    def apply(self, manifest: dict[str, Any]) -> None:
        if manifest["kind"] == "ResourceClaimTemplate":
            raise ResourceTypeMissingError(manifest["kind"])
        super().apply(manifest)

    @override
    def labelled(
        self, api_version: str, kind: str, namespace: str, labels: Any
    ) -> list[dict[str, Any]]:
        if kind == "ResourceClaimTemplate":
            raise ResourceTypeMissingError(kind)
        return super().labelled(api_version, kind, namespace, labels)


def test_a_cluster_without_dra_refuses_a_sidecar_and_applies_nothing(tmp_path: Path) -> None:
    cluster = NoDraCluster()
    deployed, _ = deployer(cluster, tmp_path)
    with pytest.raises(DeployInputError, match="serves no DRA resources.*1.34"):
        deployed.deploy(NAME, NAMESPACE, SIDECAR, {})
    # The ownership check reads the template first; nothing else was applied.
    assert cluster.applied == []
    # LMCache in vLLM's container needs no DRA, and teardown skips the kind.
    deployed.deploy(NAME, NAMESPACE, spec(), {})
    deployed.teardown(NAME, NAMESPACE, spec())
