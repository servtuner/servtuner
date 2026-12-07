FROM golang:1.27.3 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
# The release version (docker-bake.hcl sets it from the tag): openai-mock --version.
ARG SERVTUNER_VERSION=0.0.0-dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${SERVTUNER_VERSION}" -o /openai-mock .

# kind only, never released (docker-bake.hcl's mock-kind, e2e/cluster.py --tuning --tuning-server vllm-lmcache): the mock
# as a managed vLLM with kv_offload, whose container runs the deployer's bash entrypoint: `lmcache server`
# (lmcache_server.go), `python3 -c` for its health check, then `vllm serve`. Slim Debian for bash; the
# released image below stays distroless, and stays the default target by being last.
FROM docker.io/library/debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS kind
COPY --from=build /openai-mock /openai-mock
COPY --from=build /openai-mock /usr/local/bin/vllm
COPY --from=build /openai-mock /usr/local/bin/python3
COPY --from=build /openai-mock /usr/local/bin/lmcache
# distroless's nonroot user
USER 65532:65532
EXPOSE 8000
ENTRYPOINT ["/openai-mock"]

FROM gcr.io/distroless/static:nonroot
COPY --from=build /openai-mock /openai-mock
# The same binary as `vllm serve ...`: it emulates vLLM when invoked under that name (vllm.go), so a managed
# target can run this image on kind.
COPY --from=build /openai-mock /usr/local/bin/vllm
# And as `python3 -m sglang.launch_server ...`: a managed SGLang (sglang_serve.go).
COPY --from=build /openai-mock /usr/local/bin/python3
# And as `lmcache server ...`: LMCache's server in a sidecar beside the mock as vLLM (lmcache_server.go).
COPY --from=build /openai-mock /usr/local/bin/lmcache
USER nonroot:nonroot
EXPOSE 8000
ENTRYPOINT ["/openai-mock"]
