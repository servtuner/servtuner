package target

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// The test pods' vLLM: LMCache's connector, reaching the server on the pod's loopback.
const testLMCacheConnector = `--kv-transfer-config={"kv_connector":"LMCacheMPConnector","kv_connector_module_path":"lmcache.integration.vllm.lmcache_mp_connector","kv_role":"kv_both","kv_connector_extra_config":{"lmcache.mp.server_urls":"tcp://127.0.0.1:5555"}}`

// testLMCacheServerArgs are the server's args as servtuner's deployer writes them, in either layout.
var testLMCacheServerArgs = []string{
	"--host=127.0.0.1", "--port=5555", "--http-host=0.0.0.0", "--http-port=8080", "--api-key-file=/etc/servtuner/lmcache/api-key",
	"--chunk-size=512", "--eviction-policy=LRU", "--l1-size-gb=4", "--no-isolated-ipc",
}

// testLMCacheKnobs are the knobs testLMCacheServerArgs set.
var testLMCacheKnobs = Knobs{KnobLMCacheChunkSize: 512.0, "lmcache.eviction_policy": "LRU", KnobLMCacheL1SizeGB: 4.0, "lmcache.isolated_ipc": false}

var lmcacheSelector = spec.WorkloadSelector{Namespace: testNamespace, Selector: spec.WorkloadSelectorSelector{"app": "lmcache"}}

func lmcachePod(containers, initContainers []corev1.Container, statuses, initStatuses []corev1.ContainerStatus) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "vllm-0", Namespace: testNamespace, Labels: map[string]string{"app": "lmcache"}},
		Spec:       corev1.PodSpec{Containers: containers, InitContainers: initContainers},
		Status:     corev1.PodStatus{ContainerStatuses: statuses, InitContainerStatuses: initStatuses},
	}
}

func vllmServeContainer() corev1.Container {
	return corev1.Container{Name: "vllm", Image: "vllm/vllm-openai:test", Command: []string{"vllm", "serve"}, Args: []string{"model", "--max-num-seqs=64", testLMCacheConnector}}
}

// inContainerScript is vLLM's container running both servers, as the deployer's entrypoint does.
func inContainerScript(serverArgs []string) string {
	quoted := make([]string, len(serverArgs))
	for i, argument := range serverArgs {
		quoted[i] = "'" + argument + "'"
	}
	return "lmcache server " + strings.Join(quoted, " ") + " &\nlmcache_pid=$!\nuntil python3 -c 'import sys' http://127.0.0.1:8080/healthcheck; do sleep 1; done\nvllm serve \"$@\" &\nwait\n"
}

// lmcacheLayouts are LMCache beside vLLM in each layout a pod can have.
func lmcacheLayouts() map[string]*corev1.Pod {
	always := corev1.ContainerRestartPolicyAlways
	nativeSidecar := corev1.Container{Name: "lmcache", Image: "lmcache/standalone:test", RestartPolicy: &always, Command: []string{"lmcache", "server"}, Args: testLMCacheServerArgs}
	setup := corev1.Container{Name: "setup", Image: "busybox", Command: []string{"sh", "-c", "true"}}
	inContainer := vllmServeContainer()
	inContainer.Command = []string{"bash", "-c", inContainerScript(testLMCacheServerArgs), "servtuner-vllm-lmcache"}
	regular := corev1.Container{Name: "lmcache", Image: "lmcache/standalone:test", Command: []string{"/usr/local/bin/lmcache"}, Args: append([]string{"server"}, testLMCacheServerArgs...)}
	return map[string]*corev1.Pod{
		"native sidecar": lmcachePod([]corev1.Container{vllmServeContainer()}, []corev1.Container{setup, nativeSidecar},
			[]corev1.ContainerStatus{{Name: "vllm", RestartCount: 0}},
			[]corev1.ContainerStatus{{Name: "setup"}, {Name: "lmcache", RestartCount: 3, ImageID: "docker-pullable://lmcache/standalone@" + testDigest}}),
		"regular sidecar": lmcachePod([]corev1.Container{vllmServeContainer(), regular}, nil, nil, nil),
		"in container":    lmcachePod([]corev1.Container{inContainer}, nil, nil, nil),
	}
}

// TestTheSnapshotFindsLMCacheInEitherLayout: LMCache's server is found in a
// container of its own, a native sidecar (an init container that restarts on
// its own, its restarts from the init container statuses) or a regular one,
// and in vLLM's container, started by its script. Its arguments are recorded
// redacted and read into LMCache's knobs with one reader; its placement is
// recorded on the container and the kv_offload section; and vLLM's knobs are
// the same in every layout. An init container that runs to completion is not
// recorded.
func TestTheSnapshotFindsLMCacheInEitherLayout(t *testing.T) {
	adapter, err := AdapterFor(spec.TargetTypeVllm)
	if err != nil {
		t.Fatal(err)
	}
	wantPlacement := map[string]spec.KvOffloadPlacement{
		"native sidecar": spec.KvOffloadPlacementSidecar, "regular sidecar": spec.KvOffloadPlacementSidecar, "in container": spec.KvOffloadPlacementContainer,
	}
	var vllmKnobs []Knobs
	for name, pod := range lmcacheLayouts() {
		result := Capture(context.Background(), Request{
			Phase: spec.SnapshotPhasePre, Kube: fake.NewSimpleClientset(pod),
			Target: TargetRef{Adapter: adapter, Selector: &lmcacheSelector},
		})
		validSnapshot(t, result.Snapshot)
		workload := result.Snapshot.Workloads[0]
		containers := workload.Pods[0].Containers
		servers := slices.DeleteFunc(slices.Clone(containers), func(container spec.Container) bool { return container.LmcacheServer == nil })
		if len(servers) != 1 {
			t.Fatalf("%s: LMCache found in %d containers: %+v", name, len(servers), containers)
		}
		server := servers[0].LmcacheServer
		if server.Placement != wantPlacement[name] {
			t.Errorf("%s: placement %s, want %s", name, server.Placement, wantPlacement[name])
		}
		if !slices.Contains(server.Args, "--l1-size-gb=4") || !slices.Contains(server.Args, "--api-key-file="+RedactedPlaceholder) {
			t.Errorf("%s: server args %q", name, server.Args)
		}
		offload := workload.TargetInfo.KvOffload
		if offload == nil || offload.Placement == nil || *offload.Placement != wantPlacement[name] {
			t.Errorf("%s: kv_offload %+v", name, offload)
		}
		knobs, err := SnapshotKnobs(spec.TargetTypeVllm, &result.Snapshot)
		if err != nil {
			t.Fatal(err)
		}
		lmcache, vllm := Knobs{}, Knobs{}
		for knob, value := range knobs {
			if IsLMCacheKnob(knob) {
				lmcache[knob] = value
			} else {
				vllm[knob] = value
			}
		}
		if !maps.Equal(lmcache, testLMCacheKnobs) {
			t.Errorf("%s: LMCache knobs %v, want %v", name, lmcache, testLMCacheKnobs)
		}
		vllmKnobs = append(vllmKnobs, vllm)
		if name != "native sidecar" {
			continue
		}
		if len(containers) != 2 || containers[1].Name != "lmcache" || containers[1].Sidecar == nil || !*containers[1].Sidecar ||
			containers[1].RestartCount == nil || *containers[1].RestartCount != 3 || containers[1].ImageDigest == nil || containers[0].Sidecar != nil {
			t.Errorf("native sidecar: containers %+v", containers)
		}
	}
	for _, knobs := range vllmKnobs[1:] {
		if !maps.Equal(knobs, vllmKnobs[0]) || knobs[KnobVLLMMaxNumSeqs] != 64.0 || knobs[KnobKVOffload] != KVOffloadOn {
			t.Errorf("vLLM's knobs differ between layouts: %v and %v", knobs, vllmKnobs[0])
		}
	}
}

// TestAScriptThatOnlyMentionsLMCacheDoesNotRunIt: vLLM's container whose
// script names `lmcache server` in a comment or an echo runs no LMCache, so
// its args stay vLLM's; the line that runs it is the one read.
func TestAScriptThatOnlyMentionsLMCacheDoesNotRunIt(t *testing.T) {
	args := []string{"model", "--max-num-seqs=64"}
	for _, script := range []string{
		"# start lmcache server first, elsewhere\nexec vllm serve \"$@\"",
		"echo 'no lmcache server here'; exec vllm serve \"$@\"",
	} {
		if process := lmcacheServerProcess([]string{"bash", "-c", script, "x"}, args); process != nil {
			t.Errorf("%q runs LMCache: %+v", script, process)
		}
	}
	script := "echo starting lmcache server --wrong\n# lmcache server --wrong\nlmcache server --l1-size-gb=4 &\nvllm serve \"$@\""
	process := lmcacheServerProcess([]string{"bash", "-c", script, "x"}, args)
	if process == nil || !slices.Equal(process.Args, []string{"--l1-size-gb=4"}) || process.Placement != spec.KvOffloadPlacementContainer {
		t.Errorf("the running line: %+v", process)
	}
}

// TestAScriptThatRunsVLLMKeepsLMCacheInItsContainer: a script that starts
// LMCache's server and then vLLM by Python's module (any python, versioned or
// not), by a launcher this reader does not know (its connector on the line says
// it is vLLM), or by the module as words, runs vLLM: LMCache shares vLLM's
// container and vLLM's knobs stay. Beside a proxy with args, the connector is
// read where there is one (kv_offload on), and kv_offload is none without it,
// so the cases without it rest on the module check alone.
func TestAScriptThatRunsVLLMKeepsLMCacheInItsContainer(t *testing.T) {
	adapter, err := AdapterFor(spec.TargetTypeVllm)
	if err != nil {
		t.Fatal(err)
	}
	connector := "--kv-transfer-config '" + strings.TrimPrefix(testLMCacheConnector, kvTransferConfigFlag+"=") + "'"
	vllmArgs := []string{"model", "--max-num-seqs=64"}
	proxy := corev1.Container{Name: "proxy", Image: "proxy:test", Args: []string{"--listen=:9100"}}
	for name, test := range map[string]struct {
		vllm    corev1.Container
		offload string
	}{
		"python module on a script line": {corev1.Container{Command: []string{"sh", "-c"}, Args: append([]string{
			"lmcache server --l1-size-gb=4 &\nexec python3 -m vllm.entrypoints.openai.api_server \"$@\" " + connector, "vllm"}, vllmArgs...)}, KVOffloadOn},
		"connector on an unknown launcher's line": {corev1.Container{Command: []string{"sh", "-c"}, Args: append([]string{
			"lmcache server --l1-size-gb=4 & uv run vllm serve \"$@\" " + connector, "vllm"}, vllmArgs...)}, KVOffloadOn},
		"versioned python on a script line": {corev1.Container{Command: []string{"sh", "-c"}, Args: append([]string{
			"lmcache server --l1-size-gb=4 &\nexec /usr/bin/python3.12 -m vllm.entrypoints.openai.api_server \"$@\"", "vllm"}, vllmArgs...)}, KVOffloadOff},
		"python module as words": {corev1.Container{Command: []string{"sh", "-c", "lmcache server --l1-size-gb=4 & exec \"$@\"", "vllm"},
			Args: append([]string{"python3", "-m", "vllm.entrypoints.openai.api_server"}, vllmArgs...)}, KVOffloadOff},
	} {
		vllm := test.vllm
		vllm.Name, vllm.Image = "vllm", "vllm/vllm-openai:test"
		result := Capture(context.Background(), Request{
			Phase: spec.SnapshotPhasePre, Kube: fake.NewSimpleClientset(lmcachePod([]corev1.Container{vllm, proxy}, nil, nil, nil)),
			Target: TargetRef{Adapter: adapter, Selector: &lmcacheSelector},
		})
		validSnapshot(t, result.Snapshot)
		workload := result.Snapshot.Workloads[0]
		if server := workload.Pods[0].Containers[0].LmcacheServer; server == nil || server.Placement != spec.KvOffloadPlacementContainer {
			t.Errorf("%s: LMCache server %+v, want placement container", name, server)
		}
		knobs, err := SnapshotKnobs(spec.TargetTypeVllm, &result.Snapshot)
		if err != nil || knobs[KnobKVOffload] != test.offload || knobs[KnobVLLMMaxNumSeqs] != 64.0 || knobs[KnobLMCacheL1SizeGB] != 4.0 {
			t.Errorf("%s: knobs %v (%v), want kv_offload %s, 64 sequences and a 4 GB tier", name, knobs, err, test.offload)
		}
	}
}

// TestASidecarsArgsAreNotVLLMs: vLLM's knobs come from vLLM's container only.
// No LMCache flag is a vLLM knob's, so the sidecar carries a vLLM flag here to
// show its args are skipped, not merely unrecognised.
func TestASidecarsArgsAreNotVLLMs(t *testing.T) {
	workload := spec.Workload_2{Pods: []spec.Pod{{Containers: []spec.Container{
		{Name: "vllm", Args: []string{"model", "--max-num-seqs=64"}},
		{Name: "lmcache", Args: []string{"server", "--max-num-seqs=8"}, LmcacheServer: &spec.LmcacheServerProcess{
			Args: []string{"--max-num-seqs=8"}, Placement: spec.KvOffloadPlacementSidecar,
		}},
	}}}}
	if knobs := podKnobs(workload, vllmKnobsFromArgs); knobs[KnobVLLMMaxNumSeqs] != 64.0 {
		t.Errorf("max_num_seqs %v, want vLLM's 64", knobs[KnobVLLMMaxNumSeqs])
	}
}

// TestAPodWithoutLMCacheHasNoPlacement: a plain vLLM, or pods that disagree,
// record no placement.
func TestAPodWithoutLMCacheHasNoPlacement(t *testing.T) {
	sidecar := spec.Container{Name: "lmcache", LmcacheServer: &spec.LmcacheServerProcess{Args: []string{}, Placement: spec.KvOffloadPlacementSidecar}}
	inContainer := spec.Container{Name: "vllm", LmcacheServer: &spec.LmcacheServerProcess{Args: []string{}, Placement: spec.KvOffloadPlacementContainer}}
	plain := spec.Container{Name: "vllm", Args: []string{"model"}}
	for name, pods := range map[string][]spec.Pod{
		"plain":     {{Containers: []spec.Container{plain}}},
		"disagree":  {{Containers: []spec.Container{plain, sidecar}}, {Containers: []spec.Container{inContainer}}},
		"one lacks": {{Containers: []spec.Container{plain, sidecar}}, {Containers: []spec.Container{plain}}},
	} {
		if placement := lmcachePlacement(spec.Workload_2{Pods: pods}); placement != nil {
			t.Errorf("%s: placement %s", name, *placement)
		}
	}
	if process := lmcacheServerProcess([]string{"vllm", "serve"}, []string{"model", testLMCacheConnector}); process != nil {
		t.Errorf("vLLM alone runs LMCache: %+v", process)
	}
}

// TestShellWords: a script's line splits into the words a shell would give,
// up to the end of the command.
func TestShellWords(t *testing.T) {
	for line, want := range map[string][]string{
		` --a=1 '--b=two words' "--c=\"q\"" --d\ e`: {"--a=1", "--b=two words", `--c="q"`, "--d e"},
		` --a=1 & vllm serve`:                       {"--a=1"},
		` --a=1 2>&1 | tee log`:                     {"--a=1"},
		` --a=1 >log`:                               {"--a=1"},
		` --a=1; echo done`:                         {"--a=1"},
		` --a=1 # a comment`:                        {"--a=1"},
		` "$@"`:                                     {"$@"},
		``:                                          {},
	} {
		if got := shellWords(line); !slices.Equal(got, want) {
			t.Errorf("shellWords(%q) = %q, want %q", line, got, want)
		}
	}
}

// TestScriptCommand: a command on a script's line is found only at a command
// position, as a word of its own, and vLLM's commands by any python
// interpreter's name.
func TestScriptCommand(t *testing.T) {
	for script, want := range map[string]bool{
		"exec lmcache server --a": true, "/opt/bin/lmcache server": true, "mylmcache server --a": false, "lmcache serverless": false,
		"lmcacheserver --a":              false,
		"set -e\n  lmcache server --a &": true, "true && nohup lmcache server --a": true, "(lmcache server --a)": true,
		"./lmcache server --a":                     true,
		"# start lmcache server first\nvllm serve": false,
		"  # lmcache server --a":                   false,
		`echo "starting lmcache server"`:           false,
		"echo lmcache server --a":                  false,
		"echo exec lmcache server":                 false,
	} {
		if _, found := scriptCommand(script, named("lmcache"), "server"); found != want {
			t.Errorf("scriptCommand(%q) = %v, want %v", script, found, want)
		}
	}
	for script, want := range map[string]bool{
		"python -m vllm.entrypoints.openai.api_server": true, "exec python3.12 -m vllm.entrypoints.openai.api_server": true,
		"/usr/bin/python3 -m vllm.entrypoints.openai.api_server": true, "vllm serve model": true,
		"pythonista -m vllm.entrypoints.openai.api_server":    false,
		"python-config -m vllm.entrypoints.openai.api_server": false,
		"echo python3 -m vllm.entrypoints.openai.api_server":  false,
		"python3-m vllm.entrypoints.openai.api_server":        false,
	} {
		if got := scriptRunsVLLM(script); got != want {
			t.Errorf("scriptRunsVLLM(%q) = %v, want %v", script, got, want)
		}
	}
}

// TestLMCacheServerKnobsReadWhatRenderWrites: the args RenderLMCache writes
// for a managed LMCache read back as the knobs they came from.
func TestLMCacheServerKnobsReadWhatRenderWrites(t *testing.T) {
	knobs := required(Knobs{
		"lmcache.chunk_size": 256.0, "lmcache.l1_use_lazy": false, "lmcache.isolated_ipc": true,
		"lmcache.enable_gc_monitor": true, "lmcache.hash_algorithm": "blake3",
	})
	server := Knobs{}
	for name, value := range knobs {
		server[name] = value
	}
	knobs["lmcache.mp.isolated_ipc"] = true
	rendered, err := RenderLMCache(knobs, testServerURL, false)
	if err != nil {
		t.Fatal(err)
	}
	if read := LMCacheServerKnobs(rendered.ServerArgs); !maps.Equal(read, server) {
		t.Errorf("read %v, want %v", read, server)
	}
	if read := LMCacheServerKnobs([]string{"--l1-size-gb", "2.5", "--eviction-policy", "LRU", "--chunk-size=x"}); !maps.Equal(read, Knobs{KnobLMCacheL1SizeGB: 2.5, "lmcache.eviction_policy": "LRU"}) {
		t.Errorf("separate values: %v", read)
	}
}
