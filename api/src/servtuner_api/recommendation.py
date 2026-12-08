"""The recommended vLLM command line of a tuning session.

A pure function of what the session recorded: the best configuration's knobs
and evidence, the managed target's spec, the history and the boot results.
The flags come from bench's knob table (``servtuner vllm-args``), like the deploys.
"""

from __future__ import annotations

import shlex
from collections.abc import Mapping, Sequence
from typing import Any

from servtuner_api.deployer.manifests import GPU_RESOURCE, SERVER_CONTAINERS
from servtuner_api.managed_targets.fields import cpu_quantity, memory_quantity
from servtuner_api.managed_targets.spec import HostTargetSpec, ManagedTargetSpec
from servtuner_api.tuning.pool import pool_phrase

# How the user starts each server: the command before its args.
SERVER_COMMANDS = {"vllm": "vllm serve", "sglang": "python3 -m sglang.launch_server"}


def server_of(spec: ManagedTargetSpec | HostTargetSpec) -> str:
    """The model server a target runs."""
    return spec.server


def user_args(spec: ManagedTargetSpec | HostTargetSpec, knob_args: list[str]) -> list[str]:
    """The args a user's own server needs: the model, the flags never tuned, then the tuned
    ones. servtuner's deploy-only flags (host, port, cache path, certificates, SGLang's
    metrics switch) are left out: the user's Deployment has its own."""
    args = [f"--model-path={spec.model}"] if server_of(spec) == "sglang" else [spec.model]
    if spec.served_model_name:
        args.append(f"--served-model-name={spec.served_model_name}")
    return args + spec.base_flags + knob_args


def measured_for(
    spec: ManagedTargetSpec | HostTargetSpec, request: Mapping[str, Any]
) -> dict[str, Any]:
    """Results hold only for what they were measured on."""
    where: dict[str, Any]
    if isinstance(spec, HostTargetSpec):
        # A host's hardware is not in the spec; its runs' bundles record what bench captured.
        where = {"host_endpoint": spec.endpoint}
    else:
        where = {"image": spec.image, "gpus": spec.gpus, "node_selector": dict(spec.node_selector)}
    return {
        "model": spec.model,
        **where,
        "preset": request["preset"],
        # A sized preset's pool, said once for the Markdown and the answer card.
        **({"pool": pool_phrase(request["pool"])} if request.get("pool") else {}),
        "slos": dict(request["slos"]),
    }


# The resources a run sizes for the model server's container, as Kubernetes names them.
SIZED_RESOURCES = {"cpu": cpu_quantity, "memory": memory_quantity}

# Weakest first: sizes from several runs are as sure as the least sure of them.
CONFIDENCE_ORDER = ("low", "medium", "high")


# The knobs whose sizes multiply into the GPUs one server uses: tensor, data and pipeline
# parallelism, by their names in bench's knob tables. Their spellings (long flag and aliases) come
# from the knob catalog, so they are defined once.
# The objective whose figure is requests a second at the SLOs (the comparison's name for it).
SLO_MAX_OBJECTIVE = "slo_max_rps"

PARALLEL_KNOBS = {
    "vllm": (
        "vllm.tensor_parallel_size",
        "vllm.data_parallel_size",
        "vllm.pipeline_parallel_size",
    ),
    "sglang": ("sglang.tp_size", "sglang.dp_size", "sglang.pp_size"),
}


def gpus_used(args: Sequence[str], parallel_flags: Sequence[Sequence[str]]) -> int:
    """The GPUs a server's command line uses: the product of its parallel sizes, each the last
    value its spellings set (as the servers' parsers keep), else one. ``parallel_flags`` is each
    parallel knob's spellings; vLLM also takes them with underscores."""
    used = 1
    for spellings in parallel_flags:
        size = 1
        for index, arg in enumerate(args):
            flag, equals, value = arg.partition("=")
            if flag.replace("_", "-") not in spellings:
                continue
            if not equals:
                value = args[index + 1] if index + 1 < len(args) else ""
            if value.isdigit() and int(value) > 0:
                size = int(value)
        used *= size
    return used


def _host_resources(
    args: Sequence[str],
    host_gpus: Sequence[tuple[str, int]],
    parallel_flags: Sequence[Sequence[str]],
) -> dict[str, Any]:
    """A host server's GPUs: as many as its command line uses, of the cards its host record
    names (the model only when every card is the same; the smallest card's memory). A command
    that asks for more GPUs than the host has is said, never rounded down to what fits. Without
    the knob catalog's spellings the count is not said: guessing one could hide a mismatch."""
    if not host_gpus or not parallel_flags:
        return {"gpus": None, "gpu_model": None, "gpu_memory_bytes": None, "gpu_warning": None}
    models = {model for model, _ in host_gpus}
    used = gpus_used(args, parallel_flags)
    return {
        "gpus": used,
        "gpu_model": next(iter(models)) if len(models) == 1 else None,
        "gpu_memory_bytes": min(memory for _, memory in host_gpus),
        "gpu_warning": (
            f"The command uses {used} GPUs (its parallel sizes) but the host's record lists "
            f"{len(host_gpus)}: the server will not start there."
            if used > len(host_gpus)
            else None
        ),
    }


def resources_of(
    spec: ManagedTargetSpec | HostTargetSpec,
    documents: Sequence[tuple[str, Mapping[str, Any]]],
    host_gpus: Sequence[tuple[str, int]] = (),
    args: Sequence[str] = (),
    parallel_flags: Sequence[Sequence[str]] = (),
) -> dict[str, Any]:
    """What to give the server: GPUs and /dev/shm from its spec, CPU and memory from the
    winner's runs (each run's recommendations.json, by run id). A size must hold for every
    repeat, so the largest of each wins, with the lowest confidence. A host server's GPUs come
    from its host record (``host_gpus``: each card's model and memory in bytes) and its
    command line (``args``)."""
    if isinstance(spec, HostTargetSpec):
        return {
            **_host_resources(args, host_gpus, parallel_flags),
            "shm_size": None,
            "cpu": None,
            "memory": None,
            "confidence": None,
            "sized_from": [],
            "reason": "CPU and memory are not measured on a host server: its runs have no "
            "container to measure.",
        }
    largest: dict[str, dict[str, float]] = {}
    confidences: list[str] = []
    sized_from: list[str] = []
    for run_id, document in documents:
        found = False
        for recommendation in document.get("recommendations", []):
            target, subject = recommendation["target"], recommendation["subject"]
            resource, _, bound = subject["name"].partition(".")
            value = recommendation.get("recommended")
            if (
                subject["kind"] != "resource"
                or target["role"] != "target"
                or target.get("container") not in SERVER_CONTAINERS
                or resource not in SIZED_RESOURCES
                or isinstance(value, bool)
                or not isinstance(value, int | float)
            ):
                continue
            bounds = largest.setdefault(resource, {})
            bounds[bound] = max(bounds.get(bound, 0.0), float(value))
            confidences.append(recommendation["confidence"])
            found = True
        if found:
            sized_from.append(run_id)
    sizes = {
        resource: (
            {bound: SIZED_RESOURCES[resource](value) for bound, value in largest[resource].items()}
            if resource in largest
            else None
        )
        for resource in SIZED_RESOURCES
    }
    return {
        "gpus": spec.gpus,
        "shm_size": spec.shm_size,
        **sizes,
        "confidence": min(confidences, key=CONFIDENCE_ORDER.index) if confidences else None,
        "sized_from": sized_from,
        "reason": None if sized_from else _unsized_reason(documents),
    }


def _unsized_reason(documents: Sequence[tuple[str, Mapping[str, Any]]]) -> str:
    if not documents:
        return "No run of the winning configuration has sizing to read."
    if all((document.get("operating_point") or {}).get("rps") is None for _, document in documents):
        return (
            "No run of the winning configuration had a stage that was valid and met the SLOs, "
            "so nothing was sized."
        )
    return (
        "The winning configuration's runs recorded no CPU or memory use for the server's "
        "container (from Prometheus), so CPU and memory are not sized."
    )


def _patch_resources(resources: Mapping[str, Any]) -> dict[str, dict[str, str]]:
    """The container's resources block: the measured CPU and memory, and the GPUs it ran on."""
    block: dict[str, dict[str, str]] = {}
    for resource in SIZED_RESOURCES:
        for bound, quantity in (resources.get(resource) or {}).items():
            block.setdefault(f"{bound}s", {})[resource] = quantity
    if resources.get("cpu") or resources.get("memory"):
        if resources.get("gpus"):
            for bound in ("requests", "limits"):
                block.setdefault(bound, {})[GPU_RESOURCE] = str(resources["gpus"])
    return block


def recommend(
    spec: ManagedTargetSpec | HostTargetSpec,
    request: Mapping[str, Any],
    best: Mapping[str, Any],
    *,
    confirmed: bool,
    knob_args: list[str],
    history: list[dict[str, Any]],
    boot_results: list[dict[str, Any]],
    notes: list[str] | None = None,
    sized_runs: Sequence[tuple[str, Mapping[str, Any]]] = (),
    host_gpus: Sequence[tuple[str, int]] = (),
    parallel_flags: Sequence[Sequence[str]] = (),
    progress: Mapping[str, Any] | None = None,
) -> dict[str, Any]:
    """The recommendation: a literal command line, the evidence for it, and a patch.

    ``best`` is the confirmed winner, or the leader so far when the budget ran out
    (``confirmed`` False: the leader never had its confirmation repeats).
    """
    args = user_args(spec, knob_args)
    resources = resources_of(spec, sized_runs, host_gpus, args, parallel_flags)
    # The container a managed server runs its server in; the user renames it to theirs.
    container: dict[str, Any] = {"name": server_of(spec), "args": args}
    if patch_resources := _patch_resources(resources):
        container["resources"] = patch_resources
    config_id = str(best["config_id"])
    evidence = {
        key: best[key]
        for key in (
            "config_id",
            "objective_value",
            "slo_max_rps",
            "is_significant",
            "confidence",
            "run_ids",
        )
        if key in best
    }
    # How many configurations the session ran: with one, there is no runner-up to beat.
    evidence["configurations"] = len(
        {entry["config_id"] for entry in history if entry.get("action") == "run"}
    )
    return {
        "command": SERVER_COMMANDS[server_of(spec)]
        + " "
        + " ".join(shlex.quote(arg) for arg in args),
        "args": args,
        "knobs": dict(best["knobs"]),
        "confirmed": confirmed,
        "evidence": evidence,
        # Results hold only for what they were measured on.
        "measured_for": measured_for(spec, request),
        # How far tuning moved the objective (the session's comparison), when it says.
        **({"progress": dict(progress)} if progress else {}),
        "steps": [
            {
                key: entry[key]
                for key in ("action", "config_id", "knobs", "rationale", "run_ids")
                if key in entry
            }
            for entry in history
        ],
        "winner_steps": [entry for entry in history if entry.get("config_id") == config_id],
        "infeasible": [result for result in boot_results if result.get("outcome") == "infeasible"],
        # servtuner propose's findings, such as gpu_memory_utilization values that booted with the
        # same KV cache and so made no difference on this host.
        "notes": list(notes or []),
        # How the winner's KV cache was sized, when vLLM logged it (vLLM 0.34+).
        "kv_sizing": _kv_sizing_of(best["knobs"], boot_results),
        # What to give the server, from its spec and the winner's runs.
        "resources": resources,
        # A strategic merge patch replaces the whole args list, so it carries all of them; the
        # resources merge into the container's own.
        "deployment_patch": {"spec": {"template": {"spec": {"containers": [container]}}}},
    }


def _kv_sizing_of(
    knobs: Mapping[str, Any], boot_results: list[dict[str, Any]]
) -> dict[str, Any] | None:
    """The kv_sizing of the feasible boot probe whose knobs the winner's contain."""
    for result in boot_results:
        probed = result.get("knobs", {})
        if (
            result.get("outcome") == "feasible"
            and "kv_sizing" in result
            and all(knobs.get(name) == value for name, value in probed.items())
        ):
            return dict(result["kv_sizing"])
    return None


def _reached_sentence(progress: Mapping[str, Any] | None) -> str | None:
    """What the answer reached at the SLOs and from where, as the card says it; only for SLO-max
    RPS, the one objective that reads as RPS at the SLOs."""
    if not progress or progress.get("objective") != SLO_MAX_OBJECTIVE:
        return None

    def rps(figure: Mapping[str, Any]) -> str:
        return f"{'at least ' if figure.get('is_lower_bound') else ''}{figure['value']:.3g} RPS"

    sentence = f"Reached {rps(progress['reached'])} at the SLOs"
    if baseline := progress.get("baseline"):
        sentence += f", from {rps(baseline)} for the first configuration run"
        if not baseline.get("is_lower_bound") and baseline["value"] > 0:
            sentence += f" ({progress['reached']['value'] / baseline['value']:.2g}×)"
    return sentence + "."


def summary_markdown(recommendation: Mapping[str, Any], session_id: str, experiment: str) -> str:
    """The answer as Markdown, to paste into an issue or a pull request: the command line, the
    sizes, what it was measured on and how sure it is."""
    evidence = recommendation["evidence"]
    resources = recommendation.get("resources") or {}
    measured = recommendation["measured_for"]
    if not recommendation["confirmed"]:
        status = "unconfirmed: the budget ran out before the confirmation repeats"
    elif evidence.get("configurations") == 1:
        status = "the only configuration that ran, so nothing was compared"
    elif evidence.get("is_significant") is False:
        status = "repeated, but within noise of the runner-up"
    else:
        status = f"confirmed, {evidence.get('confidence', 'medium')} confidence"
    lines = [
        f"## Tuned configuration ({status})",
        "",
        "Run it with:",
        "",
        "```sh",
        recommendation["command"],
        "```",
        "",
        "Give it:",
        "",
        "| Resource | Request | Limit |",
        "|---|---|---|",
    ]
    if resources.get("gpus") is not None:
        model = f" × {resources['gpu_model']}" if resources.get("gpu_model") else ""
        lines.append(f"| GPUs | {resources['gpus']}{model} | {resources['gpus']} |")
    if resources.get("gpu_memory_bytes") is not None:
        each = "each" if resources.get("gpu_model") else "the smallest card"
        lines.append(
            f"| GPU memory | {resources['gpu_memory_bytes'] / 1024**3:.3g} GiB {each}, "
            "from the host's record | |"
        )
    if kv := recommendation.get("kv_sizing"):
        lines.append(
            f"| GPU memory the server takes | {kv['requested_gib']} GiB "
            f"(KV cache {kv['kv_cache_gib']} GiB) | |"
        )
    for name, resource in (("CPU", "cpu"), ("Memory", "memory")):
        # A bound the runs did not size (no CPU limit on the measured server) is left blank.
        size = resources.get(resource)
        cells = (size.get("request", ""), size.get("limit", "")) if size else ("not sized", "")
        lines.append(f"| {name} | {cells[0]} | {cells[1]} |")
    if resources.get("shm_size"):
        lines.append(f"| /dev/shm | {resources['shm_size']} (as set, not measured) | |")
    if resources.get("gpu_warning"):
        lines += ["", f"**{resources['gpu_warning']}**"]
    if resources.get("reason"):
        lines += ["", resources["reason"]]
    elif resources.get("confidence"):
        lines += ["", f"Sizes: {resources['confidence']} confidence."]
    where = (
        f"host {measured['host_endpoint']}"
        if "host_endpoint" in measured
        else f"{measured['gpus']} GPU(s), image {measured['image']}"
    )
    slos = ", ".join(f"{name} {value}" for name, value in measured["slos"].items()) or "none"
    lines += [
        "",
        f"Measured on: {measured['model']}, {where}, workload {measured['preset']}"
        f"{f' ({measured["pool"]})' if 'pool' in measured else ''}, SLOs {slos}.",
    ]
    if reached := _reached_sentence(recommendation.get("progress")):
        lines.append(reached)
    elif (rps := evidence.get("slo_max_rps")) is not None:
        lines.append(f"SLO-max: {rps:.4g} RPS.")
    lines.append(f"servtuner tuning session {session_id} (experiment {experiment}).")
    return "\n".join(lines) + "\n"
