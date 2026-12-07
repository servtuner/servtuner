package launcher

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/servtuner/servtuner/bench/internal/target"
)

// kvOffloadDiskDirName is the directory the disk tier lives in, under LMCacheDiskDir (LogDir by default).
// The launcher empties it at every start, so it is always one the launcher made and named: a setting
// that names a directory holding anything else (a home, /) loses nothing but this one.
const kvOffloadDiskDirName = "servtuner-lmcache-disk"

// DiskSpace reports the size of the filesystem holding dir and the bytes free on it to an unprivileged
// process, in bytes.
type DiskSpace func(dir string) (total, free uint64, err error)

// statfsSpace is DiskSpace from statfs(2).
func statfsSpace(dir string) (uint64, uint64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, 0, err
	}
	blockSize := uint64(stat.Bsize) // #nosec G115 -- a block size is positive
	return stat.Blocks * blockSize, stat.Bavail * blockSize, nil
}

// kvOffloadDiskDir is where the disk tier lives, made absolute: LMCache needs an absolute path, and the
// launcher's default log dir is relative to where it was started (it never changes directory).
func (l *Launcher) kvOffloadDiskDir() string {
	parent := l.options.LMCacheDiskDir
	if parent == "" {
		parent = l.options.LogDir
	}
	dir := filepath.Join(parent, kvOffloadDiskDirName)
	if absolute, err := filepath.Abs(dir); err == nil {
		return absolute
	}
	return dir
}

// clearKVOffloadDisk removes the disk tier once LMCache has stopped, so a stop, or a start without a
// tier, leaves no cache on the host's disk, as a Kubernetes pod's emptyDir goes with the pod. Best
// effort: a directory that cannot be removed now is emptied again at the next start with a tier.
func (l *Launcher) clearKVOffloadDisk() {
	if dir := l.kvOffloadDiskDir(); filepath.IsAbs(dir) {
		_ = os.RemoveAll(dir)
	}
}

func (l *Launcher) diskSpace() DiskSpace {
	if l.options.DiskSpace != nil {
		return l.options.DiskSpace
	}
	return statfsSpace
}

// checkKVOffloadDisk refuses, before anything stops, a disk tier that is not a size or is larger than
// the whole filesystem it would live on: no stop would make room for it.
func (l *Launcher) checkKVOffloadDisk(gigabytes float64) error {
	if gigabytes == 0 {
		return nil
	}
	if _, err := target.LMCacheDiskAdapterArg(l.kvOffloadDiskDir(), gigabytes); err != nil {
		return fmt.Errorf("kv_offload: %w", err)
	}
	total, _, err := l.diskSpace()(nearestExisting(l.kvOffloadDiskDir()))
	if err != nil {
		return nil // nothing to check against: LMCache reports a disk it cannot write itself
	}
	if wanted := gigabytes * target.LMCacheSizeBytesPerGB; wanted > float64(total) {
		return fmt.Errorf("kv_offload: disk_tier_gb %g asks for %.1f GiB, more than the %.1f GiB of the filesystem holding %s",
			gigabytes, gigabytes, float64(total)/target.LMCacheSizeBytesPerGB, l.kvOffloadDiskDir())
	}
	return nil
}

// prepareKVOffloadDisk empties the disk tier's directory, so every start begins with an empty cache as a
// Kubernetes server's fresh emptyDir does, then refuses a tier larger than the space free once the old
// files are gone. It answers the --l2-adapter argument that gives LMCache the tier.
func (l *Launcher) prepareKVOffloadDisk(gigabytes float64) (string, error) {
	dir := l.kvOffloadDiskDir()
	if _, err := target.LMCacheDiskAdapterArg(dir, gigabytes); err != nil {
		return "", refused{fmt.Errorf("kv_offload: %w", err)}
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", fmt.Errorf("empty LMCache's disk tier %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create LMCache's disk tier %s: %w", dir, err)
	}
	if _, free, err := l.diskSpace()(dir); err == nil && gigabytes*target.LMCacheSizeBytesPerGB > float64(free) {
		return "", refused{fmt.Errorf("kv_offload: disk_tier_gb %g asks for %.1f GiB, more than the %.1f GiB free on the filesystem holding %s",
			gigabytes, gigabytes, float64(free)/target.LMCacheSizeBytesPerGB, dir)}
	}
	return target.LMCacheDiskAdapterArg(dir, gigabytes)
}

// nearestExisting is dir, or its closest ancestor that exists, for statfs before the directory is made.
func nearestExisting(dir string) string {
	for {
		if _, err := os.Stat(dir); err == nil || !errors.Is(err, os.ErrNotExist) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		dir = parent
	}
}
