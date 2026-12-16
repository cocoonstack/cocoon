package api

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cocoonstack/cocoon-agent/agent"
	"github.com/cocoonstack/cocoon/config"
	"github.com/cocoonstack/cocoon/hypervisor"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

func TestSignalReseedSkipsWindows(t *testing.T) {
	vm := &types.VM{ID: "vm1", Config: types.VMConfig{Windows: true}, VsockSocket: "/tmp/whatever.sock"}
	if signalReseed(t.Context(), vm, true) {
		t.Error("attempted reseed on a Windows guest, want skip")
	}
}

func TestSignalReseedSkipsNoVsock(t *testing.T) {
	vm := &types.VM{ID: "vm1"}
	if signalReseed(t.Context(), vm, true) {
		t.Error("attempted reseed with no vsock, want skip")
	}
}

func TestSignalReseedHasItsOwnLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		saved := dialVsock
		t.Cleanup(func() { dialVsock = saved })
		dialVsock = func(ctx context.Context, _ string, _ uint32) (io.ReadWriteCloser, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		start := time.Now()
		signalReseed(t.Context(), &types.VM{ID: "vm1", VsockSocket: "vsock.sock"}, true)
		if took := time.Since(start); took != 16*time.Second {
			t.Fatalf("signalReseed returned after %v, want 16s", took)
		}
	})
}

func TestReseedVMNoVsock(t *testing.T) {
	vm := &types.VM{ID: "vm1"}
	err := ReseedVM(t.Context(), vm, false)
	if !errors.Is(err, ErrVsockNotConfigured) {
		t.Fatalf("got err=%v, want ErrVsockNotConfigured", err)
	}
}

func TestReseedVMCtxCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	vm := &types.VM{ID: "vm1", VsockSocket: "/tmp/does-not-matter.sock"}
	if err := ReseedVM(ctx, vm, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("got err=%v, want context.Canceled", err)
	}
}

func TestReseedVMAgentRejectionNotRetried(t *testing.T) {
	sock := shortSockPath(t, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	var accepts atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			br := bufio.NewReader(conn)
			_, _ = br.ReadString('\n')
			_, _ = io.WriteString(conn, "OK 1\n")
			_, _ = br.ReadString('\n')
			_ = agent.NewEncoder(conn).Encode(agent.Message{Type: agent.MsgError, Message: "version skew"})
			_ = conn.Close()
		}
	}()

	vm := &types.VM{ID: "vm1", VsockSocket: sock}
	err = ReseedVM(t.Context(), vm, false)
	if err == nil || !strings.Contains(err.Error(), "version skew") {
		t.Fatalf("err = %v, want it to carry the agent's rejection", err)
	}
	_ = ln.Close()
	<-done
	if n := accepts.Load(); n != 1 {
		t.Errorf("agent accepted %d times; a live rejection must not be retried (want 1)", n)
	}
}

func TestReseedVMWaitsForTheGuest(t *testing.T) {
	const refusalDelay = 10 * time.Millisecond
	tests := []struct {
		name        string
		listenAfter time.Duration
		acceptAfter time.Duration
		replyAfter  time.Duration
		cancelAfter time.Duration
		wantErr     string
		wantAfter   time.Duration
	}{
		{name: "late reply", replyAfter: 2 * time.Minute, wantErr: "<nil>", wantAfter: 2 * time.Minute},
		{name: "late handshake", acceptAfter: 50 * time.Second, wantErr: "<nil>", wantAfter: 50 * time.Second},
		{name: "late listener", listenAfter: 50 * time.Second, wantErr: "<nil>", wantAfter: 25 * (reseedRetryDelay + refusalDelay)},
		{name: "no listener", listenAfter: time.Hour, wantErr: "reseed: dial agent: EOF", wantAfter: time.Minute},
		{name: "canceled while redialling", listenAfter: time.Hour, cancelAfter: 3 * time.Second, wantErr: "context canceled", wantAfter: 3 * time.Second},
		{name: "no handshake", acceptAfter: time.Hour, wantErr: "reseed: dial agent: context deadline exceeded", wantAfter: time.Minute},
		{name: "no reply", replyAfter: time.Hour, wantErr: "reseed: context deadline exceeded", wantAfter: 5 * time.Minute},
		{name: "no reply after a late handshake", acceptAfter: 50 * time.Second, replyAfter: time.Hour, wantErr: "reseed: context deadline exceeded", wantAfter: 5 * time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				saved := dialVsock
				t.Cleanup(func() { dialVsock = saved })
				dialVsock = func(ctx context.Context, _ string, _ uint32) (io.ReadWriteCloser, error) {
					if time.Since(start) < tt.listenAfter {
						time.Sleep(refusalDelay)
						return nil, io.EOF
					}
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(tt.acceptAfter):
					}
					host, guest := net.Pipe()
					go func() {
						defer func() { _ = guest.Close() }()
						br := bufio.NewReader(guest)
						_, _ = br.ReadString('\n')
						reply := time.AfterFunc(tt.replyAfter, func() {
							_ = agent.NewEncoder(guest).Encode(agent.Message{Type: agent.MsgExit})
						})
						defer reply.Stop()
						_, _ = br.ReadString('\n')
					}()
					return host, nil
				}
				ctx := t.Context()
				if tt.cancelAfter > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					time.AfterFunc(tt.cancelAfter, cancel)
				}
				err := ReseedVM(ctx, &types.VM{ID: "vm1", VsockSocket: "vsock.sock"}, false)
				if got := time.Since(start); fmt.Sprint(err) != tt.wantErr || got != tt.wantAfter {
					t.Fatalf("ReseedVM = %v after %v, want %s after %v", err, got, tt.wantErr, tt.wantAfter)
				}
			})
		})
	}
}

func TestReseedVMStopsWhenTheVMMIsGone(t *testing.T) {
	closed := shortSockPath(t, "closed.sock")
	ln, err := net.Listen("unix", closed)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close()
	removed := shortSockPath(t, "removed.sock")
	tests := []struct {
		name, sock, want string
	}{
		{"socket removed", removed, "reseed: dial agent: dial unix " + removed + ": connect: no such file or directory"},
		{"socket closed", closed, "reseed: dial agent: dial unix " + closed + ": connect: connection refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			err := ReseedVM(t.Context(), &types.VM{ID: "vm1", VsockSocket: tt.sock}, false)
			if took := time.Since(start); fmt.Sprint(err) != tt.want || took >= reseedRetryDelay {
				t.Fatalf("ReseedVM = %v after %v, want %s before a redial", err, took, tt.want)
			}
		})
	}
}

func TestDetachReseedAppendsChildStderrToVMLog(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "hypervisor.log")
	if err := os.WriteFile(logPath, []byte("vmm line\n"), 0o600); err != nil {
		t.Fatalf("seed log: %v", err)
	}
	conf := &config.Config{RootDir: t.TempDir()}
	if !detachReseed(t.Context(), conf, reseedLogHypervisor{path: logPath}, &types.VM{ID: "vm1"}, false) {
		t.Fatal("detachReseed = false, want the child started")
	}
	var got []byte
	err := utils.WaitFor(t.Context(), 30*time.Second, 10*time.Millisecond, func() (bool, error) {
		var readErr error
		got, readErr = os.ReadFile(logPath)
		return strings.Contains(string(got), "root-dir"), readErr
	})
	if err != nil {
		t.Fatalf("child stderr never reached the log: %v (log: %q)", err, got)
	}
	if !strings.HasPrefix(string(got), "vmm line\n") {
		t.Errorf("log %q lost its existing content", got)
	}
}

func TestDetachReseedStartsWithoutAnOpenableLog(t *testing.T) {
	conf := &config.Config{RootDir: t.TempDir()}
	tests := []struct {
		name  string
		hyper reseedLogHypervisor
	}{
		{name: "log path lookup fails", hyper: reseedLogHypervisor{err: errors.New("record gone")}},
		{name: "log dir missing", hyper: reseedLogHypervisor{path: filepath.Join(t.TempDir(), "missing", "hypervisor.log")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !detachReseed(t.Context(), conf, tt.hyper, &types.VM{ID: "vm1"}, false) {
				t.Error("detachReseed = false, want the child started")
			}
		})
	}
}

type reseedLogHypervisor struct {
	hypervisor.Hypervisor
	path string
	err  error
}

func (h reseedLogHypervisor) LogPath(context.Context, string) (string, error) {
	return h.path, h.err
}
