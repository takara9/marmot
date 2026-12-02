package buildinfo

import (
	"os"
	"regexp"
	"testing"

	"github.com/takara9/marmot/api"
)

func ptr(s string) *string { return &s }

func TestFormat(t *testing.T) {
	full := &api.BuildInfo{
		BuildNumber: ptr("12"), Commit: ptr("abc1234-dirty"), BuildDate: ptr("2026-12-02T02:40:00Z"),
		GoVersion: ptr("go1.27.4"), Os: ptr("linux"), Arch: ptr("amd64"),
	}
	want := "build 12, commit abc1234-dirty, 2026-12-02T02:40:00Z, go1.27.4, linux/amd64"
	if got := Format(full); got != want {
		t.Errorf("Format() = %q, want %q", got, want)
	}

	if got := Format(nil); got != "" {
		t.Errorf("Format(nil) = %q, want empty", got)
	}
	if got := Format(&api.BuildInfo{Commit: ptr(" ")}); got != "" {
		t.Errorf("Format(blank) = %q, want empty", got)
	}
}

func TestFormatVersion(t *testing.T) {
	if got := FormatVersion("0.40.0", nil); got != "0.40.0" {
		t.Errorf("FormatVersion(nil) = %q", got)
	}
	b := &api.BuildInfo{BuildNumber: ptr("7")}
	if got := FormatVersion("0.40.0", b); got != "0.40.0 (build 7)" {
		t.Errorf("FormatVersion() = %q", got)
	}
}

func TestVersionLines(t *testing.T) {
	v := api.Version{
		ClientVersion: "0.40.0",
		ClientBuild:   &api.BuildInfo{BuildNumber: ptr("7")},
		ServerVersion: ptr("0.40.0\n"),
		ServerBuild:   &api.BuildInfo{BuildNumber: ptr("8")},
		ApiVersion:    ptr("0.1.0"),
		EtcdVersion:   ptr("3.6.8"),
		OvsVersion:    ptr("3.3.0"),
		OvnVersion:    ptr("24.03.2"),
	}
	want := []string{
		"Server version  = 0.40.0 (build 8)",
		"API version     = 0.1.0",
		"etcd version    = 3.6.8",
		"OVS version     = 3.3.0",
		"OVN version     = 24.03.2",
		"Client version  = 0.40.0 (build 7)",
	}
	got := VersionLines(v)
	if len(got) != len(want) {
		t.Fatalf("VersionLines() = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i, got[i], want[i])
		}
	}

	// サーバー情報が取得できない場合はクライアントのみ
	got = VersionLines(api.Version{ClientVersion: "0.40.0"})
	if len(got) != 1 || got[0] != "Client version  = 0.40.0" {
		t.Errorf("client only: %q", got)
	}
}

func TestGetDefaultsToUnknown(t *testing.T) {
	b := Get()
	if *b.BuildNumber != "unknown" || *b.Commit != "unknown" || *b.BuildDate != "unknown" {
		t.Errorf("unexpected defaults: %+v", b)
	}
	if *b.GoVersion == "" || *b.Os == "" || *b.Arch == "" {
		t.Errorf("runtime fields must be set: %+v", b)
	}
}

func TestAPIVersionMatchesSpec(t *testing.T) {
	data, err := os.ReadFile("../../api/marmot-api-v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^info:\n  version: (\S+)`).FindSubmatch(data)
	if m == nil {
		t.Fatal("info.version not found in marmot-api-v1.yaml")
	}
	if string(m[1]) != APIVersion {
		t.Errorf("APIVersion = %q, but marmot-api-v1.yaml info.version = %q", APIVersion, m[1])
	}
}
