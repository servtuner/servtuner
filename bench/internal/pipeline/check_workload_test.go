package pipeline

import (
	"context"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/tlstest"
)

// checkInCluster checks a vLLM target in namespace llm whose pods carry app=vllm, with the
// given cluster behind the Kubernetes client and a Prometheus that has vLLM but no DCGM series.
func checkInCluster(t *testing.T, kube kubernetes.Interface) spec.CheckTargetResult {
	t.Helper()
	server := tlstest.NewPlainServer(t, fakeOpenAI("tiny"))
	secretsDir := t.TempDir()
	writeSecret(t, secretsDir, "vllm-key", "token", []byte(checkKey))
	target := fmt.Sprintf(`{"type": "vllm", "endpoint": %q, "model": "tiny",
		"auth": {"secretRef": {"name": "vllm-key", "key": "token"}},
		"workload": {"namespace": "llm", "selector": {"app": "vllm"}},
		"tls": {"enabled": false}}`, server.URL+"/v1")
	request := checkRequest(t, fmt.Sprintf(`{"target": %s, "prometheus": {"url": %q, "tls": {"enabled": false}}}`, target, fakePrometheus(t, false)))
	options := CheckOptions{SecretsDir: secretsDir, KubeClient: func() (kubernetes.Interface, string, error) { return kube, "", nil }}
	return CheckTarget(context.Background(), options, request)
}

// Kubernetes refusing to list the pods is a permission to grant, so the check names the chart
// value rather than the selector, and the Prometheus step, which selects by those pods, is skipped.
func TestCheckTargetNamesTheRBACValueWhenPodsAreForbidden(t *testing.T) {
	kube := fake.NewSimpleClientset()
	kube.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", fmt.Errorf("RBAC"))
	})
	result := checkInCluster(t, kube)
	workload := checkNamed(t, result, spec.CheckNameWorkload)
	if workload.Status != spec.CheckStepStatusFailed || !strings.Contains(workload.Message, "rbac.bench.targetNamespaces") || strings.Contains(workload.Message, "matches no pods") {
		t.Errorf("workload = %+v", workload)
	}
	if metrics := checkNamed(t, result, spec.CheckNameMetrics); metrics.Status != spec.CheckStepStatusSkipped || !strings.Contains(metrics.Message, "workload check failed") {
		t.Errorf("metrics = %+v", metrics)
	}
}

// A vLLM whose pods request no GPU (a CPU build, or the mock) expects no DCGM series.
func TestCheckTargetSkipsGPUMetricsWhenThePodsRequestNoGPU(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "vllm-0", Namespace: "llm", Labels: map[string]string{"app": "vllm"}},
		Spec:       corev1.PodSpec{NodeName: "cpu-node", Containers: []corev1.Container{{Name: "vllm", Image: "vllm:cpu"}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "cpu-node"}}
	result := checkInCluster(t, fake.NewSimpleClientset(pod, node))
	if gpu := checkNamed(t, result, spec.CheckNameGpuMetrics); gpu.Status != spec.CheckStepStatusSkipped || !strings.Contains(gpu.Message, "request no GPU") {
		t.Errorf("gpu = %+v", gpu)
	}
}

// Pods listed, but the nodes they run on refused: the snapshot is partial, and the pods are there,
// so nothing asks for the namespace's pod permission.
func TestCheckTargetFindsThePodsWhenOnlyTheirNodesAreForbidden(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "vllm-0", Namespace: "llm", Labels: map[string]string{"app": "vllm"}},
		Spec:       corev1.PodSpec{NodeName: "gpu-node", Containers: []corev1.Container{{Name: "vllm", Image: "vllm:1"}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	kube := fake.NewSimpleClientset(pod)
	kube.PrependReactor("get", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, "gpu-node", fmt.Errorf("RBAC"))
	})
	workload := checkNamed(t, checkInCluster(t, kube), spec.CheckNameWorkload)
	if strings.Contains(workload.Message, "rbac.bench") {
		t.Errorf("workload = %+v", workload)
	}
}

// A pod that claims its GPU through DRA (LMCache's sidecar placement) may be a GPU server.
func TestCheckTargetLooksForGPUMetricsWhenThePodClaimsADevice(t *testing.T) {
	claim := "gpu"
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "vllm-0", Namespace: "llm", Labels: map[string]string{"app": "vllm"}},
		Spec: corev1.PodSpec{
			NodeName:       "gpu-node",
			ResourceClaims: []corev1.PodResourceClaim{{Name: claim}},
			Containers:     []corev1.Container{{Name: "vllm", Image: "vllm:1", Resources: corev1.ResourceRequirements{Claims: []corev1.ResourceClaim{{Name: claim}}}}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "gpu-node"}}
	if gpu := checkNamed(t, checkInCluster(t, fake.NewSimpleClientset(pod, node)), spec.CheckNameGpuMetrics); gpu.Status == spec.CheckStepStatusSkipped {
		t.Errorf("gpu = %+v", gpu)
	}
}
