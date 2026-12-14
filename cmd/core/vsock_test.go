package core

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadHybridVsockReply(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr string
	}{
		{name: "ok line", input: "OK 1024\n", want: "OK 1024\n"},
		{name: "stops at newline (next bytes preserved)", input: "OK 5\nLEFTOVER", want: "OK 5\n"},
		{name: "no newline EOF", input: "OK 5", wantErr: "EOF"},
		{name: "overflow", input: strings.Repeat("a", hybridVsockReplyMax+1), wantErr: "exceeds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readHybridVsockReply(strings.NewReader(tt.input))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("got err=%v, want contains %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDialHybridVsock_ConnectHandshake(t *testing.T) {
	sockPath := shortSockPath(t, "vsock.uds")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	tests := []struct {
		name    string
		reply   string
		wantErr string
	}{
		{name: "OK accepted", reply: "OK 9001\n"},
		{name: "rejected", reply: "Failed\n", wantErr: "Failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			done := make(chan struct{})
			go func() {
				defer close(done)
				server, aErr := ln.Accept()
				if aErr != nil {
					return
				}
				defer server.Close()
				buf := make([]byte, 64)
				n, _ := server.Read(buf)
				want := "CONNECT 1024\n"
				if string(buf[:n]) != want {
					t.Errorf("server got %q, want %q", buf[:n], want)
				}
				_, _ = server.Write([]byte(tt.reply))
			}()

			conn, err := DialHybridVsock(t.Context(), sockPath, 1024)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("got err=%v, want contains %q", err, tt.wantErr)
				}
				<-done
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			_ = conn.Close()
			<-done
		})
	}
}

func shortSockPath(t *testing.T, name string) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "cocoon-")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, name)
}
