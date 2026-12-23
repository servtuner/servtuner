"""Which run goes first on a server.

Runs that send load to one server at the same time measure each other's load. So a run whose
server is busy stays pending until the runs ahead of it have ended: the one that sends load now,
and the ones created before it.
"""

from collections.abc import Iterable
from urllib.parse import urlsplit

from servtuner_api.database import RunRow
from servtuner_api.documents import spec_string
from servtuner_api.records.base import RunStatus

DEFAULT_PORTS = {"http": 80, "https": 443}


def server_of(spec_raw: bytes) -> tuple[str, int | None] | None:
    """The host and port the RunSpec's target listens on: one server, whatever the path."""
    endpoint = spec_string(spec_raw, "target", "endpoint")
    if endpoint is None:
        return None
    try:
        url = urlsplit(endpoint)
        port = url.port
    except ValueError:  # validated RunSpecs have a URL; one that has none waits for nobody
        return None
    if not url.hostname:
        return None
    return url.hostname.rstrip("."), port or DEFAULT_PORTS.get(url.scheme)


def run_ahead(run: RunRow, unfinished: Iterable[RunRow]) -> RunRow | None:
    """The run that ``run`` waits for, or None when it may start: the one sending load to its
    server, else the oldest created before it. ``unfinished`` holds pending and started runs."""
    server = server_of(run.spec_raw)
    if server is None:
        return None
    ahead = [
        other
        for other in unfinished
        if other.id != run.id
        and (other.status != RunStatus.PENDING or other.id < run.id)
        and server_of(other.spec_raw) == server
    ]
    return min(ahead, key=lambda other: (other.status == RunStatus.PENDING, other.id), default=None)
