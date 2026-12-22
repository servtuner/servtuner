"""Saved targets: CRUD, write-only keys and Check connection.

The keys here are fakes, but the tests treat them as real: after a key is set,
no response, OpenAPI document, validation error or log line may contain it.
A stand-in bench answers check-target and records which key it was handed.
"""

import json
import logging
import stat
from collections.abc import Iterator
from pathlib import Path
from typing import Any

import pytest
from fastapi.testclient import TestClient
from sqlalchemy import Engine

from servtuner_api.app import create_app
from servtuner_api.secret_store import FileSecretStore, SecretStore
from servtuner_api.targets.checker import TargetChecker
from servtuner_api.targets.service import TargetService
from tests.conftest import build_service
from tests.support.fake_runner import FakeRunner

KEY = "sk-live-0123456789abcdefghijKLMN"  # 32 characters: the preview shows 4 + 4
ONE_TIME_KEY = "sk-one-time-9876543210zyxwvutsr"
PASSWORD = "admin-password-0123456789"

CHECK_RESULT = {
    "status": "ok",
    "checked_at": "2026-11-22T21:00:00Z",
    "target_type": "vllm",
    "endpoint": "http://vllm.example:8080/v1",
    "checks": [{"name": "auth", "status": "ok", "message": "200", "duration_seconds": 0.01}],
}

# Records the request and the key it found, then prints a check result.
FAKE_BENCH = f"""#!/bin/sh
while [ $# -gt 0 ]; do
  case "$1" in
    --input) cp "$2" "$RECORD_DIR/request.json" ;;
    --secrets-dir) dir="$2"; echo "$2" > "$RECORD_DIR/secrets-dir.txt" ;;
  esac
  shift
done
cat "$dir"/*/token > "$RECORD_DIR/key-seen.txt" 2>/dev/null
echo '{json.dumps(CHECK_RESULT)}'
"""


@pytest.fixture
def record_dir(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    directory = tmp_path / "record"
    directory.mkdir()
    monkeypatch.setenv("RECORD_DIR", str(directory))
    return directory


def make_client(
    engine: Engine, data_dir: Path, tmp_path: Path, store: SecretStore | None
) -> Iterator[TestClient]:
    bench = tmp_path / "bench"
    bench.write_text(FAKE_BENCH)
    bench.chmod(bench.stat().st_mode | stat.S_IXUSR)

    def service_with_targets():  # type: ignore[no-untyped-def]
        service = build_service(engine, FakeRunner(), data_dir)
        checker = TargetChecker(bench, tmp_path / "run-secrets", store, None, "the api pod test")
        service.targets = TargetService(
            service._repository,  # noqa: SLF001 - the test assembles the service by hand
            store,
            checker,
            {"url": "http://prometheus.example:9090", "tls": {"enabled": False}},
        )
        return service

    with TestClient(create_app(service_with_targets)) as client:
        yield client


@pytest.fixture
def store(tmp_path: Path) -> FileSecretStore:
    return FileSecretStore(tmp_path / "store")


@pytest.fixture
def targets(
    engine: Engine, data_dir: Path, tmp_path: Path, store: FileSecretStore, record_dir: Path
) -> Iterator[TestClient]:
    yield from make_client(engine, data_dir, tmp_path, store)


VLLM: dict[str, Any] = {
    "name": "vllm-lan",
    "description": "RTX 3070",
    "target": {
        "type": "vllm",
        "endpoint": "http://vllm.example:8080/v1",
        "model": "tiny",
        "metrics": {"namespace": "servtuner-external", "pod": "vllm-lan", "node": "vllm-lan-gpu"},
        "tls": {"enabled": False},
    },
}


def create(client: TestClient, body: dict[str, Any] = VLLM) -> dict[str, Any]:
    response = client.post("/targets", json=body)
    assert response.status_code == 201, response.text
    created: dict[str, Any] = response.json()
    return created


def everything_readable(client: TestClient, target_id: object) -> str:
    """Every response a reader can get, as one string."""
    return "".join(
        [
            client.get("/targets").text,
            client.get(f"/targets/{target_id}").text,
            json.dumps(client.get("/openapi.json").json()),
        ]
    )


def test_a_target_is_saved_without_keys_and_says_so(targets: TestClient) -> None:
    created = create(targets)
    assert created["name"] == "vllm-lan"
    assert created["slots"] == ["api_key"]
    assert created["credentials"] == {"api_key": {"is_set": False}}
    assert "auth" not in created["target"]
    assert targets.get("/targets").json()[0]["id"] == created["id"]


def test_a_key_in_the_target_body_is_refused(targets: TestClient) -> None:
    body = {**VLLM, "target": {**VLLM["target"], "auth": {"secretRef": {"name": "x", "key": "k"}}}}
    response = targets.post("/targets", json=body)
    assert response.status_code == 422
    assert "credentials" in response.text


def test_names_are_unique(targets: TestClient) -> None:
    create(targets)
    assert targets.post("/targets", json=VLLM).status_code == 409


def test_a_set_key_is_stored_and_never_returned(
    targets: TestClient, store: FileSecretStore, caplog: pytest.LogCaptureFixture
) -> None:
    target_id = create(targets)["id"]
    with caplog.at_level(logging.DEBUG):
        response = targets.put(f"/targets/{target_id}/credentials/api_key", json={"value": KEY})
    assert response.status_code == 204
    assert response.content == b""

    secret_name = f"servtuner-target-{str(target_id).lower()}-api-key"
    assert store.read(secret_name) == {"token": KEY}
    shown = targets.get(f"/targets/{target_id}").json()
    assert shown["credentials"]["api_key"] == {
        "is_set": True,
        "source": "managed",
        "form": "token",
        "preview": "sk-l" + "*" * 24 + "KLMN",
        "set_at": shown["credentials"]["api_key"]["set_at"],
    }
    assert shown["target"]["auth"] == {"secretRef": {"name": secret_name, "key": "token"}}
    assert KEY not in everything_readable(targets, target_id)
    assert KEY not in caplog.text


def test_a_rejected_key_body_does_not_echo_the_key(targets: TestClient) -> None:
    target_id = create(targets)["id"]
    for body in ({"value": KEY, "surprise": 1}, {"value": KEY, "external": {"name": "x"}}):
        response = targets.put(f"/targets/{target_id}/credentials/api_key", json=body)
        assert response.status_code == 422, response.text
        assert KEY not in response.text


@pytest.mark.parametrize(
    ("key", "preview"),
    [
        ("0123456789abcdefghijklmnopq", "0123" + "*" * 24 + "nopq"),
        ("0123456789abcdef", "*" * 28 + "cdef"),
        ("short-key", "*" * 32),
    ],
)
def test_short_keys_show_less(targets: TestClient, key: str, preview: str) -> None:
    target_id = create(targets)["id"]
    targets.put(f"/targets/{target_id}/credentials/api_key", json={"value": key})
    shown = targets.get(f"/targets/{target_id}").json()["credentials"]["api_key"]["preview"]
    assert shown == preview
    assert len(shown) == 32, "the fixed width hides the key's length"


def test_clearing_a_key_deletes_its_secret(targets: TestClient, store: FileSecretStore) -> None:
    target_id = create(targets)["id"]
    targets.put(f"/targets/{target_id}/credentials/api_key", json={"value": KEY})
    assert targets.delete(f"/targets/{target_id}/credentials/api_key").status_code == 204
    assert store.read(f"servtuner-target-{str(target_id).lower()}-api-key") is None
    shown = targets.get(f"/targets/{target_id}").json()
    assert shown["credentials"]["api_key"] == {"is_set": False}
    assert "auth" not in shown["target"]


def test_an_external_secret_is_named_not_managed(
    targets: TestClient, store: FileSecretStore
) -> None:
    store.put("my-gitops-key", {"api-key": KEY}, "user")
    target_id = create(targets)["id"]
    response = targets.put(
        f"/targets/{target_id}/credentials/api_key",
        json={"external": {"name": "my-gitops-key", "key": "api-key"}},
    )
    assert response.status_code == 204, response.text
    shown = targets.get(f"/targets/{target_id}").json()
    assert shown["credentials"]["api_key"]["source"] == "external"
    assert shown["credentials"]["api_key"]["secret_name"] == "my-gitops-key"
    assert shown["target"]["auth"] == {"secretRef": {"name": "my-gitops-key", "key": "api-key"}}
    targets.delete(f"/targets/{target_id}")
    assert store.read("my-gitops-key") == {"api-key": KEY}, "the user's Secret is never deleted"


BIFROST: dict[str, Any] = {
    "name": "bifrost",
    "target": {
        "type": "bifrost",
        "endpoint": "http://bifrost.example:8080/v1",
        "model": "mock",
        "tls": {"enabled": False},
    },
}


def test_slots_follow_the_type(targets: TestClient, store: FileSecretStore) -> None:
    vllm_id = create(targets)["id"]
    response = targets.put(f"/targets/{vllm_id}/credentials/admin", json={"value": KEY})
    assert response.status_code == 422
    assert "api_key" in response.text

    bifrost_id = create(targets, BIFROST)["id"]
    response = targets.put(
        f"/targets/{bifrost_id}/credentials/admin",
        json={"username": "admin", "password": PASSWORD},
    )
    assert response.status_code == 204, response.text
    admin = targets.get(f"/targets/{bifrost_id}").json()["credentials"]["admin"]
    assert (admin["form"], admin["username"]) == ("basic", "admin")
    assert PASSWORD not in everything_readable(targets, bifrost_id)

    # Becoming a vLLM target drops the admin slot and its Secret.
    renamed = {**BIFROST, "target": {**BIFROST["target"], "type": "vllm"}}
    assert targets.put(f"/targets/{bifrost_id}", json=renamed).status_code == 200
    assert store.read(f"servtuner-target-{str(bifrost_id).lower()}-admin") is None
    assert "admin" not in targets.get(f"/targets/{bifrost_id}").json()["credentials"]


def test_a_refused_edit_keeps_the_stored_key(targets: TestClient, store: FileSecretStore) -> None:
    bifrost = create(targets, BIFROST)
    route = f"/targets/{bifrost['id']}"
    assert targets.put(f"{route}/credentials/admin", json={"value": KEY}).status_code == 204
    before = targets.get(route).json()
    # Becoming vLLM drops the admin slot, but the price book has no such node type.
    edited = {
        **BIFROST,
        "target": {**BIFROST["target"], "type": "vllm"},
        "pricing": {"hourly": {"kind": "node_type", "node_type": "gone", "gpu_count": 1}},
    }
    assert targets.put(route, json=edited).status_code == 422
    assert targets.get(route).json() == before
    secret = f"servtuner-target-{str(bifrost['id']).lower()}-admin"
    assert store.read(secret) == {"token": KEY}


def test_an_edit_stands_when_a_dropped_key_cannot_be_deleted(
    targets: TestClient,
    store: FileSecretStore,
    monkeypatch: pytest.MonkeyPatch,
    caplog: pytest.LogCaptureFixture,
) -> None:
    route = f"/targets/{create(targets, BIFROST)['id']}"
    assert targets.put(f"{route}/credentials/admin", json={"value": KEY}).status_code == 204

    def refuse(name: str) -> None:
        raise OSError("the store is down")

    monkeypatch.setattr(store, "delete", refuse)
    edited = {**BIFROST, "target": {**BIFROST["target"], "type": "vllm"}}
    response = targets.put(route, json=edited)
    assert response.status_code == 200, response.text
    assert set(response.json()["credentials"]) == {"api_key"}
    secret = f"servtuner-target-{route.rsplit('/', 1)[1].lower()}-admin"
    assert f"Secret {secret} is no longer used" in caplog.text and KEY not in caplog.text


@pytest.mark.parametrize("name", ["Foo Bar", "a/b", "..", "trailing.", "x" * 254])
def test_an_external_secrets_name_is_one_kubernetes_accepts(targets: TestClient, name: str) -> None:
    route = f"/targets/{create(targets)['id']}/credentials/api_key"
    refused = targets.put(route, json={"external": {"name": name, "key": "token"}})
    assert refused.status_code == 422
    assert refused.json()["detail"]["violations"][0].startswith("external.name: ")
    dotted = {"name": "my.secret", "key": "token"}
    assert targets.put(route, json={"external": dotted}).status_code == 204


def test_without_a_secret_store_only_external_keys_are_accepted(
    engine: Engine, data_dir: Path, tmp_path: Path, record_dir: Path
) -> None:
    for client in make_client(engine, data_dir, tmp_path, None):
        target_id = create(client)["id"]
        managed = client.put(f"/targets/{target_id}/credentials/api_key", json={"value": KEY})
        assert managed.status_code == 503
        assert "external" in managed.json()["detail"]
        external = client.put(
            f"/targets/{target_id}/credentials/api_key",
            json={"external": {"name": "mine", "key": "token"}},
        )
        assert external.status_code == 204


def test_check_uses_the_stored_key_and_keeps_the_result(
    targets: TestClient, record_dir: Path
) -> None:
    target_id = create(targets)["id"]
    targets.put(f"/targets/{target_id}/credentials/api_key", json={"value": KEY})

    response = targets.post(f"/targets/{target_id}/check", json={})
    assert response.status_code == 200, response.text
    assert response.json()["result"]["status"] == "ok"
    assert response.json()["checked_from"] == "the api pod test"
    assert (record_dir / "key-seen.txt").read_text() == KEY
    request = json.loads((record_dir / "request.json").read_text())
    assert request["prometheus"]["url"] == "http://prometheus.example:9090"
    assert KEY not in json.dumps(request), "the request names the Secret, never the key"
    secrets_dir = Path((record_dir / "secrets-dir.txt").read_text().strip())
    assert not secrets_dir.exists(), "the check's secrets are removed afterwards"
    assert targets.get(f"/targets/{target_id}").json()["last_check"]["result"]["status"] == "ok"
    assert KEY not in response.text


def test_a_one_time_key_is_used_once_and_never_kept(
    targets: TestClient, record_dir: Path, store: FileSecretStore
) -> None:
    target_id = create(targets)["id"]
    targets.put(f"/targets/{target_id}/credentials/api_key", json={"value": KEY})
    response = targets.post(f"/targets/{target_id}/check", json={"api_key": ONE_TIME_KEY})
    assert response.status_code == 200, response.text
    assert (record_dir / "key-seen.txt").read_text() == ONE_TIME_KEY
    assert store.read(f"servtuner-target-{str(target_id).lower()}-api-key") == {"token": KEY}
    shown = targets.get(f"/targets/{target_id}").json()
    assert "last_check" not in shown, "a one-time key's result is not kept"
    assert ONE_TIME_KEY not in everything_readable(targets, target_id)
    assert ONE_TIME_KEY not in response.text


def test_an_unsaved_target_is_checked_with_the_secrets_it_names(
    targets: TestClient, record_dir: Path, store: FileSecretStore
) -> None:
    store.put("handmade", {"token": KEY}, "user")
    target = {**VLLM["target"], "auth": {"secretRef": {"name": "handmade", "key": "token"}}}
    response = targets.post("/targets/check", json={"target": target, "generate": True})
    assert response.status_code == 200, response.text
    assert (record_dir / "key-seen.txt").read_text() == KEY
    assert json.loads((record_dir / "request.json").read_text())["generate"] is True


def test_deleting_a_target_deletes_its_managed_secrets(
    targets: TestClient, store: FileSecretStore
) -> None:
    target_id = create(targets)["id"]
    targets.put(f"/targets/{target_id}/credentials/api_key", json={"value": KEY})
    assert targets.delete(f"/targets/{target_id}").status_code == 204
    assert targets.get(f"/targets/{target_id}").status_code == 404
    assert store.read(f"servtuner-target-{str(target_id).lower()}-api-key") is None


LMCACHE_KEY = "lmc-live-0123456789abcdefghijKLMN"
OFFLOAD = {"type": "lmcache", "endpoint": "http://vllm.example:8090", "tls": {"enabled": False}}
VLLM_LMCACHE: dict[str, Any] = {**VLLM, "target": {**VLLM["target"], "kv_offload": OFFLOAD}}


def test_lmcaches_key_has_a_slot_only_with_kv_offload(
    targets: TestClient, store: FileSecretStore
) -> None:
    plain_id = create(targets)["id"]
    refused = targets.put(f"/targets/{plain_id}/credentials/lmcache_api_key", json={"value": KEY})
    assert refused.status_code == 422
    assert "kv_offload" in refused.text

    created = create(targets, {**VLLM_LMCACHE, "name": "vllm-lmcache"})
    assert created["slots"] == ["api_key", "lmcache_api_key"]
    target_id = created["id"]
    response = targets.put(
        f"/targets/{target_id}/credentials/lmcache_api_key", json={"value": LMCACHE_KEY}
    )
    assert response.status_code == 204, response.text
    secret = f"servtuner-target-{str(target_id).lower()}-lmcache-api-key"
    shown = targets.get(f"/targets/{target_id}").json()
    assert shown["credentials"]["lmcache_api_key"]["form"] == "token"
    reference = {"secretRef": {"name": secret, "key": "token"}}
    assert shown["target"]["kv_offload"]["auth"] == reference
    assert shown["run_target"]["kv_offload"]["auth"] == reference
    assert LMCACHE_KEY not in everything_readable(targets, target_id)

    # Saving the target again keeps the key; dropping kv_offload forgets it and its Secret.
    assert (
        targets.put(
            f"/targets/{target_id}", json={**VLLM_LMCACHE, "name": "vllm-lmcache"}
        ).status_code
        == 200
    )
    assert targets.get(f"/targets/{target_id}").json()["credentials"]["lmcache_api_key"]["is_set"]
    assert (
        targets.put(f"/targets/{target_id}", json={**VLLM, "name": "vllm-lmcache"}).status_code
        == 200
    )
    assert store.read(secret) is None
    after = targets.get(f"/targets/{target_id}").json()
    assert "lmcache_api_key" not in after["credentials"]
    assert "kv_offload" not in after["target"]


def test_lmcaches_key_in_the_body_is_refused(targets: TestClient) -> None:
    offload = {**OFFLOAD, "auth": {"secretRef": {"name": "x", "key": "k"}}}
    body = {**VLLM, "target": {**VLLM["target"], "kv_offload": offload}}
    response = targets.post("/targets", json=body)
    assert response.status_code == 422
    assert "kv_offload.auth" in response.text


def test_lmcaches_key_can_name_an_external_secret(targets: TestClient) -> None:
    target_id = create(targets, VLLM_LMCACHE)["id"]
    admin_shape = targets.put(
        f"/targets/{target_id}/credentials/lmcache_api_key",
        json={"external": {"name": "lmcache-key", "token_key": "token"}},
    )
    assert admin_shape.status_code == 422
    assert "names its Secret's key with key" in admin_shape.text
    basic = targets.put(
        f"/targets/{target_id}/credentials/lmcache_api_key",
        json={"username": "admin", "password": PASSWORD},
    )
    assert basic.status_code == 422
    response = targets.put(
        f"/targets/{target_id}/credentials/lmcache_api_key",
        json={"external": {"name": "lmcache-key", "key": "api-key"}},
    )
    assert response.status_code == 204, response.text
    shown = targets.get(f"/targets/{target_id}").json()
    auth = shown["target"]["kv_offload"]["auth"]
    assert auth == {"secretRef": {"name": "lmcache-key", "key": "api-key"}}


def test_a_check_names_lmcaches_key(
    targets: TestClient, record_dir: Path, store: FileSecretStore
) -> None:
    target_id = create(targets, VLLM_LMCACHE)["id"]
    targets.put(f"/targets/{target_id}/credentials/lmcache_api_key", json={"value": LMCACHE_KEY})
    assert targets.post(f"/targets/{target_id}/check", json={}).status_code == 200
    request = json.loads((record_dir / "request.json").read_text())
    secret = f"servtuner-target-{str(target_id).lower()}-lmcache-api-key"
    assert request["target"]["kv_offload"]["auth"]["secretRef"]["name"] == secret
    assert LMCACHE_KEY in (record_dir / "key-seen.txt").read_text(), "its Secret was materialized"
    assert LMCACHE_KEY not in json.dumps(request)
