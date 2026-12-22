"""RunSpec and event bodies built from the shared schema fixtures."""

import json
from pathlib import Path
from typing import Any

EXAMPLES_ROOT = Path(__file__).resolve().parents[3] / "schema" / "examples"


def example_bytes(schema_name: str, kind: str, name: str) -> bytes:
    return (EXAMPLES_ROOT / schema_name / kind / f"{name}.json").read_bytes()


def example_paths(schema_name: str, kind: str) -> list[Path]:
    return sorted((EXAMPLES_ROOT / schema_name / kind).glob("*.json"))


def run_spec_bytes(**changes: Any) -> bytes:
    """The minimal valid RunSpec with top-level fields replaced."""
    document = json.loads(example_bytes("runspec", "valid", "minimal-vllm-client-cert"))
    return json.dumps(document | changes).encode()


# A target that names no Secret, which every role that may create runs can name.
OPEN_TARGET: dict[str, Any] = {
    "type": "vllm",
    "endpoint": "http://vllm.example:8000/v1",
    "model": "example/model-8b",
    "tls": {"enabled": False},
}


def event_body(run_id: str, sequence: int, state: str = "running", **changes: Any) -> bytes:
    document = {
        "run_id": run_id,
        "sequence": sequence,
        "time": "2026-10-28T12:05:00Z",
        "step": "load",
        "state": state,
    }
    return json.dumps(document | changes).encode()
