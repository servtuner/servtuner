"""Managed targets: vLLM templates servtuner deploys itself.

Storage and checks only: the deployer creates the Kubernetes objects.
"""

import copy
import json
from collections.abc import Iterator, Mapping
from pathlib import Path
from typing import Any

import httpx2
import pytest
from fastapi.testclient import TestClient
from lightkube import ApiError
from lightkube.models.meta_v1 import Status
from sqlalchemy import Engine, text

from servtuner_api.app import create_app
from servtuner_api.deployer.base import (
    DeployInputError,
    ForbiddenError,
    ObjectRef,
    ResourceTypeMissingError,
)
from servtuner_api.deployer.kubernetes import Deployer
from servtuner_api.managed_targets.service import ManagedTargetService
from servtuner_api.secret_store import FileSecretStore
from tests.conftest import build_service
from tests.support.dra import gpu, resource_slice
from tests.support.fake_runner import FakeRunner
from tests.support.managed import (
    NAME,
    NAMESPACE,
    FakeChecker,
    FakeCluster,
    check_view,
    fake_lmcache_args,
)

# servtuner's one managed namespace, where every Kubernetes managed server goes.
MANAGED_NAMESPACE = "servtuner-tune-qwen"

QWEN: dict[str, Any] = {
    "name": "qwen",
    "description": "Qwen3-32B on the H200 node",
    "namespace": "servtuner-tune-qwen",
    "spec": {
        "image": "vllm/vllm-openai:v0.34.0",
        "model": "Qwen/Qwen3-32B",
        "gpus": 2,
        "cpu": "16",
        "memory": "128Gi",
        "node_selector": {"nvidia.com/gpu.product": "NVIDIA-H200"},
        "tolerations": [{"key": "nvidia.com/gpu", "operator": "Exists", "effect": "NoSchedule"}],
        "hf_token": {"name": "hf-token", "key": "token"},
        "base_flags": ["--max-model-len=32768"],
        "model_cache": {"size": "200Gi"},
    },
}


@pytest.fixture
def client(engine: Engine, data_dir: Path) -> Iterator[TestClient]:
    def service_with_namespaces():  # type: ignore[no-untyped-def]
        service = build_service(engine, FakeRunner(), data_dir)
        service.managed_targets = ManagedTargetService(
            service._repository,  # noqa: SLF001 - the test assembles the service by hand
            MANAGED_NAMESPACE,
        )
        return service

    with TestClient(create_app(service_with_namespaces)) as test_client:
        yield test_client


def with_spec(**changes: Any) -> dict[str, Any]:
    body = copy.deepcopy(QWEN)
    body["spec"].update(changes)
    return body


def test_create_defaults_to_plain_http_and_derives_the_run_target(client: TestClient) -> None:
    created = client.post("/managed-targets", json=QWEN)
    assert created.status_code == 201, created.text
    target = created.json()
    assert target["spec"]["transport"] == {"enabled": False}
    assert target["run_target"] == {
        "type": "vllm",
        "endpoint": "http://qwen.servtuner-tune-qwen.svc:8000/v1",
        "model": "Qwen/Qwen3-32B",
        "workload": {
            "namespace": "servtuner-tune-qwen",
            "selector": {"servtuner.dev/managed-target": "qwen"},
        },
        "tls": {"enabled": False},
        "upstreams": [],
    }
    assert target["run_labels"] == {
        "servtuner.managed-target": target["id"].lower(),
        "servtuner.managed-target-name": "qwen",
    }
    assert client.get(f"/managed-targets/{target['id']}").json() == target
    assert [listed["name"] for listed in client.get("/managed-targets").json()] == ["qwen"]


def test_tls_uses_the_targets_own_certificate_and_a_ca_copy_for_bench(client: TestClient) -> None:
    body = with_spec(
        transport={"enabled": True, "issuer": {"kind": "ClusterIssuer", "name": "servtuner-ca"}},
        served_model_name="qwen",
    )
    target = client.post("/managed-targets", json=body).json()
    assert target["run_target"]["endpoint"] == "https://qwen.servtuner-tune-qwen.svc:8000/v1"
    assert target["run_target"]["model"] == "qwen"
    assert target["run_target"]["tls"] == {
        "enabled": True,
        "caSecretRef": {"name": "servtuner-managed-qwen-ca"},
    }
    # Client certificates are not offered yet: the policy is none, in the spec's own shape.
    assert target["spec"]["transport"]["client_auth"] == "none"


@pytest.mark.parametrize(
    ("change", "reason"),
    [
        ({"namespace": "default"}, "managed servers run in servtuner-tune-qwen"),
        ({"spec": {**QWEN["spec"], "image": "vllm/vllm-openai"}}, "pin the image"),
        ({"spec": {**QWEN["spec"], "image": "vllm/vllm-openai:latest"}}, "latest tag moves"),
        ({"spec": {**QWEN["spec"], "base_flags": ["--port", "9000"]}}, "servtuner sets --port"),
        ({"spec": {**QWEN["spec"], "base_flags": ["--ssl-certfile=/x"]}}, "--ssl-certfile"),
        ({"spec": {**QWEN["spec"], "base_flags": ["--port 9000"]}}, "write --port=value"),
        ({"spec": {**QWEN["spec"], "base_flags": [" --seed=1"]}}, "a space before or after it"),
        ({"spec": {**QWEN["spec"], "gpus": 9}}, "gpus"),
        ({"spec": {**QWEN["spec"], "memory": "lots"}}, "memory"),
        ({"spec": {**QWEN["spec"], "transport": {"mode": "mtls"}}}, "transport"),
        ({"spec": {**QWEN["spec"], "transport": {"enabled": True}}}, "exactly one certificate"),
        (
            {
                "spec": {
                    **QWEN["spec"],
                    "transport": {"enabled": True, "client_auth": "required", "secret": "c"},
                }
            },
            "client_auth",
        ),
        ({"spec": {**QWEN["spec"], "transport": {"enabled": False, "secret": "c"}}}, "transport"),
        ({"spec": {**QWEN["spec"], "hf_token": {"name": "hf", "key": "t", "value": "x"}}}, "value"),
    ],
)
def test_rejects_what_cannot_be_deployed_safely(
    client: TestClient, change: dict[str, Any], reason: str
) -> None:
    response = client.post("/managed-targets", json={**QWEN, **change})
    assert response.status_code == 422
    assert reason in response.text


def test_a_secret_may_have_dots_in_its_name(client: TestClient) -> None:
    store = {"kind": "object_store", "uri": "s3://m/x", "credentials": {"name": "s3.keys"}}
    body = with_spec(
        hf_token={"name": "hf.token", "key": "token"},
        transport={"enabled": True, "secret": "qwen.tls"},
        model_cache=None,
        model_source=store,
    )
    created = client.post("/managed-targets", json=body)
    assert created.status_code == 201, created.text


def test_many_servers_share_the_managed_namespace_and_names_stay_unique(client: TestClient) -> None:
    assert client.post("/managed-targets", json=QWEN).status_code == 201
    no_namespace = {key: value for key, value in QWEN.items() if key != "namespace"}
    second = client.post("/managed-targets", json={**no_namespace, "name": "qwen-2"})
    assert second.status_code == 201, second.text
    assert second.json()["namespace"] == MANAGED_NAMESPACE  # filled in
    assert client.post("/managed-targets", json=QWEN).status_code == 409  # the same name
    elsewhere = client.post("/managed-targets", json={**QWEN, "name": "q3", "namespace": "other"})
    assert elsewhere.status_code == 422
    assert f"managed servers run in {MANAGED_NAMESPACE}" in elsewhere.text


def test_update_and_delete(client: TestClient) -> None:
    target = client.post("/managed-targets", json=QWEN).json()
    moved = client.put(
        f"/managed-targets/{target['id']}",
        json={**QWEN, "spec": {**QWEN["spec"], "gpus": 1}},
    )
    assert moved.status_code == 200, moved.text
    assert moved.json()["spec"]["gpus"] == 1
    assert moved.json()["run_target"]["workload"]["namespace"] == MANAGED_NAMESPACE
    assert client.delete(f"/managed-targets/{target['id']}").status_code == 204
    assert client.get(f"/managed-targets/{target['id']}").status_code == 404


def test_a_kubernetes_target_keeps_no_credentials_here(client: TestClient) -> None:
    """Its Hugging Face token is a Secret in its namespace, named in the spec (hf_token)."""
    target = client.post("/managed-targets", json=QWEN).json()
    assert target["credentials"] == {}
    response = client.put(
        f"/managed-targets/{target['id']}/credentials/api_key", json={"value": "x"}
    )
    assert response.status_code == 422 and "only a host target" in response.text


def test_no_managed_namespace_means_nothing_can_be_stored(engine: Engine, data_dir: Path) -> None:
    with TestClient(create_app(lambda: build_service(engine, FakeRunner(), data_dir))) as plain:
        response = plain.post("/managed-targets", json=QWEN)
    assert response.status_code == 422
    assert "managed servers are off" in response.text


# --- deploying, through the API with a fake cluster


def render_or_refuse(knobs: Mapping[str, Any], server: str = "vllm") -> list[str]:
    if "vllm.nope" in knobs:
        raise DeployInputError(['knob "vllm.nope" is not a known vLLM knob'])
    return [f"--max-num-seqs={knobs['vllm.max_num_seqs']}"] if "vllm.max_num_seqs" in knobs else []


@pytest.fixture
def cluster() -> FakeCluster:
    cluster = FakeCluster()
    # LMCache's key, as an operator creates it before saving a server with KV offload.
    cluster.secrets[(MANAGED_NAMESPACE, "lmcache-key")] = {"token": "lmcache-test-key"}
    return cluster


@pytest.fixture
def deploying(
    engine: Engine, data_dir: Path, tmp_path: Path, cluster: FakeCluster
) -> Iterator[TestClient]:
    def service_with_deployer():  # type: ignore[no-untyped-def]
        service = build_service(engine, FakeRunner(), data_dir)
        deployer = Deployer(
            cluster,
            render_or_refuse,
            FakeChecker(check_view("ok")),
            FileSecretStore(tmp_path / "s"),
            render_lmcache=fake_lmcache_args,
        )
        service.managed_targets = ManagedTargetService(
            service._repository,  # noqa: SLF001 - the test assembles the service by hand
            MANAGED_NAMESPACE,
            deployer,
        )
        return service

    with TestClient(create_app(service_with_deployer)) as test_client:
        yield test_client


def test_deploying_needs_the_kubernetes_deployer(client: TestClient) -> None:
    target = client.post("/managed-targets", json=QWEN).json()
    response = client.post(f"/managed-targets/{target['id']}/deploy", json={"knobs": {}})
    assert response.status_code == 503
    assert client.get(f"/managed-targets/{target['id']}/readiness").json()["state"] == "failed"


def test_deploy_poll_scale_down_and_teardown(deploying: TestClient, cluster: FakeCluster) -> None:
    target = deploying.post("/managed-targets", json=QWEN).json()
    deployed = deploying.post(
        f"/managed-targets/{target['id']}/deploy", json={"knobs": {"vllm.max_num_seqs": 128}}
    )
    assert deployed.status_code == 202, deployed.text
    deployment = deployed.json()["deployment"]
    assert deployment["knobs"] == {"vllm.max_num_seqs": 128}
    assert deployment["args"][-1] == "--max-num-seqs=128"
    assert deploying.get(f"/managed-targets/{target['id']}").json()["deployment"] == deployment

    assert deploying.get(f"/managed-targets/{target['id']}/readiness").json()["state"] == "pending"
    deployment_ref = ObjectRef("apps/v1", "Deployment", NAMESPACE, NAME)
    cluster.objects[deployment_ref]["metadata"]["generation"] = 1
    cluster.objects[deployment_ref]["status"] = {
        "observedGeneration": 1,
        "updatedReplicas": 1,
        "readyReplicas": 1,
    }
    cluster.pod_list = [
        {
            "metadata": {"name": "qwen-1"},
            "spec": {"containers": [{"name": "vllm", "args": deployment["args"]}]},
            "status": {
                "containerStatuses": [{"name": "vllm", "state": {"running": {}}, "ready": True}]
            },
        }
    ]
    ready = deploying.get(f"/managed-targets/{target['id']}/readiness").json()
    assert ready["state"] == "ready"
    assert ready["check"]["result"]["status"] == "ok"

    assert deploying.post(f"/managed-targets/{target['id']}/scale-down").status_code == 204
    assert cluster.scaled == [(NAMESPACE, NAME, 0)]
    scaled = deploying.get(f"/managed-targets/{target['id']}").json()["deployment"]
    assert scaled["scaled_down_at"] is not None, "the list says the GPU is free"
    assert scaled["args"] == deployment["args"]
    redeployed = deploying.post(f"/managed-targets/{target['id']}/deploy", json={"knobs": {}})
    assert "scaled_down_at" not in redeployed.json()["deployment"], "a deploy starts over"
    assert deploying.delete(f"/managed-targets/{target['id']}").status_code == 204
    assert {ref.kind for ref in cluster.deleted} == {"Deployment", "PodMonitor", "Service"}


HOST_BODY: dict[str, Any] = {
    "name": "qwen",
    "namespace": MANAGED_NAMESPACE,
    "spec": {
        "placement": "host",
        "launcher_url": "http://vllm-host.example:9123",
        "endpoint": "http://vllm-host.example:8000/v1",
        "model": "Qwen/Qwen3-32B",
        "metrics": {"job": "servtuner-external", "pod": "vllm-lan"},
    },
}


@pytest.mark.parametrize("scaled_down", [False, True])
@pytest.mark.parametrize(
    ("body", "changed"), [({**QWEN, "name": "qwen-new"}, "name"), (HOST_BODY, "placement")]
)
def test_a_deployed_server_keeps_what_its_objects_are_found_by(
    deploying: TestClient,
    cluster: FakeCluster,
    body: dict[str, Any],
    changed: str,
    scaled_down: bool,
) -> None:
    """Its objects carry its name: renamed or moved, the Deployment would keep its GPU unseen."""
    target = deploying.post("/managed-targets", json=QWEN).json()
    route = f"/managed-targets/{target['id']}"
    assert deploying.post(f"{route}/deploy", json={"knobs": {}}).status_code == 202
    if scaled_down:
        assert deploying.post(f"{route}/scale-down").status_code == 204
    before = deploying.get(route).json()
    refused = deploying.put(route, json=body)
    assert refused.status_code == 409, refused.text
    assert f"so its {changed}" in refused.json()["detail"]
    assert deploying.get(route).json() == before
    # The server is still found, so deleting it removes its Deployment.
    assert deploying.delete(route).status_code == 204
    assert ObjectRef("apps/v1", "Deployment", NAMESPACE, NAME) not in cluster.objects


def test_a_server_deployed_before_the_managed_namespace_changed_stays_where_it_is(
    engine: Engine, data_dir: Path, deploying: TestClient
) -> None:
    target = deploying.post("/managed-targets", json=QWEN).json()
    route = f"/managed-targets/{target['id']}"
    assert deploying.post(f"{route}/deploy", json={"knobs": {}}).status_code == 202

    def service_in_another_namespace():  # type: ignore[no-untyped-def]
        service = build_service(engine, FakeRunner(), data_dir)
        service.managed_targets = ManagedTargetService(
            service._repository,  # noqa: SLF001 - the test assembles the service by hand
            "another-namespace",
        )
        return service

    with TestClient(create_app(service_in_another_namespace)) as moved:
        refused = moved.put(route, json={**QWEN, "namespace": None})
    assert refused.status_code == 409 and "so its namespace" in refused.json()["detail"]


def test_a_server_never_deployed_may_be_renamed_and_moved(deploying: TestClient) -> None:
    target = deploying.post("/managed-targets", json=QWEN).json()
    moved = deploying.put(f"/managed-targets/{target['id']}", json={**HOST_BODY, "name": "other"})
    assert moved.status_code == 200, moved.text
    assert (moved.json()["name"], moved.json()["spec"]["placement"]) == ("other", "host")


def test_deploy_refuses_an_unknown_knob_and_a_foreign_object(
    deploying: TestClient, cluster: FakeCluster
) -> None:
    target = deploying.post("/managed-targets", json=QWEN).json()
    unknown = deploying.post(
        f"/managed-targets/{target['id']}/deploy", json={"knobs": {"vllm.nope": 1}}
    )
    assert unknown.status_code == 422
    assert "vllm.nope" in unknown.text
    cluster.objects[ObjectRef("v1", "Service", NAMESPACE, NAME)] = {
        "metadata": {"labels": {"app": "theirs"}}
    }
    foreign = deploying.post(f"/managed-targets/{target['id']}/deploy", json={"knobs": {}})
    assert foreign.status_code == 409
    assert cluster.applied == []


@pytest.mark.parametrize(
    ("error", "code", "reason"),
    [
        (
            ApiError(status=Status(code=422, message="spec is immutable after creation")),
            422,
            "Kubernetes refused it: spec is immutable after creation",
        ),
        (
            ApiError(status=Status(code=403, message="exceeded quota: gpus")),
            422,
            "Kubernetes refused it: exceeded quota: gpus",
        ),
        (
            ApiError(status=Status(code=500, message="etcdserver: request timed out")),
            503,
            "the Kubernetes API server failed: etcdserver: request timed out",
        ),
        *(
            (
                ApiError(status=Status(code=code, message="not now")),
                503,
                "the Kubernetes API server failed: not now",
            )
            for code in (401, 408, 429)
        ),
        (
            httpx2.ConnectError("connection refused"),
            503,
            "the Kubernetes API server failed: connection refused",
        ),
    ],
)
def test_a_deploy_kubernetes_refuses_says_why(
    deploying: TestClient,
    cluster: FakeCluster,
    caplog: pytest.LogCaptureFixture,
    error: Exception,
    code: int,
    reason: str,
) -> None:
    target = deploying.post("/managed-targets", json=QWEN).json()

    def refuse(manifest: dict[str, Any]) -> None:
        raise error

    cluster.apply = refuse  # type: ignore[method-assign]
    response = deploying.post(f"/managed-targets/{target['id']}/deploy", json={"knobs": {}})
    assert response.status_code == code, response.text
    detail = response.json()["detail"]
    assert (detail["violations"] if code == 422 else [detail]) == [reason]
    status = error.status.code if isinstance(error, ApiError) else "none"
    assert f"Kubernetes call failed (status {status}): " in caplog.text


def vllm_pod(name: str, created: str, state: dict[str, Any]) -> dict[str, Any]:
    return {
        "metadata": {"name": name, "creationTimestamp": created},
        "spec": {"containers": [{"name": "vllm", "args": []}]},
        "status": {"containerStatuses": [{"name": "vllm", "state": state, "ready": False}]},
    }


def test_logs_come_from_the_newest_pod(deploying: TestClient, cluster: FakeCluster) -> None:
    """A Recreate rollout can leave an old pod terminating beside the new one."""
    target = deploying.post("/managed-targets", json=QWEN).json()
    logs = f"/managed-targets/{target['id']}/logs"
    assert deploying.get(logs).json() == {
        "source": "no pod: not deployed, or scaled to zero",
        "lines": [],
    }

    cluster.pod_list = [
        vllm_pod("qwen-old", "2026-11-24T09:00:00Z", {"terminated": {"exitCode": 0}}),
        vllm_pod("qwen-new", "2026-11-24T10:00:00Z", {"waiting": {"reason": "ContainerCreating"}}),
    ]
    assert deploying.get(logs).json() == {"source": "pod qwen-new (ContainerCreating)", "lines": []}

    cluster.pod_list[1]["status"]["containerStatuses"][0]["state"] = {
        "waiting": {"reason": "CrashLoopBackOff"}
    }
    cluster.pod_list[1]["status"]["containerStatuses"][0]["lastState"] = {
        "terminated": {"exitCode": 1}
    }
    cluster.logs = {"qwen-new": "ValueError: No available memory for the cache blocks.\n"}
    assert deploying.get(logs).json() == {
        "source": "pod qwen-new",
        "lines": ["ValueError: No available memory for the cache blocks."],
    }

    # SGLang logs its API key at startup; the panel never shows it.
    cluster.logs = {
        "qwen-new": "server_args={'api_key': 'sentinel-secret-api-key', 'port': 8000}\n"
    }
    assert deploying.get(logs).json()["lines"] == [
        "server_args={'api_key': '[redacted]', 'port': 8000}"
    ]


def test_boot_probe_through_the_api(deploying: TestClient, cluster: FakeCluster) -> None:
    target = deploying.post("/managed-targets", json=QWEN).json()
    probe = f"/managed-targets/{target['id']}/boot-probe"
    assert (
        deploying.post(probe, json={"tokens_per_request": 4096}).json()["readiness"]["state"]
        == "failed"
    )
    deployed = deploying.post(
        f"/managed-targets/{target['id']}/deploy", json={"knobs": {"vllm.max_num_seqs": 64}}
    ).json()
    still = deploying.post(probe, json={"tokens_per_request": 4096}).json()
    assert still["readiness"]["state"] == "pending" and "result" not in still
    deployment_ref = ObjectRef("apps/v1", "Deployment", NAMESPACE, NAME)
    cluster.objects[deployment_ref]["metadata"]["generation"] = 1
    cluster.objects[deployment_ref]["status"] = {
        "observedGeneration": 1,
        "updatedReplicas": 1,
        "readyReplicas": 1,
    }
    cluster.pod_list = [
        {
            "metadata": {"name": "qwen-1"},
            "spec": {"containers": [{"name": "vllm", "args": deployed["deployment"]["args"]}]},
            "status": {
                "containerStatuses": [{"name": "vllm", "state": {"running": {}}, "ready": True}]
            },
        }
    ]
    done = deploying.post(probe, json={"tokens_per_request": 4096}).json()
    assert done["result"] == {
        "knobs": {"vllm.max_num_seqs": 64},
        "outcome": "feasible",
        "num_gpu_blocks": 8192,
        "c_kv": 32.0,
    }
    assert deploying.post(probe, json={"tokens_per_request": 0}).status_code == 422


def test_a_stored_exists_toleration_with_a_value_still_loads(
    engine: Engine, client: TestClient
) -> None:
    """An earlier servtuner stored Exists with a value, which Kubernetes refuses: the server still
    lists, opens and deletes, with the value dropped."""
    created = client.post("/managed-targets", json=QWEN).json()
    stored = {
        **created["spec"],
        "tolerations": [{"key": "gpu", "operator": "Exists", "value": "x"}],
    }
    with engine.begin() as connection:
        connection.execute(
            text("UPDATE managed_targets SET spec = CAST(:spec AS JSONB) WHERE id = :id"),
            {"spec": json.dumps(stored), "id": created["id"]},
        )
    assert client.get("/managed-targets").status_code == 200
    opened = client.get(f"/managed-targets/{created['id']}")
    assert opened.status_code == 200
    assert opened.json()["spec"]["tolerations"] == [{"key": "gpu", "operator": "Exists"}]
    assert client.delete(f"/managed-targets/{created['id']}").status_code == 204


def test_a_kubernetes_target_with_kv_offload_deploys_lmcache_beside_vllm(
    deploying: TestClient, cluster: FakeCluster
) -> None:
    cluster.secrets[(MANAGED_NAMESPACE, "lmcache-key")] = {"token": "s3cret"}
    offload = {"memory_tier_gb": 2, "api_key": {"name": "lmcache-key", "key": "token"}}
    target = deploying.post("/managed-targets", json=with_spec(kv_offload=offload))
    assert target.status_code == 201, target.text
    assert target.json()["spec"]["kv_offload"]["memory_tier_gb"] == 2
    target_id = target.json()["id"]
    knobs = {"vllm.max_num_seqs": 64, "lmcache.chunk_size": 128}
    response = deploying.post(f"/managed-targets/{target_id}/deploy", json={"knobs": knobs})
    assert response.status_code == 202, response.text
    deployment = next(cluster.objects[ref] for ref in cluster.applied if ref.kind == "Deployment")
    (container,) = deployment["spec"]["template"]["spec"]["containers"]
    assert "--chunk-size=128" in container["command"][2]
    assert "--max-num-seqs=64" in container["args"]


# --- switching a deployed target, through the API


def with_offload(**offload: Any) -> dict[str, Any]:
    body = copy.deepcopy(QWEN)
    body["spec"]["kv_offload"] = {
        "memory_tier_gb": 2,
        "api_key": {"name": "lmcache-key", "key": "token"},
        **offload,
    }
    return body


def deployments(cluster: FakeCluster) -> int:
    return sum(ref.kind == "Deployment" for ref in cluster.applied)


def claim_templates(cluster: FakeCluster) -> list[str]:
    return [ref.name for ref in cluster.objects if ref.kind == "ResourceClaimTemplate"]


def has_sidecar(cluster: FakeCluster) -> bool:
    deployment = next(ref for ref in cluster.objects if ref.kind == "Deployment")
    return "initContainers" in cluster.objects[deployment]["spec"]["template"]["spec"]


def test_moving_lmcache_redeploys_a_running_target(
    deploying: TestClient,
    cluster: FakeCluster,
) -> None:
    cluster.secrets[(MANAGED_NAMESPACE, "lmcache-key")] = {"token": "s3cret"}
    created = deploying.post("/managed-targets", json=with_offload(placement="sidecar"))
    assert created.status_code == 201, created.text
    target_id = created.json()["id"]
    knobs = {"lmcache.chunk_size": 128}
    first = deploying.post(f"/managed-targets/{target_id}/deploy", json={"knobs": knobs})
    assert first.status_code == 202, first.text
    assert deployments(cluster) == 1
    assert has_sidecar(cluster) and [
        template.startswith(created.json()["name"] + "-gpu-")
        for template in claim_templates(cluster)
    ] == [True]

    # Into vLLM's container: redeployed with the knobs it ran, the claim template gone, and the
    # runs say container.
    moved = deploying.put(f"/managed-targets/{target_id}", json=with_offload())
    assert moved.status_code == 200, moved.text
    assert deployments(cluster) == 2
    assert moved.json()["deployment"]["knobs"] == knobs
    assert moved.json()["deployment"]["deployed_at"] != first.json()["deployment"]["deployed_at"]
    assert not has_sidecar(cluster) and claim_templates(cluster) == []
    run = deploying.get(f"/managed-targets/{target_id}").json()["run_target"]
    assert run["kv_offload"]["placement"] == "container"

    # Back to a sidecar with knobs it cannot run: refused, and nothing changes.
    engine = {"lmcache.mp.mp_transfer_mode": "engine_driven"}
    assert (
        deploying.post(f"/managed-targets/{target_id}/deploy", json={"knobs": engine}).status_code
        == 202
    )
    back = deploying.put(f"/managed-targets/{target_id}", json=with_offload(placement="sidecar"))
    assert back.status_code == 422
    assert back.json()["detail"]["violations"][0].startswith(
        "knob lmcache.mp.mp_transfer_mode='engine_driven'"
    )
    stored = deploying.get(f"/managed-targets/{target_id}").json()
    assert stored["spec"]["kv_offload"]["placement"] == "container"
    assert not has_sidecar(cluster)
    deploying.post(f"/managed-targets/{target_id}/deploy", json={"knobs": {}})

    # Other changes, and a scaled-down target, store without a deploy.
    applied = deployments(cluster)
    tier = deploying.put(f"/managed-targets/{target_id}", json=with_offload(memory_tier_gb=3))
    assert tier.status_code == 200 and deployments(cluster) == applied
    assert deploying.post(f"/managed-targets/{target_id}/scale-down").status_code == 204
    parked = deploying.put(f"/managed-targets/{target_id}", json=with_offload(placement="sidecar"))
    assert parked.status_code == 200 and deployments(cluster) == applied
    assert parked.json()["spec"]["kv_offload"]["placement"] == "sidecar"


# --- LMCache in a sidecar: what the cluster's DRA allows


def test_a_key_secret_without_its_key_is_saved_with_a_warning(
    deploying: TestClient, cluster: FakeCluster
) -> None:
    cluster.secrets[(MANAGED_NAMESPACE, "lmcache-key")] = {"api-key": "lmcache-test-key"}
    saved = deploying.post("/managed-targets", json=with_offload())
    assert saved.status_code == 201, saved.text
    assert saved.json()["warnings"] == [
        f"spec.kv_offload.api_key: Secret {MANAGED_NAMESPACE}/lmcache-key has no key token yet:"
        " Deploy fails until it does"
    ]


def test_a_sidecar_without_published_gpus_is_saved_with_a_warning(
    deploying: TestClient, cluster: FakeCluster
) -> None:
    # The driver's classes are there, but no node publishes a GPU now (a pool scaled to zero, a
    # restarting driver): saved, with the reason the deploy would fail.
    del cluster.cluster_objects["ResourceSlice"]
    saved = deploying.post("/managed-targets", json=with_offload(placement="sidecar"))
    assert saved.status_code == 201, saved.text
    (warning,) = saved.json()["warnings"]
    assert warning.startswith("spec.kv_offload.placement: no node publishes a whole GPU")
    assert "warnings" not in deploying.get(f"/managed-targets/{saved.json()['id']}").json()
    # The form offers it too, with the same warning, and suggests every class the cluster has.
    defaults = deploying.get("/run-defaults").json()
    assert "lmcache_sidecar" not in defaults["capabilities"]
    assert defaults["sidecar_warning"] == warning.split(": ", 1)[1]
    assert defaults["sidecar_device_classes"] == ["gpu.nvidia.com", "mig.nvidia.com"]
    # LMCache in vLLM's container needs no DRA, and warns of nothing.
    plain = deploying.post("/managed-targets", json=with_offload() | {"name": "plain"})
    assert plain.status_code == 201 and "warnings" not in plain.json()


def test_a_sidecar_is_refused_without_dra_or_its_device_class(
    deploying: TestClient, cluster: FakeCluster
) -> None:
    defaults = deploying.get("/run-defaults").json()
    assert defaults["sidecar_device_classes"] == ["gpu.nvidia.com"]
    assert "lmcache_sidecar" not in defaults["capabilities"]
    assert "sidecar_warning" not in defaults
    # What a sidecar runs when kv_offload leaves them unset, for the form to say.
    assert defaults["sidecar_device_class"] == "gpu.nvidia.com"
    assert defaults["sidecar_image"] == "lmcache/standalone:v0.5.8"
    missing = deploying.post(
        "/managed-targets", json=with_offload(placement="sidecar", device_class="gpu.example.com")
    )
    assert missing.status_code == 422
    assert missing.json()["detail"]["violations"] == [
        "spec.kv_offload.placement: the cluster has no DeviceClass gpu.example.com"
        " (it has: gpu.nvidia.com, mig.nvidia.com)"
    ]
    # A class that exists but selects no published GPU only warns.
    mig = deploying.post(
        "/managed-targets", json=with_offload(placement="sidecar", device_class="mig.nvidia.com")
    )
    assert mig.status_code == 201
    assert "the classes that do: gpu.nvidia.com" in mig.json()["warnings"][0]

    def no_dra(api_version: str, kind: str) -> list[dict[str, Any]]:
        raise ResourceTypeMissingError(kind)  # no resource.k8s.io/v1 at all

    cluster.cluster_wide = no_dra  # type: ignore[method-assign]
    refused = deploying.post(
        "/managed-targets", json=with_offload(placement="sidecar") | {"name": "other"}
    )
    assert refused.status_code == 422
    (violation,) = refused.json()["detail"]["violations"]
    assert "serves no DRA resources" in violation
    # The form refuses it for the same reason, and suggests no class.
    defaults = deploying.get("/run-defaults").json()
    assert defaults["capabilities"]["lmcache_sidecar"] == violation.split(": ", 1)[1]
    assert "sidecar_device_classes" not in defaults and "sidecar_warning" not in defaults


def test_a_sidecar_on_another_drivers_dra_is_offered_and_saved_with_a_warning(
    deploying: TestClient, cluster: FakeCluster
) -> None:
    # DRA with only another vendor's driver (kind's example driver): no whole NVIDIA GPU, so the
    # sidecar may not be allocated, but it is not refused, and the driver's class is suggested.
    cluster.cluster_objects = {
        "DeviceClass": [{"metadata": {"name": "gpu.example.com"}, "spec": {}}],
        "ResourceSlice": [resource_slice([gpu(0)], driver="gpu.example.com")],
    }
    defaults = deploying.get("/run-defaults").json()
    assert "lmcache_sidecar" not in defaults["capabilities"]
    assert defaults["sidecar_device_classes"] == ["gpu.example.com"]
    assert defaults["sidecar_warning"].startswith("no node publishes a whole GPU")
    saved = deploying.post(
        "/managed-targets", json=with_offload(placement="sidecar", device_class="gpu.example.com")
    )
    assert saved.status_code == 201, saved.text
    assert saved.json()["warnings"] == [f"spec.kv_offload.placement: {defaults['sidecar_warning']}"]


def test_an_unrelated_edit_of_a_sidecar_never_asks_the_cluster(
    deploying: TestClient, cluster: FakeCluster
) -> None:
    created = deploying.post("/managed-targets", json=with_offload(placement="sidecar")).json()
    asked: list[str] = []

    def unreachable(api_version: str, kind: str) -> list[dict[str, Any]]:
        asked.append(kind)
        raise ForbiddenError(kind)

    cluster.cluster_wide = unreachable  # type: ignore[method-assign]
    body = with_offload(placement="sidecar") | {"description": "renamed"}
    edited = deploying.put(f"/managed-targets/{created['id']}", json=body)
    assert edited.status_code == 200, edited.text
    assert asked == [] and "warnings" not in edited.json()
    # Another class is checked again; a read it may not make only warns.
    moved = deploying.put(
        f"/managed-targets/{created['id']}",
        json=with_offload(placement="sidecar", device_class="mig.nvidia.com"),
    )
    assert moved.status_code == 200, moved.text
    assert asked == ["DeviceClass"]
    assert "rbac.api.readDRA" in moved.json()["warnings"][0]


def test_without_a_deployer_the_sidecar_is_stored_and_unavailable(client: TestClient) -> None:
    assert (
        client.post("/managed-targets", json=with_offload(placement="sidecar")).status_code == 201
    )
    # The capability means a sidecar cannot be deployed now: without a deployer nothing can, so
    # the form disables it with that reason, though the save stores one.
    defaults = client.get("/run-defaults").json()
    assert defaults["capabilities"]["lmcache_sidecar"].startswith(
        "This install can't deploy servers on Kubernetes"
    )
    assert "sidecar_device_classes" not in defaults and "sidecar_warning" not in defaults


def test_the_logs_route_reads_lmcaches_sidecar(deploying: TestClient, cluster: FakeCluster) -> None:
    cluster.secrets[(MANAGED_NAMESPACE, "lmcache-key")] = {"token": "s3cret"}
    sidecar = deploying.post("/managed-targets", json=with_offload(placement="sidecar")).json()
    pod = vllm_pod("qwen-1", "2026-12-07T10:00:00Z", {"waiting": {"reason": "PodInitializing"}})
    pod["status"]["initContainerStatuses"] = [
        {"name": "lmcache", "state": {"running": {}}, "started": False}
    ]
    cluster.pod_list = [pod]
    cluster.container_logs[("qwen-1", "lmcache")] = "LMCache INFO: allocating the memory tier\n"
    logs = f"/managed-targets/{sidecar['id']}/logs"
    assert deploying.get(logs, params={"container": "lmcache"}).json() == {
        "source": "pod qwen-1",
        "lines": ["LMCache INFO: allocating the memory tier"],
    }
    assert deploying.get(logs).json() == {"source": "pod qwen-1 (PodInitializing)", "lines": []}
    assert deploying.get(logs, params={"container": "router"}).status_code == 422
    # Elsewhere LMCache's lines are vLLM's.
    other = deploying.post("/managed-targets", json=with_offload() | {"name": "other"}).json()
    refused = deploying.get(f"/managed-targets/{other['id']}/logs", params={"container": "lmcache"})
    assert refused.status_code == 422
    assert (
        "elsewhere LMCache's lines are in vLLM's log" in refused.json()["detail"]["violations"][0]
    )
