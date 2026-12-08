#!/usr/bin/env bash
# Kubernetes' example DRA driver on a kind cluster, as deploy/kind/README.md ("DRA") describes: it publishes fake
# GPUs (driver and DeviceClass gpu.example.com) and prepares their claims through CDI, so a managed vLLM with
# LMCache in a sidecar (`just e2e-lmcache-placement`) gets its pod's GPU claim allocated and started on kind, which
# has no GPU. Nothing reads the devices: the mock never touches a GPU. kind-up leaves it out, as it does Prometheus.
# Needs kind's containerd with CDI (on by default since containerd 2.0) and Kubernetes 1.34 or later (DRA's v1).
set -euo pipefail

CLUSTER_NAME="${SERVTUNER_KIND_CLUSTER:-kind}"
context="kind-${CLUSTER_NAME}"
# The example driver's chart, pinned: kind-only, never in a release or the images lock.
VERSION=0.5.0
NAMESPACE=dra-example-driver

helm --kube-context "$context" upgrade --install dra-example-driver \
  oci://registry.k8s.io/dra-example-driver/charts/dra-example-driver --version "$VERSION" \
  -n "$NAMESPACE" --create-namespace --wait --timeout 5m
echo "kind-dra: dra-example-driver $VERSION on context $context (DeviceClass gpu.example.com)"
