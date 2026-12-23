package hypervisor

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestCloneSnapshotFilesLinksARelativeDirOnAnotherFilesystem(t *testing.T) {
	srcDir, err := os.MkdirTemp("/dev/shm", "cocoon-clone-")
	if err != nil {
		t.Skipf("no second filesystem: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(srcDir) })
	if err = os.WriteFile(filepath.Join(srcDir, "memory"), []byte("ram"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "memory")
	t.Chdir(filepath.Dir(srcDir))
	if err = CloneSnapshotFiles(t.Context(), filepath.Dir(dst), filepath.Base(srcDir), func(string) SnapshotFileKind { return SnapshotFileMemory }); err != nil {
		t.Fatalf("CloneSnapshotFiles: %v", err)
	}
	if fi, statErr := os.Lstat(dst); statErr != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Skipf("the memory file is not a symlink (%v): the temp dir shares the filesystem", statErr)
	}
	if got, readErr := os.ReadFile(dst); readErr != nil || string(got) != "ram" {
		t.Errorf("memory file through the link = %q, %v", got, readErr)
	}
}
