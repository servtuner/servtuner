"""Stand-ins for the deployer's Kubernetes calls and check-target."""

import json
from collections.abc import Mapping
from typing import Any

from servtuner_api.deployer.base import LMCacheArgs, LMCacheDisk, ObjectRef
from servtuner_api.resources.targets import TargetCheckView
from tests.support.dra import WORKING_DRIVER

NAME, NAMESPACE = "qwen", "servtuner-tune-qwen"


def check_view(
    status: str, failed: str | None = None, warned: str | None = None
) -> TargetCheckView:
    checks = [{"name": "connect", "status": "ok", "message": "ok", "duration_seconds": 0.01}]
    for name, step_status in ((failed, "failed"), (warned, "warning")):
        if name:
            checks.append(
                {"name": name, "status": step_status, "message": "no", "duration_seconds": 0.01}
            )
    return TargetCheckView.model_validate(
        {
            "result": {
                "status": status,
                "checked_at": "2026-11-23T10:00:00Z",
                "target_type": "vllm",
                "endpoint": f"http://{NAME}.{NAMESPACE}.svc:8000/v1",
                "checks": checks,
            },
            "checked_from": "the test",
        }
    )


def fake_lmcache_args(
    knobs: Mapping[str, Any], server_url: str, disk: LMCacheDisk | None = None
) -> LMCacheArgs:
    """As servtuner lmcache-args renders: server knobs as flags in name order (a whole number
    plainly, as Go writes it), then a disk tier as one marker argument (bench builds the real
    adapter JSON; its tests check it), and the connector's settings,
    LMCache's own connector and the server's URL in one --kv-transfer-config=<json> argument."""

    def plain(value: Any) -> Any:
        return int(value) if isinstance(value, float) and value.is_integer() else value

    server = [
        f"--{name.removeprefix('lmcache.').replace('_', '-')}={plain(value)}"
        for name, value in sorted(knobs.items())
        if not name.startswith("lmcache.mp.")
    ]
    extra = {name: value for name, value in knobs.items() if name.startswith("lmcache.mp.")}
    connector = {
        "kv_connector": "LMCacheMPConnector",
        "kv_connector_module_path": "lmcache.integration.vllm.lmcache_mp_connector",
        "kv_role": "kv_both",
        "kv_connector_extra_config": {**extra, "lmcache.mp.server_urls": server_url},
    }
    if disk is not None:
        server.append(f"--l2-adapter=fs_native:{disk.path}:{plain(disk.gigabytes)}")
    return LMCacheArgs(server, [f"--kv-transfer-config={json.dumps(connector, sort_keys=True)}"])


class FakeChecker:
    def __init__(self, view: TargetCheckView) -> None:
        self.view = view
        self.requests: list[dict[str, Any]] = []

    def check(self, request: dict[str, Any], one_time: tuple[str, str] | None = None) -> Any:
        self.requests.append(request)
        return self.view

    def boot_probe(self, request: dict[str, Any]) -> dict[str, Any]:
        """As servtuner boot-probe answers a target with 8192 blocks of 16 tokens."""
        self.requests.append(request)
        c_kv = 8192 * 16 / request["tokens_per_request"]
        return {
            "knobs": request["knobs"],
            "outcome": "feasible",
            "num_gpu_blocks": 8192,
            "c_kv": c_kv,
        }


class FakeCluster:
    def __init__(self) -> None:
        self.objects: dict[ObjectRef, dict[str, Any]] = {}
        self.secrets: dict[tuple[str, str], dict[str, str]] = {
            (NAMESPACE, "hf-token"): {"token": "hf_x"}
        }
        self.pod_list: list[dict[str, Any]] = []
        # By pod (vLLM's container), or by pod and container.
        self.logs: dict[str, str] = {}
        self.container_logs: dict[tuple[str, str], str] = {}
        # Cluster-scoped objects by kind: the NVIDIA DRA driver on a GPU node, unless a test
        # says otherwise.
        self.cluster_objects: dict[str, list[dict[str, Any]]] = {
            kind: list(items) for kind, items in WORKING_DRIVER.items()
        }
        self.applied: list[ObjectRef] = []
        self.deleted: list[ObjectRef] = []
        self.scaled: list[tuple[str, str, int]] = []

    def get(self, ref: ObjectRef) -> dict[str, Any] | None:
        return self.objects.get(ref)

    def apply(self, manifest: dict[str, Any]) -> None:
        ref = ObjectRef.of(manifest)
        self.applied.append(ref)
        self.objects[ref] = manifest

    def delete(self, ref: ObjectRef) -> None:
        self.deleted.append(ref)
        self.objects.pop(ref, None)

    def scale(self, namespace: str, name: str, replicas: int) -> None:
        self.scaled.append((namespace, name, replicas))

    def pods(self, namespace: str, labels: Mapping[str, str]) -> list[dict[str, Any]]:
        return self.pod_list

    def labelled(
        self, api_version: str, kind: str, namespace: str, labels: Mapping[str, str]
    ) -> list[dict[str, Any]]:
        return [
            manifest
            for ref, manifest in self.objects.items()
            if (ref.api_version, ref.kind, ref.namespace) == (api_version, kind, namespace)
            and labels.items() <= (manifest.get("metadata", {}).get("labels") or {}).items()
        ]

    def cluster_wide(self, api_version: str, kind: str) -> list[dict[str, Any]]:
        return self.cluster_objects.get(kind, [])

    def log(self, namespace: str, pod: str, container: str, tail_lines: int) -> str:
        if (pod, container) in self.container_logs:
            return self.container_logs[(pod, container)]
        return self.logs.get(pod, "") if container == "vllm" else ""

    def secret_value(self, namespace: str, name: str, key: str) -> str | None:
        return self.secrets.get((namespace, name), {}).get(key)
