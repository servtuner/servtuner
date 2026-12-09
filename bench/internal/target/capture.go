package target

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/servtuner/servtuner/bench/internal/spec"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// NoClusterReason is recorded when no Kubernetes client is available, which is
// the normal case for a subprocess run (bench/CLAUDE.md, "Snapshot").
const NoClusterReason = "no cluster reachable: not running in a cluster and no kubeconfig was given"

// NewKubeClient returns the read-only client for the snapshot, or nil and the
// reason it was skipped. It uses the in-cluster config when bench runs in a
// pod, else the kubeconfig the caller names. It never reads KUBECONFIG or
// ~/.kube/config on its own: a user's kubeconfig points wherever that user
// last worked, and the snapshot must read only the cluster the caller chose.
// A kubeconfig that was named but cannot be used is an error, not a skip.
func NewKubeClient(kubeconfigPath string) (kubernetes.Interface, string, error) {
	config, err := rest.InClusterConfig()
	switch {
	case err == nil:
	case errors.Is(err, rest.ErrNotInCluster) && kubeconfigPath == "":
		return nil, NoClusterReason, nil
	case errors.Is(err, rest.ErrNotInCluster):
		config, err = clientcmd.BuildConfigFromFlags("", kubeconfigPath)
		if err != nil {
			return nil, "", fmt.Errorf("load kubeconfig %s: %w", kubeconfigPath, err)
		}
	default:
		return nil, "", fmt.Errorf("load in-cluster config: %w", err)
	}
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, "", fmt.Errorf("build kubernetes client: %w", err)
	}
	return client, "", nil
}

// TargetRef is one workload to capture: the RunSpec's target, or one of its
// upstreams.
type TargetRef struct {
	Adapter TargetAdapter
	// Selector names the Kubernetes workload; nil when the RunSpec gives none.
	Selector *spec.WorkloadSelector
	// Endpoint is where Info reaches the server; nil skips Info (for example an
	// upstream, which the router reaches and bench may not).
	Endpoint *Endpoint
	// KVOffload is the KV offload layer's frontend (target.kv_offload), read
	// into target_info.kv_offload.server; nil when the RunSpec names none.
	KVOffload *Endpoint
	// Launcher is the server's args as its launcher reported them, for a
	// target outside Kubernetes (target.launcher); nil when the RunSpec has none.
	Launcher *spec.LauncherServer
}

// Request describes one snapshot.
type Request struct {
	// Phase is pre or post (target/snapshot-pre.json, snapshot-post.json).
	Phase spec.SnapshotPhase
	// Kube is the read-only client from NewKubeClient; nil skips the Kubernetes part.
	Kube      kubernetes.Interface
	Target    TargetRef
	Upstreams []TargetRef
	// Now is the clock; the caller passes the run's clock source.
	Now func() time.Time
}

// Result is everything one snapshot produced. The caller (the pipeline) writes
// the files; this package returns the documents.
type Result struct {
	// Snapshot is the document of target/snapshot-<phase>.json.
	Snapshot spec.TargetSnapshot
	// Knobs are the captured values of the RunSpec's knobs, by knob name. A knob
	// two workloads disagree on, or that could not be read, is absent.
	Knobs Knobs
	// ConfigDocuments are the redacted files for target/config/, keyed by file
	// name; upstream documents are prefixed "upstream-<index>-".
	ConfigDocuments map[string][]byte
	// KubeSkipReason is non-empty when the Kubernetes part was skipped.
	KubeSkipReason string
	// Problems lists what could not be read, one entry each. They never contain
	// secrets: errors name the path and status, not bodies or headers.
	Problems []string
	// ForbiddenNamespaces are the namespaces whose pods Kubernetes refused to
	// list (RBAC): a permission to grant, not a selector to fix.
	ForbiddenNamespaces []string
}

// Capture takes one snapshot of the target and its upstreams. It does not fail
// on a partial read: a workload that cannot be read is recorded with what was
// read, and the reason goes to Result.Problems.
func Capture(ctx context.Context, request Request) Result {
	result := Result{
		Snapshot:        spec.TargetSnapshot{Phase: request.Phase},
		ConfigDocuments: map[string][]byte{},
	}
	if request.Now == nil {
		request.Now = time.Now
	}
	if request.Kube == nil {
		result.KubeSkipReason = NoClusterReason
	}
	var knobSets []Knobs

	targetWorkload, knobs := captureWorkload(ctx, request, request.Target, spec.WorkloadRoleTarget, nil, "", &result)
	result.Snapshot.Workloads = append(result.Snapshot.Workloads, targetWorkload)
	knobSets = append(knobSets, knobs)
	for index, upstream := range request.Upstreams {
		upstreamIndex := index
		workload, knobs := captureWorkload(ctx, request, upstream, spec.WorkloadRoleUpstream, &upstreamIndex, "upstream-"+strconv.Itoa(index)+"-", &result)
		result.Snapshot.Workloads = append(result.Snapshot.Workloads, workload)
		knobSets = append(knobSets, knobs)
	}

	result.Knobs = agreedKnobs(knobSets)
	result.Snapshot.CapturedAt = spec.UtcTimestamp(request.Now().UTC().Format(time.RFC3339Nano))
	return result
}

func captureWorkload(ctx context.Context, request Request, ref TargetRef, role spec.WorkloadRole, upstreamIndex *int, documentPrefix string, result *Result) (spec.Workload_2, Knobs) {
	workload := spec.Workload_2{
		Role:          role,
		UpstreamIndex: upstreamIndex,
		TargetType:    ref.Adapter.Type(),
		Pods:          []spec.Pod{},
	}
	label := string(role)
	if upstreamIndex != nil {
		label += " " + strconv.Itoa(*upstreamIndex)
	}

	if request.Kube != nil && ref.Selector != nil {
		read, err := ref.Adapter.Snapshot(ctx, request.Kube, *ref.Selector)
		read.Role, read.UpstreamIndex = role, upstreamIndex
		workload = read
		if err != nil {
			result.Problems = append(result.Problems, fmt.Sprintf("%s workload: %v", label, err))
			if apierrors.IsForbidden(err) {
				result.ForbiddenNamespaces = append(result.ForbiddenNamespaces, ref.Selector.Namespace)
			}
		}
	} else if request.Kube != nil {
		result.Problems = append(result.Problems, label+" workload: the RunSpec names no workload selector, so Kubernetes facts were not captured")
	}

	if ref.Launcher != nil && len(workload.Pods) == 0 {
		// Redacted again here, as a pod's args are: the bundle never holds a secret,
		// whoever wrote the RunSpec.
		workload.Launcher = &spec.LauncherServer{Args: RedactArgs(ref.Launcher.Args)}
	}
	knobs := ref.Adapter.KnobsFromWorkload(workload)
	if ref.Endpoint != nil {
		info, err := ref.Adapter.Info(ctx, *ref.Endpoint)
		if err != nil {
			result.Problems = append(result.Problems, fmt.Sprintf("%s info: %v", label, err))
		}
		if info.TargetInfo.Version != nil || info.TargetInfo.Models != nil || info.TargetInfo.CacheConfig != nil || info.TargetInfo.KvOffload != nil {
			targetInfo := info.TargetInfo
			workload.TargetInfo = &targetInfo
		}
		knobs = overlayKnobs(knobs, info.Knobs)
		for name, document := range info.ConfigDocuments {
			result.ConfigDocuments[documentPrefix+name] = document
		}
	}
	if ref.Adapter.Type() == spec.TargetTypeVllm {
		if offload := kvOffload(ctx, workload, ref, role, label, result); offload != nil {
			if workload.TargetInfo == nil {
				workload.TargetInfo = &spec.TargetInfo{}
			}
			workload.TargetInfo.KvOffload = offload
		} else if workload.TargetInfo != nil {
			workload.TargetInfo.KvOffload = nil
		}
	}
	return workload, knobs
}

// kvOffload is a vLLM workload's target_info.kv_offload: the connector from its
// container args, else from /server_info (already in the workload's
// target_info), and for the target the server behind it from the frontend the
// RunSpec names. An upstream cannot name a frontend, so its connector says only
// that the server was not read.
func kvOffload(ctx context.Context, workload spec.Workload_2, ref TargetRef, role spec.WorkloadRole, label string, result *Result) *spec.KvOffloadInfo {
	offload := kvOffloadFromWorkload(workload)
	if offload == nil && workload.TargetInfo != nil {
		offload = workload.TargetInfo.KvOffload
	}
	if offload != nil && offload.Type == spec.KvOffloadKindLmcache {
		offload.Placement = lmcachePlacement(workload)
	}
	if role != spec.WorkloadRoleTarget {
		if offload != nil && offload.ServerAbsentReason != nil {
			reason := kvOffloadUpstreamReason
			offload.ServerAbsentReason = &reason
		}
		return offload
	}
	if ref.KVOffload == nil {
		return offload
	}
	if offload == nil {
		// Neither container args nor /server_info to read (a server outside
		// Kubernetes, not in dev mode): the RunSpec still says an LMCache server
		// is there.
		offload = &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Placement: lmcachePlacement(workload)}
	}
	if offload.Type != spec.KvOffloadKindLmcache {
		result.Problems = append(result.Problems, fmt.Sprintf("%s kv_offload: target.kv_offload names an LMCache frontend, but vLLM runs the %s connector, so it was not read", label, offload.Connector.Name))
		return offload
	}
	server, err := FetchKVOffloadServer(ctx, *ref.KVOffload)
	if err != nil {
		result.Problems = append(result.Problems, fmt.Sprintf("%s kv_offload: %v", label, err))
	}
	if server != nil {
		offload.Server, offload.ServerAbsentReason = server, nil
	} else {
		reason := kvOffloadServerProblem(err)
		offload.ServerAbsentReason = &reason
	}
	return offload
}

// lmcachePlacement is where the workload's LMCache server runs, from the
// container of each pod that runs it, when every pod has one and they agree;
// nil otherwise.
func lmcachePlacement(workload spec.Workload_2) *spec.KvOffloadPlacement {
	var placement *spec.KvOffloadPlacement
	for _, pod := range CommandLinePods(workload) {
		index := slices.IndexFunc(pod.Containers, func(container spec.Container) bool { return container.LmcacheServer != nil })
		if index < 0 {
			return nil
		}
		found := pod.Containers[index].LmcacheServer.Placement
		if placement != nil && *placement != found {
			return nil
		}
		placement = &found
	}
	return placement
}

// kvOffloadUpstreamReason is server_absent_reason for an upstream's LMCache connector.
const kvOffloadUpstreamReason = "an upstream's LMCache server is not read: only the target names a frontend (target.kv_offload)"

// UpstreamClient returns the HTTP client for one upstream's hop, built from the
// upstream's own tls (tlsconfig.NewHTTPClient over spec.DecodeTLS of
// upstream.Tls). The mode is the upstream's declaration, never the target's and
// never inferred.
type UpstreamClient func(upstream spec.Upstream) (*http.Client, error)

// RefsFromRunSpec builds the TargetRefs of a RunSpec. client is the HTTP client
// of the target hop (from tlsconfig.NewHTTPClient) and authorization the
// resolved Authorization header value, or empty.
//
// An upstream is captured with the adapter of its type, or openai-compatible
// when it states none. It gets an Info call only when it has an endpoint and
// upstreamClient is non-nil: the call goes through upstreamClient(upstream),
// i.e. through that upstream's own tls. With a nil upstreamClient only the
// Kubernetes facts are captured.
func RefsFromRunSpec(runTarget spec.Target, client *http.Client, authorization string, upstreamClient UpstreamClient) (TargetRef, []TargetRef, error) {
	adapter, err := AdapterFor(runTarget.Type)
	if err != nil {
		return TargetRef{}, nil, err
	}
	targetRef := TargetRef{
		Adapter:  adapter,
		Selector: runTarget.Workload,
		Endpoint: &Endpoint{Client: client, BaseURL: runTarget.Endpoint, Authorization: authorization},
		Launcher: runTarget.Launcher,
	}
	var upstreams []TargetRef
	for _, upstream := range runTarget.Upstreams {
		upstreamType := spec.TargetTypeOpenaiCompatible
		if upstream.Type != nil {
			upstreamType = *upstream.Type
		}
		upstreamAdapter, err := AdapterFor(upstreamType)
		if err != nil {
			return TargetRef{}, nil, fmt.Errorf("upstream %q: %w", upstream.Name, err)
		}
		ref := TargetRef{Adapter: upstreamAdapter, Selector: upstream.Workload}
		if upstream.Endpoint != nil && upstreamClient != nil {
			upstreamHTTP, err := upstreamClient(upstream)
			if err != nil {
				return TargetRef{}, nil, fmt.Errorf("upstream %q: %w", upstream.Name, err)
			}
			ref.Endpoint = &Endpoint{Client: upstreamHTTP, BaseURL: *upstream.Endpoint}
		}
		upstreams = append(upstreams, ref)
	}
	return targetRef, upstreams, nil
}

// SnapshotKnobs reads the knobs back out of a snapshot with the adapter of the
// target type that wrote it (KnobsFromWorkload), so the extraction rules live
// in one place; nil without a snapshot. For vLLM it adds whether vLLM ran with
// LMCache (kvOffloadKnob, so a declared kv_offload is verified, not merely
// named) and the LMCache knobs its server's arguments (in whichever container
// runs it), its connector's options and its frontend's /config reported,
// whatever the runner: a host target has no pods, only its target_info. Knobs
// that only the live endpoints reveal are not in the snapshot document;
// environment.json carries those.
func SnapshotKnobs(targetType spec.TargetType, snapshot *spec.TargetSnapshot) (Knobs, error) {
	if snapshot == nil {
		return nil, nil
	}
	adapter, err := AdapterFor(targetType)
	if err != nil {
		return nil, err
	}
	for _, workload := range snapshot.Workloads {
		if workload.Role != spec.WorkloadRoleTarget {
			continue
		}
		knobs := adapter.KnobsFromWorkload(workload)
		if targetType != spec.TargetTypeVllm {
			return knobs, nil
		}
		var offload *spec.KvOffloadInfo
		if info := workload.TargetInfo; info != nil {
			offload = info.KvOffload
		}
		if knobs == nil {
			knobs = Knobs{}
		}
		if value, ok := kvOffloadKnob(offload, argsRead(workload)); ok {
			knobs[KnobKVOffload] = value
		}
		// The server's own report (/config) over its arguments.
		maps.Copy(knobs, overlayKnobs(lmcacheProcessKnobs(workload), LMCacheKnobs(offload)))
		if len(knobs) == 0 {
			return nil, nil
		}
		return knobs, nil
	}
	return nil, nil
}

// kvOffloadKnob is the kv_offload a vLLM ran with: on with a KV connector (from
// its args or /server_info); off when the snapshot holds its args (argsRead)
// and they name none; else on when the LMCache frontend lists an engine
// registered with it. The snapshot keeps an engine's model name only, so
// that engine is a vLLM running the connector, not necessarily this target's:
// sound for a managed host target, whose frontend the api names only when the
// args carry the connector and whose LMCache stops with its vLLM, but a
// frontend an external target shares can mislead. A frontend that answered
// with no engine, or the RunSpec's naming one alone, proves nothing.
func kvOffloadKnob(offload *spec.KvOffloadInfo, hasArgs bool) (string, bool) {
	switch {
	case offload != nil && offload.Connector != nil:
		return KVOffloadOn, true
	case hasArgs:
		return KVOffloadOff, true
	case offload != nil && offload.Server != nil && len(offload.Server.Engines) > 0:
		return KVOffloadOn, true
	}
	return "", false
}

// argsRead reports whether the snapshot holds the server's command line: every
// container that may be the server has args (a host's launcher args count as
// one container, CommandLinePods), and there is one. The snapshot keeps no
// container's command, so a container without args may be vLLM running from
// its command or image default, with a connector nobody read: then kv_offload
// stays uncaptured rather than off. An LMCache server in a container of its
// own (lmcacheSidecar) is not vLLM, so its args neither count nor are needed.
func argsRead(workload spec.Workload_2) bool {
	read := false
	for _, pod := range CommandLinePods(workload) {
		for _, container := range pod.Containers {
			if lmcacheSidecar(container) {
				continue
			}
			if len(container.Args) == 0 {
				return false
			}
			read = true
		}
	}
	return read
}
