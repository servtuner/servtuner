# Prometheus (community chart)

For clusters that run the community `prometheus` chart. The kind dev cluster runs kube-prometheus-stack
instead (deploy/kind/README.md, "Prometheus"); there the same job definitions go into the
`servtuner-additional-scrape-configs` Secret, and managed targets get PodMonitors (`tuning.monitor: podmonitor`).

`servtuner-targets.values.yaml` adds the `servtuner-targets` job to the community
`prometheus` chart through `extraScrapeConfigs`:

- 5s interval, 4s timeout, for targets under test only. The global interval is untouched.
- A pod opts in with the label `servtuner.dev/scrape=true`; remove the label to drop it back to the normal interval.
- Optional annotations `servtuner.dev/metrics-port`, `servtuner.dev/metrics-path`, `servtuner.dev/metrics-scheme`.
- `metric_relabel_configs` keep only `vllm:*`, `sglang:*`, `bifrost_*`, `http_request*`, `http_response*`, `litellm_*` and the mock's `openai_mock_*`.
- `servtuner-targets-lmcache` scrapes an LMCache server beside vLLM in the same pod on the port the pod's
  `servtuner.dev/lmcache-metrics-port` annotation names (its frontend's `--http-port`). Its series take the job
  name `servtuner-targets` and the pod's namespace and pod, so servtuner's `lmcache` catalog finds them with
  the run's selector. LMCache's `cache_salt` label is kept: it tells tenants' series apart, so dropping it would
  make duplicate series; the catalog sums it away. A frontend with a key needs `authorization` on the job.
  Only this job keeps `lmcache_mp_*`, so annotate the pod with `servtuner.dev/metrics-port` too: without it,
  `servtuner-targets` scrapes every declared port, the sidecar's included, and drops LMCache's series.
- The pod label and annotations are `servtuner.dev/...`, which Prometheus sees as
  `__meta_kubernetes_pod_label_servtuner_dev_*` and `__meta_kubernetes_pod_annotation_servtuner_dev_*`.
- servtuner's catalogs select `job="servtuner-targets"`. A pod that is also annotated `prometheus.io/scrape` is scraped twice by distinct jobs, which is harmless.

Authenticated targets (LiteLLM key, Bifrost basic auth) need one job per target type; see the comments in the file.

`servtuner-cadvisor.values.yaml` adds a 15s cAdvisor job for the `servtuner*` namespaces only,
with the kubelet's TLS verified (no `insecure_skip_verify`). It mounts the kubelet's
serving CA from the ConfigMap `servtuner-kubelet-ca`; on `kind`, create it with
`deploy/kind/kubelet-ca.sh` before upgrading.

`extraScrapeConfigs` is a single string. Applying either file alone replaces the
jobs already in it, so merge them with your existing jobs.

This changes Prometheus configuration. Review it and apply it yourself; nothing here is applied automatically.
With the Prometheus Operator, use ServiceMonitors with `interval: 5s` instead.
