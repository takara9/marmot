package marmotd

import (
	"errors"
	"testing"

	"github.com/takara9/marmot/api"
)

const sampleProcCPUInfo = `processor	: 0
vendor_id	: AuthenticAMD
model name	: AMD Ryzen 5 3600 6-Core Processor
bogomips	: 7200.22

processor	: 1
model name	: Another Model
bogomips	: 1.00
`

func TestParseProcCPUInfo(t *testing.T) {
	got := parseProcCPUInfo(sampleProcCPUInfo)
	if got.model != "AMD Ryzen 5 3600 6-Core Processor" {
		t.Errorf("model = %q, want the first model name", got.model)
	}
	if got.bogoMips != 7200.22 {
		t.Errorf("bogoMips = %v, want 7200.22", got.bogoMips)
	}

	if empty := parseProcCPUInfo(""); empty != (hostCPUInfo{}) {
		t.Errorf("empty input must give zero value, got %+v", empty)
	}
}

func TestCollectHostCPUInfoReadsFrequencies(t *testing.T) {
	orig := readCPUInfoFile
	t.Cleanup(func() { readCPUInfoFile = orig })
	files := map[string]string{
		procCPUInfoPath:   sampleProcCPUInfo,
		cpuFreqMaxKHzPath: "4208203\n",
		// min は読めない（cpufreq が無い環境）
	}
	readCPUInfoFile = func(path string) ([]byte, error) {
		if v, ok := files[path]; ok {
			return []byte(v), nil
		}
		return nil, errors.New("not found")
	}

	got := collectHostCPUInfo()
	if got.maxMHz != 4208.203 || got.minMHz != 0 {
		t.Errorf("frequencies = max %v / min %v, want 4208.203 / 0", got.maxMHz, got.minMHz)
	}

	capacity := &api.HostCapacity{}
	applyHostCPUInfo(capacity, got)
	if capacity.CpuModel == nil || capacity.CpuMaxMHz == nil || capacity.BogoMips == nil {
		t.Fatalf("available values must be set: %+v", capacity)
	}
	if capacity.CpuMinMHz != nil {
		t.Errorf("unavailable cpuMinMHz must be omitted, got %v", *capacity.CpuMinMHz)
	}
}
