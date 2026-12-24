package cloudhypervisor

import (
	"context"
	"encoding/json/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/utils"
)

func TestPauseAndResumeAcceptTheStateTheVMIsIn(t *testing.T) {
	tests := []struct {
		name    string
		op      func(context.Context, *http.Client) error
		state   string
		refusal string
		wantErr bool
	}{
		{name: "pause of a paused VM, v55", op: pauseVM, state: chStatePaused, refusal: `["Invalid transition: InvalidStateTransition(Paused, Paused)"]`},
		{name: "pause of a paused VM, dev", op: pauseVM, state: chStatePaused, refusal: `["Invalid transition: Invalid VM state transition: Paused to Paused"]`},
		{name: "resume of a running VM, v55", op: resumeVM, state: chStateRunning, refusal: `["Invalid transition: InvalidStateTransition(Running, Running)"]`},
		{name: "resume of a running VM, dev", op: resumeVM, state: chStateRunning, refusal: `["Invalid transition: Invalid VM state transition: Running to Running"]`},
		{name: "resume of a running VM, typed errors", op: resumeVM, state: chStateRunning, refusal: `["Invalid transition","Invalid VM state transition: Running to Running"]`},
		{name: "failed pause of a running VM", op: pauseVM, state: chStateRunning, refusal: `["Could not pause the VM"]`, wantErr: true},
		{name: "failed resume of a paused VM", op: resumeVM, state: chStatePaused, refusal: `["Could not resume the VM"]`, wantErr: true},
		{name: "vm.info fails too", op: resumeVM, refusal: `["Could not resume the VM"]`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hc := utils.NewSocketHTTPClient(serveCHHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/vm.info" || tt.state == "" {
					http.Error(w, tt.refusal, http.StatusInternalServerError)
					return
				}
				if err := json.MarshalWrite(w, chVMInfoResponse{State: tt.state}); err != nil {
					t.Errorf("encode vm.info: %v", err)
				}
			})))

			err := tt.op(t.Context(), hc)

			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want an error: %v", err, tt.wantErr)
			}
			if tt.wantErr && !strings.Contains(err.Error(), "PUT ") {
				t.Errorf("err = %v, want the refusal itself", err)
			}
		})
	}
}

func TestSaveConsolePTYWritesQueriedPath(t *testing.T) {
	runDir := t.TempDir()
	sockPath := serveVMInfo(t, "/dev/pts/7")

	saveConsolePTY(t.Context(), "vm1", runDir, sockPath, true)

	got, err := os.ReadFile(hypervisor.ConsolePTYPath(runDir))
	if err != nil {
		t.Fatalf("read console.pty: %v", err)
	}
	if string(got) != "/dev/pts/7" {
		t.Errorf("console.pty = %q, want %q", got, "/dev/pts/7")
	}
}

func TestSaveConsolePTYSkipsUEFI(t *testing.T) {
	runDir := t.TempDir()

	saveConsolePTY(t.Context(), "vm1", runDir, serveVMInfo(t, "/dev/pts/7"), false)

	if utils.FileExists(hypervisor.ConsolePTYPath(runDir)) {
		t.Error("console.pty written for a UEFI boot")
	}
}

func TestConfirmVMBootedAcceptsARunningVM(t *testing.T) {
	sockPath := serveVMState(t, chStateRunning)

	if err := confirmVMBooted(t.Context(), utils.NewSocketHTTPClient(sockPath), os.Getpid(), time.Second); err != nil {
		t.Fatalf("confirmVMBooted: %v", err)
	}
}

func TestConfirmVMBootedWaitsOutACreatedVM(t *testing.T) {
	sockPath := serveVMState(t, "Created")

	err := confirmVMBooted(t.Context(), utils.NewSocketHTTPClient(sockPath), os.Getpid(), 50*time.Millisecond)

	if err == nil {
		t.Fatal("confirmVMBooted accepted a VM that had been created but never booted")
	}
	if !strings.Contains(err.Error(), "wait for a running VM") {
		t.Errorf("err = %v, want the unbooted VM named", err)
	}
}

func TestConfirmVMBootedFailsFastWhenTheVMMIsGone(t *testing.T) {
	sockPath := serveVMState(t, chStateRunning)
	if err := os.Remove(sockPath); err != nil {
		t.Fatalf("remove %s: %v", sockPath, err)
	}

	err := confirmVMBooted(t.Context(), utils.NewSocketHTTPClient(sockPath), reapedPID(t), time.Second)

	if err == nil {
		t.Fatal("confirmVMBooted accepted a launch whose VMM had exited")
	}
	if !strings.Contains(err.Error(), "exited before the VM booted") {
		t.Errorf("err = %v, want the dead VMM named", err)
	}
}

func serveVMState(t *testing.T, state string) string {
	t.Helper()
	return serveCHAPI(t, chVMInfoResponse{State: state})
}

func serveVMInfo(t *testing.T, ptyPath string) string {
	t.Helper()
	return serveCHAPI(t, chVMInfoResponse{Config: chVMConfig{Console: &chRuntimeFile{Mode: "Pty", File: ptyPath}}})
}

func serveCHAPI(t *testing.T, resp chVMInfoResponse) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/vm.info", func(w http.ResponseWriter, _ *http.Request) {
		if err := json.MarshalWrite(w, resp); err != nil {
			t.Errorf("encode vm.info: %v", err)
		}
	})
	return serveCHHandler(t, mux)
}

func serveCHHandler(t *testing.T, handler http.Handler) string {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "ch")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "api.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen %s: %v", sockPath, err)
	}
	srv := &http.Server{Handler: handler}
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close() })
	return sockPath
}

func reapedPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("/usr/bin/true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run /usr/bin/true: %v", err)
	}
	return cmd.Process.Pid
}
