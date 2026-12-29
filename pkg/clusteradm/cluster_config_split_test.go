package clusteradm

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/takara9/marmot/pkg/marmotd"
)

// config-sample/marmotd.json と同じ形（全キーを含む）。
const fullMarmotdJSON = `{
  "node_name": "hv1",
  "domain": "labo.local",
  "etcd_url": "http://127.0.0.1:2379",
  "api_listen_addr": "0.0.0.0:8750",
  "api-advertise-host-bridge-address": "192.168.1.8",
  "dns_listen_addr": "192.168.1.8:53",
  "dns_upstream": "8.8.8.8:53",
  "dns_client_allow_cidrs": ["127.0.0.1/32", "192.168.1.0/24"],
  "default_underlay_interface": "br0",
  "overlay_mtu": 1442,
  "os_volume_group": "vg-os",
  "data_volume_group": "vg-data",
  "iscsi_server": true,
  "storage_classes_enabled": true,
  "storage_classes": [
    {"name": "high-class", "volume_group": "hi-speed-vg"},
    {"name": "standard", "volume_group": "vg1"}
  ],
  "deletion_delay_seconds": 10,
  "session_idle_timeout": "5d",
  "image_create_from_vm_timeout_seconds": 600,
  "image_create_from_url_timeout_seconds": 1800,
  "image_download_timeout_seconds": 1800,
  "image_resize_timeout_seconds": 600,
  "image_delete_timeout_seconds": 120,
  "ceph_volume_operation_timeout_seconds": 120,
  "os_images": [{"name": "ubuntu24.04", "url": "https://example.test/u.img", "osName": "ubuntu", "osVersion": "24.04"}],
  "loki_push_url": "http://192.168.1.9:3100/loki/api/v1/push",
  "tls_cert_file": "/root/certs/marmot.crt",
  "tls_key_file": "/root/certs/marmot.key",
  "image_sync_http_allowed_heads": ["192.168.1.11"],
  "host-bridge-ip-net-addr": "192.168.1.0/24",
  "host-bridge-ip-addr-start": "192.168.1.170",
  "host-bridge-ip-addr-end": "192.168.1.189",
  "host-bridge-default": {"netmasklen": 24, "routes": [{"to": "default", "via": "192.168.1.1"}]},
  "ceph_enabled": true,
  "ceph_crush_rule_by_class": {"hdd": "rule-hdd"},
  "ceph_pool_by_class": [{"storageClass": "hdd", "pool": "marmot-hdd"}],
  "management_network_acl_allow": [{"description": "dns", "cidr": "10.245.0.1/32", "protocol": "udp", "port": 53}],
  "management_network_cidr": "10.245.0.0/16",
  "apt_cacher_ng_enabled": true
}`

func objectKeys(t *testing.T, data []byte) []string {
	t.Helper()
	keys, _, err := parseJSONObject(data)
	if err != nil {
		t.Fatalf("parseJSONObject() error = %v", err)
	}
	return keys
}

func sortedKeysOf(keys []string) []string {
	out := append([]string(nil), keys...)
	sort.Strings(out)
	return out
}

func TestSplitMarmotdConfig_EveryKeyGoesToExactlyOneSide(t *testing.T) {
	result, err := SplitMarmotdConfig([]byte(fullMarmotdJSON))
	if err != nil {
		t.Fatalf("SplitMarmotdConfig() error = %v", err)
	}

	all := objectKeys(t, []byte(fullMarmotdJSON))
	nodeKeys := objectKeys(t, result.Node)
	var sharedKeys []string
	for key := range result.Shared.Shared {
		sharedKeys = append(sharedKeys, key)
	}

	nodeSet := map[string]bool{}
	for _, key := range nodeKeys {
		nodeSet[key] = true
	}
	for _, key := range all {
		inNode, inShared := nodeSet[key], result.Shared.Shared[key] != nil
		switch key {
		case "storage_classes":
			if !inNode || !inShared {
				t.Errorf("storage_classes must be on both sides (node: volume_group, shared: name): node=%v shared=%v", inNode, inShared)
			}
		default:
			if inNode == inShared {
				t.Errorf("key %q: node=%v shared=%v, want exactly one side", key, inNode, inShared)
			}
		}
	}
	if len(result.Unclassified) != 0 {
		t.Errorf("Unclassified = %v, want none for a file made of known keys", result.Unclassified)
	}
	if got, want := len(nodeKeys)+len(sharedKeys), len(all)+1; got != want { // storage_classes は両側
		t.Errorf("node(%d)+shared(%d) keys = %d, want %d", len(nodeKeys), len(sharedKeys), got, want)
	}
}

func TestSplitMarmotdConfig_NodeSideHoldsExactlyTheNodeConfigKeys(t *testing.T) {
	result, err := SplitMarmotdConfig([]byte(fullMarmotdJSON))
	if err != nil {
		t.Fatal(err)
	}
	want := sortedKeysOf(jsonKeysOf(reflect.TypeOf(marmotd.NodeConfig{})))
	if got := sortedKeysOf(objectKeys(t, result.Node)); !reflect.DeepEqual(got, want) {
		t.Errorf("node keys = %v, want the NodeConfig keys %v", got, want)
	}

	wantShared := sortedKeysOf(jsonKeysOf(reflect.TypeOf(marmotd.ClusterConfig{})))
	wantShared = append(wantShared, "storage_classes")
	sort.Strings(wantShared)
	var gotShared []string
	for key := range result.Shared.Shared {
		gotShared = append(gotShared, key)
	}
	if sort.Strings(gotShared); !reflect.DeepEqual(gotShared, wantShared) {
		t.Errorf("shared keys = %v, want %v", gotShared, wantShared)
	}
}

func TestSplitMarmotdConfig_StorageClassesAreSplitByName(t *testing.T) {
	result, err := SplitMarmotdConfig([]byte(fullMarmotdJSON))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(result.Shared.Shared["storage_classes"]); got != `[{"name":"high-class"},{"name":"standard"}]` {
		t.Errorf("shared storage_classes = %s, want names only", got)
	}
	_, nodeValues, _ := parseJSONObject(result.Node)
	var node []map[string]string
	if err := json.Unmarshal(nodeValues["storage_classes"], &node); err != nil {
		t.Fatal(err)
	}
	if len(node) != 2 || node[0]["volume_group"] != "hi-speed-vg" || node[1]["name"] != "standard" {
		t.Errorf("node storage_classes = %v, want name and volume_group kept", node)
	}
	if string(nodeValues["storage_classes"]) == string(result.Shared.Shared["storage_classes"]) {
		t.Error("the two sides must differ")
	}
}

func TestSplitMarmotdConfig_EmptyOrAbsentStorageClasses(t *testing.T) {
	for name, doc := range map[string]string{
		"absent": `{"node_name":"hv1"}`,
		"empty":  `{"node_name":"hv1","storage_classes":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			result, err := SplitMarmotdConfig([]byte(doc))
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := result.Shared.Shared["storage_classes"]; ok {
				t.Errorf("an empty storage_classes must not be moved to the shared side: %v", result.Shared.Shared)
			}
		})
	}
	for name, doc := range map[string]string{
		"not an array": `{"storage_classes":"fast"}`,
		"no name":      `{"storage_classes":[{"volume_group":"vg1"}]}`,
		"empty name":   `{"storage_classes":[{"name":" ","volume_group":"vg1"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := SplitMarmotdConfig([]byte(doc)); err == nil {
				t.Error("error = nil, want an error")
			}
		})
	}
}

func TestSplitMarmotdConfig_ValuesAndOrderArePreserved(t *testing.T) {
	result, err := SplitMarmotdConfig([]byte(fullMarmotdJSON))
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Shared.Shared["host-bridge-default"]; !strings.Contains(string(got), `"via": "192.168.1.1"`) {
		t.Errorf("a nested value was altered: %s", got)
	}
	if got := string(result.Shared.Shared["overlay_mtu"]); got != "1442" {
		t.Errorf("overlay_mtu = %s", got)
	}
	nodeKeys := objectKeys(t, result.Node)
	if want := []string{"node_name", "etcd_url", "dns_listen_addr", "default_underlay_interface", "os_volume_group", "data_volume_group", "iscsi_server", "storage_classes"}; !reflect.DeepEqual(nodeKeys, want) {
		t.Errorf("node key order = %v, want the file's order %v", nodeKeys, want)
	}
	if !strings.HasSuffix(string(result.Node), "\n") {
		t.Error("the node JSON must end with a newline")
	}
}

func TestSplitMarmotdConfig_LegacyKeysAreShared(t *testing.T) {
	result, err := SplitMarmotdConfig([]byte(`{"node_name":"hv1","dns_upstream_allow_cidrs":["10.0.0.0/8"],"dns_client_allow_ciders":["10.1.0.0/16"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Shared.Shared) != 2 || len(result.Unclassified) != 0 {
		t.Errorf("shared=%v unclassified=%v, want both legacy keys shared", result.Shared.Shared, result.Unclassified)
	}
	if keys := objectKeys(t, result.Node); !reflect.DeepEqual(keys, []string{"node_name"}) {
		t.Errorf("node keys = %v", keys)
	}
}

func TestSplitMarmotdConfig_UnknownKeysStayOnTheNodeSide(t *testing.T) {
	result, err := SplitMarmotdConfig([]byte(`{"node_name":"hv1","domain":"d","typo_key":1,"future_key":{"a":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"future_key", "typo_key"}; !reflect.DeepEqual(result.Unclassified, want) {
		t.Errorf("Unclassified = %v, want %v", result.Unclassified, want)
	}
	if keys := objectKeys(t, result.Node); !reflect.DeepEqual(keys, []string{"node_name", "typo_key", "future_key"}) {
		t.Errorf("node keys = %v, want the unknown keys kept so that nothing is lost", keys)
	}
	if _, ok := result.Shared.Shared["typo_key"]; ok {
		t.Error("an unknown key must not be shared")
	}
	if !reflect.DeepEqual(result.MovedKeys, []string{"domain"}) {
		t.Errorf("MovedKeys = %v", result.MovedKeys)
	}
}

func TestSplitMarmotdConfig_NoKeyIsLost(t *testing.T) {
	// 分離した 2 つを合わせると、元の全キーと全値が復元できる（storage_classes は、ノード側が完全な値を持つ）
	result, err := SplitMarmotdConfig([]byte(fullMarmotdJSON))
	if err != nil {
		t.Fatal(err)
	}
	_, original, _ := parseJSONObject([]byte(fullMarmotdJSON))
	_, nodeValues, _ := parseJSONObject(result.Node)

	rebuilt := map[string]json.RawMessage{}
	for key, raw := range result.Shared.Shared {
		rebuilt[key] = raw
	}
	for key, raw := range nodeValues {
		rebuilt[key] = raw // storage_classes は、ノード側（volume_group 付き）を採用する
	}
	if len(rebuilt) != len(original) {
		t.Fatalf("rebuilt %d keys, want %d", len(rebuilt), len(original))
	}
	for key, want := range original {
		var w, g any
		_ = json.Unmarshal(want, &w)
		_ = json.Unmarshal(rebuilt[key], &g)
		if !reflect.DeepEqual(w, g) {
			t.Errorf("key %q: got %s, want %s", key, rebuilt[key], want)
		}
	}
}

func TestSplitMarmotdConfig_SharedSideIsAValidClusterConfigFile(t *testing.T) {
	result, err := SplitMarmotdConfig([]byte(fullMarmotdJSON))
	if err != nil {
		t.Fatal(err)
	}
	// init は、この内容を、そのまま push の検証に通す。etcd_url は、呼び出し側が、公開 URL を追加する
	result.Shared.Shared["etcd_url"] = json.RawMessage(`"http://10.1.0.13:2379"`)
	if err := result.Shared.Validate(); err != nil {
		t.Errorf("Validate() error = %v, want the split result to be pushable", err)
	}

	data, err := result.Shared.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseClusterConfigFile(data); err != nil {
		t.Errorf("the marshaled shared side must parse again: %v", err)
	}
}

func TestSplitMarmotdConfig_MissingRequiredKeysFailValidation(t *testing.T) {
	// host-bridge-ip-* が無い marmotd.json は、分離はできるが、共有側の検証で拒否される（init は、エラーで終了する）
	result, err := SplitMarmotdConfig([]byte(testConfig))
	if err != nil {
		t.Fatalf("SplitMarmotdConfig() error = %v", err)
	}
	if err := result.Shared.Validate(); err == nil || !strings.Contains(err.Error(), "host-bridge-ip-net-addr") {
		t.Errorf("Validate() error = %v, want it to require host-bridge-ip-net-addr", err)
	}
}

func TestSplitMarmotdConfig_RejectsNonObject(t *testing.T) {
	for _, doc := range []string{`[]`, `"x"`, ``, `{"a":`} {
		if _, err := SplitMarmotdConfig([]byte(doc)); err == nil {
			t.Errorf("SplitMarmotdConfig(%q) error = nil, want an error", doc)
		}
	}
}

func TestSplitMarmotdConfig_SampleConfigIsFullyClassified(t *testing.T) {
	data, err := os.ReadFile("../../config-sample/marmotd.json")
	if err != nil {
		t.Skipf("sample config not found: %v", err)
	}
	// サンプルは、JSON の末尾にカンマがあるなど、厳密な JSON でない場合がある
	if !json.Valid(data) {
		t.Skip("the sample config is not strictly valid JSON")
	}
	result, err := SplitMarmotdConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Unclassified) != 0 {
		t.Errorf("the sample config has keys that are in neither NodeConfig nor ClusterConfig: %v", result.Unclassified)
	}
}
