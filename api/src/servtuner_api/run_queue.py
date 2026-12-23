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


def runs_ahead(unfinished: Iterable[RunRow]) -> dict[str, RunRow]:
    """Each waiting run's id, with the run at the head of its server's line: the one sending load,
    else the oldest one waiting. A pending run that is not here may start. ``unfinished`` holds
    every pending and started run."""
    head: dict[tuple[str, int | None], RunRow] = {}
    ahead: dict[str, RunRow] = {}
    for run in sorted(unfinished, key=lambda run: (run.status == RunStatus.PENDING, run.id)):
        server = server_of(run.spec_raw)
        if server is None:
            continue
        first = head.setdefault(server, run)
        if first is not run and run.status == RunStatus.PENDING:
            ahead[run.id] = first
    return ahead
