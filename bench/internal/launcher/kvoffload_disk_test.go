package launcher

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/target"
)

// fakeDisk is a filesystem of total GiB with free GiB available.
func fakeDisk(total, free float64) DiskSpace {
	return func(string) (uint64, uint64, error) {
		return uint64(total * target.LMCacheSizeBytesPerGB), uint64(free * target.LMCacheSizeBytesPerGB), nil
	}
}

func withDiskTier(body map[string]any, gigabytes float64) map[string]any {
	body["kv_offload"].(map[string]any)["disk_tier_gb"] = gigabytes
	return body
}

// TestKVOffloadDiskTierStartsEmptyInTheLaunchersDirectory: a disk tier is LMCache's fs_native adapter in
// a directory of the launcher's own, emptied at every start, capped at the size asked for.
func TestKVOffloadDiskTierStartsEmptyInTheLaunchersDirectory(t *testing.T) {
	l, server, dir := newKVOffloadLauncher(t, "")
	l.options.DiskSpace = fakeDisk(100, 50)
	tier := filepath.Join(dir, kvOffloadDiskDirName)
	if err := os.MkdirAll(tier, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(tier, "left-from-the-last-start.data")
	if err := os.WriteFile(stale, []byte("kv"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, port := frontend(t, dir, http.StatusOK, false)
	if response, body := call(t, server, http.MethodPut, "/server", withDiskTier(withKVOffload("127.0.0.1", port), 4)); response.StatusCode != http.StatusOK {
		t.Fatalf("a disk tier of 4 GB: %d %s", response.StatusCode, body)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the last start's file survived: %v", err)
	}
	if info, err := os.Stat(tier); err != nil || !info.IsDir() {
		t.Errorf("the disk tier's directory is missing: %v", err)
	}
	log := readLog(t, server, kvOffloadProcess)
	want := `--l2-adapter={"type":"fs_native","base_path":"` + tier + `","max_capacity_gb":4,` +
		`"eviction":{"eviction_policy":"LRU","trigger_watermark":0.8,"eviction_ratio":0.2}}`
	if !strings.Contains(log, want) {
		t.Errorf("LMCache's args lack the disk tier %s:\n%s", want, log)
	}
}

// TestKVOffloadDiskTierUnderItsOwnSetting: lmcache_disk_dir moves the tier's directory, which is still
// one the launcher names, so a setting that names a directory with other files in it keeps them.
func TestKVOffloadDiskTierUnderItsOwnSetting(t *testing.T) {
	l, server, dir := newKVOffloadLauncher(t, "")
	l.options.DiskSpace = fakeDisk(100, 50)
	parent := t.TempDir()
	l.options.LMCacheDiskDir = parent
	kept := filepath.Join(parent, "someone-elses-file")
	if err := os.WriteFile(kept, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, port := frontend(t, dir, http.StatusOK, false)
	if response, body := call(t, server, http.MethodPut, "/server", withDiskTier(withKVOffload("127.0.0.1", port), 1)); response.StatusCode != http.StatusOK {
		t.Fatalf("a disk tier under lmcache_disk_dir: %d %s", response.StatusCode, body)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("a file beside the tier's directory was removed: %v", err)
	}
	if log := readLog(t, server, kvOffloadProcess); !strings.Contains(log, filepath.Join(parent, kvOffloadDiskDirName)) {
		t.Errorf("the tier is not under lmcache_disk_dir:\n%s", log)
	}
}

// TestKVOffloadDiskTierTheHostCannotHold: a tier larger than its whole filesystem is refused before
// anything stops; one larger than the space free once the old tier is emptied is refused at the start.
// Neither starts LMCache, and a request still cannot pass an adapter of its own.
func TestKVOffloadDiskTierTheHostCannotHold(t *testing.T) {
	l, server, dir := newKVOffloadLauncher(t, "")
	_, port := frontend(t, dir, http.StatusOK, false)
	for name, testCase := range map[string]struct {
		disk DiskSpace
		size float64
		want string
	}{
		"larger than the filesystem": {fakeDisk(10, 10), 20, "more than the 10.0 GiB of the filesystem"},
		"larger than the free space": {fakeDisk(100, 3), 4, "more than the 3.0 GiB free"},
		"not a size":                 {fakeDisk(100, 50), -1, "not a size above 0"},
	} {
		l.options.DiskSpace = testCase.disk
		response, body := call(t, server, http.MethodPut, "/server", withDiskTier(withKVOffload("127.0.0.1", port), testCase.size))
		if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), testCase.want) {
			t.Errorf("%s: %d %s, want 400 %q", name, response.StatusCode, body, testCase.want)
		}
	}
	l.options.DiskSpace = fakeDisk(100, 50)
	adapter := withKVOffload("127.0.0.1", port, "--l2-adapter", `{"type":"fs","base_path":"/"}`)
	if response, body := call(t, server, http.MethodPut, "/server", adapter); response.StatusCode != http.StatusBadRequest ||
		!strings.Contains(string(body), "--l2-adapter is not a flag") {
		t.Errorf("a request's own adapter: %d %s, want 400", response.StatusCode, body)
	}
}

// TestKVOffloadDiskTierUnderARelativeLogDir: the launcher's default log dir is relative; the tier's
// directory is made absolute against where the launcher runs, since LMCache needs an absolute path.
func TestKVOffloadDiskTierUnderARelativeLogDir(t *testing.T) {
	l, server, dir := newKVOffloadLauncher(t, "")
	l.options.DiskSpace = fakeDisk(100, 50)
	t.Chdir(dir)
	l.options.LMCacheDiskDir = "relative-cache"
	_, port := frontend(t, dir, http.StatusOK, false)
	if response, body := call(t, server, http.MethodPut, "/server", withDiskTier(withKVOffload("127.0.0.1", port), 1)); response.StatusCode != http.StatusOK {
		t.Fatalf("a disk tier under a relative directory: %d %s", response.StatusCode, body)
	}
	cwd, err := os.Getwd() // dir as the OS spells it, symlinks resolved or not
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(cwd, "relative-cache", kvOffloadDiskDirName)
	if log := readLog(t, server, kvOffloadProcess); !strings.Contains(log, `"base_path":"`+want+`"`) {
		t.Errorf("the tier is not at %s:\n%s", want, log)
	}
}

// TestKVOffloadDiskTierGoesWithItsServer: a stop, or a start without a tier, removes the tier's
// directory, so no cache stays on the host's disk once LMCache is gone.
func TestKVOffloadDiskTierGoesWithItsServer(t *testing.T) {
	l, server, dir := newKVOffloadLauncher(t, "")
	l.options.DiskSpace = fakeDisk(100, 50)
	tier := filepath.Join(dir, kvOffloadDiskDirName)
	_, port := frontend(t, dir, http.StatusOK, false)
	for name, next := range map[string]func(){
		"a stop": func() { call(t, server, http.MethodDelete, "/server", nil) },
		"a start without a tier": func() {
			if response, body := call(t, server, http.MethodPut, "/server", withKVOffload("127.0.0.1", port)); response.StatusCode != http.StatusOK {
				t.Fatalf("a start without a tier: %d %s", response.StatusCode, body)
			}
		},
	} {
		if response, body := call(t, server, http.MethodPut, "/server", withDiskTier(withKVOffload("127.0.0.1", port), 1)); response.StatusCode != http.StatusOK {
			t.Fatalf("a disk tier: %d %s", response.StatusCode, body)
		}
		if err := os.WriteFile(filepath.Join(tier, "chunk.data"), []byte("kv"), 0o600); err != nil {
			t.Fatal(err)
		}
		next()
		if _, err := os.Stat(tier); !os.IsNotExist(err) {
			t.Errorf("after %s the tier's directory remains: %v", name, err)
		}
	}
}

// TestAVLLMThatExitsClearsTheDiskTier: the LMCache a vLLM's exit stops takes its disk tier with it, so no
// cache outlives its server.
func TestAVLLMThatExitsClearsTheDiskTier(t *testing.T) {
	l, server, dir := newKVOffloadLauncher(t, "")
	l.options.DiskSpace = fakeDisk(100, 50)
	tier := filepath.Join(dir, kvOffloadDiskDirName)
	_, port := frontend(t, dir, http.StatusOK, false)
	if response, body := call(t, server, http.MethodPut, "/server", withDiskTier(withKVOffload("127.0.0.1", port), 4)); response.StatusCode != http.StatusOK {
		t.Fatalf("a disk tier of 4 GB: %d %s", response.StatusCode, body)
	}
	if _, err := os.Stat(tier); err != nil {
		t.Fatalf("the disk tier's directory is missing: %v", err)
	}
	if err := syscall.Kill(-status(t, server).PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		_, err := os.Stat(tier)
		return status(t, server).KVOffload.State == StateStopped && os.IsNotExist(err)
	}, "LMCache stopped and its disk tier gone")
}
