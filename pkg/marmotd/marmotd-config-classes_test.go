package marmotd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// marmotd.json の全キーの分類。クラスタ共有設定（docs/MEMO-cluster-shared-config.md）では、
// 区分ごとに保存先が異なる。新しいキーを追加したときは、NodeConfig と ClusterConfig の
// どちらに置くかを決め、このリストも更新すること。
var (
	// ノードごとに値が異なり、クラスタで共有しないキー。
	// etcd_url は起動用のブートストラップ値、storage_classes はクラス名と Volume Group の対応である。
	nodeConfigKeys = []string{
		"node_name",
		"etcd_url",
		"dns_listen_addr",
		"default_underlay_interface",
		"os_volume_group",
		"data_volume_group",
		"iscsi_server",
		"storage_classes",
	}

	// クラスタ内の全ノードで共有するキー。
	clusterConfigKeys = []string{
		"domain",
		"api_listen_addr",
		"api-advertise-host-bridge-address",
		"dns_upstream",
		"dns_client_allow_cidrs",
		"overlay_mtu",
		"host-bridge-ip-net-addr",
		"host-bridge-ip-addr-start",
		"host-bridge-ip-addr-end",
		"host-bridge-default",
		"deletion_delay_seconds",
		"session_idle_timeout",
		"image_create_from_vm_timeout_seconds",
		"image_create_from_url_timeout_seconds",
		"image_download_timeout_seconds",
		"image_resize_timeout_seconds",
		"image_delete_timeout_seconds",
		"ceph_volume_operation_timeout_seconds",
		"os_images",
		"loki_push_url",
		"tls_cert_file",
		"tls_key_file",
		"image_sync_http_allowed_heads",
		"ceph_enabled",
		"storage_classes_enabled",
		"ceph_crush_rule_by_class",
		"ceph_pool_by_class",
		"management_network_acl_allow",
		"management_network_cidr",
		"apt_cacher_ng_enabled",
	}
)

func jsonKeysOf(t *testing.T, typ reflect.Type) []string {
	t.Helper()
	keys := make([]string, 0, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.Anonymous || name == "" || name == "-" {
			t.Errorf("%s.%s: json キー名のあるフィールドだけを置くこと", typ.Name(), field.Name)
			continue
		}
		keys = append(keys, name)
	}
	sort.Strings(keys)
	return keys
}

func sortedCopy(keys []string) []string {
	out := append([]string(nil), keys...)
	sort.Strings(out)
	return out
}

func TestConfigKeyClassification(t *testing.T) {
	nodeKeys := jsonKeysOf(t, reflect.TypeOf(NodeConfig{}))
	clusterKeys := jsonKeysOf(t, reflect.TypeOf(ClusterConfig{}))

	if want := sortedCopy(nodeConfigKeys); !reflect.DeepEqual(nodeKeys, want) {
		t.Errorf("NodeConfig のキー = %v, want %v", nodeKeys, want)
	}
	if want := sortedCopy(clusterConfigKeys); !reflect.DeepEqual(clusterKeys, want) {
		t.Errorf("ClusterConfig のキー = %v, want %v", clusterKeys, want)
	}

	// 同じキー名が両方にあると、フラットな JSON では、どちらも読み込まれなくなる
	inNode := make(map[string]struct{}, len(nodeKeys))
	for _, key := range nodeKeys {
		inNode[key] = struct{}{}
	}
	for _, key := range clusterKeys {
		if _, dup := inNode[key]; dup {
			t.Errorf("キー %q が NodeConfig と ClusterConfig の両方にある", key)
		}
	}
}

func TestMarmotdConfigEmbedsOnlyNodeAndClusterConfig(t *testing.T) {
	typ := reflect.TypeOf(MarmotdConfig{})
	want := []reflect.Type{reflect.TypeOf(NodeConfig{}), reflect.TypeOf(ClusterConfig{})}
	if typ.NumField() != len(want) {
		t.Fatalf("MarmotdConfig のフィールド数 = %d, want %d（キーは NodeConfig か ClusterConfig に置くこと）", typ.NumField(), len(want))
	}
	for i, wantType := range want {
		if field := typ.Field(i); !field.Anonymous || field.Type != wantType {
			t.Errorf("MarmotdConfig.%s は、%s の埋め込みであること", field.Name, wantType.Name())
		}
	}
}

func TestMarmotdConfigMarshalsFlatKeys(t *testing.T) {
	data, err := json.Marshal(defaultConfig())
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	got := make([]string, 0, len(decoded))
	for key := range decoded {
		got = append(got, key)
	}
	sort.Strings(got)

	want := sortedCopy(append(append([]string(nil), nodeConfigKeys...), clusterConfigKeys...))
	if !reflect.DeepEqual(got, want) {
		t.Errorf("JSON のキー = %v, want %v", got, want)
	}
}

// すべてのキーを含む設定を LoadConfig で読み、NodeConfig 側と ClusterConfig 側の
// どちらのキーも、フラットな JSON から読み込まれることを確認する。
func TestLoadConfig_DecodesNodeAndClusterKeys(t *testing.T) {
	const body = `{
  "node_name": "hv9",
  "etcd_url": "http://10.1.0.13:2379",
  "default_underlay_interface": "br9",
  "os_volume_group": "vg-os",
  "data_volume_group": "vg-data",
  "iscsi_server": true,
  "storage_classes_enabled": true,
  "storage_classes": [{"name": "fast", "volume_group": "vg-fast"}],
  "domain": "example.test",
  "api_listen_addr": "0.0.0.0:9750",
  "api-advertise-host-bridge-address": "192.168.1.10",
  "dns_listen_addr": "192.168.1.10:53",
  "dns_upstream": "9.9.9.9:53",
  "dns_upstream_allow_cidrs": ["10.0.0.0/8"],
  "overlay_mtu": 1442,
  "host-bridge-ip-net-addr": "192.168.1.0/24",
  "host-bridge-ip-addr-start": "192.168.1.170",
  "host-bridge-ip-addr-end": "192.168.1.189",
  "host-bridge-default": {"netmasklen": 24},
  "deletion_delay_seconds": 7,
  "session_idle_timeout": "2h",
  "image_create_from_vm_timeout_seconds": 11,
  "image_create_from_url_timeout_seconds": 12,
  "image_download_timeout_seconds": 13,
  "image_resize_timeout_seconds": 14,
  "image_delete_timeout_seconds": 15,
  "ceph_volume_operation_timeout_seconds": 16,
  "os_images": [{"name": "ubuntu24.04", "url": "http://example.test/u.img", "osName": "ubuntu", "osVersion": "24.04"}],
  "loki_push_url": "http://192.168.1.9:3100/loki/api/v1/push",
  "tls_cert_file": "/etc/marmot/tls/cluster.crt",
  "tls_key_file": "/etc/marmot/tls/cluster.key",
  "image_sync_http_allowed_heads": ["192.168.1.11"],
  "ceph_enabled": true,
  "ceph_crush_rule_by_class": {"hdd": "rule-hdd"},
  "ceph_pool_by_class": [{"storageClass": "hdd", "pool": "marmot-hdd"}],
  "management_network_acl_allow": [{"description": "dns", "cidr": "10.245.0.1/32", "protocol": "udp", "port": 53}],
  "apt_cacher_ng_enabled": true
}`
	path := filepath.Join(t.TempDir(), "marmotd.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	originalConfPath, originalKeyringPath := cephConfPathForRuntime, cephKeyringPathForRuntime
	t.Cleanup(func() {
		cephConfPathForRuntime = originalConfPath
		cephKeyringPathForRuntime = originalKeyringPath
	})
	cephDir := t.TempDir()
	cephConfPathForRuntime = filepath.Join(cephDir, "ceph.conf")
	cephKeyringPathForRuntime = filepath.Join(cephDir, "ceph.client.admin.keyring")
	for _, fixturePath := range []string{cephConfPathForRuntime, cephKeyringPathForRuntime} {
		if err := os.WriteFile(fixturePath, nil, 0o600); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}

	checks := []struct {
		name string
		got  any
		want any
	}{
		{"node_name", cfg.NodeName, "hv9"},
		{"etcd_url", cfg.EtcdURL, "http://10.1.0.13:2379"},
		{"default_underlay_interface", cfg.DefaultUnderlayInterface, "br9"},
		{"os_volume_group", cfg.OSVolumeGroup, "vg-os"},
		{"data_volume_group", cfg.DataVolumeGroup, "vg-data"},
		{"iscsi_server", cfg.IscsiServer, true},
		{"storage_classes_enabled", cfg.StorageClassesEnabled, true},
		{"storage_classes[0].volume_group", cfg.StorageClasses[0].VolumeGroup, "vg-fast"},
		{"domain", cfg.Domain, "example.test"},
		{"api_listen_addr", cfg.APIListenAddr, "0.0.0.0:9750"},
		{"api-advertise-host-bridge-address", cfg.APIAdvertiseHostBridgeAddress, "192.168.1.10"},
		{"dns_listen_addr", cfg.DNSListenAddr, "192.168.1.10:53"},
		{"dns_upstream", cfg.DNSUpstream, "9.9.9.9:53"},
		{"dns_client_allow_cidrs (legacy key)", cfg.DNSUpstreamAllowCIDRs[0], "10.0.0.0/8"},
		{"overlay_mtu", cfg.OverlayMTU, 1442},
		{"host-bridge-ip-net-addr", cfg.HostBridgeIPNetAddr, "192.168.1.0/24"},
		{"host-bridge-ip-addr-start", cfg.HostBridgeIPAddrStart, "192.168.1.170"},
		{"host-bridge-ip-addr-end", cfg.HostBridgeIPAddrEnd, "192.168.1.189"},
		{"host-bridge-default", cfg.HostBridgeDefault.Netmasklen, 24},
		{"deletion_delay_seconds", cfg.DeletionDelaySeconds, 7},
		{"session_idle_timeout", cfg.SessionIdleTimeout, "2h"},
		{"image_create_from_vm_timeout_seconds", cfg.ImageCreateFromVMTimeoutSeconds, 11},
		{"image_create_from_url_timeout_seconds", cfg.ImageCreateFromURLTimeoutSeconds, 12},
		{"image_download_timeout_seconds", cfg.ImageDownloadTimeoutSeconds, 13},
		{"image_resize_timeout_seconds", cfg.ImageResizeTimeoutSeconds, 14},
		{"image_delete_timeout_seconds", cfg.ImageDeleteTimeoutSeconds, 15},
		{"ceph_volume_operation_timeout_seconds", cfg.CephVolumeOperationTimeoutSeconds, 16},
		{"os_images", cfg.OSImages[0].Name, "ubuntu24.04"},
		{"loki_push_url", cfg.LokiPushURL, "http://192.168.1.9:3100/loki/api/v1/push"},
		{"tls_cert_file", cfg.TLSCertFile, "/etc/marmot/tls/cluster.crt"},
		{"tls_key_file", cfg.TLSKeyFile, "/etc/marmot/tls/cluster.key"},
		{"image_sync_http_allowed_heads", cfg.ImageSyncHTTPAllowedHeads[0], "192.168.1.11"},
		{"ceph_enabled", cfg.CephEnabled, true},
		{"ceph_crush_rule_by_class", cfg.CephCrushRuleByClass["hdd"], "rule-hdd"},
		{"ceph_pool_by_class", cfg.CephPoolByClass["hdd"], "marmot-hdd"},
		{"management_network_acl_allow", cfg.ManagementNetworkACLAllow[0].Port, 53},
		{"apt_cacher_ng_enabled", cfg.AptCacherNGEnabled, true},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}
