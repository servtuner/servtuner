#!/usr/bin/env bash
# kube-prometheus-stack on a kind cluster `just kind-up` made, as deploy/kind/README.md ("Prometheus")
# describes: the managed-server e2e (`just e2e-managed-ui`, `e2e/cluster.py --tuning`) deploys PodMonitors,
# which need the Prometheus Operator. kind-up leaves it out, since the CI jobs deploy none.
# The off-cluster scrape jobs' Secret is created empty when absent; fill it with your own jobs if you have any.
set -euo pipefail

CLUSTER_NAME="${SERVTUNER_KIND_CLUSTER:-kind}"
context="kind-${CLUSTER_NAME}"
here="$(cd "$(dirname "$0")" && pwd)"
# The chart version is the helmfile's pin, read from where it is defined.
version="$(awk '/^versions:/ {inside = 1; next} /^[^ #]/ {inside = 0} inside && $1 == "prometheus:" {print $2}' "$here/../helmfile/env/common.yaml")"
[ -n "$version" ] || { echo "kind-prometheus: no kube-prometheus-stack version in deploy/helmfile/env/common.yaml" >&2; exit 1; }

kube() { kubectl --context "$context" "$@"; }
kube get namespace monitoring >/dev/null 2>&1 || kube create namespace monitoring
KUBE_CONTEXT="$context" "$here/kubelet-ca.sh" "${CLUSTER_NAME}-control-plane" monitoring
if ! kube -n monitoring get secret servtuner-additional-scrape-configs >/dev/null 2>&1; then
  kube -n monitoring create secret generic servtuner-additional-scrape-configs --from-literal=scrape-configs.yaml='[]'
fi
helm --kube-context "$context" upgrade --install kube-prometheus-stack \
  oci://ghcr.io/prometheus-community/charts/kube-prometheus-stack --version "$version" \
  -n monitoring -f "$here/kube-prometheus-stack.values.yaml" --wait --timeout 10m
echo "kind-prometheus: kube-prometheus-stack $version on context $context"
