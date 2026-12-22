"""Request bodies as documents: JSON parsed with one error shape, timestamps in UTC."""

import json
from datetime import UTC, datetime

from servtuner_api.errors import InvalidDocumentError


def _unique_keys(pairs: list[tuple[str, object]]) -> dict[str, object]:
    document = dict(pairs)
    if len(document) != len(pairs):
        raise ValueError("an object has the same key twice")
    return document


def parse_json_document(raw: bytes) -> object:
    """The body as a document. A repeated key is refused: Python keeps the last value and bench's
    decoder merges them, so bench would run a RunSpec other than the one checked here."""
    try:
        return json.loads(raw, object_pairs_hook=_unique_keys)
    except ValueError as error:
        raise InvalidDocumentError([f"body is not valid JSON: {error}"]) from error


def parse_timestamp(timestamp: str) -> datetime:
    return datetime.fromisoformat(timestamp).astimezone(UTC)
