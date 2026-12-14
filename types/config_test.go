package types

import (
	"encoding/json/v2"
	"testing"
)

func TestConfigKeepsCgroupKnobsAtTheTopLevelOfItsJSON(t *testing.T) {
	const stored = `{"pci":true,"cpu_weight":100,"cpu_quota_us":20000,"cpu_period_us":100000,"cpu_burst_us":-1,"cpuset_cpus":"0-1"}`
	var cfg Config
	if err := json.Unmarshal([]byte(stored), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	want := CgroupKnobs{CPUWeight: 100, CPUQuotaUs: 20000, CPUPeriodUs: 100000, CPUBurstUs: -1, CPUSetCPUs: "0-1"}
	if !cfg.PCI || cfg.CgroupKnobs != want {
		t.Fatalf("decoded %+v, want PCI and knobs %+v", cfg, want)
	}
	got, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(got) != stored {
		t.Errorf("re-encoded %s, want %s", got, stored)
	}
}
