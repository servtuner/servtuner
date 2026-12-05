"""A managed target's recorded deployment, as the deployers' poll reads it."""

from typing import Any


def deployment(args: list[str], frontend_open: bool = False) -> dict[str, Any]:
    """What a deploy with these vLLM args recorded; ``frontend_open`` is a host's
    lmcache_frontend_open (the deploy opened LMCache's frontend with servtuner's key)."""
    return {"knobs": {}, "args": args, "lmcache_frontend_open": frontend_open or None}
