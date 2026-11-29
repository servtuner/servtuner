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
    OFFLINE_HUB,
    EstimateRequest,
    estimate_fit,
    model_size_request,
)
from servtuner_api.targets.checker import TargetChecker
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
    assert view.readable and view.gpus == 2
    assert view.gpu_memory_needed_bytes == 16 * GIB + ONE_REQUEST
    assert (view.fits, view.gpu_memory_bytes) == (None, None)
    assert view.minimum_cache == "16Gi"
    assert any("measured by the first boot" in line for line in view.basis)


def test_a_host_says_whether_it_fits() -> None:
    host = {"placement": "host", "host_id": "01HOST"}
    roomy = estimate_fit(body(**host), Sizer(SIZE), Hosts(48), offline=False)
    assert roomy.fits is True and roomy.gpu_memory_source == "rtx-box"
    assert roomy.spare_bytes == 48 * GIB - 16 * GIB - ONE_REQUEST
    assert roomy.minimum_cache is None  # a host has no model cache to size
    small = estimate_fit(body(**host), Sizer(SIZE), Hosts(8), offline=False)
    assert (small.fits, small.spare_bytes) == (False, None)
    # Tensor parallel: two cards hold equal shares, so the smaller one bounds the total.
    pair = estimate_fit(body(**host), Sizer(SIZE), Hosts(24, 12), offline=False)
    assert pair.gpus == 2 and pair.gpu_memory_bytes == 24 * GIB and pair.fits is True


def test_without_a_kv_shape_it_counts_the_weights_and_says_so() -> None:
    size = {**SIZE, "kv_cache": None, "kv_cache_reason": "config.json has no num_hidden_layers"}
    del size["kv_cache"]
    view = estimate_fit(body(), Sizer(size), Hosts(), offline=False)
    assert view.gpu_memory_needed_bytes == 16 * GIB
    assert any("num_hidden_layers" in line for line in view.basis)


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


def test_the_route_refuses_a_bad_body_and_needs_bench(client: TestClient) -> None:
    assert client.post("/managed-targets/estimate", json={"gpus": 1}).status_code == 422
    response = client.post("/managed-targets/estimate", json={"model": "org/tiny"})
    assert response.status_code == 503
    assert "SERVTUNER_BENCH_BINARY" in response.json()["detail"]
