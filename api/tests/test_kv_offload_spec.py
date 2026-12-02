"""A KV offload layer (LMCache) on managed targets: what the spec takes and refuses, and that
nothing deploys it before the deployer can."""

from __future__ import annotations

from typing import Any

import pytest
from pydantic import ValidationError

from servtuner_api.managed_targets.spec import (
    KV_OFFLOAD_NOT_DEPLOYED,
    HostTargetSpec,
    ManagedTargetSpec,
    parse_spec,
)

KUBERNETES: dict[str, Any] = {
    "image": "vllm/vllm-openai:v0.34.0",
    "model": "Qwen/Qwen2.5-0.5B-Instruct",
    "gpus": 1,
    "cpu": "4",
    "memory": "16Gi",
    "model_cache": {"size": "20Gi"},
}
HOST: dict[str, Any] = {
    "placement": "host",
    "launcher_url": "http://gpu-host.localtest.me:9123",
    "endpoint": "http://gpu-host.localtest.me:8080/v1",
    "model": "Qwen/Qwen2.5-0.5B-Instruct",
    "metrics": {"job": "servtuner-external", "pod": "vllm-lan"},
}
SIDECAR = {"memory_tier_gb": 2, "image": "lmcache/standalone:v0.5.8", "cpu": "2"}


def test_a_kubernetes_target_takes_lmcache_with_its_container() -> None:
    spec = parse_spec({**KUBERNETES, "kv_offload": SIDECAR})
    assert isinstance(spec, ManagedTargetSpec)
    assert spec.kv_offload is not None
    assert (spec.kv_offload.kind, spec.kv_offload.memory_tier_gb) == ("lmcache", 2.0)
    assert parse_spec(KUBERNETES).kv_offload is None  # stored targets keep working


def test_a_host_target_takes_lmcache_without_a_container() -> None:
    spec = parse_spec({**HOST, "kv_offload": {"memory_tier_gb": 1.5}})
    assert isinstance(spec, HostTargetSpec)
    assert spec.kv_offload is not None
    assert spec.kv_offload.memory_tier_gb == 1.5


@pytest.mark.parametrize(
    ("stored", "reason"),
    [
        ({**KUBERNETES, "server": "sglang", "kv_offload": SIDECAR}, "beside vLLM only"),
        ({**KUBERNETES, "kv_offload": {"memory_tier_gb": 2}}, "needs the image and cpu"),
        ({**KUBERNETES, "kv_offload": {**SIDECAR, "image": "lmcache/standalone"}}, "pin the image"),
        ({**KUBERNETES, "kv_offload": {**SIDECAR, "memory_tier_gb": 0}}, "greater than 0"),
        ({**KUBERNETES, "kv_offload": {**SIDECAR, "kind": "mooncake"}}, "lmcache"),
        (
            {**KUBERNETES, "base_flags": ["--num-gpu-blocks-override=256"], "kv_offload": SIDECAR},
            "--num-gpu-blocks-override",
        ),
        (
            {**KUBERNETES, "base_flags": ["--kv-transfer-config", "{}"], "kv_offload": SIDECAR},
            "--kv-transfer-config",
        ),
        ({**HOST, "kv_offload": SIDECAR}, "drop kv_offload image and cpu"),
        ({**HOST, "server": "sglang", "kv_offload": {"memory_tier_gb": 2}}, "beside vLLM only"),
    ],
)
def test_kv_offload_refusals(stored: dict[str, Any], reason: str) -> None:
    with pytest.raises(ValidationError, match=reason):
        parse_spec(stored)


def test_the_message_says_kv_offload_is_not_deployed_yet() -> None:
    assert "not deployed yet" in KV_OFFLOAD_NOT_DEPLOYED
    assert "remove kv_offload" in KV_OFFLOAD_NOT_DEPLOYED
