"""Which Secrets a RunSpec may use when its author is not an admin.

bench sends a Secret's value to the address beside it in the RunSpec, so whoever writes both
can read any Secret in the runs namespace. An admin may (``secrets.write``). Anyone else may only
repeat a connection an admin set up: a saved or managed target's, or the install's Prometheus,
with the same address, tls block and Secret.
"""

from collections.abc import Iterable, Iterator, Mapping
from typing import Any

from servtuner_api.secret_store import secret_names_in

# A connection that uses a Secret: its kind, and everything that decides where the Secret goes.
Connection = tuple[str, dict[str, Any]]


def _connections(document: Mapping[str, Any]) -> Iterator[tuple[str, Connection]]:
    """Every connection of a RunSpec (or check request) that names a Secret, with its field."""

    def connection(
        kind: str, block: Mapping[str, Any], *keys: str
    ) -> Iterator[tuple[str, Connection]]:
        used = {key: block[key] for key in keys if key in block}
        if secret_names_in(used):
            yield kind, (kind, used)

    target = document.get("target", {})
    yield from connection("target.tls", target, "endpoint", "tls")
    for credential in ("auth", "admin"):
        if credential in target:
            yield from connection(f"target.{credential}", target, "endpoint", "tls", credential)
    yield from connection(
        "target.kv_offload", target.get("kv_offload", {}), "endpoint", "tls", "auth"
    )
    for index, upstream in enumerate(target.get("upstreams", [])):
        for _, used in connection("target.upstreams", upstream, *upstream):
            yield f"target.upstreams.{index}", used
    yield from connection("prometheus", document.get("prometheus", {}), "url", "tls")


def _elsewhere(document: Mapping[str, Any]) -> list[str]:
    """The Secrets named outside the connections above (engine.options, say)."""
    covered = {"endpoint", "tls", "auth", "admin", "kv_offload", "upstreams"}
    target = {key: value for key, value in document.get("target", {}).items() if key not in covered}
    rest = {key: value for key, value in document.items() if key != "prometheus"}
    return secret_names_in({**rest, "target": target})


def refused_secrets(
    document: Mapping[str, Any], approved: Iterable[Mapping[str, Any]]
) -> list[str]:
    """Why a non-admin may not submit ``document``, one line per field; empty when they may.
    ``approved`` are the documents whose connections an admin set up."""
    allowed = [used for source in approved for _, used in _connections(source)]
    problems = [
        f"{field}: only an admin can use Secret {', '.join(secret_names_in(used[1]))} here. "
        "Use a saved target with its endpoint, tls and keys unchanged, or ask an admin to save "
        "this one"
        for field, used in _connections(document)
        if used not in allowed
    ]
    return problems + [f"only an admin can use Secret {name} here" for name in _elsewhere(document)]
