package marmotd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/buildinfo"
)

func TestFormatLibvirtVersion(t *testing.T) {
	cases := map[uint32]string{
		10000000: "10.0.0",
		9005001:  "9.5.1",
		8000000:  "8.0.0",
	}
	for in, want := range cases {
		if got := formatLibvirtVersion(in); got != want {
			t.Errorf("formatLibvirtVersion(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestParseCommandVersion(t *testing.T) {
	cases := map[string]string{
		"ovs-vsctl (Open vSwitch) 3.3.0\nDB Schema 8.5.0\n": "3.3.0",
		"ovs-vsctl (Open vSwitch) 2.17.9":                   "2.17.9",
		"ovn-nbctl 24.03.2\nOpen vSwitch Library 3.3.0\n":   "24.03.2",
		"":     "",
		"  \n": "",
	}
	for in, want := range cases {
		if got := parseCommandVersion(in); got != want {
			t.Errorf("parseCommandVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCollectRuntimeVersionsNilMarmot(t *testing.T) {
	if got := collectRuntimeVersions(nil); got != (runtimeVersions{}) {
		t.Errorf("collectRuntimeVersions(nil) = %+v, want zero value", got)
	}
}

func TestApiGetVersionIncludesBuildInfoAndOmitsUnavailable(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/version", nil)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)

	s := &Server{}
	if err := s.ApiGetVersion(ctx); err != nil {
		t.Fatal(err)
	}

	var got api.Version
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ServerBuild == nil || got.ServerBuild.GoVersion == nil || *got.ServerBuild.GoVersion == "" {
		t.Errorf("serverBuild must include goVersion: %+v", got.ServerBuild)
	}
	if got.ApiVersion == nil || *got.ApiVersion != buildinfo.APIVersion {
		t.Errorf("apiVersion = %v", got.ApiVersion)
	}
	// Ma が nil の場合 etcd/libvirt は取得できず、応答から省略される
	if got.EtcdVersion != nil || got.LibvirtVersion != nil {
		t.Errorf("unavailable versions must be omitted: etcd=%v libvirt=%v", got.EtcdVersion, got.LibvirtVersion)
	}
}
