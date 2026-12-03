package marmotd

import (
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/takara9/marmot/api"
)

const (
	cpuFreqMaxKHzPath    = "/sys/devices/system/cpu/cpu0/cpufreq/cpuinfo_max_freq"
	cpuFreqMinKHzPath    = "/sys/devices/system/cpu/cpu0/cpufreq/cpuinfo_min_freq"
	kHzPerMHz            = 1000.0
	cpuInfoModelNameKey  = "model name"
	cpuInfoBogoMipsKey   = "bogomips"
	cpuInfoKeyValueDelim = ":"
)

// hostCPUInfo は CPU の静的な情報（実行中に変化しない値）を表す。
type hostCPUInfo struct {
	model    string
	maxMHz   float64
	minMHz   float64
	bogoMips float64
}

var readCPUInfoFile = os.ReadFile

var hostCPUInfoState struct {
	once sync.Once
	info hostCPUInfo
}

// loadHostCPUInfo は CPU 情報を初回のみ取得し、以降はキャッシュを返す。
func loadHostCPUInfo() hostCPUInfo {
	hostCPUInfoState.once.Do(func() {
		hostCPUInfoState.info = collectHostCPUInfo()
	})
	return hostCPUInfoState.info
}

func collectHostCPUInfo() hostCPUInfo {
	var info hostCPUInfo
	if data, err := readCPUInfoFile(procCPUInfoPath); err == nil {
		info = parseProcCPUInfo(string(data))
	}
	info.maxMHz = readCPUFreqMHz(cpuFreqMaxKHzPath)
	info.minMHz = readCPUFreqMHz(cpuFreqMinKHzPath)
	return info
}

// parseProcCPUInfo は /proc/cpuinfo から、最初に現れる model name と bogomips を取り出す。
func parseProcCPUInfo(content string) hostCPUInfo {
	var info hostCPUInfo
	for _, line := range strings.Split(content, "\n") {
		key, value, ok := strings.Cut(line, cpuInfoKeyValueDelim)
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		switch key {
		case cpuInfoModelNameKey:
			if info.model == "" {
				info.model = value
			}
		case cpuInfoBogoMipsKey:
			if info.bogoMips == 0 {
				if v, err := strconv.ParseFloat(value, 64); err == nil {
					info.bogoMips = v
				}
			}
		}
	}
	return info
}

// readCPUFreqMHz は cpufreq の sysfs ファイル（kHz）を MHz で返す。取得できない場合は 0。
func readCPUFreqMHz(path string) float64 {
	data, err := readCPUInfoFile(path)
	if err != nil {
		return 0
	}
	kHz, err := strconv.ParseFloat(strings.TrimSpace(string(data)), 64)
	if err != nil || kHz <= 0 {
		return 0
	}
	return kHz / kHzPerMHz
}

// applyHostCPUInfo は取得できた CPU 情報だけを capacity に設定する。
func applyHostCPUInfo(capacity *api.HostCapacity, info hostCPUInfo) {
	if capacity == nil {
		return
	}
	if info.model != "" {
		model := info.model
		capacity.CpuModel = &model
	}
	if info.maxMHz > 0 {
		v := info.maxMHz
		capacity.CpuMaxMHz = &v
	}
	if info.minMHz > 0 {
		v := info.minMHz
		capacity.CpuMinMHz = &v
	}
	if info.bogoMips > 0 {
		v := info.bogoMips
		capacity.BogoMips = &v
	}
}
