package marmotd

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type nodeRecordingSource struct {
	*fakeClusterSource
	nodes []string
}

func (s *nodeRecordingSource) GetNodeOverrides(node string) (json.RawMessage, error) {
	s.nodes = append(s.nodes, node)
	return s.fakeClusterSource.GetNodeOverrides(node)
}

func writeConfigFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "marmotd.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func failingConnector(t *testing.T) clusterConfigConnector {
	return func(string) (ClusterConfigSource, func(), error) {
		t.Helper()
		t.Fatal("etcd must not be contacted")
		return nil, nil, nil
	}
}

func TestLoadEffectiveConfig_LocalEtcdUsesFileOnly(t *testing.T) {
	path := writeConfigFile(t, `{"node_name":"file-node","etcd_url":"http://127.0.0.1:2379","domain":"file.example"}`)

	result, err := loadEffectiveConfig(path, "os-host", "", failingConnector(t))
	if err != nil {
		t.Fatal(err)
	}
	if result.Source != ClusterConfigSourceLocal || result.Config.Domain != "file.example" {
		t.Fatalf("unexpected result: source=%s domain=%s", result.Source, result.Config.Domain)
	}
	if result.Config.NodeName != "os-host" {
		t.Fatalf("node name override not applied: %s", result.Config.NodeName)
	}
}

func TestLoadEffectiveConfig_MissingFileUsesDefaults(t *testing.T) {
	result, err := loadEffectiveConfig(filepath.Join(t.TempDir(), "absent.json"), "", "", failingConnector(t))
	if err != nil {
		t.Fatal(err)
	}
	if result.Source != ClusterConfigSourceLocal || result.Config == nil {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestLoadEffectiveConfig_AppliesSharedConfigWithOverridesForGivenNodeName(t *testing.T) {
	path := writeConfigFile(t, `{"node_name":"file-node","etcd_url":"http://10.1.0.13:2379","domain":"local.example"}`)
	src := &nodeRecordingSource{fakeClusterSource: enabledClusterSource(`{"domain":"labo.local","overlay_mtu":1442}`, `{"overlay_mtu":1400}`)}
	closed := false
	connect := func(url string) (ClusterConfigSource, func(), error) {
		if url != "http://10.1.0.13:2379" {
			t.Fatalf("unexpected etcd url: %s", url)
		}
		return src, func() { closed = true }, nil
	}

	result, err := loadEffectiveConfig(path, "os-host", filepath.Join(t.TempDir(), "cache.json"), connect)
	if err != nil {
		t.Fatal(err)
	}
	if result.Source != ClusterConfigSourceEtcd || result.Config.Domain != "labo.local" || result.Config.OverlayMTU != 1400 {
		t.Fatalf("unexpected config: source=%s domain=%s mtu=%d", result.Source, result.Config.Domain, result.Config.OverlayMTU)
	}
	if len(src.nodes) != 1 || src.nodes[0] != "os-host" {
		t.Fatalf("node_overrides must be read with the given node name: %v", src.nodes)
	}
	if !closed {
		t.Fatal("the etcd client was not closed")
	}
}

func TestLoadEffectiveConfig_ConnectFailureFallsBackToCacheOrFails(t *testing.T) {
	path := writeConfigFile(t, `{"node_name":"hv2","etcd_url":"http://10.1.0.13:2379"}`)
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	connect := func(string) (ClusterConfigSource, func(), error) {
		return nil, nil, errors.New("dial failed")
	}

	if _, err := loadEffectiveConfig(path, "hv2", cachePath, connect); err == nil {
		t.Fatal("expected an error without a cache")
	}

	cache := ClusterConfigCache{NodeName: "hv2", Shared: json.RawMessage(`{"domain":"cached.example"}`)}
	if err := WriteClusterConfigCache(cachePath, cache); err != nil {
		t.Fatal(err)
	}
	result, err := loadEffectiveConfig(path, "hv2", cachePath, connect)
	if err != nil {
		t.Fatal(err)
	}
	if result.Source != ClusterConfigSourceCache || result.Config.Domain != "cached.example" {
		t.Fatalf("unexpected result: source=%s domain=%s", result.Source, result.Config.Domain)
	}
}

// 到達できない etcd でも、起動がキャッシュへ切り替わること（待ち続けないこと）を確認する。
func TestLoadEffectiveConfig_UnreachableEtcdFallsBackToCache(t *testing.T) {
	path := writeConfigFile(t, `{"node_name":"hv2","etcd_url":"http://192.0.2.1:2379"}`)
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	cache := ClusterConfigCache{NodeName: "hv2", Shared: json.RawMessage(`{"domain":"cached.example"}`)}
	if err := WriteClusterConfigCache(cachePath, cache); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	var result *ClusterConfigResult
	var err error
	go func() {
		defer close(done)
		result, err = loadEffectiveConfig(path, "hv2", cachePath, connectClusterConfigSource)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("startup is blocked while etcd is unreachable")
	}
	if err != nil {
		t.Fatal(err)
	}
	if result.Source != ClusterConfigSourceCache || result.Config.Domain != "cached.example" {
		t.Fatalf("unexpected result: source=%s domain=%s", result.Source, result.Config.Domain)
	}
}

func TestLoadEffectiveConfig_InvalidFileIsAnError(t *testing.T) {
	path := writeConfigFile(t, `{not json`)
	if _, err := loadEffectiveConfig(path, "", "", failingConnector(t)); err == nil {
		t.Fatal("expected an error for a malformed file")
	}
}
