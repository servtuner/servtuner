"""Where LMCache runs on a managed target (kv_offload.placement): vLLM's container or a sidecar,
the checks each placement passes, the switch between them, and what runs record."""

from __future__ import annotations

from pathlib import Path
from typing import Any

import pytest
from pydantic import ValidationError

from servtuner_api.deployer.base import DeployInputError
from servtuner_api.managed_targets.runs import run_target
from servtuner_api.managed_targets.spec import (
    SIDECAR_NOT_YET_SUPPORTED,
    HostTargetSpec,
    ManagedTargetSpec,
    kv_offload_session_problem,
    parse_spec,
    placement_moved,
    sidecar_knob_problems,
)
from tests.support.managed import NAME, NAMESPACE, FakeCluster
from tests.test_deployer import BASE
from tests.test_deployer_lmcache import KEY, deployer

SIDECAR = {"memory_tier_gb": 4, "api_key": KEY, "placement": "sidecar"}


def kubernetes(**offload: Any) -> ManagedTargetSpec:
    return ManagedTargetSpec.model_validate(
        BASE | {"memory": "16Gi", "kv_offload": {"memory_tier_gb": 4, "api_key": KEY, **offload}}
    )


def test_a_target_saved_without_a_placement_keeps_lmcache_in_vllms_container() -> None:
    spec = parse_spec(
        BASE | {"memory": "16Gi", "kv_offload": {"memory_tier_gb": 4, "api_key": KEY}}
    )
    assert spec.kv_offload is not None and spec.kv_offload.placement == "container"
    sidecar = kubernetes(placement="sidecar")
    assert sidecar.kv_offload is not None
    assert (sidecar.kv_offload.device_class, sidecar.kv_offload.sidecar_image) == (None, None)
    chosen = kubernetes(
        placement="sidecar", device_class="gpu.example.com", sidecar_image="lmcache/standalone:v1"
    )
    assert chosen.kv_offload is not None and chosen.kv_offload.device_class == "gpu.example.com"


@pytest.mark.parametrize(
    ("spec", "reason"),
    [
        (
            BASE | {"kv_offload": {"memory_tier_gb": 4, "api_key": KEY, "device_class": "gpu"}},
            "device_class and sidecar_image are for placement sidecar",
        ),
        (
            BASE | {"kv_offload": {**SIDECAR, "sidecar_image": "lmcache/standalone"}},
            "pin the image",
        ),
        (
            BASE | {"kv_offload": {**SIDECAR, "sidecar_image": "lmcache/standalone:latest"}},
            "the latest tag moves",
        ),
        (BASE | {"kv_offload": {**SIDECAR, "device_class": "GPU_class"}}, "device_class"),
        (BASE | {"gpus": 0, "kv_offload": SIDECAR}, "placement sidecar needs a GPU"),
        (BASE | {"kv_offload": {**SIDECAR, "placement": "node"}}, "placement"),
    ],
)
def test_impossible_placements_are_refused_with_the_reason(
    spec: dict[str, Any], reason: str
) -> None:
    with pytest.raises(ValidationError, match=reason):
        ManagedTargetSpec.model_validate(spec)


def test_a_host_runs_lmcache_beside_vllm_only() -> None:
    host = {
        "placement": "host",
        "launcher_url": "http://gpu-host.localtest.me:9123",
        "endpoint": "http://gpu-host.localtest.me:8000/v1",
        "model": "Qwen/Qwen3-0.6B",
        "metrics": {"job": "vllm", "pod": "vllm-host"},
    }
    on_host = HostTargetSpec.model_validate(host | {"kv_offload": {"memory_tier_gb": 4}})
    # Moving a target between a host and Kubernetes is not a placement move.
    assert not placement_moved(on_host, kubernetes(placement="sidecar"))
    assert placement_moved(kubernetes(), kubernetes(placement="sidecar"))
    with pytest.raises(ValidationError, match="placement sidecar is for Kubernetes targets"):
        HostTargetSpec.model_validate(
            host | {"kv_offload": {"memory_tier_gb": 4, "placement": "sidecar"}}
        )


def test_the_sidecar_moves_kv_lmcache_driven_only() -> None:
    assert sidecar_knob_problems({"lmcache.chunk_size": 128}) == []
    assert sidecar_knob_problems({"lmcache.supported_transfer_mode": "lmcache_driven"}) == []
    problems = sidecar_knob_problems(
        {
            "lmcache.supported_transfer_mode": "auto",
            "lmcache.mp.mp_transfer_mode": "engine_driven",
            "lmcache.isolated_ipc": True,
            "lmcache.mp.isolated_ipc": True,
        }
    )
    assert len(problems) == 4
    assert problems[0].startswith("knob lmcache.supported_transfer_mode='auto'")
    assert "takes only 'lmcache_driven'" in problems[0]
    assert problems[2].startswith("knob lmcache.isolated_ipc=True")
    assert "isolated IPC fails across two containers" in problems[2]


def test_the_deployer_refuses_a_sidecar_until_it_can_render_one(tmp_path: Path) -> None:
    cluster = FakeCluster()
    deployed, _ = deployer(cluster, tmp_path)
    sidecar = kubernetes(placement="sidecar")
    with pytest.raises(DeployInputError) as refused:
        deployed.deploy(NAME, NAMESPACE, sidecar, {})
    assert refused.value.problems == [SIDECAR_NOT_YET_SUPPORTED]
    with pytest.raises(DeployInputError) as both:
        deployed.deploy(NAME, NAMESPACE, sidecar, {"lmcache.mp.mp_transfer_mode": "auto"})
    assert both.value.problems[0].startswith("knob lmcache.mp.mp_transfer_mode='auto'")
    assert both.value.problems[-1] == SIDECAR_NOT_YET_SUPPORTED
    assert cluster.applied == []
    # Without LMCache (the kv_offload knob off), nothing sits beside vLLM, so it deploys.
    deployed.deploy(NAME, NAMESPACE, sidecar, {"kv_offload": "none"})
    assert cluster.applied


def test_a_session_on_a_sidecar_target_is_refused_with_the_reason() -> None:
    sidecar = kubernetes(placement="sidecar")
    assert kv_offload_session_problem(sidecar, {"knobs": []}) == SIDECAR_NOT_YET_SUPPORTED
    space: dict[str, Any] = {"knobs": [{"name": "lmcache.mp.mp_transfer_mode"}], "base": {}}
    problem = kv_offload_session_problem(sidecar, space)
    assert problem is not None and "lmcache.mp.mp_transfer_mode" in problem
    assert kv_offload_session_problem(kubernetes(), space) is None


def test_runs_record_where_lmcache_ran() -> None:
    connected = ["m", "--kv-transfer-config={}"]
    for placement in ("container", "sidecar"):
        target = run_target(
            NAME, NAMESPACE, kubernetes(placement=placement), deployed_args=connected
        )
        assert target["kv_offload"]["placement"] == placement
