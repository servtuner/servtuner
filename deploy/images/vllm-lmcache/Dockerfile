# servtuner-vllm-lmcache: vLLM's own image with LMCache at the version servtuner pins, for a managed vLLM
# with kv_offload (LMCache's server runs as a second process in vLLM's container, so the image carries both).
#
# vLLM's image already carries LMCache: its build installs vLLM's kv_connectors requirements (lmcache >= 0.5.6),
# from before LMCache 0.5.8 was released. servtuner reads LMCache's knobs and flags from 0.5.8, so this upgrades
# it the way vLLM's own connector step installs it: torch, triton and CUDA's Python packages held where vLLM put
# them, wheels only. Everything else stays vLLM's: its FlashInfer kernels, its user (root), its entrypoint.
# The build fails when vLLM, torch or LMCache end up at any other version.
#
# The base is the [vllm] image of deploy/release/images.lock, by digest (images.py check compares the two).
ARG VLLM_IMAGE=docker.io/vllm/vllm-openai:v0.34.0@sha256:cf5b2fdd087eb4f6d261736967cc5cde974bd22ff4df50365f8fa419b6b4c484
FROM ${VLLM_IMAGE}
# The versions servtuner pins: vLLM's (its knob catalog) and LMCache's (servtuner knobs --server lmcache).
ARG VLLM_VERSION=0.34.0
ARG LMCACHE_VERSION=0.5.8
RUN set -eu; \
    held='^(vllm|torch|torchaudio|torchvision|triton|cuda-bindings|cuda-python|cuda-toolkit)=='; \
    uv pip freeze --system | grep -E "$held" > /tmp/held.txt; \
    uv pip install --system --no-cache --no-build -c /tmp/held.txt "lmcache==${LMCACHE_VERSION}"; \
    uv pip freeze --system | grep -E "$held" | diff /tmp/held.txt -; \
    python3 -c 'import importlib.metadata as m, sys; found = (m.version("vllm"), m.version("lmcache")); sys.exit(0 if found == tuple(sys.argv[1:]) else f"vLLM and LMCache are {found}, not {tuple(sys.argv[1:])}")' "$VLLM_VERSION" "$LMCACHE_VERSION"; \
    command -v lmcache vllm python3 bash; \
    rm /tmp/held.txt
