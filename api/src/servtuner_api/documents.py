"""Request bodies as documents: JSON parsed with one error shape, timestamps in UTC."""

import json
from datetime import UTC, datetime

from servtuner_api.errors import InvalidDocumentError


def _checked_object(pairs: list[tuple[str, object]]) -> dict[str, object]:
    document = dict(pairs)
    if len(document) != len(pairs):
        raise ValueError("an object has the same key twice")
    for text in (*document, *(value for value in document.values() if isinstance(value, str))):
        text.encode("utf-8")  # a lone surrogate escape is no text, and raises
        if "\0" in text:
            raise ValueError("a string has a NUL character")
    return document


def parse_json_document(raw: bytes) -> object:
    """The body as a document, only when bench reads the same one from these bytes: UTF-8 (Python
    also takes UTF-16), and no repeated key (Python keeps the last value, bench merges them). Text
    Postgres cannot store (a NUL, half a surrogate pair) is refused here too."""
    try:
        return json.loads(raw.decode("utf-8"), object_pairs_hook=_checked_object)
    except ValueError as error:
        raise InvalidDocumentError([f"body is not valid JSON: {error}"]) from error


def parse_timestamp(timestamp: str) -> datetime:
    return datetime.fromisoformat(timestamp).astimezone(UTC)
