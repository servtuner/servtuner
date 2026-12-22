"""An operator's session sets performance knobs; a flag that loads code or names an address needs an
admin. Checked against the catalogs the real bench carries."""

import json
from pathlib import Path
from typing import Any

import pytest

from servtuner_api.managed_targets.kv_offload import space_knob_names
from servtuner_api.models.generated.knob_catalog_schema import KnobCatalogServer
from servtuner_api.specs import SpecValidator
from servtuner_api.tuning.knob_use import admin_knobs

SPACES = Path(__file__).resolve().parents[2] / "schema" / "search-spaces"


def test_the_starting_search_spaces_need_no_admin(bench_binary: Path) -> None:
    validator = SpecValidator(bench_binary)
    catalogs = {server: validator.knob_catalog(server) for server in KnobCatalogServer}
    templates = validator.search_space_templates()
    assert len(templates) == len(list(SPACES.glob("*.yaml")))
    for template in templates:
        space: dict[str, Any] = template.space.model_dump(mode="json", exclude_none=True)
        is_sglang = "sglang." in json.dumps(space)
        server = KnobCatalogServer.sglang if is_sglang else KnobCatalogServer.vllm
        assert admin_knobs(space_knob_names(space), catalogs[server]) == [], template.name


@pytest.mark.parametrize(
    ("server", "names"),
    [
        (
            KnobCatalogServer.vllm,
            [
                "trust_remote_code",
                "tokenizer",
                "chat_template",
                "tool_parser_plugin",
                "reasoning_parser_plugin",
                "io_processor_plugin",
                "worker_cls",
                "worker_extension_cls",
                "scheduler_cls",
                "hf_token",
                "hf_config_path",
                "code_revision",
                "load_format",
                "allowed_local_media_path",
                "otlp_traces_endpoint",
                "tool_server",
                "spec_model",
                "spec_method",
                "a_flag_of_a_later_version",
            ],
        ),
        (
            KnobCatalogServer.sglang,
            [
                "trust_remote_code",
                "enable_custom_logit_processor",
                "chat_template",
                "load_format",
                "model_loader_extra_config",
                "speculative_draft_model_path",
                "otlp_traces_endpoint",
                "tool_server",
            ],
        ),
    ],
)
def test_what_loads_code_or_names_an_address_needs_an_admin(
    bench_binary: Path, server: KnobCatalogServer, names: list[str]
) -> None:
    catalog = SpecValidator(bench_binary).knob_catalog(server)
    known = {knob.name for knob in catalog.knobs}
    for name in (f"{server.value}.{name}" for name in names):
        assert name in known or name.endswith("later_version"), f"{name} is no knob: a typo here?"
        assert admin_knobs([name], catalog) == [name]


def test_a_space_names_its_fixed_and_its_tuned_knobs() -> None:
    assert space_knob_names({"base": {"a": 1}, "knobs": [{"name": "b"}]}) == ["b", "a"]
    shapeless_spaces: list[dict[str, Any]] = [{}, {"base": None, "knobs": None}, {"base": 5}]
    for shapeless in shapeless_spaces:
        assert space_knob_names(shapeless) == []


def test_performance_knobs_stay_open(bench_binary: Path) -> None:
    catalog = SpecValidator(bench_binary).knob_catalog(KnobCatalogServer.vllm)
    base = {
        "vllm.max_num_seqs": 64,
        "vllm.gpu_memory_utilization": 0.9,
        "vllm.enforce_eager": True,
        "vllm.kv_cache_dtype": "fp8",
        "vllm.long_prefill_token_threshold": 4096,
        "kv_offload": "none",
        "lmcache.l1_size_gb": 8,
    }
    assert admin_knobs(base, catalog) == []
