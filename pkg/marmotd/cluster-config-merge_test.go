package marmotd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

type fakeClusterSource struct {
	info         *api.ClusterInfo
	infoErr      error
	record       *db.ClusterConfigRecord
	recordErr    error
	overrides    json.RawMessage
	overridesErr error
	reads        int
}

func (f *fakeClusterSource) GetClusterInfo() (*api.ClusterInfo, error) {
	f.reads++
	if f.infoErr != nil {
		return nil, f.infoErr
	}
	return f.info, nil
}

func (f *fakeClusterSource) GetClusterConfig() (*db.ClusterConfigRecord, int64, error) {
	if f.recordErr != nil {
		return nil, 0, f.recordErr
	}
	return f.record, 1, nil
}

func (f *fakeClusterSource) GetNodeOverrides(string) (json.RawMessage, error) {
	if f.overridesErr != nil {
		return nil, f.overridesErr
	}
	return f.overrides, nil
}

func clusterNodeConfig() *MarmotdConfig {
	cfg := defaultConfig()
	cfg.NodeName = "hv2"
	cfg.EtcdURL = "http://10.1.0.13:2379"
	cfg.DefaultUnderlayInterface = "br0"
	cfg.OSVolumeGroup = "vg-os"
	cfg.DataVolumeGroup = "vg-data"
	cfg.IscsiServer = true
	return cfg
}

func enabledClusterSource(shared, overrides string) *fakeClusterSource {
	src := &fakeClusterSource{
		info:   &api.ClusterInfo{ClusterId: "id", MasterNode: "hv1"},
		record: &db.ClusterConfigRecord{Config: json.RawMessage(shared)},
	}
	if overrides == "" {
		src.overridesErr = db.ErrNotFound
	} else {
		src.overrides = json.RawMessage(overrides)
	}
	return src
}

func TestApplyClusterConfig_SharedValuesReplaceLocalAndKeepNodeValues(t *testing.T) {
	local := clusterNodeConfig()
	local.Domain = "local.example"
	local.OverlayMTU = 1300
	local.DNSUpstream = "1.1.1.1:53"

	shared := `{"domain":"labo.local","overlay_mtu":1442,"api_listen_addr":"0.0.0.0:9750","host-bridge-ip-net-addr":"192.168.1.0/24"}`
	result, err := ApplyClusterConfig(local, nil, json.RawMessage(shared), nil)
	if err != nil {
		t.Fatalf("ApplyClusterConfig() error = %v", err)
	}
	cfg := result.Config

	if cfg.Domain != "labo.local" || cfg.OverlayMTU != 1442 || cfg.APIListenAddr != "0.0.0.0:9750" || cfg.HostBridgeIPNetAddr != "192.168.1.0/24" {
		t.Errorf("shared values were not applied: %+v", cfg.ClusterConfig)
	}
	// ローカルの共有項目の値は使わず、共有設定に無いキーは既定値になる
	if cfg.DNSUpstream != defaultConfig().DNSUpstream {
		t.Errorf("DNSUpstream = %q, want the default %q", cfg.DNSUpstream, defaultConfig().DNSUpstream)
	}
	if !reflect.DeepEqual(cfg.NodeConfig, local.NodeConfig) {
		t.Errorf("node config changed: got %+v, want %+v", cfg.NodeConfig, local.NodeConfig)
	}
	if local.Domain != "local.example" {
		t.Error("the local config must not be modified")
	}
}

func TestApplyClusterConfig_NodeOverridesTakePrecedenceOverShared(t *testing.T) {
	shared := `{"domain":"labo.local","dns_upstream":"8.8.8.8:53"}`
	overrides := `{"domain":"override.local"}`

	result, err := ApplyClusterConfig(clusterNodeConfig(), nil, json.RawMessage(shared), json.RawMessage(overrides))
	if err != nil {
		t.Fatalf("ApplyClusterConfig() error = %v", err)
	}
	if got := result.Config.Domain; got != "override.local" {
		t.Errorf("Domain = %q, want the node override", got)
	}
	if got := result.Config.DNSUpstream; got != "8.8.8.8:53" {
		t.Errorf("DNSUpstream = %q, want the shared value", got)
	}
}

func TestApplyClusterConfig_IgnoresDNSListenAddrFromClusterWithWarnings(t *testing.T) {
	local := clusterNodeConfig()
	local.DNSListenAddr = "10.0.0.5:53"
	shared := `{"domain":"labo.local","dns_listen_addr":"192.168.1.8:53"}`
	overrides := `{"dns_listen_addr":"0.0.0.0:53"}`

	result, err := ApplyClusterConfig(local, nil, json.RawMessage(shared), json.RawMessage(overrides))
	if err != nil {
		t.Fatalf("ApplyClusterConfig() error = %v", err)
	}
	if got := result.Config.DNSListenAddr; got != "10.0.0.5:53" {
		t.Errorf("DNSListenAddr = %q, want the node's own value", got)
	}
	if len(result.Warnings) != 2 {
		t.Fatalf("Warnings = %v, want one for the shared config and one for node_overrides", result.Warnings)
	}
	for _, w := range result.Warnings {
		if !strings.Contains(w, "dns_listen_addr") {
			t.Errorf("warning %q does not name dns_listen_addr", w)
		}
	}
}

func TestApplyClusterConfig_RejectsInvalidKeys(t *testing.T) {
	tests := []struct {
		name      string
		shared    string
		overrides string
		wantErr   string
	}{
		{"node key in shared config", `{"node_name":"hv9"}`, "", `key "node_name"`},
		{"unknown key in shared config", `{"no_such_key":1}`, "", `key "no_such_key"`},
		{"shared config is not an object", `[]`, "", "must be a JSON object"},
		{"node key in overrides", `{}`, `{"default_underlay_interface":"br1"}`, `key "default_underlay_interface"`},
		{"etcd_url in overrides", `{}`, `{"etcd_url":"http://x:2379"}`, `key "etcd_url"`},
		{"storage_classes in overrides", `{}`, `{"storage_classes":[]}`, `key "storage_classes"`},
		{"host-bridge range in overrides", `{}`, `{"host-bridge-ip-addr-start":"192.168.1.200"}`, `key "host-bridge-ip-addr-start"`},
		{"host-bridge default in overrides", `{}`, `{"host-bridge-default":{"netmasklen":24}}`, `key "host-bridge-default"`},
		{"management network CIDR in overrides", `{}`, `{"management_network_cidr":"10.246.0.0/16"}`, `key "management_network_cidr"`},
		{"management network CIDR is a host address", `{"management_network_cidr":"10.246.0.1/16"}`, "", "management_network_cidr"},
		{"management network CIDR is IPv6", `{"management_network_cidr":"fd00::/64"}`, "", "management_network_cidr"},
		{"management network CIDR is too small", `{"management_network_cidr":"10.246.0.0/30"}`, "", "management_network_cidr"},
		{"overrides is not an object", `{}`, `"text"`, "must be a JSON object"},
		{"invalid session_idle_timeout", `{"session_idle_timeout":"forever"}`, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ApplyClusterConfig(clusterNodeConfig(), nil, json.RawMessage(tt.shared), json.RawMessage(tt.overrides))
			if err == nil {
				t.Fatal("ApplyClusterConfig() error = nil, want an error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestApplyClusterConfig_AcceptsHostBridgeInSharedConfig(t *testing.T) {
	shared := `{"host-bridge-ip-addr-start":"192.168.1.170","host-bridge-ip-addr-end":"192.168.1.189","host-bridge-default":{"netmasklen":24}}`
	result, err := ApplyClusterConfig(clusterNodeConfig(), nil, json.RawMessage(shared), nil)
	if err != nil {
		t.Fatalf("ApplyClusterConfig() error = %v", err)
	}
	if result.Config.HostBridgeIPAddrStart != "192.168.1.170" || result.Config.HostBridgeDefault.Netmasklen != 24 {
		t.Errorf("host-bridge values were not applied: %+v", result.Config.ClusterConfig)
	}
}

func TestApplyClusterConfig_SharedFormatsMatchMarmotdJSON(t *testing.T) {
	shared := `{"ceph_pool_by_class":[{"storageClass":"hdd","pool":"marmot-hdd"}],"dns_client_allow_ciders":["10.0.0.0/8"]}`
	result, err := ApplyClusterConfig(clusterNodeConfig(), nil, json.RawMessage(shared), nil)
	if err != nil {
		t.Fatalf("ApplyClusterConfig() error = %v", err)
	}
	if got := result.Config.CephPoolByClass["hdd"]; got != "marmot-hdd" {
		t.Errorf("CephPoolByClass[hdd] = %q", got)
	}
	if got := result.Config.DNSUpstreamAllowCIDRs; !reflect.DeepEqual(got, []string{"10.0.0.0/8"}) {
		t.Errorf("DNSUpstreamAllowCIDRs = %v", got)
	}
}

func TestApplyClusterConfig_WarnsWhenPublishedEtcdURLDiffers(t *testing.T) {
	local := clusterNodeConfig()
	result, err := ApplyClusterConfig(local, nil, json.RawMessage(`{"etcd_url":"http://10.1.0.99:2379"}`), nil)
	if err != nil {
		t.Fatalf("ApplyClusterConfig() error = %v", err)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "etcd_url") {
		t.Errorf("Warnings = %v, want one etcd_url warning", result.Warnings)
	}
	if result.Config.EtcdURL != local.EtcdURL {
		t.Errorf("EtcdURL = %q, want the local value %q (the published value is a reference only)", result.Config.EtcdURL, local.EtcdURL)
	}

	same, err := ApplyClusterConfig(local, nil, json.RawMessage(`{"etcd_url":"http://10.1.0.13:2379"}`), nil)
	if err != nil || len(same.Warnings) != 0 {
		t.Errorf("a matching etcd_url must not warn: err=%v warnings=%v", err, same.Warnings)
	}
}

func TestApplyClusterConfig_StorageClassesAreJoinedByName(t *testing.T) {
	nodeEntries := []StorageClassEntry{
		{Name: "fast", VolumeGroup: "vg-fast"},
		{Name: "local-only", VolumeGroup: "vg-local"},
	}
	shared := `{"storage_classes_enabled":true,"storage_classes":[{"name":"fast"},{"name":"slow"}]}`

	result, err := ApplyClusterConfig(clusterNodeConfig(), nodeEntries, json.RawMessage(shared), nil)
	if err != nil {
		t.Fatalf("ApplyClusterConfig() error = %v", err)
	}
	if want := []StorageClassEntry{{Name: "fast", VolumeGroup: "vg-fast"}}; !reflect.DeepEqual(result.Config.StorageClasses, want) {
		t.Errorf("StorageClasses = %v, want %v", result.Config.StorageClasses, want)
	}
	if want := []string{"slow"}; !reflect.DeepEqual(result.UnavailableStorageClasses, want) {
		t.Errorf("UnavailableStorageClasses = %v, want %v", result.UnavailableStorageClasses, want)
	}
	if len(result.Warnings) != 2 {
		t.Errorf("Warnings = %v, want one for the unavailable class and one for the ignored node class", result.Warnings)
	}
}

func TestApplyClusterConfig_StorageClassesIgnoredWhenDisabled(t *testing.T) {
	nodeEntries := []StorageClassEntry{{Name: "fast", VolumeGroup: "vg-fast"}}
	result, err := ApplyClusterConfig(clusterNodeConfig(), nodeEntries, json.RawMessage(`{"storage_classes":[{"name":"fast"}]}`), nil)
	if err != nil {
		t.Fatalf("ApplyClusterConfig() error = %v", err)
	}
	if result.Config.StorageClassesEnabled || result.Config.StorageClasses != nil {
		t.Errorf("storage classes must be off: enabled=%v classes=%v", result.Config.StorageClassesEnabled, result.Config.StorageClasses)
	}
}

func TestApplyClusterConfig_InvalidStorageClasses(t *testing.T) {
	enabled := `{"storage_classes_enabled":true,"storage_classes":[{"name":"fast"}]}`
	if _, err := ApplyClusterConfig(clusterNodeConfig(), []StorageClassEntry{{Name: "fast"}}, json.RawMessage(enabled), nil); err == nil {
		t.Error("a node storage class without volume_group must be rejected")
	}
	for _, shared := range []string{
		`{"storage_classes":[{"name":""}]}`,
		`{"storage_classes":[{"name":"a"},{"name":"a"}]}`,
		`{"storage_classes":"fast"}`,
	} {
		if _, err := ApplyClusterConfig(clusterNodeConfig(), nil, json.RawMessage(shared), nil); err == nil {
			t.Errorf("shared storage_classes %s must be rejected", shared)
		}
	}
}

func TestIgnoredLocalSharedKeys(t *testing.T) {
	raw := `{"node_name":"hv2","etcd_url":"http://x:2379","domain":"a","host-bridge-ip-addr-start":"1.1.1.1","dns_upstream_allow_cidrs":[],"storage_classes":[]}`
	want := []string{"dns_upstream_allow_cidrs", "domain", "host-bridge-ip-addr-start"}
	if got := IgnoredLocalSharedKeys([]byte(raw)); !reflect.DeepEqual(got, want) {
		t.Errorf("IgnoredLocalSharedKeys() = %v, want %v", got, want)
	}
	if got := IgnoredLocalSharedKeys([]byte(`{"node_name":"hv2"}`)); len(got) != 0 {
		t.Errorf("IgnoredLocalSharedKeys() = %v, want none", got)
	}
}

func TestIsLocalEtcdURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"http://127.0.0.1:2379": true,
		"http://localhost:2379": true,
		"http://[::1]:2379":     true,
		"http://10.1.0.13:2379": false,
		"https://etcd.example":  false,
		"":                      false,
	} {
		if got := IsLocalEtcdURL(raw); got != want {
			t.Errorf("IsLocalEtcdURL(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestResolveClusterConfig_StandaloneUsesLocalWithoutReadingEtcd(t *testing.T) {
	local := defaultConfig()
	local.Domain = "from-file"
	src := enabledClusterSource(`{"domain":"from-etcd"}`, "")

	result, err := ResolveClusterConfig(src, local, nil, filepath.Join(t.TempDir(), "cache.json"))
	if err != nil {
		t.Fatalf("ResolveClusterConfig() error = %v", err)
	}
	if result.Source != ClusterConfigSourceLocal || result.Config != local || src.reads != 0 {
		t.Errorf("standalone must use the local config only: source=%q reads=%d", result.Source, src.reads)
	}
}

func TestResolveClusterConfig_ClusterWithoutSharedConfigKeepsLocal(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	tests := map[string]*fakeClusterSource{
		"no cluster info":      {infoErr: db.ErrNotFound},
		"no shared config yet": {info: &api.ClusterInfo{}, recordErr: db.ErrNotFound},
	}
	for name, src := range tests {
		t.Run(name, func(t *testing.T) {
			local := clusterNodeConfig()
			local.Domain = "from-file"
			result, err := ResolveClusterConfig(src, local, nil, cachePath)
			if err != nil {
				t.Fatalf("ResolveClusterConfig() error = %v", err)
			}
			if result.Source != ClusterConfigSourceLocal || result.Config.Domain != "from-file" {
				t.Errorf("source=%q domain=%q, want the local config", result.Source, result.Config.Domain)
			}
			if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
				t.Errorf("the cache must not be written: %v", err)
			}
		})
	}
}

func TestResolveClusterConfig_AppliesEtcdAndWritesCache(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "sub", "cache.json")
	src := enabledClusterSource(`{"domain":"labo.local","dns_upstream":"1.1.1.1:53"}`, `{"dns_upstream":"0.0.0.0:53"}`)
	localRaw := `{"node_name":"hv2","etcd_url":"http://10.1.0.13:2379","domain":"stale","storage_classes":[]}`

	result, err := ResolveClusterConfig(src, clusterNodeConfig(), []byte(localRaw), cachePath)
	if err != nil {
		t.Fatalf("ResolveClusterConfig() error = %v", err)
	}
	if result.Source != ClusterConfigSourceEtcd || result.Config.Domain != "labo.local" || result.Config.DNSUpstream != "0.0.0.0:53" {
		t.Errorf("source=%q domain=%q upstream=%q", result.Source, result.Config.Domain, result.Config.DNSUpstream)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "domain") {
		t.Errorf("Warnings = %v, want the ignored local key warning", result.Warnings)
	}

	info, err := os.Stat(cachePath)
	if err != nil {
		t.Fatalf("the cache was not written: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("cache permission = %v, want 0600", info.Mode().Perm())
	}
}

func TestResolveClusterConfig_ReadsNodeStorageClassesFromRawFile(t *testing.T) {
	src := enabledClusterSource(`{"storage_classes_enabled":true,"storage_classes":[{"name":"fast"}]}`, "")
	local := clusterNodeConfig() // LoadConfig は、storage_classes_enabled が無いファイルの storage_classes を捨てる
	localRaw := `{"node_name":"hv2","etcd_url":"http://10.1.0.13:2379","storage_classes":[{"name":"fast","volume_group":"vg-fast"}]}`

	result, err := ResolveClusterConfig(src, local, []byte(localRaw), "")
	if err != nil {
		t.Fatalf("ResolveClusterConfig() error = %v", err)
	}
	if want := []StorageClassEntry{{Name: "fast", VolumeGroup: "vg-fast"}}; !reflect.DeepEqual(result.Config.StorageClasses, want) {
		t.Errorf("StorageClasses = %v, want %v", result.Config.StorageClasses, want)
	}
}

func TestResolveClusterConfig_FallsBackToCacheWhenEtcdIsUnreachable(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	good := enabledClusterSource(`{"domain":"labo.local","ceph_pool_by_class":[{"storageClass":"hdd","pool":"p"}]}`, `{"overlay_mtu":1400}`)
	if _, err := ResolveClusterConfig(good, clusterNodeConfig(), nil, cachePath); err != nil {
		t.Fatalf("ResolveClusterConfig() error = %v", err)
	}

	tests := map[string]*fakeClusterSource{
		"cluster info":   {infoErr: errors.New("connection refused")},
		"shared config":  {info: &api.ClusterInfo{}, recordErr: errors.New("timeout")},
		"node overrides": {info: &api.ClusterInfo{}, record: &db.ClusterConfigRecord{Config: json.RawMessage(`{}`)}, overridesErr: errors.New("timeout")},
	}
	for name, src := range tests {
		t.Run(name, func(t *testing.T) {
			result, err := ResolveClusterConfig(src, clusterNodeConfig(), nil, cachePath)
			if err != nil {
				t.Fatalf("ResolveClusterConfig() error = %v", err)
			}
			if result.Source != ClusterConfigSourceCache || result.Config.Domain != "labo.local" || result.Config.OverlayMTU != 1400 || result.Config.CephPoolByClass["hdd"] != "p" {
				t.Errorf("the cached config was not applied: source=%q cfg=%+v", result.Source, result.Config.ClusterConfig)
			}
		})
	}
	if _, err := ResolveClusterConfig(nil, clusterNodeConfig(), nil, cachePath); err != nil {
		t.Errorf("a nil source must fall back to the cache: %v", err)
	}
}

func TestResolveClusterConfig_DoesNotUseCacheWhenStoredConfigIsMalformed(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	good := enabledClusterSource(`{"domain":"labo.local"}`, "")
	if _, err := ResolveClusterConfig(good, clusterNodeConfig(), nil, cachePath); err != nil {
		t.Fatalf("ResolveClusterConfig() error = %v", err)
	}

	decodeErr := fmt.Errorf("json unmarshal failed: %w", &json.SyntaxError{})
	tests := map[string]*fakeClusterSource{
		"shared config":  {info: &api.ClusterInfo{}, recordErr: decodeErr},
		"node overrides": {info: &api.ClusterInfo{}, record: &db.ClusterConfigRecord{Config: json.RawMessage(`{}`)}, overridesErr: decodeErr},
	}
	for name, src := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := ResolveClusterConfig(src, clusterNodeConfig(), nil, cachePath); err == nil {
				t.Fatal("a malformed stored config must not be hidden by the cache")
			}
		})
	}
}

func TestResolveClusterConfig_MissingConfigFieldIsAnErrorNotAFallback(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	good := enabledClusterSource(`{"domain":"labo.local"}`, "")
	if _, err := ResolveClusterConfig(good, clusterNodeConfig(), nil, cachePath); err != nil {
		t.Fatal(err)
	}

	tests := map[string]*db.ClusterConfigRecord{
		"nil record":   nil,
		"empty config": {},
		"null config":  {Config: json.RawMessage(`null`)},
	}
	for name, record := range tests {
		t.Run(name, func(t *testing.T) {
			src := &fakeClusterSource{info: &api.ClusterInfo{}, record: record}
			if _, err := ResolveClusterConfig(src, clusterNodeConfig(), nil, cachePath); err == nil {
				t.Fatal("a record without config must be reported, not hidden by the cache or local config")
			}
		})
	}
}

func TestResolveClusterConfig_InvalidSharedConfigIsNotHiddenByCacheWhenOverridesReadFails(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	good := enabledClusterSource(`{"domain":"labo.local"}`, "")
	if _, err := ResolveClusterConfig(good, clusterNodeConfig(), nil, cachePath); err != nil {
		t.Fatal(err)
	}

	for name, shared := range map[string]string{
		"non-shared key": `{"node_name":"hv9"}`,
		"wrong type":     `{"storage_classes":"hdd"}`,
		"not an object":  `[]`,
	} {
		t.Run(name, func(t *testing.T) {
			src := enabledClusterSource(shared, "")
			src.overridesErr = errors.New("context deadline exceeded")
			if _, err := ResolveClusterConfig(src, clusterNodeConfig(), nil, cachePath); err == nil {
				t.Fatal("an invalid shared config must not be hidden by the cache")
			}
		})
	}
}

func TestResolveClusterConfig_FailsWhenEtcdAndCacheAreUnavailable(t *testing.T) {
	unreachable := &fakeClusterSource{infoErr: errors.New("connection refused")}
	dir := t.TempDir()

	if _, err := ResolveClusterConfig(unreachable, clusterNodeConfig(), nil, filepath.Join(dir, "missing.json")); err == nil {
		t.Error("a missing cache must fail the start (shared keys must not silently fall back to defaults)")
	}
	if _, err := ResolveClusterConfig(unreachable, clusterNodeConfig(), nil, ""); err == nil {
		t.Error("no cache path must fail the start")
	}

	corrupt := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corrupt, []byte(`{"node_name":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveClusterConfig(unreachable, clusterNodeConfig(), nil, corrupt); err == nil {
		t.Error("a corrupt cache must fail the start")
	}

	other := filepath.Join(dir, "other-node.json")
	if err := WriteClusterConfigCache(other, ClusterConfigCache{NodeName: "hv9", Shared: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveClusterConfig(unreachable, clusterNodeConfig(), nil, other); err == nil {
		t.Error("a cache saved for another node must not be used")
	}
}

func TestResolveClusterConfig_InvalidEtcdConfigIsAnErrorNotAFallback(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	good := enabledClusterSource(`{"domain":"labo.local"}`, "")
	if _, err := ResolveClusterConfig(good, clusterNodeConfig(), nil, cachePath); err != nil {
		t.Fatal(err)
	}

	bad := enabledClusterSource(`{"node_name":"hv9"}`, "")
	if _, err := ResolveClusterConfig(bad, clusterNodeConfig(), nil, cachePath); err == nil {
		t.Error("an invalid cluster config in etcd must be reported, not hidden by the cache")
	}
}

func TestClusterConfigCache_RoundTripAndNoTLSMaterial(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.json")
	want := ClusterConfigCache{NodeName: "hv2", Shared: json.RawMessage(`{"domain":"d"}`), Overrides: json.RawMessage(`{"overlay_mtu":1}`)}
	if err := WriteClusterConfigCache(path, want); err != nil {
		t.Fatalf("WriteClusterConfigCache() error = %v", err)
	}
	got, err := ReadClusterConfigCache(path, "hv2")
	if err != nil {
		t.Fatalf("ReadClusterConfigCache() error = %v", err)
	}
	if got.NodeName != "hv2" || string(got.Shared) != `{"domain":"d"}` || string(got.Overrides) != `{"overlay_mtu":1}` || got.CachedAt.IsZero() {
		t.Errorf("round trip mismatch: %+v", got)
	}

	data, _ := os.ReadFile(path)
	for _, forbidden := range []string{"cert_pem", "key_pem", "PRIVATE KEY"} {
		if strings.Contains(string(data), forbidden) {
			t.Errorf("the cache must not contain TLS material (%q)", forbidden)
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Errorf("temporary files were left behind: %v", entries)
	}
}

func TestApplyClusterConfig_NodeOverridesReplaceArraysWithoutInheritingSharedElementFields(t *testing.T) {
	shared := `{"management_network_acl_allow":[{"description":"shared","cidr":"0.0.0.0/0","protocol":"tcp","port":443}],` +
		`"os_images":[{"name":"shared","url":"http://example/shared.img","osName":"ubuntu","osVersion":"22.04"}]}`
	overrides := `{"management_network_acl_allow":[{"protocol":"tcp","port":9090}],"os_images":[{"name":"node"}]}`

	result, err := ApplyClusterConfig(clusterNodeConfig(), nil, json.RawMessage(shared), json.RawMessage(overrides))
	if err != nil {
		t.Fatalf("ApplyClusterConfig() error = %v", err)
	}
	wantACL := []ManagementNetworkACLAllowEntry{{Protocol: "tcp", Port: 9090}}
	if got := result.Config.ManagementNetworkACLAllow; !reflect.DeepEqual(got, wantACL) {
		t.Errorf("ManagementNetworkACLAllow = %+v, want %+v", got, wantACL)
	}
	wantImages := []OSImage{{Name: "node"}}
	if got := result.Config.OSImages; !reflect.DeepEqual(got, wantImages) {
		t.Errorf("OSImages = %+v, want %+v", got, wantImages)
	}
}
