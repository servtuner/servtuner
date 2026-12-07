"""A KV offload layer (LMCache) on managed targets: what the spec takes and refuses."""

from __future__ import annotations

from typing import Any

import pytest
from pydantic import ValidationError

from servtuner_api.managed_targets.spec import (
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
KEYED = {"memory_tier_gb": 2, "api_key": {"name": "lmcache-key", "key": "token"}}


def test_a_kubernetes_target_takes_lmcache_with_its_key() -> None:
    spec = parse_spec({**KUBERNETES, "kv_offload": KEYED})
    assert isinstance(spec, ManagedTargetSpec)
    assert spec.kv_offload is not None
    assert (spec.kv_offload.kind, spec.kv_offload.memory_tier_gb) == ("lmcache", 2.0)
    assert parse_spec(KUBERNETES).kv_offload is None  # stored targets keep working


def test_a_host_target_takes_lmcache_without_a_key() -> None:
    spec = parse_spec({**HOST, "kv_offload": {"memory_tier_gb": 1.5}})
    assert isinstance(spec, HostTargetSpec)
    assert spec.kv_offload is not None
    assert spec.kv_offload.memory_tier_gb == 1.5


def test_a_host_target_takes_a_copy_of_its_launchers_lmcache_key() -> None:
    spec = parse_spec({**HOST, "kv_offload": KEYED})
    assert isinstance(spec, HostTargetSpec)
    assert spec.kv_offload is not None and spec.kv_offload.api_key is not None
    assert spec.kv_offload.api_key.name == "lmcache-key"


@pytest.mark.parametrize(
    ("stored", "reason"),
    [
        ({**KUBERNETES, "server": "sglang", "kv_offload": KEYED}, "beside vLLM only"),
        ({**KUBERNETES, "kv_offload": {"memory_tier_gb": 2}}, "needs api_key"),
        # The server runs from the target's own image: there is no second container to describe.
        ({**KUBERNETES, "kv_offload": {**KEYED, "image": "lmcache/standalone:v0.5.8"}}, "extra"),
        ({**KUBERNETES, "kv_offload": {**KEYED, "memory_tier_gb": 0}}, "greater than 0"),
        ({**KUBERNETES, "kv_offload": {**KEYED, "kind": "mooncake"}}, "lmcache"),
        (
            {**KUBERNETES, "base_flags": ["--num-gpu-blocks-override=256"], "kv_offload": KEYED},
            "--num-gpu-blocks-override",
        ),
        (
            {**KUBERNETES, "base_flags": ["--kv-transfer-config", "{}"], "kv_offload": KEYED},
            "--kv-transfer-config",
        ),
        ({**KUBERNETES, "env": {"DO_NOT_TRACK": "0"}, "kv_offload": KEYED}, "owns DO_NOT_TRACK"),
        (
            {**KUBERNETES, "env": {"LMCACHE_API_KEY_FILE": "/tmp/k"}, "kv_offload": KEYED},
            "owns LMCACHE_API_KEY_FILE",
        ),
        (
            {**KUBERNETES, "env": {"LMCACHE_API_KEY": "k"}, "kv_offload": KEYED},
            "owns LMCACHE_API_KEY:",
        ),
        (
            {**KUBERNETES, "env": {"LMCACHE_HTTP_API_KEY": "k"}, "kv_offload": KEYED},
            "owns LMCACHE_HTTP_API_KEY:",
        ),
        (
            {**KUBERNETES, "env": {"LMCACHE_HTTP_API_KEY_FILE": "/tmp/k"}, "kv_offload": KEYED},
            "owns LMCACHE_HTTP_API_KEY_FILE",
        ),
        ({**KUBERNETES, "kv_offload": {**KEYED, "port": 6555}}, "are for hosts"),
        ({**HOST, "server": "sglang", "kv_offload": {"memory_tier_gb": 2}}, "beside vLLM only"),
    ],
)
def test_kv_offload_refusals(stored: dict[str, Any], reason: str) -> None:
    with pytest.raises(ValidationError, match=reason):
        parse_spec(stored)
