package daemon

import (
	"testing"
	"time"

	"github.com/cocoonstack/cocoon/config"
)

func TestDaemonConfigReadsTheAPIFlags(t *testing.T) {
	conf := &config.Config{RootDir: "/var/lib/cocoon", RunDir: "/run/cocoon"}
	cmd := Command(Handler{})
	if err := cmd.ParseFlags([]string{"--write-api", "--shutdown-timeout", "5s"}); err != nil {
		t.Fatal(err)
	}
	got, err := daemonConfig(cmd, conf)
	if err != nil || !got.WriteAPI || got.ShutdownTimeout != 5*time.Second || got.Conf != conf {
		t.Fatalf("daemonConfig = %+v, %v; want the write API on, a 5s shutdown timeout and conf", got, err)
	}
	if got, err = daemonConfig(Command(Handler{}), conf); err != nil || got.WriteAPI {
		t.Fatalf("daemonConfig without flags = %+v, %v; want the write API off", got, err)
	}
	for _, v := range []string{"0s", "-1s"} {
		cmd := Command(Handler{})
		if err := cmd.ParseFlags([]string{"--shutdown-timeout", v}); err != nil {
			t.Fatal(err)
		}
		if _, err := daemonConfig(cmd, conf); err == nil {
			t.Errorf("daemonConfig accepted --shutdown-timeout %s", v)
		}
	}
}
