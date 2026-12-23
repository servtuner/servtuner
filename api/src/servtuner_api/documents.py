"""Request bodies as documents: JSON parsed with one error shape, timestamps in UTC."""

import json
import re
from datetime import UTC, datetime

from servtuner_api.errors import InvalidDocumentError


def _unique_keys(pairs: list[tuple[str, object]]) -> dict[str, object]:
    document = dict(pairs)
    if len(document) != len(pairs):
        raise ValueError("an object has the same key twice")
    return document


# The JSON escapes of text Postgres cannot store: a NUL, and the halves of a surrogate pair.
SUSPECT_ESCAPE = re.compile(rb"\\u(0000|[dD][89a-fA-F])")


def check_storable(raw: bytes) -> None:
    """Refuse a JSON body with a string Postgres cannot store. Only an escape can write one, so
    most bodies are not parsed for it; one that is no JSON is left to its route."""
    if b"\0" in raw:  # never in UTF-8 JSON, always in UTF-16 or UTF-32, which hide the escapes
        raise InvalidDocumentError(["the body is not UTF-8 text"])
    if SUSPECT_ESCAPE.search(raw) is None:
        return
    try:
        document = json.loads(raw)
    except ValueError:
        return
    try:
        _check_text(document)
    except ValueError as error:
        raise InvalidDocumentError([f"the body has text that cannot be stored: {error}"]) from error


def _check_text(node: object) -> None:
    if isinstance(node, str):
        node.encode("utf-8")  # raises for a lone surrogate
        if "\0" in node:
            raise ValueError("a string has a NUL character")
    elif isinstance(node, dict):
        for key, value in node.items():
            _check_text(key)
            _check_text(value)
    elif isinstance(node, list):
        for item in node:
            _check_text(item)


def parse_json_document(raw: bytes) -> object:
    """The body as a document, only when bench reads the same one from these bytes: UTF-8 (Python
    also takes UTF-16), and no repeated key (Python keeps the last value, bench merges them)."""
    try:
        return json.loads(raw.decode("utf-8"), object_pairs_hook=_unique_keys)
    except ValueError as error:
        raise InvalidDocumentError([f"body is not valid JSON: {error}"]) from error


def parse_timestamp(timestamp: str) -> datetime:
    return datetime.fromisoformat(timestamp).astimezone(UTC)


def spec_string(spec_raw: bytes, *path: str) -> str | None:
    """A string field of the stored spec (JSON, as the service stores it), or None."""
    try:
        node: object = json.loads(spec_raw)
    except ValueError:
        return None
    for key in path:
        node = node.get(key) if isinstance(node, dict) else None
    return node if isinstance(node, str) else None
