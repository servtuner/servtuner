"""Which knobs a session may set when the caller may not write managed servers.

A session deploys its knobs as the server's flags, and some of a server's flags load code, read
files or name an address. Setting those is configuring the server, which needs ``targets.write``.
Anyone who may tune can set the knobs that only change how fast the server runs: numbers, the
settings servtuner knows by name, and LMCache's, whose catalog already leaves out paths and code
(bench/internal/target/catalog_lmcache.go). Everything else is refused, so a flag a new server
version adds stays with admins until servtuner knows it.
"""

from collections.abc import Mapping
from typing import Any

from servtuner_api.managed_targets.kv_offload import KV_OFFLOAD_KNOB
from servtuner_api.models import KnobCatalog
from servtuner_api.models.generated.knob_catalog_schema import KnobKind

LMCACHE_PREFIX = "lmcache."
NUMERIC_KINDS = frozenset({KnobKind.integer, KnobKind.number, KnobKind.size})
# Known by name, but its value names a model to load.
LOADS_A_MODEL = frozenset({"vllm.spec_model"})


def admin_knobs(space: Mapping[str, Any], catalog: KnobCatalog) -> list[str]:
    """The knobs of a search space (fixed and tuned) that only an admin may set, sorted."""
    tunable = {
        knob.name
        for knob in catalog.knobs
        if (knob.kind in NUMERIC_KINDS or knob.built_in) and knob.name not in LOADS_A_MODEL
    }
    tuned = [knob.get("name") for knob in space.get("knobs", []) if isinstance(knob, Mapping)]
    names = {str(name) for name in (*space.get("base", {}), *tuned)}
    return sorted(
        name
        for name in names
        if name not in tunable and name != KV_OFFLOAD_KNOB and not name.startswith(LMCACHE_PREFIX)
    )
