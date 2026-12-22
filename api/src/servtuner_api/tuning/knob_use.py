"""Which knobs a session may set when its author may not write managed servers.

A session deploys its knobs as the server's flags, and some of a server's flags load code, read
files or name an address. Setting those is configuring the server, which needs ``targets.write``.
Anyone who may tune can set the knobs that only change how the server runs: any number, the
settings servtuner knows by name, and LMCache's, whose catalog leaves out paths and code
(bench/internal/target/catalog_lmcache.go; servtuner propose refuses names outside it). Everything
else is refused, so a flag a new server version adds stays with admins until servtuner knows it.
"""

from collections.abc import Iterable

from servtuner_api.managed_targets.kv_offload import KV_OFFLOAD_KNOB, LMCACHE_KNOB_PREFIX
from servtuner_api.models import KnobCatalog
from servtuner_api.models.generated.knob_catalog_schema import KnobKind

NUMERIC_KINDS = frozenset({KnobKind.integer, KnobKind.number, KnobKind.size})
# Known by name, but their text says what else to load beside the model.
SPECULATIVE_KNOBS = frozenset(
    {"vllm.spec_model", "vllm.spec_method", "sglang.speculative_algorithm"}
)


def admin_knobs(names: Iterable[str], catalog: KnobCatalog) -> list[str]:
    """The knobs among ``names`` that only an admin may set, sorted."""
    tunable = {
        knob.name for knob in catalog.knobs if knob.kind in NUMERIC_KINDS or knob.built_in
    } - SPECULATIVE_KNOBS
    return sorted(
        name
        for name in set(names) - tunable
        if name != KV_OFFLOAD_KNOB and not name.startswith(LMCACHE_KNOB_PREFIX)
    )
