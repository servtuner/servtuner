"""The recommendation's notes and KV sizing."""

import json
from pathlib import Path
from typing import Any

from servtuner_api.managed_targets.spec import HostTargetSpec, ManagedTargetSpec
from servtuner_api.recommendation import recommend, resources_of, summary_markdown
from servtuner_api.tuning.outcome import sized_runs

# The Markdown a session's answer copies, as a person would paste it.
GOLDEN = Path(__file__).parent / "support" / "tuning-summary.md"
BENCH_GOLDEN = (
    Path(__file__).resolve().parents[2] / "bench" / "testdata" / "analysis" / "recommendations"
)

SPEC = HostTargetSpec.model_validate(
    {
        "placement": "host",
        "launcher_url": "http://vllm-host.example:9123",
        "launcher_token": {"name": "launcher-token", "key": "token"},
        "endpoint": "http://vllm-host.example:8080/v1",
        "model": "Qwen/Qwen2.5-0.5B-Instruct",
        "metrics": {"job": "servtuner-external", "pod": "vllm-lan"},
    }
)
NOTE = (
    "vllm.gpu_memory_utilization=0.95 booted with the same KV cache as "
    "vllm.gpu_memory_utilization=0.75 (5312 blocks, sized by the memory free after warmup)"
)
SIZING = {"bound": "memory", "kv_cache_gib": 3.89, "requested_gib": 6.0}


def test_the_recommendation_carries_the_notes_and_the_winners_kv_sizing() -> None:
    knobs = {"vllm.gpu_memory_utilization": 0.75, "vllm.max_num_seqs": 32}
    recommendation = recommend(
        SPEC,
        {"preset": "chat-short@1", "slos": {"ttft_p95": "500ms"}},
        {"config_id": "c-1", "knobs": knobs},
        confirmed=False,
        knob_args=["--gpu-memory-utilization=0.75", "--max-num-seqs=32"],
        history=[],
        boot_results=[
            {"knobs": {"vllm.gpu_memory_utilization": 0.6}, "outcome": "feasible"},
            {
                "knobs": {"vllm.gpu_memory_utilization": 0.75},
                "outcome": "feasible",
                "kv_sizing": SIZING,
            },
        ],
        notes=[NOTE],
    )
    assert recommendation["notes"] == [NOTE]
    assert recommendation["kv_sizing"] == SIZING


def test_no_sizing_without_a_logged_boot() -> None:
    recommendation = recommend(
        SPEC,
        {"preset": "chat-short@1", "slos": {}},
        {"config_id": "c-1", "knobs": {"vllm.max_num_seqs": 32}},
        confirmed=True,
        knob_args=["--max-num-seqs=32"],
        history=[],
        boot_results=[],
    )
    assert (recommendation["notes"], recommendation["kv_sizing"]) == ([], None)


def test_the_command_starts_each_server_its_own_way() -> None:
    def command(spec: ManagedTargetSpec | HostTargetSpec, knob_args: list[str]) -> str:
        best: dict[str, object] = {"config_id": "c-1", "knobs": {"vllm.max_num_seqs": 32}}
        request = {"preset": "chat-short@1", "slos": {"ttft_p95": "500ms"}}
        return recommend(
            spec, request, best, confirmed=True, knob_args=knob_args, history=[], boot_results=[]
        )["command"]

    sglang = ManagedTargetSpec.model_validate(
        {
            "server": "sglang",
            "image": "lmsysorg/sglang:v0.5.23-runtime",
            "model": "Qwen/Qwen3-32B",
            "served_model_name": "qwen",
            "gpus": 1,
            "cpu": "8",
            "memory": "64Gi",
            "base_flags": ["--context-length=32768"],
            "model_cache": {"size": "100Gi"},
        }
    )
    assert command(sglang, ["--max-running-requests=64", "--tp-size=1"]) == (
        "python3 -m sglang.launch_server --model-path=Qwen/Qwen3-32B --served-model-name=qwen"
        " --context-length=32768 --max-running-requests=64 --tp-size=1"
    )
    assert command(SPEC, ["--max-num-seqs=32"]) == (
        "vllm serve Qwen/Qwen2.5-0.5B-Instruct --max-num-seqs=32"
    )


KUBE = ManagedTargetSpec.model_validate(
    {
        "image": "vllm/vllm-openai:v0.34.0",
        "model": "Qwen/Qwen3-32B",
        "gpus": 2,
        "cpu": "16",
        "memory": "128Gi",
        "shm_size": "8Gi",
        "model_cache": {"size": "200Gi"},
    }
)
REQUEST = {"preset": "chat-short@1", "slos": {"ttft_p95": "500ms"}}
BEST = {
    "config_id": "c-0000bbbb",
    "knobs": {"vllm.max_num_seqs": 128},
    "slo_max_rps": 6.5,
    "is_significant": True,
    "confidence": "high",
    "run_ids": ["r1", "r2"],
}


def sizing(name: str, value: object, confidence: str = "medium", **target: str) -> dict[str, Any]:
    """One resource recommendation for the model server's container."""
    return {
        "target": {"role": "target", "container": "vllm", **target},
        "subject": {"kind": "resource", "name": name},
        "recommended": value,
        "confidence": confidence,
    }


def sized(*recommendations: dict[str, Any], rps: float | None = 4.0) -> dict[str, Any]:
    return {"operating_point": {"rps": rps}, "recommendations": list(recommendations)}


def answer(
    spec: ManagedTargetSpec | HostTargetSpec, runs: list[tuple[str, dict[str, Any]]]
) -> dict[str, Any]:
    return recommend(
        spec,
        REQUEST,
        BEST,
        confirmed=True,
        knob_args=["--max-num-seqs=128"],
        history=[],
        boot_results=[],
        sized_runs=runs,
    )


def test_the_largest_size_across_the_winners_runs_wins() -> None:
    runs = [
        (
            "r1",
            sized(
                sizing("cpu.request", 2.5),
                sizing("memory.request", 20 * 1024**3),
                sizing("memory.limit", 24 * 1024**3, "high"),
            ),
        ),
        (
            "r2",
            sized(
                sizing("cpu.request", 3.0, "low"),
                sizing("memory.request", 18 * 1024**3),
                sizing("memory.limit", 26 * 1024**3),
                # Not the model server's container, and not a resource: both ignored.
                sizing("cpu.request", 9.0, container="sidecar"),
                {**sizing("GOMAXPROCS", 4), "subject": {"kind": "env", "name": "GOMAXPROCS"}},
            ),
        ),
    ]
    resources = answer(KUBE, runs)["resources"]
    assert resources == {
        "gpus": 2,
        "shm_size": "8Gi",
        "cpu": {"request": "3"},
        "memory": {"request": "20Gi", "limit": "26Gi"},
        "confidence": "low",
        "sized_from": ["r1", "r2"],
        "reason": None,
    }


def test_the_patch_carries_args_and_resources() -> None:
    runs = [("r1", sized(sizing("cpu.request", 2.5), sizing("memory.limit", 24 * 1024**3)))]
    container = answer(KUBE, runs)["deployment_patch"]["spec"]["template"]["spec"]["containers"][0]
    assert container == {
        "name": "vllm",
        "args": ["Qwen/Qwen3-32B", "--max-num-seqs=128"],
        "resources": {
            "requests": {"cpu": "2500m", "nvidia.com/gpu": "2"},
            "limits": {"memory": "24Gi", "nvidia.com/gpu": "2"},
        },
    }


def test_unsized_winners_say_why_and_patch_only_the_args() -> None:
    no_valid_stage = answer(KUBE, [("r1", sized(rps=None)), ("r2", sized(rps=None))])
    assert no_valid_stage["resources"]["cpu"] is None
    assert "valid and met the SLOs" in no_valid_stage["resources"]["reason"]
    container = no_valid_stage["deployment_patch"]["spec"]["template"]["spec"]["containers"][0]
    assert "resources" not in container
    assert "from Prometheus" in answer(KUBE, [("r1", sized())])["resources"]["reason"]
    assert "No run" in answer(KUBE, [])["resources"]["reason"]


def test_a_host_server_has_no_container_to_size() -> None:
    resources = answer(SPEC, [("r1", sized(sizing("cpu.request", 2.0)))])["resources"]
    assert (resources["cpu"], resources["memory"], resources["gpus"]) == (None, None, None)
    assert "host server" in resources["reason"]


def test_the_markdown_summary() -> None:
    runs = [("r1", sized(sizing("cpu.request", 2.5), sizing("memory.request", 20 * 1024**3)))]
    recommendation = answer(KUBE, runs)
    recommendation["kv_sizing"] = {"bound": "memory", "kv_cache_gib": 31.2, "requested_gib": 70.4}
    assert summary_markdown(recommendation, "01SESSION", "tune-qwen") == GOLDEN.read_text()


# A model server run's recommendations.json, from bench's golden file with the target swapped.
RECOMMENDATIONS = json.loads((BENCH_GOLDEN / "bifrost-memory-leak.json").read_text())
for _recommendation in RECOMMENDATIONS["recommendations"]:
    if _recommendation["target"].get("container") == "bifrost":
        _recommendation["target"]["container"] = "vllm"
    if _recommendation["subject"]["name"] == "cpu.request":
        _recommendation["recommended"] = 1.5


class Runs:
    """The runs a session reads sizes from: r1 analysed, r2 not yet, r3 unreadable, r4 gone."""

    def get_run(self, run_id: str) -> object | None:
        return None if run_id == "r4" else run_id

    def read_document(self, run: str, path: str, schema_name: str, model: type) -> object | None:
        assert (path, schema_name) == ("recommendations.json", "recommendations")
        if run == "r3":
            raise ValueError("breaks its schema")
        if run == "r2":
            return None
        return model.model_validate(RECOMMENDATIONS)


def test_sized_runs_reads_each_analysed_run() -> None:
    documents = sized_runs(Runs(), ["r1", "r2", "r3", "r4"])  # type: ignore[arg-type]
    assert [run_id for run_id, _ in documents] == ["r1"]
    assert resources_of(KUBE, documents)["cpu"]["request"] == "1500m"


def test_a_host_servers_gpus_come_from_its_host_record() -> None:
    card = ("NVIDIA GeForce RTX 3070", 8 * 1024**3)
    recommendation = recommend(
        SPEC,
        REQUEST,
        BEST,
        confirmed=False,
        knob_args=["--max-num-seqs=128"],
        history=[],
        boot_results=[],
        host_gpus=[card],
    )
    resources = recommendation["resources"]
    assert (resources["gpus"], resources["gpu_model"], resources["gpu_memory_bytes"]) == (
        1,
        "NVIDIA GeForce RTX 3070",
        8 * 1024**3,
    )
    assert "| GPUs | 1 × NVIDIA GeForce RTX 3070 | 1 |" in summary_markdown(
        recommendation, "01S", "tune"
    )


def test_a_host_server_gets_the_gpus_its_command_line_uses() -> None:
    from servtuner_api.recommendation import resources_of

    two = [("NVIDIA RTX 4090", 24 * 1024**3), ("NVIDIA RTX 4090", 24 * 1024**3)]
    # Two cards, no tensor parallelism: one GPU.
    assert resources_of(SPEC, [], two, ["--max-num-seqs=128"])["gpus"] == 1
    # Each spelling of tensor parallelism.
    assert resources_of(SPEC, [], two, ["--tensor-parallel-size", "2"])["gpus"] == 2
    assert resources_of(SPEC, [], two, ["-tp=2"])["gpus"] == 2
    assert resources_of(SPEC, [], two, ["--tp", "2"])["gpu_warning"] is None
    # More than the host has: the size the command asks for, and a warning, never rounded down.
    over = resources_of(SPEC, [], two, ["--tp-size", "4"])
    assert (
        over["gpus"] == 4
        and "uses 4 GPUs" in over["gpu_warning"]
        and "lists 2" in over["gpu_warning"]
    )
    over_text = summary_markdown(
        recommend(
            SPEC,
            REQUEST,
            BEST,
            confirmed=False,
            knob_args=["-tp=2"],
            history=[],
            boot_results=[],
            host_gpus=two[:1],
        ),
        "01S",
        "tune",
    )
    assert (
        "**The command uses 2 GPUs (tensor parallelism) but the host's record lists 1" in over_text
    )
    # Mixed cards: no single model to name; the smallest card's memory.
    mixed = resources_of(SPEC, [], [("NVIDIA GeForce RTX 3070", 8 * 1024**3), two[0]], [])
    assert (mixed["gpu_model"], mixed["gpu_memory_bytes"]) == (None, 8 * 1024**3)
    # No host record: no GPUs said.
    assert resources_of(SPEC, [], [], [])["gpus"] is None
