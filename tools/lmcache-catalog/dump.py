"""Dump LMCache's own server flags and connector keys into bench's knob catalog.

Names, kinds, defaults, choices and help come from LMCache's source at the pinned tag, never written
by hand. `lmcache server` builds its parser from add_*_args functions that call parser.add_argument
(lmcache/v1/multiprocess/config.py, distributed/config.py, mp_observability/config.py), so the calls
are read with ``ast``, without importing LMCache or torch. The vLLM connector reads its settings from
kv_connector_extra_config under lmcache.mp.* names; those names are collected from the connector's
source so a test can hold bench's hand-written table of them to the pinned version. Dev-time only:
`just lmcache-catalog` runs it against a checkout at the tag. CI only checks the checked-in result.

    python3 -I dump.py <lmcache checkout> <version> > lmcache_catalog.json
"""

import ast
import json
import re
import subprocess
import sys
from pathlib import Path
from typing import Any

SERVER_FILES = [
    Path("lmcache/v1/multiprocess/config.py"),
    Path("lmcache/v1/distributed/config.py"),
    Path("lmcache/v1/mp_observability/config.py"),
    Path("lmcache/v1/distributed/l2_adapters/config.py"),
    Path("lmcache/security/api_key.py"),
]
# The connector's ExtraConfigDefault enum: each member is a key (lmcache.mp.<name>) and its default.
CONNECTOR_DEFAULTS = Path("lmcache/integration/vllm/vllm_multi_process_adapter.py")
# Connector keys are named anywhere in the package (the vLLM connector and its lazy-offload policies,
# the SDK), so the whole package is scanned.
CONNECTOR_DIR = Path("lmcache")
CONNECTOR_KEY = re.compile(r"""["'](lmcache\.mp\.[a-z0-9_.]+)["']""")
SCALAR_KINDS = {"int": "integer", "float": "number", "str": "text"}


def main() -> None:
    checkout, version = Path(sys.argv[1]), sys.argv[2]
    flags: list[dict[str, Any]] = []
    other: list[str] = []
    for relative in SERVER_FILES:
        tree = ast.parse((checkout / relative).read_text())
        constants = module_constants(tree)
        for function in tree.body:
            if isinstance(function, ast.FunctionDef) and function.name.startswith("add_"):
                for entry in arguments_of(function, constants):
                    if entry.pop("is_knob"):
                        flags.append(entry)
                    else:
                        other.extend([entry["flag"], *entry["aliases"]])
    connector_keys: dict[str, Any] = {}
    for path in sorted((checkout / CONNECTOR_DIR).rglob("*.py")):
        text = path.read_text()
        for key in CONNECTOR_KEY.findall(text):
            connector_keys.setdefault(key, None)
        connector_keys.update(formatted_keys(ast.parse(text)))
    connector_keys.update(connector_defaults(checkout / CONNECTOR_DEFAULTS))
    commit = subprocess.run(
        ["git", "-C", str(checkout), "rev-parse", "HEAD"], capture_output=True, text=True, check=True
    ).stdout.strip()
    json.dump(
        {
            "lmcache_version": version,
            "lmcache_commit": commit,
            "flags": sorted(flags, key=lambda flag: flag["flag"]),
            "other_flags": sorted(set(other)),
            "connector_keys": [
                {"key": key, "default": connector_keys[key]} for key in sorted(connector_keys)
            ],
        },
        sys.stdout,
        indent=1,
    )
    sys.stdout.write("\n")


def formatted_keys(tree: ast.Module) -> dict[str, Any]:
    """Keys a helper builds with an f-string, f"lmcache.mp.<prefix>{name}", from the literal names
    its enclosing function passes it: number("horizon_steps", 2.5) is lmcache.mp.lazy_offload_horizon_steps."""
    constants = module_constants(tree)
    keys: dict[str, Any] = {}
    for outer in ast.walk(tree):
        if not isinstance(outer, (ast.FunctionDef, ast.AsyncFunctionDef)):
            continue
        helpers: dict[str, str] = {}
        for inner in outer.body:
            if isinstance(inner, ast.FunctionDef) and inner.args.args:
                parameter = inner.args.args[0].arg
                for node in ast.walk(inner):
                    prefix = key_prefix(node, parameter)
                    if prefix:
                        helpers[inner.name] = prefix
        for node in ast.walk(outer):
            if isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id in helpers and node.args:
                name = literal(node.args[0], constants)
                if isinstance(name, str):
                    default = literal(node.args[1], constants) if len(node.args) > 1 else None
                    keys[helpers[node.func.id] + name] = default
    return keys


def key_prefix(node: ast.AST, parameter: str) -> str:
    """The constant prefix of f"lmcache.mp.<prefix>{parameter}", or ""."""
    if not isinstance(node, ast.JoinedStr) or len(node.values) != 2:
        return ""
    head, tail = node.values
    if (
        isinstance(head, ast.Constant)
        and isinstance(head.value, str)
        and head.value.startswith("lmcache.mp.")
        and isinstance(tail, ast.FormattedValue)
        and isinstance(tail.value, ast.Name)
        and tail.value.id == parameter
    ):
        return head.value
    return ""


def connector_defaults(path: Path) -> dict[str, Any]:
    """lmcache.mp.<member> -> default for every member of the ExtraConfigDefault enum."""
    defaults: dict[str, Any] = {}
    for node in ast.parse(path.read_text()).body:
        if isinstance(node, ast.ClassDef) and node.name == "ExtraConfigDefault":
            for item in node.body:
                if isinstance(item, ast.Assign) and len(item.targets) == 1 and isinstance(item.targets[0], ast.Name):
                    try:
                        defaults["lmcache.mp." + item.targets[0].id] = ast.literal_eval(item.value)
                    except (ValueError, SyntaxError):
                        pass
    return defaults


def module_constants(tree: ast.Module) -> dict[str, Any]:
    """Module-level NAME = value assignments and the fields of module classes (Class.field), for
    defaults and choices given by name."""
    constants: dict[str, Any] = {}
    for node in tree.body:
        if isinstance(node, ast.Assign) and len(node.targets) == 1 and isinstance(node.targets[0], ast.Name):
            value = literal(node.value, constants)
            if value is not None:
                constants[node.targets[0].id] = value
        if isinstance(node, ast.ClassDef):
            for item in node.body:
                if isinstance(item, ast.AnnAssign) and isinstance(item.target, ast.Name) and item.value is not None:
                    value = literal(item.value, constants)
                    if value is not None:
                        constants[node.name + "." + item.target.id] = value
    return constants


def arguments_of(function: ast.FunctionDef, constants: dict[str, Any]) -> list[dict[str, Any]]:
    """Every add_argument call in an add_*_args function, with its group's title."""
    groups: dict[str, str] = {}
    for node in ast.walk(function):
        if (
            isinstance(node, ast.Assign)
            and len(node.targets) == 1
            and isinstance(node.targets[0], ast.Name)
            and isinstance(node.value, ast.Call)
            and getattr(node.value.func, "attr", "") == "add_argument_group"
            and node.value.args
        ):
            title = literal(node.value.args[0], constants)
            if isinstance(title, str):
                groups[node.targets[0].id] = title
    entries = []
    for node in ast.walk(function):
        if not (isinstance(node, ast.Call) and getattr(node.func, "attr", "") == "add_argument"):
            continue
        spellings = [literal(arg, constants) for arg in node.args]
        long_flags = [s for s in spellings if isinstance(s, str) and s.startswith("--")]
        if not long_flags:
            continue
        owner = node.func.value.id if isinstance(node.func.value, ast.Name) else ""
        entries.append(entry_of(long_flags, keywords(node, constants), groups.get(owner, function.name)))
    return entries


def keywords(node: ast.Call, constants: dict[str, Any]) -> dict[str, Any]:
    values: dict[str, Any] = {}
    for keyword in node.keywords:
        if keyword.arg is None:
            continue
        if keyword.arg in ("type", "action"):
            values[keyword.arg] = source_name(keyword.value)
        else:
            values[keyword.arg] = literal(keyword.value, constants)
    return values


def entry_of(long_flags: list[str], options: dict[str, Any], group: str) -> dict[str, Any]:
    flag, aliases = long_flags[0], long_flags[1:]
    action, type_name = options.get("action") or "", options.get("type") or ""
    dest = options.get("dest") or flag[2:].replace("-", "_")
    choices = options.get("choices")
    negative: list[str] = []
    is_knob = True
    if action.endswith("BooleanOptionalAction"):
        kind, negative = "boolean", ["--no-" + flag[2:]]
    elif action == "store_true":
        kind = "switch"
    elif action in ("append", "store_false", "count") or options.get("nargs") not in (None, "?"):
        kind, is_knob = "list", False
    elif isinstance(choices, (list, tuple)) and choices:
        kind = "choice"
    # Choices computed by a call (available_backends(), the registered policies) are not literals,
    # so those flags stay text: the server checks the value.
    elif type_name in SCALAR_KINDS or (not type_name and not action):
        kind = SCALAR_KINDS.get(type_name, "text")
    else:
        kind, is_knob = "text", False  # a custom parser (JSON and the like): set whole, not tuned
    default = options.get("default")
    if "default" not in options and action == "store_true":
        default = False  # argparse's default for store_true
    if not isinstance(default, (str, int, float, bool, type(None))):
        default = None
    help_text = " ".join(str(options.get("help") or "").split())
    help_text = help_text.replace("%(default)s", str(default)).replace("%%", "%")
    return {
        "flag": flag,
        "aliases": aliases,
        "negative_flags": negative,
        "dest": dest,
        "group": group,
        "kind": kind,
        "default": default,
        "choices": [str(choice) for choice in choices] if isinstance(choices, (list, tuple)) else None,
        "suggestions": None,
        "help": help_text,
        "limits": None,
        "is_knob": is_knob,
    }


def literal(node: ast.AST, constants: dict[str, Any]) -> Any:
    """A literal, a module constant, Class.field of a class in the module, or constant arithmetic
    (6 * 3600); None for anything else."""
    if isinstance(node, ast.Name):
        return constants.get(node.id)
    if isinstance(node, ast.Attribute) and isinstance(node.value, ast.Name):
        return constants.get(node.value.id + "." + node.attr)
    if isinstance(node, ast.BinOp) and isinstance(node.op, (ast.Mult, ast.Add, ast.Sub, ast.FloorDiv)):
        left, right = literal(node.left, constants), literal(node.right, constants)
        if isinstance(left, (int, float)) and isinstance(right, (int, float)):
            operations = {ast.Mult: lambda a, b: a * b, ast.Add: lambda a, b: a + b, ast.Sub: lambda a, b: a - b, ast.FloorDiv: lambda a, b: a // b}
            return operations[type(node.op)](left, right)
        return None
    try:
        return ast.literal_eval(node)
    except (ValueError, SyntaxError):
        return None


def source_name(node: ast.AST) -> str:
    """The dotted name a type= or action= names (int, argparse.BooleanOptionalAction)."""
    if isinstance(node, ast.Name):
        return node.id
    if isinstance(node, ast.Attribute):
        return source_name(node.value) + "." + node.attr
    if isinstance(node, ast.Constant) and isinstance(node.value, str):
        return node.value
    return ""


if __name__ == "__main__":
    main()
