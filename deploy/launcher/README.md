# servtuner launcher as a service

`servtuner launcher` runs on a GPU host outside Kubernetes and starts and stops
`vllm serve` for the api.

It runs SGLang too when `sglang` (`--sglang`) names the Python of SGLang's virtualenv:
`PUT /server` says which server to start (`{"server": "vllm"|"sglang", "args", "env"}`), and
`GET /server/version?server=sglang` reads the installed SGLang's version. SGLang reads no API key from
its environment, so the launcher writes the key to `sglang-api-key.yaml` (0600) in `log_dir` and passes
it as `--config`: the key is never in the process's argv.

It runs an LMCache server beside vLLM when `lmcache` (`--lmcache`) names the `lmcache` executable (installed
in vLLM's environment: vLLM first, then LMCache). A `kv_offload` in `PUT /server`
(`{"server": "vllm", "args", "env", "kv_offload": {"args", "env"}}`) starts `lmcache server <args>` first, waits
until its frontend answers `/healthcheck` (from its `--http-host` and `--http-port`), then starts vLLM. The pair
starts and stops together: a new `PUT`, a `DELETE`, or a vLLM that fails to start stops both, and a vLLM that
exits, during boot or later, stops LMCache too (`GET /server` then shows vLLM `exited` and `kv_offload`
`stopped`). An LMCache that exits does not stop vLLM: vLLM keeps serving without the offload tier and
reconnects when an LMCache answers again, so `GET /server` only reports `kv_offload` as `exited`. The launcher
never restarts LMCache alone; a new `PUT`, which restarts both, brings the tier back. `GET /server`
shows LMCache under `kv_offload`, and `GET /server/log?process=kv_offload` reads its log (`lmcache.log` in
`log_dir`). LMCache's anonymous usage statistics are always off (`DO_NOT_TRACK=1`). LMCache's flags are
allowlisted, spelled in full: where it listens, the memory tier, eviction,
chunking, transfer and worker settings. Storage adapters, paths, keys, plugins, scripts and load policies are
refused, as are abbreviations, which argparse would accept; the only variable a request may set is
`LMCACHE_LOG_LEVEL`. A memory tier (`--l1-size-gb`) larger than the host's available memory is refused, and so is
a frontend port another process already answers on. A request's `disk_tier_gb` gives LMCache a disk tier of that
many GiB (its `fs_native` adapter, capped, with LRU eviction) in `servtuner-lmcache-disk` under `lmcache_disk_dir`
(`--lmcache-disk-dir`, the log dir by default). The launcher names that directory, empties it at every start and removes
it when LMCache stops, so a request never names a path and no cache outlives its server. A tier larger than its
filesystem, or than the space free there once the old tier is gone, is refused. A `lmcache_disk_dir` must exist and be
writable by the launcher's user (the system unit's `StateDirectory`, the default log dir, is). Starts are serialised, and a `DELETE` cancels a start still
waiting for LMCache. `lmcache_api_key_file` (`--lmcache-api-key-file`, or the `lmcache-api-key` credential under
systemd) gives its frontend a key, passed as `--api-key-file`. LMCache's key guards the request port vLLM's
connector talks to as well, so the launcher points vLLM's `LMCACHE_API_KEY_FILE` at the same file; a request
may not set that variable. Without a key the frontend listens on loopback only
(`--http-host` 127.0.0.1, localhost or ::1): it answers its configuration, status and admin routes to whoever
reaches it. With a key it may listen on the host's network (`--http-host 0.0.0.0`), which servtuner asks for at the next deploy
once it has a copy of the key (the managed target's `lmcache_api_key` credential). Every route but `/` and
`/healthcheck` then needs the key, admin routes included. servtuner reaches the frontend at the vLLM endpoint's host
and `kv_offload.http_port` (8080 by default), so the host's firewall must open that port to servtuner and
Prometheus; readiness reads the frontend with the key and fails on a key the launcher's file does not match. The
frontend is plain HTTP, as the vLLM endpoint is: the key crosses the network unencrypted, so keep both on a trusted
network or behind a mesh that encrypts. Prometheus scrapes LMCache's metrics with the key as a bearer token. The
launcher polls a frontend on every address over loopback.

Two systemd units keep it running: it starts at boot, restarts if it fails,
and logs to the journal. A stop (or a reboot) stops vLLM first, so the GPU is
freed.

| Unit | For | Config | Secrets |
|---|---|---|---|
| `servtuner-launcher-system.service` | a bare-metal host: a system service, user `servtuner` | `/etc/servtuner/launcher.yaml` | systemd credentials (`LoadCredential=`) |
| `servtuner-launcher.service` | a workstation or WSL2: a user service | `~/.config/servtuner/launcher.yaml` | files in `~/servtuner-launcher` |

## Before tuning: GPU kernels

vLLM's FlashInfer kernels must be installed on the host, or buildable there. FlashInfer downloads most of
them, but builds some on first use (fp8 KV cache prefill, for one), which needs a CUDA toolkit (`nvcc`) and
`ninja`. Install the prebuilt kernels for the host's GPU with `vllm download-kernels` (the command vLLM's own
warning names), or the `flashinfer-cubin` and per-GPU `flashinfer-jit-cache` wheels as INSTALL.md's "GPU
kernels" shows, or install a CUDA toolkit and
`ninja`. Otherwise a tuning session marks the configurations that need a built kernel infeasible. Without
internet access, see INSTALL.md, "GPU kernels (FlashInfer)".

## The config file

`launcher.yaml` here is a commented example. Every key matches a flag
(`listen`, `tls`, `client_auth`, `tls_cert_file`, `tls_key_file`, `tls_client_ca_file`, `token_file`,
`api_key_file`, `vllm`, `sglang`, `lmcache`, `lmcache_api_key_file`, `lmcache_disk_dir`, `log_dir`), and a flag on the
command line wins.
Unknown keys are refused. The launcher reads the first of:

1. `--config <file>`,
2. `$SERVTUNER_LAUNCHER_CONFIG`,
3. `$XDG_CONFIG_HOME/servtuner/launcher.yaml` (`~/.config/servtuner/launcher.yaml`
   when unset),
4. `/etc/servtuner/launcher.yaml`.

A file named by 1 or 2 must exist; 3 and 4 are skipped when absent. The
config never holds a secret, only the files that do. Under systemd, leave
`token_file` and `api_key_file` unset and give the unit
`LoadCredential=launcher-token:...` (and `vllm-api-key:...`): they default to
`$CREDENTIALS_DIRECTORY`, a directory only that service can read, which
systemd creates at start and removes at stop. (`$XDG_RUNTIME_DIR` is not used
for the config: it is a tmpfs that is emptied at logout and reboot, and a
system service has none.)

## Install as a system service (bare metal)

```
sudo useradd --system --create-home --home-dir /var/lib/servtuner-launcher servtuner
sudo usermod -aG video,render servtuner        # GPU device access, as your distribution names it
sudo install -m 0755 servtuner /usr/local/bin/servtuner
sudo install -d -m 0750 -o root -g servtuner /etc/servtuner
sudo install -m 0640 -o root -g servtuner launcher.yaml /etc/servtuner/launcher.yaml   # then edit vllm: and listen:
sudo install -m 0600 /dev/stdin /etc/servtuner/launcher-token  <<< "<the launcher token>"
sudo install -m 0644 servtuner-launcher-system.service /etc/systemd/system/servtuner-launcher.service
sudo systemctl daemon-reload && sudo systemctl enable --now servtuner-launcher
```

For vLLM's API key, put it in `/etc/servtuner/vllm-api-key` (0600) and
uncomment its `LoadCredential=` line. Logs: `journalctl -u servtuner-launcher -f`;
The server's own log is `/var/lib/servtuner-launcher/server.log`, which the api's log
panel reads.

## Install as a user service (a workstation, WSL2)

1. Put the files in `~/servtuner-launcher` (each secret file 0600, one line):

   ```
   ~/servtuner-launcher/servtuner      # the servtuner binary (linux/amd64)
   ~/servtuner-launcher/token          # the launcher's bearer token (the api's launcher token Secret)
   ~/servtuner-launcher/vllm-api-key   # vLLM's API key (the api's vLLM key Secret)
   ```

2. Write the config, from the example (`token_file`, `api_key_file` and `log_dir`
   under `~/servtuner-launcher`; `vllm` the full path when it is in a virtualenv):

   ```
   mkdir -p ~/.config/servtuner && cp launcher.yaml ~/.config/servtuner/launcher.yaml
   ```

3. Install and start the unit:

   ```
   mkdir -p ~/.config/systemd/user
   cp servtuner-launcher.service ~/.config/systemd/user/
   systemctl --user daemon-reload
   systemctl --user enable --now servtuner-launcher
   ```

4. Keep it running without a login session: `sudo loginctl enable-linger $USER`.

5. Check it: `systemctl --user status servtuner-launcher`, and its log with
   `journalctl --user -u servtuner-launcher -f` (vLLM's own log stays in
   `~/servtuner-launcher/server.log`, which the api's log panel reads).

## WSL2

- systemd must be on: `/etc/wsl.conf` has `[boot]` `systemd=true` (then
  `wsl --shutdown` from Windows once).
- WSL starts when Windows logs in or when something opens it, not at Windows
  boot: start it with a Task Scheduler task running `wsl.exe -d <distro>
  --exec /bin/true` at log on if the host must come back unattended.
- The launcher and vLLM listen inside WSL; reach them from the LAN through a
  Windows port proxy to `127.0.0.1`, which WSL's localhost forwarding carries
  into WSL. **Each proxy must forward to a different port than it listens on:**
  WSL forwards a Linux listener by opening the same port on Windows'
  `127.0.0.1`, which it cannot do while the proxy holds that port on
  `0.0.0.0`. A launcher restarted after its proxy existed was unreachable
  until it moved. The rule is about proxies to `127.0.0.1`: a proxy to WSL's
  own address, like LMCache's frontend's below, bypasses that forwarding and
  keeps the same port. So in the config:

  ```
  listen: 127.0.0.1:9124   # the proxy listens on 9123 and forwards here
  ```

  and, in an administrator PowerShell:

  ```
  netsh interface portproxy add v4tov4 listenport=9123 listenaddress=0.0.0.0 connectport=9124 connectaddress=127.0.0.1
  netsh interface portproxy add v4tov4 listenport=8080 listenaddress=0.0.0.0 connectport=8000 connectaddress=127.0.0.1
  ```

  servtuner's managed target then uses port 9123 for the launcher and 8080 for
  vLLM's endpoint. Allow both in the Windows firewall. Mirrored networking
  (`networkingMode=mirrored` in `.wslconfig`) removes the proxies instead.
- With LMCache and its key (`kv_offload` with `lmcache_api_key`), servtuner
  and Prometheus also read LMCache's frontend at the vLLM endpoint's host and
  the target's `kv_offload.http_port`, so that port needs a proxy and a
  firewall rule too. LMCache listens on that same port inside WSL, so its
  proxy forwards to WSL's own address rather than `127.0.0.1`. Pick an
  `http_port` no other proxy listens on: the default, 8080, is vLLM's proxy
  above. In an administrator PowerShell, with `<http_port>` the target's
  `kv_offload.http_port` and `<WSL IP>` the first address `wsl hostname -I`
  prints:

  ```
  netsh interface portproxy add v4tov4 listenport=<http_port> listenaddress=0.0.0.0 connectport=<http_port> connectaddress=<WSL IP>
  New-NetFirewallRule -DisplayName "LMCache frontend" -Direction Inbound -Protocol TCP -LocalPort <http_port> -Action Allow
  ```

  WSL's address changes when WSL restarts; re-point the proxy after each
  restart. The same Task Scheduler task can run it, with "Run with highest
  privileges" checked, since `netsh interface portproxy` needs an
  administrator:

  ```
  $wsl = (wsl hostname -I).Trim().Split(" ")[0]
  netsh interface portproxy set v4tov4 listenport=<http_port> listenaddress=0.0.0.0 connectport=<http_port> connectaddress=$wsl
  ```

  Without the proxy or the rule, the target's readiness fails with "LMCache's
  frontend at ... is not reachable from servtuner".

## TLS

The launcher serves plain HTTP with `tls: false` (`--tls=false`), and TLS with
`tls: true` plus its own certificate: `tls_cert_file` and `tls_key_file`
(`--tls-cert-file`, `--tls-key-file`). With TLS, `client_auth` (`--client-auth`)
sets client certificates: `none`, `optional` (a certificate that is sent is
verified against `tls_client_ca_file`) or `required`. servtuner's api presents
no client certificate to launchers yet, so use `none`, or `optional` if other
clients have one; `required` would refuse the api. There is no skip-verify on
the api side.

servtuner 0.1's `tls_mode` was replaced: `platform` is `tls: false`, and `tls`
is `tls: true` with `client_auth: none`.
