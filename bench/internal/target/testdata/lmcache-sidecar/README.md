# LMCache in a sidecar container: recordings

Recorded live for #380 with vLLM 0.34.0 and LMCache 0.5.8 on one RTX 3070 (WSL2), model
Qwen/Qwen2.5-0.5B-Instruct. vLLM ran from vLLM's image with LMCache installed
(`deploy/images/vllm-lmcache`), LMCache from its own image `lmcache/standalone:v0.5.8`. The two containers
modelled one pod in Docker: they joined a pause container's network and IPC namespaces (so they shared
`/dev/shm`), each was given the GPU, and LMCache's ran as root like vLLM's. The GPU host cannot run the
NVIDIA DRA driver, so no Kubernetes pod was run.

LMCache's API answers the same in both layouts: nothing in these bodies says LMCache runs in its own
container. The placement has to come from the pod spec (#384). `/version` and `/config/adapters` were
identical to the in-container recordings, so they are not repeated here: see `../lmcache/version.json` and
`../lmcache/config-adapters.json`.

- `pod.yaml`: that layout written as a pod (one `ResourceClaimTemplate` on `gpu.nvidia.com` named by both
  containers, LMCache as a native sidecar with a `/healthcheck` startup probe, one memory `emptyDir` at
  `/dev/shm` in both, the same uid in both). It was never applied to a cluster.
- `lmcache-driven/`: LMCache's frontend with `lmcache_driven` transfer after about 40 requests (prompts
  stored, pushed out of vLLM's KV cache, loaded back): `config.json` (`GET /config`), `status.json`
  (`GET /status`), `metrics.txt` (`GET /metrics`), and each container's command line as Docker recorded it
  (`vllm-command.json`, `lmcache-command.json`). Instance ids zeroed.
- `engine-driven-cpu/`: the same with `engine_driven` inline transfer and no GPU in LMCache's container
  (`--supported-transfer-mode engine_driven`, `lmcache.mp.mp_transfer_mode: engine_driven`).
- `logs/`: log lines for the api's boot classifier tests (`api/src/servtuner_api/deployer/boot.py`) and for
  restart handling, ANSI colours removed, GPU UUID zeroed:
  - `fd-channel-missing.txt`: the containers share no `/dev/shm`.
  - `uid-mismatch-store.txt`: they share it but run as different users; registration works, every store fails
    on CUDA's interprocess event.
  - `server-without-gpu.txt`: LMCache's container cannot see vLLM's GPU; vLLM waits out
    `lmcache.mp.mq_timeout`.
  - `isolated-ipc.txt`: `--isolated-ipc` with vLLM 0.34's KV cache.
  - `shm-pool-illegal-address.txt`, `shm-too-small-fallback.txt`: `engine_driven` with LMCache's
    shared-memory pool, with and without the shared `/dev/shm`.
  - `restarts.txt`: vLLM's connector when LMCache's container restarts, and LMCache when vLLM's does.
  - `dra-claim-unallocatable.txt`: the DRA driver's kubelet plugin on a node it cannot use, and the pod
    event of a claim that cannot be allocated.

No ResourceSlice or working DeviceClass could be captured (the driver never published a slice here), so the
cluster capability check (#383) needs a hand-written fixture from the driver's docs, or one recorded on a
native Linux GPU node.
