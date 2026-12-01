package marmotd

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
)

const (
	kvmDevicePath        = "/dev/kvm"
	procCPUInfoPath      = "/proc/cpuinfo"
	procModulesPath      = "/proc/modules"
	kvmIntelNestedPath   = "/sys/module/kvm_intel/parameters/nested"
	kvmVirtHintMessage   = "BIOS/UEFI で VT-x/AMD-V を有効にしてください。ネストした仮想マシン上の場合は、親ハイパーバイザーで nested 仮想化を有効にしてください。"
	kvmModuleHintMessage = "kvm_intel または kvm_amd カーネルモジュールをロードしてください。"
)

// CheckKVMSupport は、VMの起動に必要なハードウェア仮想化支援(vmx/svm)と /dev/kvm の有効性を確認する。
// いずれかが満たされない場合はエラーを返す。カーネルモジュールと nested の状態は情報としてログに出力する。
func CheckKVMSupport() error {
	return checkKVMSupport(kvmDevicePath, procCPUInfoPath, procModulesPath, kvmIntelNestedPath)
}

func checkKVMSupport(devicePath, cpuInfoPath, modulesPath, nestedPath string) error {
	var errs []error

	// CPUの仮想化支援機能
	cpuFlag, err := detectVirtualizationFlag(cpuInfoPath)
	switch {
	case err != nil:
		errs = append(errs, fmt.Errorf("%s を確認できません: %w", cpuInfoPath, err))
	case cpuFlag == "":
		errs = append(errs, fmt.Errorf("CPUの仮想化支援機能(vmx/svm)が有効ではありません。%s", kvmVirtHintMessage))
	default:
		slog.Info("CPU virtualization extension detected", "flag", cpuFlag)
	}

	// /dev/kvm の存在
	info, err := os.Stat(devicePath)
	switch {
	case err != nil:
		errs = append(errs, fmt.Errorf("%s を利用できません: %w。%s", devicePath, err, kvmModuleHintMessage))
	case info.Mode()&os.ModeDevice == 0:
		errs = append(errs, fmt.Errorf("%s がデバイスファイルではありません", devicePath))
	}

	// 参考情報(失敗しても停止しない)
	if modules, err := loadedKVMModules(modulesPath); err != nil {
		slog.Warn("Failed to read loaded kernel modules", "path", modulesPath, "err", err)
	} else {
		slog.Info("Loaded KVM kernel modules", "modules", modules)
	}
	if nested, err := os.ReadFile(nestedPath); err == nil {
		value := strings.TrimSpace(string(nested))
		slog.Info("kvm_intel nested parameter", "value", value)
		if value == "0" || strings.EqualFold(value, "N") {
			slog.Warn("kvm_intel nested virtualization is disabled", "path", nestedPath)
		}
	}

	return errors.Join(errs...)
}

// detectVirtualizationFlag は /proc/cpuinfo の flags 行から vmx または svm を探し、見つかったフラグ名を返す。
func detectVirtualizationFlag(cpuInfoPath string) (string, error) {
	f, err := os.Open(cpuInfoPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	return parseVirtualizationFlag(f)
}

func parseVirtualizationFlag(r io.Reader) (string, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		name, value, ok := strings.Cut(scanner.Text(), ":")
		if !ok || strings.TrimSpace(name) != "flags" {
			continue
		}
		for _, flag := range strings.Fields(value) {
			if flag == "vmx" || flag == "svm" {
				return flag, nil
			}
		}
	}
	return "", scanner.Err()
}

// loadedKVMModules は /proc/modules からロード済みの kvm 系モジュール名を返す。
func loadedKVMModules(modulesPath string) ([]string, error) {
	data, err := os.ReadFile(modulesPath)
	if err != nil {
		return nil, err
	}
	var modules []string
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[0] == "kvm" || strings.HasPrefix(fields[0], "kvm_") {
			modules = append(modules, fields[0])
		}
	}
	return modules, nil
}
