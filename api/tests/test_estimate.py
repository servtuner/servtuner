"""The fit estimate: a lower bound on a model's GPU memory, read before the first deploy."""

import json
import struct
import threading
from collections.abc import Iterator
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any, override

import pytest
from fastapi.testclient import TestClient
from sqlalchemy import Engine

from servtuner_api.app import create_app
from servtuner_api.managed_targets.estimate import (
    NO_GPU,
    OFFLINE_HUB,
    VLLM_OVERHEAD_FLOOR_BYTES,
    EstimateRequest,
    estimate_fit,
    model_size_request,
)
from servtuner_api.specs import SpecValidator
from servtuner_api.targets.checker import TargetChecker
from servtuner_api.targets.common import CheckUnavailableError
from servtuner_api.targets.service import TargetService
from tests.conftest import build_service
from tests.support.fake_runner import FakeRunner

GIB = 1024**3
# What servtuner model-size answers for an 8B bf16 model: 16 GiB of weights, 144 KiB a token.
SIZE = {
    "model": "Qwen/Qwen3-8B",
    "source": {"kind": "hub", "location": "https://huggingface.co"},
    "readable": True,
    "weights_bytes": 16 * GIB,
    "parameters": 8 * GIB,
    "dtype": "bfloat16",
    "max_context": 40960,
    "kv_cache": {
        "attention": "standard",
        "layers": 36,
        "kv_heads": 8,
        "head_dim": 128,
        "bytes_per_token": 147456,
        "is_upper_bound": False,
    },
}
ONE_REQUEST = 147456 * 40960  # 5.6 GiB


class Sizer:
    """servtuner model-size: records the request and answers ``answer``."""

    def __init__(self, answer: dict[str, Any]) -> None:
        self.answer = answer
        self.calls: list[tuple[dict[str, Any], list[str]]] = []

    def model_size(self, request: dict[str, Any], secret_names: list[str]) -> dict[str, Any]:
        self.calls.append((request, secret_names))
        return self.answer


class Hardware:
    def __init__(self, *memory_gib: int) -> None:
        self.gpus = [type("Gpu", (), {"memory_bytes": gib * GIB})() for gib in memory_gib]


class Hosts:
    def __init__(self, *memory_gib: int) -> None:
        self.host = type("Host", (), {"name": "rtx-box", "hardware": Hardware(*memory_gib)})()

    def get(self, host_id: str) -> Any:
        assert host_id == "01HOST"
        return self.host


def body(**fields: Any) -> EstimateRequest:
    return EstimateRequest.model_validate({"model": "Qwen/Qwen3-8B", **fields})


def test_the_request_follows_the_weights_source() -> None:
    hub, secrets = model_size_request(body(hf_token={"name": "hf", "key": "token"}))
    assert hub == {
        "model": "Qwen/Qwen3-8B",
        "source": {"kind": "hub"},
        "hf_token": {"secret": "hf", "key": "token"},
    }
    assert secrets == ["hf"]
    mirror, _ = model_size_request(
        body(model_source={"kind": "mirror", "endpoint": "http://mirror.internal:8080"})
    )
    assert mirror["source"] == {
        "kind": "mirror",
        "endpoint": "http://mirror.internal:8080",
        "tls": False,
    }
    store, secrets = model_size_request(
        body(
            model_source={
                "kind": "object_store",
                "uri": "s3://models/qwen3-8b",
                "endpoint": "https://rustfs.internal",
                "credentials": {"name": "store-keys"},
            },
            hf_token={"name": "hf", "key": "token"},
        )
    )
    assert store["source"]["tls"] is True
    assert store["source"]["credentials"]["secret"] == "store-keys"
    assert "hf_token" not in store  # a store is not Hugging Face
    assert secrets == ["store-keys"]
    claim, _ = model_size_request(body(model_source={"kind": "pvc", "claim": "weights"}))
    assert claim["source"] == {"kind": "pvc", "claim": "weights"}


def test_on_kubernetes_it_states_the_need_only() -> None:
    view = estimate_fit(body(gpus=2), Sizer(SIZE), Hosts(), offline=False)
    assert view.readable and view.gpus_used == 1  # no tensor parallelism: one GPU
    assert view.gpu_memory_needed_bytes == 16 * GIB + ONE_REQUEST
    assert (view.verdict, view.gpu_memory_bytes) == (None, None)
    assert view.minimum_cache == "17Gi"  # the weights and a GiB for the rest of the repository
    # The cache holds the files: a tied head stored twice counts there, not in GPU memory.
    on_disk = estimate_fit(
        body(), Sizer({**SIZE, "file_bytes": 17 * GIB + 1}), Hosts(), offline=False
    )
    assert on_disk.minimum_cache == "19Gi"
    # An older bench answers no file_bytes: the cache falls back to the weights.
    older = {key: value for key, value in SIZE.items() if key != "file_bytes"}
    assert estimate_fit(body(), Sizer(older), Hosts(), offline=False).minimum_cache == "17Gi"
    assert any("measured by the first boot" in line for line in view.basis)
    assert any("no tensor parallelism set" in line for line in view.basis)


def test_a_host_says_whether_it_fits() -> None:
    host = {"placement": "host", "host_id": "01HOST"}
    roomy = estimate_fit(body(**host), Sizer(SIZE), Hosts(48), offline=False)
    assert roomy.verdict == "fits" and roomy.gpu_memory_source == "rtx-box"
    assert roomy.spare_bytes == 48 * GIB - 16 * GIB - ONE_REQUEST
    assert roomy.minimum_cache is None  # a host has no model cache to size
    small = estimate_fit(body(**host), Sizer(SIZE), Hosts(8), offline=False)
    assert (small.verdict, small.spare_bytes) == ("does_not_fit", None)
    assert any("weights alone" in line for line in small.basis)


def test_a_host_counts_one_gpu_unless_tensor_parallel_is_set() -> None:
    host = {"placement": "host", "host_id": "01HOST"}
    # 16 GiB of weights and 5.6 GiB for one request on two 12 GiB cards: one card is too small.
    one = estimate_fit(body(**host), Sizer(SIZE), Hosts(12, 12), offline=False)
    assert (one.gpus_used, one.gpu_memory_bytes, one.verdict) == (1, 12 * GIB, "does_not_fit")
    both = estimate_fit(
        body(**host, tensor_parallel_size=2), Sizer(SIZE), Hosts(12, 12), offline=False
    )
    assert (both.gpus_used, both.gpu_memory_bytes, both.verdict) == (2, 24 * GIB, "fits")
    # Which cards the server takes is not known: the smallest bounds each share.
    uneven = estimate_fit(
        body(**host, tensor_parallel_size=2), Sizer(SIZE), Hosts(24, 12), offline=False
    )
    assert uneven.gpu_memory_bytes == 24 * GIB
    too_many = estimate_fit(
        body(**host, tensor_parallel_size=4), Sizer(SIZE), Hosts(24, 24), offline=False
    )
    assert too_many.verdict == "does_not_fit"
    assert any("rtx-box has 2" in line for line in too_many.basis)
    kube = estimate_fit(body(gpus=1, tensor_parallel_size=2), Sizer(SIZE), Hosts(), offline=False)
    assert kube.verdict == "does_not_fit"
    assert any("the server asks for 1" in line for line in kube.basis)


def test_a_full_context_that_does_not_fit_and_a_shorter_one() -> None:
    host = {"placement": "host", "host_id": "01HOST"}
    # 16 GiB of weights fit 20 GiB, but not with 5.6 GiB for one 40,960-token request.
    full = estimate_fit(body(**host), Sizer(SIZE), Hosts(20), offline=False)
    assert full.verdict == "does_not_fit"
    assert any("a shorter --max-model-len may" in line for line in full.basis)
    shorter = estimate_fit(body(**host, max_model_len=8192), Sizer(SIZE), Hosts(20), offline=False)
    assert (shorter.verdict, shorter.context_tokens) == ("fits", 8192)
    assert shorter.gpu_memory_needed_bytes == 16 * GIB + 147456 * 8192
    # Sliding-window layers keep less, so the figure is an upper bound: it may still fit.
    windowed = {**SIZE, "kv_cache": {**SIZE["kv_cache"], "is_upper_bound": True}}
    maybe = estimate_fit(body(**host), Sizer(windowed), Hosts(20), offline=False)
    assert maybe.verdict == "may_not_fit"


def test_without_a_kv_shape_it_counts_the_weights_and_says_so() -> None:
    size = {k: v for k, v in SIZE.items() if k != "kv_cache"}
    size["kv_cache_reason"] = "config.json has no num_hidden_layers"
    view = estimate_fit(
        body(placement="host", host_id="01HOST"), Sizer(size), Hosts(48), offline=False
    )
    assert view.gpu_memory_needed_bytes == 16 * GIB
    assert view.verdict is None  # the weights fit, but without the KV cache that is no answer
    assert any("num_hidden_layers" in line for line in view.basis)


def test_no_gpu_no_estimate() -> None:
    sizer = Sizer(SIZE)
    view = estimate_fit(body(gpus=0), sizer, Hosts(), offline=False)
    assert (view.readable, view.reason, sizer.calls) == (False, NO_GPU, [])


def test_an_unreadable_source_and_an_offline_hub_give_a_reason() -> None:
    unreadable = {**SIZE, "readable": False, "reason": "The weights are on the claim weights."}
    view = estimate_fit(body(), Sizer(unreadable), Hosts(), offline=False)
    assert (view.readable, view.reason) == (False, "The weights are on the claim weights.")
    sizer = Sizer(SIZE)
    offline = estimate_fit(body(), sizer, Hosts(), offline=True)
    assert (offline.readable, offline.reason, sizer.calls) == (False, OFFLINE_HUB, [])
    # Offline with a mirror is how an air-gapped install gets an estimate.
    mirror = body(model_source={"kind": "mirror", "endpoint": "http://mirror.internal"})
    assert estimate_fit(mirror, sizer, Hosts(), offline=True).readable


def test_an_answer_out_of_contract_is_not_a_crash() -> None:
    no_reason = {k: v for k, v in SIZE.items() if k not in ("weights_bytes", "reason")}
    view = estimate_fit(body(), Sizer(no_reason), Hosts(), offline=False)
    assert view.readable is False and view.reason
    with pytest.raises(CheckUnavailableError, match="out of contract"):
        estimate_fit(body(), Sizer({"readable": True}), Hosts(), offline=False)


# --- the route, with the real bench and a local mirror


def safetensors(tensors: dict[str, tuple[str, list[int], int]]) -> bytes:
    header: dict[str, Any] = {}
    offset = 0
    for name, (dtype, shape, size) in tensors.items():
        header[name] = {"dtype": dtype, "shape": shape, "data_offsets": [offset, offset + size]}
        offset += size
    encoded = json.dumps(header).encode()
    return struct.pack("<Q", len(encoded)) + encoded + bytes(offset)


CONFIG = {
    "architectures": ["Qwen3ForCausalLM"],
    "torch_dtype": "bfloat16",
    "max_position_embeddings": 1024,
    "num_hidden_layers": 2,
    "num_attention_heads": 4,
    "num_key_value_heads": 2,
    "head_dim": 64,
}
FILES = {
    "config.json": json.dumps(CONFIG).encode(),
    "model.safetensors": safetensors({"w": ("BF16", [1024, 512], 1024 * 512 * 2)}),
}


@pytest.fixture
def mirror() -> Iterator[str]:
    """A Hugging Face mirror on loopback serving one tiny model."""

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self) -> None:  # noqa: N802 - the http.server interface
            name = self.path.rsplit("/", 1)[-1]
            body = FILES.get(name)
            self.send_response(200 if body is not None else 404)
            self.end_headers()
            if body is not None:
                self.wfile.write(body)

        @override
        def log_message(self, format: str, *args: Any) -> None:  # noqa: A002 - its interface
            pass

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    yield f"http://127.0.0.1:{server.server_address[1]}"
    server.shutdown()


@pytest.fixture
def client_with_bench(
    engine: Engine, data_dir: Path, bench_binary: Path, tmp_path: Path
) -> Iterator[TestClient]:
    def service():  # type: ignore[no-untyped-def]
        built = build_service(engine, FakeRunner(), data_dir)
        checker = TargetChecker(bench_binary, tmp_path / "secrets", None, None, "the test")
        built.targets = TargetService(built._repository, None, checker)  # noqa: SLF001
        built._validator = SpecValidator(bench_binary)  # noqa: SLF001 - the real GPU catalog
        # One node that names its card only by product: the GPU catalog must say its memory.
        built.managed_targets.node_lister = OneNode()
        return built

    with TestClient(create_app(service)) as client:
        yield client


def test_the_route_reads_the_model_through_bench(
    client_with_bench: TestClient, mirror: str
) -> None:
    response = client_with_bench.post(
        "/managed-targets/estimate",
        json={
            "model": "org/tiny",
            "gpus": 1,
            "model_source": {"kind": "mirror", "endpoint": mirror},
        },
    )
    assert response.status_code == 200, response.text
    view = response.json()
    # 1 MiB of weights; 2 x 2 layers x 2 KV heads x 64 x 2 bytes = 1 KiB a token, 1024 tokens.
    assert view["weights_bytes"] == 1024 * 512 * 2
    assert view["kv_bytes_per_token"] == 1024
    assert view["gpu_memory_needed_bytes"] == 1024 * 512 * 2 + 1024 * 1024
    claim = client_with_bench.post(
        "/managed-targets/estimate",
        json={"model": "org/tiny", "model_source": {"kind": "pvc", "claim": "weights"}},
    )
    assert claim.json()["readable"] is False and "claim weights" in claim.json()["reason"]


def test_the_route_reads_node_gpus_through_the_gpu_catalog(
    client_with_bench: TestClient, mirror: str
) -> None:
    response = client_with_bench.post(
        "/managed-targets/estimate",
        json={
            "model": "org/tiny",
            "gpus": 1,
            "placement": "kubernetes",
            "model_source": {"kind": "mirror", "endpoint": mirror},
        },
    )
    view = response.json()
    assert view["gpu_memory_bytes"] == 24 * 1024**3, view
    assert "NVIDIA-L4" in view["gpu_memory_source"]


class OneNode:
    """A node lister with one L4 node that states no memory label, only its product name."""

    def list_nodes(self) -> list[dict[str, Any]]:
        return [
            {
                "metadata": {"name": "l4", "labels": {"nvidia.com/gpu.product": "NVIDIA-L4"}},
                "spec": {},
                "status": {"allocatable": {"nvidia.com/gpu": "1"}},
            }
        ]


def test_the_route_refuses_a_bad_body_and_needs_bench(client: TestClient) -> None:
    assert client.post("/managed-targets/estimate", json={"gpus": 1}).status_code == 422
    response = client.post("/managed-targets/estimate", json={"model": "org/tiny"})
    assert response.status_code == 503
    assert "SERVTUNER_BENCH_BINARY" in response.json()["detail"]


def test_a_fit_that_leaves_less_than_vllms_own_overhead_is_tight() -> None:
    host = {"placement": "host", "host_id": "01HOST"}
    # 16 GiB of weights and 5.6 GiB for one request leave 0.4 GiB of 22 GiB: less than vLLM used.
    tight = estimate_fit(body(**host), Sizer(SIZE), Hosts(22), offline=False)
    assert (tight.verdict, tight.is_tight) == ("fits", True)
    assert any(line.startswith("Tight:") for line in tight.basis)
    roomy = estimate_fit(body(**host), Sizer(SIZE), Hosts(24), offline=False)
    assert (roomy.verdict, roomy.is_tight) == ("fits", None)
    # Measured on vLLM only: SGLang is not marked.
    sglang = estimate_fit(body(**host, server="sglang"), Sizer(SIZE), Hosts(22), offline=False)
    assert sglang.is_tight is None


def test_tight_is_per_gpu_and_at_the_floor() -> None:
    host = {"placement": "host", "host_id": "01HOST"}
    # Two 11 GiB cards: 16 GiB of weights and one 8,192-token request (1.125 GiB) leave 4.875 GiB,
    # over the 1.74 GiB two cards' overhead takes: not tight.
    roomy = estimate_fit(
        body(**host, tensor_parallel_size=2, max_model_len=8192),
        Sizer(SIZE),
        Hosts(11, 11),
        offline=False,
    )
    assert (roomy.verdict, roomy.is_tight) == ("fits", None)
    # One 32,768-token request (4.5 GiB) leaves 1.5 GiB on two cards: 0.75 a card, under the floor.
    tight = estimate_fit(
        body(**host, tensor_parallel_size=2, max_model_len=32768),
        Sizer(SIZE),
        Hosts(11, 11),
        offline=False,
    )
    assert (tight.verdict, tight.is_tight) == ("fits", True)
    assert any("a GPU" in line for line in tight.basis)


def test_an_upper_bound_kv_figure_says_at_least() -> None:
    windowed = {**SIZE, "kv_cache": {**SIZE["kv_cache"], "is_upper_bound": True}}
    view = estimate_fit(
        body(placement="host", host_id="01HOST"), Sizer(windowed), Hosts(22), offline=False
    )
    assert view.is_tight is True
    assert any(line.startswith("Tight: at least") for line in view.basis)


def test_spare_equal_to_the_floor_is_not_tight() -> None:
    needed = 16 * GIB + ONE_REQUEST
    card = needed + VLLM_OVERHEAD_FLOOR_BYTES

    class Exact(Hosts):
        def __init__(self) -> None:
            super().__init__(1)
            self.host.hardware.gpus[0].memory_bytes = card

    view = estimate_fit(
        body(placement="host", host_id="01HOST"), Sizer(SIZE), Exact(), offline=False
    )
    assert (view.verdict, view.spare_bytes, view.is_tight) == (
        "fits",
        VLLM_OVERHEAD_FLOOR_BYTES,
        None,
    )
