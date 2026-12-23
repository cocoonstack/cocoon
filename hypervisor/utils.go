package hypervisor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/projecteru2/core/log"
	"github.com/vishvananda/netns"

	"github.com/cocoonstack/cocoon/cgroup"
	"github.com/cocoonstack/cocoon/lock/vmlock"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

const (
	SnapshotFileMemory SnapshotFileKind = iota
	SnapshotFileCOW
	SnapshotFileMeta
	SnapshotFileSkip

	// CloneLocksDirName holds FC clone locks outside any VM dir so a clone can lock a source whose dir is gone.
	CloneLocksDirName = "clone-locks"

	// SelfExe is the running build: a daemon outlives a swap of the file at its path, and the helpers it starts must speak its own protocol.
	SelfExe = "/proc/self/exe"

	restoreStagingName = ".restore-staging"
	// GC never clears restoreDirtyName.
	restoreDirtyName = ".restore-dirty"
	captureDirPrefix = "snapshot-"

	// socketReadyPollInterval matches a VMM socket appearing within a few ms of process start.
	socketReadyPollInterval = 1 * time.Millisecond

	onlineCPUsPath = cgroup.SysCPURoot + "/online"
)

var hostCPUCount = sync.OnceValue(func() int { return hostCPUCountAt(onlineCPUsPath) })

// SnapshotFileKind tells CloneSnapshotFiles how to bring a file over.
type SnapshotFileKind int

// LockVMOps serializes mutating verbs on one VM across processes; the flock dies with the holder so a crash never wedges the VM.
func (b *Backend) LockVMOps(ctx context.Context, vmID string) (func(), error) {
	l, err := vmlock.New(b.Conf.RootDirPath(), vmID)
	if err != nil {
		return nil, err
	}
	if err := l.Lock(ctx); err != nil {
		return nil, err
	}
	return func() { _ = l.Unlock(ctx) }, nil
}

// PeekRecord reads the record via a plain self-locking view (nil when absent).
func (b *Backend) PeekRecord(ctx context.Context, vmID string) (*VMRecord, error) {
	return b.viewValue(ctx, func(t *vmTx) (*VMRecord, error) { return t.Get(vmID) })
}

// PinnedBlobIDs reports every image blob pinned by a VM record — image GC's under-digest-lock recheck source.
func (b *Backend) PinnedBlobIDs(ctx context.Context) (map[string]struct{}, error) {
	pins := map[string]struct{}{}
	if err := b.view(ctx, func(t *vmTx) error {
		return t.Scan(func(_ string, rec *VMRecord) error {
			maps.Copy(pins, rec.ImageBlobIDs)
			return nil
		})
	}); err != nil {
		return nil, err
	}
	return pins, nil
}

func (b *Backend) PIDFilePath(runDir string) string {
	return filepath.Join(runDir, b.Conf.PIDFileName())
}

// LogFilePath returns the per-VM hypervisor log file under logDir.
func (b *Backend) LogFilePath(logDir string) string {
	return filepath.Join(logDir, b.Typ+".log")
}

func (b *Backend) LogPath(ctx context.Context, ref string) (string, error) {
	id, rec, err := b.ResolveAndLoad(ctx, ref)
	if err != nil {
		return "", err
	}
	return b.LogFilePath(cmp.Or(rec.LogDir, b.Conf.VMLogDir(id))), nil
}

// forEachVM runs fn over ids in parallel up to EffectivePoolSize, logging per-id failures.
func (b *Backend) forEachVM(ctx context.Context, ids []string, op string, fn VMOp) ([]string, error) {
	logger := log.WithFunc(b.Typ + "." + op)
	result := utils.ForEach(ctx, ids, fn, b.Conf.EffectivePoolSize())
	for _, err := range result.Errors {
		logger.Error(ctx, err, op)
	}
	return result.Succeeded, result.Err()
}

func SocketPath(runDir string) string { return filepath.Join(runDir, APISocketName) }

func ConsoleSockPath(runDir string) string { return filepath.Join(runDir, ConsoleSockName) }

func ConsolePTYPath(runDir string) string { return filepath.Join(runDir, ConsolePTYName) }

func VsockSockPath(runDir string) string { return filepath.Join(runDir, VsockSockName) }

// BalloonSize returns (bytes, enabled); Windows is always off since the virtio-win driver loops on deflation.
func BalloonSize(cfg types.Config) (int64, bool) {
	if cfg.NoBalloon || cfg.Windows || cfg.Memory < minBalloonMemory {
		return 0, false
	}
	return cfg.Memory / defaultBalloonDiv, true
}

// IsDirectBoot reports whether boot uses a direct kernel (OCI) rather than UEFI firmware (cloudimg).
func IsDirectBoot(boot *types.BootConfig) bool {
	return boot != nil && boot.KernelPath != ""
}

// CleanupRuntimeFiles removes runDir entries by name; a name with glob metacharacters matches entries of runDir only.
func CleanupRuntimeFiles(ctx context.Context, runDir string, files []string) {
	for _, pattern := range files {
		names := []string{pattern}
		if strings.ContainsAny(pattern, "*?[") {
			names, _ = fs.Glob(os.DirFS(runDir), pattern)
		}
		for _, name := range names {
			p := filepath.Join(runDir, name)
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				log.WithFunc("hypervisor.CleanupRuntimeFiles").Warnf(ctx, "cleanup %s: %v", p, err)
			}
		}
	}
}

func ExtractBlobIDs(storageConfigs []*types.StorageConfig, boot *types.BootConfig) map[string]struct{} {
	ids := make(map[string]struct{})
	if IsDirectBoot(boot) {
		for _, s := range storageConfigs {
			if s.Role == types.StorageRoleLayer {
				ids[BlobHexFromPath(s.Path)] = struct{}{}
			}
		}
		ids[filepath.Base(filepath.Dir(boot.KernelPath))] = struct{}{}
		if boot.InitrdPath != "" {
			ids[filepath.Base(filepath.Dir(boot.InitrdPath))] = struct{}{}
		}
	} else if len(storageConfigs) > 0 {
		// storageConfigs[0] is the base qcow2 only before the overlay replaces it.
		ids[BlobHexFromPath(storageConfigs[0].Path)] = struct{}{}
	}
	return ids
}

// BlobHexFromPath returns the digest hex of a blob path (e.g. .../abc123.erofs → abc123).
func BlobHexFromPath(path string) string {
	base := filepath.Base(path)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// BuildBaseCmdline appends cocoon's overlay and per-NIC ip= params to the backend prefix.
func BuildBaseCmdline(prefix, layers, cow string, networkConfigs []*types.NetworkConfig, vmName string, dnsServers []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s boot=cocoon-overlay cocoon.layers=%s cocoon.cow=%s clocksource=kvm-clock rw", prefix, layers, cow)
	if len(networkConfigs) > 0 {
		b.WriteString(" net.ifnames=0")
		b.WriteString(buildIPParams(networkConfigs, vmName, dnsServers))
	}
	return b.String()
}

// HostCPUCount returns the online CPU count; runtime.NumCPU honors the affinity mask and undersizes guests.
func HostCPUCount() int { return hostCPUCount() }

// QueueCPUs parses the host cpus the record's writable disk queues pin to; nil leaves the scheduler in charge.
func QueueCPUs(rec *VMRecord) []int {
	cpus, _ := cgroup.ParseCPUList(rec.QueueCPUs)
	return cpus
}

// ValidateSnapshotIntegrity asserts the sidecar is valid and every snapshot-resident disk is present; layers are shared blobs.
func ValidateSnapshotIntegrity(srcDir string, sidecar []*types.StorageConfig) error {
	if err := types.ValidateStorageConfigs(sidecar); err != nil {
		return fmt.Errorf("sidecar invalid: %w", err)
	}
	for _, sc := range sidecar {
		fname := snapshotResidentBasename(sc)
		if fname == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(srcDir, fname)); err != nil {
			return fmt.Errorf("snapshot file %s missing: %w", fname, err)
		}
	}
	return nil
}

func RecordDisksForSidecar(sidecar, rec []*types.StorageConfig) []*types.StorageConfig {
	isCidata := func(sc *types.StorageConfig) bool { return sc.Role == types.StorageRoleCidata }
	if slices.ContainsFunc(sidecar, isCidata) {
		return rec
	}
	return slices.DeleteFunc(slices.Clone(rec), isCidata)
}

// ValidateResidentPaths runs after validateRoleSequence, which bounds sidecar by rec.
func ValidateResidentPaths(sidecar, rec []*types.StorageConfig) error {
	for i, sc := range sidecar {
		if snapshotResidentBasename(sc) == "" || sc.Path == rec[i].Path {
			continue
		}
		return utils.Invalidf("disk[%d] is recorded at %s but this VM's is %s: Firecracker reopens the snapshot's own paths, so restore into the VM it was taken from or use vm clone", i, sc.Path, rec[i].Path)
	}
	return nil
}

func ValidateRestoreMACs(snapMACs []string, rec *VMRecord) error {
	if snapMACs != nil && len(snapMACs) != len(rec.NetworkConfigs) {
		return utils.Invalidf("snapshot has %d NICs, vm has %d; NIC identity must match for restore", len(snapMACs), len(rec.NetworkConfigs))
	}
	for i, mac := range snapMACs {
		if !strings.EqualFold(mac, rec.NetworkConfigs[i].MAC) {
			return utils.Invalidf("nic %d MAC drifted since snapshot (%s -> %s, net resize?); recreate via clone instead", i, mac, rec.NetworkConfigs[i].MAC)
		}
	}
	return nil
}

func VerifyBaseFiles(storageConfigs []*types.StorageConfig, boot *types.BootConfig) error {
	for _, sc := range storageConfigs {
		if sc.Role != types.StorageRoleLayer {
			continue
		}
		if _, err := os.Stat(sc.Path); err != nil {
			return fmt.Errorf("base layer %s: %w", sc.Path, err)
		}
	}
	if boot == nil {
		return nil
	}
	for _, check := range []struct{ name, path string }{
		{"kernel", boot.KernelPath},
		{"initrd", boot.InitrdPath},
		{"firmware", boot.FirmwarePath},
	} {
		if check.path == "" {
			continue
		}
		if _, err := os.Stat(check.path); err != nil {
			return fmt.Errorf("%s %s: %w", check.name, check.path, err)
		}
	}
	return nil
}

// CloneSnapshotFiles copies snapshot files by kind: COW-class copies fan out concurrently, links and small meta stay serial.
func CloneSnapshotFiles(ctx context.Context, dstDir, srcDir string, classify func(name string) SnapshotFileKind) error {
	srcDir, err := filepath.Abs(srcDir)
	if err != nil {
		return fmt.Errorf("resolve srcDir: %w", err)
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return fmt.Errorf("read srcDir: %w", err)
	}
	var cowPairs [][2]string
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		name := entry.Name()
		src := filepath.Join(srcDir, name)
		dst := filepath.Join(dstDir, name)

		switch classify(name) {
		case SnapshotFileMemory:
			// Hypervisors MAP_PRIVATE the file, so neither link is mutated.
			if linkErr := os.Link(src, dst); linkErr != nil {
				if !errors.Is(linkErr, syscall.EXDEV) {
					return fmt.Errorf("link %s: %w", name, linkErr)
				}
				if symlinkErr := os.Symlink(src, dst); symlinkErr != nil {
					return fmt.Errorf("symlink %s: %w", name, symlinkErr)
				}
			}
		case SnapshotFileCOW:
			cowPairs = append(cowPairs, [2]string{dst, src})
		case SnapshotFileMeta:
			if err := copyFile(dst, src); err != nil {
				return fmt.Errorf("copy %s: %w", name, err)
			}
		}
	}
	return copyPairs(ctx, cowPairs)
}

// CleanSnapshotFiles removes snapshot-specific files from runDir.
func CleanSnapshotFiles(runDir string, match func(name string) bool) error {
	entries, err := os.ReadDir(runDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		t := entry.Type()
		if !t.IsRegular() && t&os.ModeSymlink == 0 {
			continue
		}
		if match(entry.Name()) {
			if removeErr := os.Remove(filepath.Join(runDir, entry.Name())); removeErr != nil {
				return fmt.Errorf("remove %s: %w", entry.Name(), removeErr)
			}
		}
	}
	return nil
}

func WaitForSocket(ctx context.Context, socketPath string, pid int, timeout time.Duration, processName string) error {
	return utils.WaitFor(ctx, timeout, socketReadyPollInterval, func() (bool, error) {
		if utils.CheckSocket(socketPath) == nil {
			return true, nil
		}
		if !utils.IsProcessAlive(pid) {
			return false, fmt.Errorf("%s exited before socket was ready", processName)
		}
		return false, nil
	})
}

// StartInScope starts a helper of vmID in the VM's cgroup scope, outside the cgroup of whatever launched it, so a restart of that service does not end the helper.
func StartInScope(cmd *exec.Cmd, cgroupParentDir, vmID string) error {
	scope, err := os.Open(cgroup.ScopeDir(cgroupParentDir, vmID))
	if err != nil {
		return fmt.Errorf("open cgroup scope: %w", err)
	}
	defer scope.Close() //nolint:errcheck
	setCmdCgroupFD(cmd, scope)
	return cmd.Start()
}

func removeVMDirs(runDir, logDir string) error {
	return errors.Join(
		os.RemoveAll(runDir),
		os.RemoveAll(logDir),
	)
}

func buildIPParams(networkConfigs []*types.NetworkConfig, vmName string, dnsServers []string) string {
	var params strings.Builder
	fmt.Fprintf(&params, " cocoon.hostname=%s", vmName)
	dns := strings.Join(dnsServers[:min(len(dnsServers), 2)], ":")
	for i, n := range networkConfigs {
		if n.Network == nil || n.Network.IP == "" {
			continue
		}
		fmt.Fprintf(&params, " ip=%s::%s:%s::eth%d:off",
			n.Network.IP, n.Network.Gateway,
			net.IP(net.CIDRMask(n.Network.Prefix, 32)).String(), i)
		if dns != "" {
			params.WriteString(":" + dns)
		}
	}
	return params.String()
}

func copyFile(dst, src string) error {
	return utils.CopyWithCleanup(dst, src, utils.NoSync, func(srcFile, dstFile *os.File) error {
		fi, err := srcFile.Stat()
		if err != nil {
			return err
		}
		if err = dstFile.Chmod(fi.Mode()); err != nil {
			return err
		}
		_, err = io.Copy(dstFile, srcFile)
		return err
	})
}

// mergeDirInto renames entries from src to dst, overwriting existing files.
func mergeDirInto(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return fmt.Errorf("read staging dir: %w", err)
	}
	for _, e := range entries {
		srcPath := filepath.Join(src, e.Name())
		dstPath := filepath.Join(dst, e.Name())
		if err := os.Rename(srcPath, dstPath); err != nil {
			return fmt.Errorf("rename %s to %s: %w", srcPath, dstPath, err)
		}
	}
	return nil
}

func validateHostCPU(cpu int) error {
	maxCPU := HostCPUCount()
	if cpu > maxCPU {
		return utils.Invalidf("requested %d vCPUs exceeds host cores (%d)", cpu, maxCPU)
	}
	return nil
}

// validateRoleSequence checks sidecar is a role+serial prefix of rec; cidata is the only disk rec may add.
func validateRoleSequence(sidecar, rec []*types.StorageConfig) error {
	rec = RecordDisksForSidecar(sidecar, rec)
	if len(sidecar) > len(rec) {
		return fmt.Errorf("snapshot has %d disks, record only %d", len(sidecar), len(rec))
	}
	for i, sc := range sidecar {
		if rec[i].Role != sc.Role {
			return fmt.Errorf("disk[%d] role mismatch: snapshot=%s record=%s", i, sc.Role, rec[i].Role)
		}
		if rec[i].Serial != sc.Serial {
			return fmt.Errorf("disk[%d] serial mismatch: snapshot=%q record=%q", i, sc.Serial, rec[i].Serial)
		}
	}
	for i := len(sidecar); i < len(rec); i++ {
		if rec[i].Role != types.StorageRoleCidata {
			return fmt.Errorf("disk[%d] only present in record must be cidata, got %s", i, rec[i].Role)
		}
	}
	return nil
}

func enterNetns(nsPath string) (restore func(), err error) {
	runtime.LockOSThread()

	orig, err := netns.Get()
	if err != nil {
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("get current netns: %w", err)
	}

	target, err := netns.GetFromPath(nsPath)
	if err != nil {
		_ = orig.Close()
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("open netns %s: %w", nsPath, err)
	}
	defer target.Close() //nolint:errcheck

	if err := netns.Set(target); err != nil {
		_ = orig.Close()
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("setns %s: %w", nsPath, err)
	}

	return func() {
		_ = netns.Set(orig)
		_ = orig.Close()
		runtime.UnlockOSThread()
	}, nil
}

// snapshotResidentBasename returns the basename for sidecar entries inside srcDir; "" for shared base layers (not in tar).
func snapshotResidentBasename(sc *types.StorageConfig) string {
	switch sc.Role {
	case types.StorageRoleData:
		return DataDiskBaseName(sc.Serial)
	case types.StorageRoleCOW, types.StorageRoleCidata:
		return filepath.Base(sc.Path)
	default:
		return ""
	}
}

func hostCPUCountAt(path string) int {
	cpus, err := cgroup.ReadCPUList(path)
	if err != nil || len(cpus) == 0 {
		return runtime.NumCPU()
	}
	return len(cpus)
}
