"""Hosts outside Kubernetes, through servtuner launcher."""

from __future__ import annotations

import logging
import subprocess
from collections.abc import Callable, Mapping
from dataclasses import dataclass
from typing import Any, Literal, override

import httpx2

from servtuner_api.deployer.base import (
    HTTP_BAD_REQUEST,
    HTTP_FORBIDDEN,
    HTTP_NOT_FOUND,
    HTTP_OK,
    PROMPT_TOKENS_DETAILS_FLAG,
    AnySpec,
    BootProbes,
    Checker,
    DeployInputError,
    LMCacheRenderer,
    Readiness,
    VllmLog,
    host_spec,
    offline_env,
)
from servtuner_api.deployer.boot import LOG_TAIL_LINES, SIZING_LOG_TAIL_LINES, classify_boot_failure
from servtuner_api.deployer.lmcache import (
    render_host_kv_offload,
    split_knobs,
    with_offload_choice,
)
from servtuner_api.deployer.redact import REDACTED, redact_secrets
from servtuner_api.managed_targets.kv_offload import deployed_with_offload, lmcache_port_clash
from servtuner_api.managed_targets.runs import deployed_run_target
from servtuner_api.managed_targets.spec import HostTargetSpec
from servtuner_api.models.generated.host_machine_schema import HostMachine
from servtuner_api.secret_store import SecretStore

logger = logging.getLogger(__name__)

MAX_QUOTED_CHARACTERS = 1000  # of a launcher's answer in a message: a refusal lists its problems
LAUNCHER_TIMEOUT_SECONDS = 60.0  # a request that starts or stops nothing
# How long the api waits to connect to a host's launcher or LMCache frontend. A port the host's
# firewall filters never refuses, so without this a request would hang until the gateway in front
# of the api gives up (the chart sets no timeout: ingress-nginx's default is 60 s, Envoy
# Gateway's 15 s) and the user would see a 504, not why.
CONNECT_TIMEOUT_SECONDS = 5.0
# The launcher's StopGrace: how long it waits for a process to stop before it kills it.
LAUNCHER_STOP_GRACE_SECONDS = 30.0
# A PUT or DELETE stops whatever runs first: vLLM, then the LMCache beside it, each up to the stop
# grace, plus a margin for the reply.
LAUNCHER_STOP_TIMEOUT_SECONDS = 2 * LAUNCHER_STOP_GRACE_SECONDS + 30.0
# A PUT with kv_offload also waits for the new LMCache's frontend to answer, up to the launcher's
# kvOffloadBootTimeout (3 min: LMCache pins its memory tier first, seconds per GB), and on a failed
# boot stops it again before it answers.
LAUNCHER_KV_OFFLOAD_TIMEOUT_SECONDS = (
    LAUNCHER_STOP_TIMEOUT_SECONDS + 180.0 + LAUNCHER_STOP_GRACE_SECONDS
)


class LauncherError(RuntimeError):
    """The launcher did not answer as expected: a network or host problem; sessions retry."""


def host_args(spec: HostTargetSpec, knob_args: list[str]) -> list[str]:
    """The server's args on a host: the model, where it listens, the base flags, then the knobs.
    vllm serve takes the model first, and its prompt tokens details before the base flags;
    SGLang takes --model-path and needs --enable-metrics for the series runs read. The launcher
    adds the program and passes the API key itself."""
    if spec.server == "sglang":
        args = [f"--model-path={spec.model}", "--host=0.0.0.0", f"--port={spec.port}"]
        args.append("--enable-metrics")
    else:
        args = [spec.model, "--host=0.0.0.0", f"--port={spec.port}", PROMPT_TOKENS_DETAILS_FLAG]
    if spec.served_model_name:
        args.append(f"--served-model-name={spec.served_model_name}")
    return args + spec.base_flags + knob_args


# How messages name each model server.
SERVER_NAMES = {"vllm": "vLLM", "sglang": "SGLang"}


# What servtuner says about a launcher from before servtuner 0.2: it accepts the token but has no
# /server routes (it served /vllm), and its config's tls_mode is refused by the current one.
REFUSED_TOKEN = "the launcher refused the token: it is not the one it was started with"
OUTDATED_LAUNCHER = (
    "the launcher is older than this api: it has no /server routes. Install the current servtuner"
    " binary on the host, replace tls_mode with tls (true or false) in its launcher.yaml, and"
    " restart it (https://docs.servtuner.dev/deployment/launcher/#upgrade-the-launcher)"
)


HTTP_UNAUTHORIZED = 401


@dataclass(frozen=True)
class LauncherCheck:
    """Can the api work this host's launcher: reached, token accepted, and what vLLM is doing."""

    status: Literal["ok", "unreachable", "refused", "no_token", "outdated", "error"]
    message: str
    vllm_state: str | None = None
    vllm_args: list[str] | None = None


@dataclass
class LauncherDeployer(BootProbes):
    """Deploys a host target through its ``servtuner launcher``: same interface as ``Deployer``."""

    render_knobs: Callable[[Mapping[str, Any], str], list[str]]
    # Takes the credentials out of the args a launcher reports (servtuner redact-args).
    redact_args: Callable[[list[str]], list[str]]
    checker: Checker
    store: SecretStore | None
    # Renders LMCache's knobs for a target with kv_offload (servtuner lmcache-args).
    render_lmcache: LMCacheRenderer | None = None
    prometheus: dict[str, Any] | None = None
    offline: bool = False  # an install without internet access: offline_env
    # Tests pass an httpx2 transport; production uses the network.
    transport: Any = None

    def deploy(
        self,
        name: str,
        namespace: str,
        any_spec: AnySpec,
        knobs: Mapping[str, Any],
        restarted_at: str | None = None,
    ) -> list[str]:
        """Start vLLM (and LMCache) with these knobs. Every PUT /server restarts the server, so a
        restart (``restarted_at``) needs nothing more."""
        spec, knobs = with_offload_choice(host_spec(any_spec), knobs)
        server_knobs, lmcache_knobs = split_knobs(knobs)
        if lmcache_knobs and spec.kv_offload is None:
            raise DeployInputError(
                [f"{', '.join(sorted(lmcache_knobs))}: LMCache knobs need kv_offload on the target"]
            )
        args = host_args(spec, self.render_knobs(server_knobs, spec.server))
        env = offline_env(spec.env, self.offline)
        body: dict[str, Any] = {"server": spec.server, "args": args, "env": env}
        if spec.kv_offload is not None:
            clash = lmcache_port_clash(spec)
            if clash:
                raise DeployInputError([clash])
            # The launcher starts LMCache first and vLLM once its frontend answers, and keeps
            # LMCache's usage statistics off in both.
            body["kv_offload"], connector_args = render_host_kv_offload(
                spec, lmcache_knobs, self.render_lmcache
            )
            args = [*args, *connector_args]
            body["args"] = args
        timeout = (
            LAUNCHER_KV_OFFLOAD_TIMEOUT_SECONDS
            if "kv_offload" in body
            else LAUNCHER_STOP_TIMEOUT_SECONDS
        )
        response = self._call(spec, "PUT", "/server", json=body, timeout=timeout)
        if response.status_code == HTTP_BAD_REQUEST:
            raise DeployInputError([f"the launcher refused the request: {_quoted(response)}"])
        self._expect_ok(response)
        return args

    @override
    def boot_log(self, name: str, namespace: str, any_spec: AnySpec) -> str:
        response = self._call(
            host_spec(any_spec), "GET", "/server/log", params={"tail": str(SIZING_LOG_TAIL_LINES)}
        )
        return response.text if response.status_code == HTTP_OK else ""

    def installed_vllm_version(self, any_spec: AnySpec) -> str | None:
        """The host's vLLM version before it boots (`vllm --version` through the launcher), or
        None when the launcher cannot say: unreachable, no token, or a launcher too old for it."""
        try:
            spec = host_spec(any_spec)
            response = self._call(spec, "GET", "/server/version", params={"server": spec.server})
        except LauncherError, DeployInputError:
            return None
        if response.status_code != HTTP_OK:
            return None
        version = response.json().get("version")
        return str(version) if version else None

    def machine(self, any_spec: AnySpec) -> HostMachine:
        """The host's GPUs, CPU and memory as its launcher reads them (GET /machine)."""
        return self._read_machine(self._call(host_spec(any_spec), "GET", "/machine"))

    def machine_at(self, launcher_url: str, token: str) -> HostMachine:
        """The same, through a launcher no target names yet, with a pasted token (used for this
        one call, never kept): the add form's Add a host."""
        return self._read_machine(self._request(launcher_url, token, "GET", "/machine"))

    def _read_machine(self, response: httpx2.Response) -> HostMachine:
        if response.status_code in (HTTP_UNAUTHORIZED, HTTP_FORBIDDEN):
            raise DeployInputError([REFUSED_TOKEN])
        if response.status_code == HTTP_NOT_FOUND:
            raise DeployInputError(
                [
                    "the launcher is too old to report its machine: "
                    "update servtuner launcher on the host"
                ]
            )
        self._expect_ok(response)
        return HostMachine.model_validate(response.json())

    def check(self, any_spec: AnySpec) -> LauncherCheck:
        """One status call with the token, explained for a person (Check launcher)."""
        spec = host_spec(any_spec)
        try:
            response = self._call(spec, "GET", "/server")
        except DeployInputError as error:
            return LauncherCheck("no_token", "; ".join(error.problems))
        except LauncherError as error:
            return LauncherCheck("unreachable", str(error))
        if response.status_code in (HTTP_UNAUTHORIZED, HTTP_FORBIDDEN):
            return LauncherCheck("refused", REFUSED_TOKEN)
        if response.status_code == HTTP_NOT_FOUND:
            return LauncherCheck("outdated", OUTDATED_LAUNCHER)
        if response.status_code != HTTP_OK:
            return LauncherCheck(
                "error",
                f"the launcher answered {response.status_code}: {_quoted(response)}",
            )
        status: dict[str, Any] = response.json()
        state = str(status.get("state", "unknown"))
        # The launcher names the server it started; one from before SGLang support ran only vLLM.
        server_name = SERVER_NAMES.get(str(status.get("server", "vllm")), "the server")
        return LauncherCheck(
            "ok",
            f"token accepted; {_server_state(server_name, state)}",
            vllm_state=state,
            vllm_args=status.get("args"),
        )

    def running_args(self, any_spec: AnySpec) -> list[str] | None:
        """The args the host's server runs with now, as the launcher reports them (GET /server),
        with every credential redacted; None when nothing runs or the launcher cannot
        say. A run's RunSpec carries them (target.launcher), never the token that read them."""
        check = self.check(any_spec)
        if check.status != "ok" or check.vllm_state != "running" or check.vllm_args is None:
            return None
        try:
            return self.redact_args(check.vllm_args)
        except OSError, subprocess.SubprocessError, ValueError:
            # Args whose credentials could not be taken out go nowhere: as if it could not say.
            logger.warning("could not redact the launcher's args; leaving them out", exc_info=True)
            return None

    @override
    def recent_log(self, name: str, namespace: str, any_spec: AnySpec, tail_lines: int) -> VllmLog:
        spec = host_spec(any_spec)
        response = self._call(spec, "GET", "/server/log", params={"tail": str(tail_lines)})
        self._expect_ok(response)
        return VllmLog(source=f"launcher {spec.launcher_url}", text=response.text)

    @override
    def poll(
        self,
        target_id: str,
        name: str,
        namespace: str,
        any_spec: AnySpec,
        deployment: Mapping[str, Any],
    ) -> Readiness:
        spec = host_spec(any_spec)
        args = list(deployment["args"])
        target = deployed_run_target(name, namespace, spec, deployment)
        server_name = SERVER_NAMES[spec.server]
        response = self._call(spec, "GET", "/server")
        self._expect_ok(response)
        status: dict[str, Any] = response.json()
        state = status.get("state")
        if state == "none":
            return Readiness("failed", "the launcher has started nothing: deploy first")
        if state == "exited":
            exit_code = status.get("exit_code")
            if exit_code == 0:
                return Readiness("failed", f"{server_name} exited cleanly before it was ready")
            log = self._call(spec, "GET", "/server/log", params={"tail": str(LOG_TAIL_LINES)})
            self._expect_ok(log)
            failure = classify_boot_failure(log.text, exit_code, None, server=spec.server)
            state_name = "infeasible" if failure.kind == "infeasible" else "failed"
            return Readiness(state_name, f"{failure.rule}: {failure.message}", failure=failure)
        if state != "running":
            return Readiness("failed", f"{server_name} is {state} on the host")
        if spec.kv_offload is not None and deployed_with_offload(args):
            lmcache = status.get("kv_offload") or {}
            if lmcache.get("state") != "running":
                exit_code = lmcache.get("exit_code")
                return Readiness(
                    "failed",
                    f"LMCache is {lmcache.get('state', 'not started')} on the host"
                    + (f" (exit code {exit_code})" if exit_code is not None else "")
                    + ": its log is GET /server/log?process=kv_offload on the launcher",
                )
        refused = self._lmcache_key_problem(spec, target.get("kv_offload"))
        if refused is not None:
            return Readiness("failed", refused)
        if status.get("args") != args:
            ran = status.get("args")
            reason = f"{server_name} runs other args than rendered: {ran} != {args}"
            return Readiness("failed", reason)
        request: dict[str, Any] = {"target": target}
        if self.prometheus is not None:
            request["prometheus"] = self.prometheus
        view = self.checker.check(request)
        failed = [step.name.value for step in view.result.checks if step.status.value == "failed"]
        if failed:
            return Readiness(
                "pending", f"check-target not passing yet: {', '.join(failed)}", check=view
            )
        return Readiness("ready", "running with the rendered args, check-target ok", check=view)

    def scale_to_zero(self, name: str, namespace: str, spec: AnySpec | None = None) -> None:
        """Free the GPU: stop the host's vLLM."""
        if spec is None:
            raise TypeError("a host target's scale-down needs its spec (the launcher's address)")
        self._expect_ok(
            self._call(host_spec(spec), "DELETE", "/server", timeout=LAUNCHER_STOP_TIMEOUT_SECONDS)
        )

    def teardown(self, name: str, namespace: str, any_spec: AnySpec, **_: Any) -> None:
        self.scale_to_zero(name, namespace, any_spec)

    def _call(self, spec: HostTargetSpec, method: str, path: str, **kwargs: Any) -> httpx2.Response:
        return self._request(spec.launcher_url, self._token(spec), method, path, **kwargs)

    def _request(
        self, launcher_url: str, token: str, method: str, path: str, **kwargs: Any
    ) -> httpx2.Response:
        timeout = kwargs.pop("timeout", LAUNCHER_TIMEOUT_SECONDS)
        with httpx2.Client(
            base_url=launcher_url.rstrip("/"),
            headers={"Authorization": f"Bearer {token}"},
            timeout=httpx2.Timeout(timeout, connect=CONNECT_TIMEOUT_SECONDS),
            follow_redirects=False,  # a redirect could carry the token elsewhere
            transport=self.transport,
        ) as client:
            try:
                return client.request(method, path, **kwargs)
            except httpx2.RequestError as error:
                raise LauncherError(
                    f"the launcher at {launcher_url} is unreachable: {error}"
                ) from None

    def _lmcache_key_problem(
        self, spec: HostTargetSpec, offload: Mapping[str, Any] | None
    ) -> str | None:
        """Why servtuner cannot read the host's LMCache frontend with its copy of the key, when the
        deploy opened it (``offload``, the run target's kv_offload): a key the launcher's file does
        not match, or a port the host's network does not reach. Neither would end a boot, but every
        run would read nothing from LMCache."""
        if offload is None or spec.kv_offload is None or spec.kv_offload.api_key is None:
            return None
        ref = spec.kv_offload.api_key
        key = ((self.store.read(ref.name) if self.store is not None else None) or {}).get(ref.key)
        if not key:
            return f"Secret {ref.name} has no key {ref.key} (lmcache_api_key)"
        endpoint = offload["endpoint"]
        with httpx2.Client(
            headers={"Authorization": f"Bearer {key}"},
            timeout=httpx2.Timeout(LAUNCHER_TIMEOUT_SECONDS, connect=CONNECT_TIMEOUT_SECONDS),
            follow_redirects=False,  # a redirect could carry the key elsewhere
            transport=self.transport,
        ) as client:
            try:
                response = client.get(f"{endpoint}/version")
            except httpx2.RequestError as error:
                return (
                    f"LMCache's frontend at {endpoint} is not reachable from servtuner ({error}):"
                    " the host's firewall must let servtuner and Prometheus reach"
                    " kv_offload.http_port at the vLLM endpoint's host"
                )
        if response.status_code in (401, 403):
            return (
                f"LMCache's frontend at {endpoint} refused servtuner's key"
                f" ({response.status_code}): lmcache_api_key must hold the key in the launcher's"
                " --lmcache-api-key-file"
            )
        if response.status_code != 200:
            return f"LMCache's frontend at {endpoint} answered /version with {response.status_code}"
        return None

    def _token(self, spec: HostTargetSpec) -> str:
        if self.store is None:
            raise LauncherError("no secret store: the launcher token cannot be read")
        if spec.launcher_token is None:
            raise DeployInputError(
                ["set the launcher token first (the server's launcher_token credential)"]
            )
        secret = self.store.read(spec.launcher_token.name) or {}
        token = secret.get(spec.launcher_token.key)
        if not token:
            raise DeployInputError(
                [
                    f"Secret {spec.launcher_token.name} has no key {spec.launcher_token.key} "
                    "(launcher_token)"
                ]
            )
        return token

    @staticmethod
    def _expect_ok(response: httpx2.Response) -> None:
        # Every route the api uses is under /server: a 404 there is a launcher that predates them.
        is_server_route = response.request.url.path.startswith("/server")
        if response.status_code == HTTP_NOT_FOUND and is_server_route:
            raise LauncherError(OUTDATED_LAUNCHER)
        if response.status_code in (HTTP_UNAUTHORIZED, HTTP_FORBIDDEN):
            raise LauncherError(f"{REFUSED_TOKEN}. Edit the server and paste the right one")
        if response.status_code != HTTP_OK:
            raise LauncherError(
                f"the launcher answered {response.status_code}: {_quoted(response)}"
            )


def _quoted(response: httpx2.Response) -> str:
    """The start of the launcher's answer for a message. A launcher never repeats its token, but a
    proxy in front of it may, so what the request sent is taken out before the cut."""
    token = response.request.headers.get("Authorization", "").removeprefix("Bearer ")
    text = response.text.replace(token, REDACTED) if token else response.text
    return redact_secrets(text).strip()[:MAX_QUOTED_CHARACTERS]


def _server_state(server_name: str, state: str) -> str:
    """What the launcher says its server is doing, as a sentence ("vLLM is running"); "none" is a
    launcher that has started nothing yet."""
    if state == "none":
        return f"no {server_name} started yet"
    if state == "exited":
        return f"{server_name} exited on its own"
    return f"{server_name} is {state}"
