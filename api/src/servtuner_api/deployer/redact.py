"""Secrets out of a model server's log before servtuner shows or stores any of it.

SGLang prints every ServerArgs field at startup, its API keys included, even when servtuner passes
them in a config file only the server can read; a vLLM given ``--api-key`` echoes it among its
non-default args. The log panel and boot-failure excerpts carry that text to users, so every line
leaves the api through ``redact_secrets``.
"""

from __future__ import annotations

import re

# What a redacted value reads as.
REDACTED = "[redacted]"

# Settings whose values are secrets, as SGLang and vLLM name them.
_SECRET_NAMES = r"(?:admin_api_key|api_key|ssl_keyfile_password)"

# A dict or JSON entry: 'api_key': 'value' or "api_key": "value". None and null stay readable.
_MAPPING = re.compile(rf"""(['"]{_SECRET_NAMES}['"]\s*:\s*)(['"])(?:(?!\2).)*\2""")

# A list of them, as vLLM prints its non-default args: 'api_key': ['value', ...].
_MAPPING_LIST = re.compile(rf"""(['"]{_SECRET_NAMES}['"]\s*:\s*)\[[^\]]*\]""")

# A keyword argument or repr field: api_key='value'.
_KEYWORD = re.compile(rf"""(\b{_SECRET_NAMES}\s*=\s*)(['"])(?:(?!\2).)*\2""")

# A command-line flag: --api-key value or --api-key=value.
_FLAG = re.compile(r"(--(?:admin-api-key|api-key|ssl-keyfile-password)(?:=|\s+))(?!--)(\S+)")


def redact_secrets(text: str) -> str:
    """The log text with every secret value replaced by ``REDACTED``."""
    text = _MAPPING.sub(rf"\1\2{REDACTED}\2", text)
    text = _MAPPING_LIST.sub(rf"\1['{REDACTED}']", text)
    text = _KEYWORD.sub(rf"\1\2{REDACTED}\2", text)
    return _FLAG.sub(rf"\1{REDACTED}", text)


# What a redacted argument reads as: bench's placeholder (target.RedactedPlaceholder), since the
# args go into the RunSpec and bench redacts them again for the snapshot.
ARG_REDACTED = "[REDACTED]"

# bench's rules for argv (target/redact.go), the same patterns: a flag name that says its value is
# a secret, after dropping the parts that are counts or file names (--max-num-batched-tokens is a
# knob), and a URL carrying a password, whatever the flag.
_SECRET_NAME = re.compile(r"(key|token|secret|passw(or)?d|credential|auth|bearer)")
_NOT_SECRET_NAME_PARTS = ("tokens", "tokenizer")
_URL_WITH_PASSWORD = re.compile(r"[A-Za-z][A-Za-z0-9+.-]*://[^/\s:@]+:[^/\s@]+@")


def _is_secret_name(name: str) -> bool:
    lowered = name.lower()
    for part in _NOT_SECRET_NAME_PARTS:
        lowered = lowered.replace(part, "")
    return _SECRET_NAME.search(lowered) is not None


def redact_args(args: list[str]) -> list[str]:
    """A server's argv as bench's RedactArgs stores a container's: a secret-named flag's value
    (``--api-key value`` or ``--api-key=value``) and any argument holding a URL with a password
    replaced by ``ARG_REDACTED``. The launcher reads keys on the host and never puts one in argv,
    but a run must not store a secret whatever a launcher reports."""
    redacted: list[str] = []
    redact_next = False
    for argument in args:
        if redact_next:
            redact_next = False
            redacted.append(ARG_REDACTED)
        elif argument.startswith("-"):
            name, has_value, _ = argument.lstrip("-").partition("=")
            if _is_secret_name(name) and has_value:
                redacted.append(argument[: argument.index("=") + 1] + ARG_REDACTED)
            elif _is_secret_name(name):
                redact_next = True
                redacted.append(argument)
            elif _URL_WITH_PASSWORD.search(argument):
                redacted.append(ARG_REDACTED)
            else:
                redacted.append(argument)
        elif _URL_WITH_PASSWORD.search(argument):
            redacted.append(ARG_REDACTED)
        else:
            redacted.append(argument)
    return redacted
