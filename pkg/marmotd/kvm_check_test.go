package marmotd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseVirtualizationFlag(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"intel", "processor\t: 0\nflags\t\t: fpu vme vmx sse\n", "vmx"},
		{"amd", "flags\t\t: fpu svm sse\n", "svm"},
		{"none", "flags\t\t: fpu vme sse\n", ""},
		{"substring is not a match", "flags\t\t: fpu vmxe notsvm\n", ""},
		{"vmx outside flags line", "model name\t: vmx cpu\nflags\t\t: fpu\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseVirtualizationFlag(strings.NewReader(tt.in))
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCheckKVMSupport(t *testing.T) {
	dir := t.TempDir()
	cpuOK := filepath.Join(dir, "cpuinfo-ok")
	cpuNG := filepath.Join(dir, "cpuinfo-ng")
	modules := filepath.Join(dir, "modules")
	if err := os.WriteFile(cpuOK, []byte("flags : fpu vmx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cpuNG, []byte("flags : fpu\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modules, []byte("kvm_intel 1 0 - Live 0x0\nkvm 1 1 kvm_intel, Live 0x0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 通常ファイルはデバイスファイルではないため、/dev/kvm の代用にはならない
	notDevice := filepath.Join(dir, "kvm")
	if err := os.WriteFile(notDevice, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")

	if err := checkKVMSupport(notDevice, cpuOK, modules, missing); err == nil {
		t.Fatal("expected error when /dev/kvm is not a device")
	}
	if err := checkKVMSupport(missing, cpuOK, modules, missing); err == nil {
		t.Fatal("expected error when /dev/kvm is missing")
	}
	err := checkKVMSupport("/dev/null", cpuNG, modules, missing)
	if err == nil || !strings.Contains(err.Error(), "vmx/svm") {
		t.Fatalf("expected vmx/svm error, got %v", err)
	}
	// /dev/null はデバイスファイルなので、vmx があれば成功する
	if err := checkKVMSupport("/dev/null", cpuOK, modules, missing); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
