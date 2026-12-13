package clusteradm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/takara9/marmot/pkg/marmotd"
)

const validClusterConfigJSON = `{
  "domain": "labo.local",
  "etcd_url": "http://10.1.0.13:2379",
  "dns_upstream": "192.168.1.8:53",
  "overlay_mtu": 1442,
  "tls_cert_file": "/root/certs/marmot.crt",
  "tls_key_file": "/root/certs/marmot.key",
  "host-bridge-ip-net-addr": "192.168.1.0/24",
  "host-bridge-ip-addr-start": "192.168.1.170",
  "host-bridge-ip-addr-end": "192.168.1.189",
  "host-bridge-default": {"netmasklen": 24},
  "storage_classes_enabled": true,
  "storage_classes": [{"name": "fast"}, {"name": "slow"}],
  "ceph_enabled": true,
  "ceph_pool_by_class": [{"storageClass": "hdd", "pool": "marmot-hdd"}],
  "node_overrides": {
    "hv3": {"dns_upstream": "0.0.0.0:53"},
    "hv4": {"dns_upstream": "10.245.0.1:53", "ceph_enabled": false}
  }
}`

func mustParse(t *testing.T, doc string) *ClusterConfigFile {
	t.Helper()
	file, err := ParseClusterConfigFile([]byte(doc))
	if err != nil {
		t.Fatalf("ParseClusterConfigFile() error = %v", err)
	}
	return file
}

// withKeys は、有効なドキュメントに、キーを追加（または上書き）した JSON を返す。
func withKeys(t *testing.T, extra map[string]any) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(validClusterConfigJSON), &doc); err != nil {
		t.Fatal(err)
	}
	for key, value := range extra {
		doc[key] = value
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestParseClusterConfigFile_SplitsSharedAndNodeOverrides(t *testing.T) {
	file := mustParse(t, validClusterConfigJSON)

	if _, ok := file.Shared[nodeOverridesKey]; ok {
		t.Error("node_overrides must not remain in Shared")
	}
	if got := string(file.Shared["domain"]); got != `"labo.local"` {
		t.Errorf("Shared[domain] = %s", got)
	}
	if len(file.NodeOverrides) != 2 || string(file.NodeOverrides["hv3"]["dns_upstream"]) != `"0.0.0.0:53"` {
		t.Errorf("NodeOverrides = %v", file.NodeOverrides)
	}

	none := mustParse(t, `{"domain":"d"}`)
	if len(none.NodeOverrides) != 0 {
		t.Errorf("NodeOverrides = %v, want none", none.NodeOverrides)
	}
	null := mustParse(t, `{"domain":"d","node_overrides":null}`)
	if len(null.NodeOverrides) != 0 {
		t.Errorf("a null node_overrides must mean none: %v", null.NodeOverrides)
	}
}

func TestParseClusterConfigFile_RejectsBadStructure(t *testing.T) {
	for name, doc := range map[string]string{
		"not json":                `{"domain":`,
		"array":                   `[]`,
		"null":                    `null`,
		"node_overrides is array": `{"node_overrides":[]}`,
		"override is not object":  `{"node_overrides":{"hv3":"x"}}`,
		"override is null":        `{"node_overrides":{"hv3":null}}`,
		"empty node name":         `{"node_overrides":{"":{}}}`,
		"node name with slash":    `{"node_overrides":{"a/b":{}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseClusterConfigFile([]byte(doc)); err == nil {
				t.Errorf("ParseClusterConfigFile(%s) error = nil, want an error", doc)
			}
		})
	}
}

// sameClusterConfig は、2 つのファイルの内容が、JSON として等しいかを返す。
// Marshal は値をインデントし直すため、生のバイト列は、空白が異なりうる。
func sameClusterConfig(t *testing.T, a, b *ClusterConfigFile) bool {
	t.Helper()
	decode := func(f *ClusterConfigFile) any {
		data, err := f.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		var v any
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	return reflect.DeepEqual(decode(a), decode(b))
}

func TestClusterConfigFile_MarshalRoundTrip(t *testing.T) {
	file := mustParse(t, validClusterConfigJSON)
	data, err := file.Marshal()
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	if !strings.HasSuffix(string(data), "\n") {
		t.Error("the output must end with a newline")
	}
	if idx := strings.Index(string(data), `"node_overrides"`); idx < strings.Index(string(data), `"tls_key_file"`) {
		t.Error("node_overrides must come after the shared keys")
	}

	again, err := ParseClusterConfigFile(data)
	if err != nil {
		t.Fatalf("round trip parse error = %v", err)
	}
	if !sameClusterConfig(t, file, again) {
		t.Errorf("round trip mismatch:\n got %v\nwant %v", again, file)
	}

	second, _ := again.Marshal()
	if string(second) != string(data) {
		t.Error("Marshal() must be deterministic and stable across a round trip")
	}
}

func TestClusterConfigFile_ReadWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "etc", "marmot", "cluster-config.json")
	file := mustParse(t, validClusterConfigJSON)

	if err := WriteClusterConfigFile(path, file); err != nil {
		t.Fatalf("WriteClusterConfigFile() error = %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 0600", info.Mode().Perm())
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Errorf("temporary files were left behind: %v", entries)
	}

	got, err := ReadClusterConfigFile(path)
	if err != nil || !sameClusterConfig(t, got, file) {
		t.Errorf("ReadClusterConfigFile() = %v, %v", got, err)
	}

	if _, err := ReadClusterConfigFile(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Error("a missing file must be an error")
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadClusterConfigFile(bad); err == nil || !strings.Contains(err.Error(), bad) {
		t.Errorf("error = %v, want it to name the file", err)
	}
}

func TestClusterConfigFile_ValidateAcceptsAValidFile(t *testing.T) {
	if err := mustParse(t, validClusterConfigJSON).Validate(); err != nil {
		t.Errorf("Validate() error = %v", err)
	}
}

func TestClusterConfigFile_ValidateRequiresHostBridgeKeys(t *testing.T) {
	for _, key := range requiredClusterConfigKeys {
		t.Run(key, func(t *testing.T) {
			file := mustParse(t, validClusterConfigJSON)
			delete(file.Shared, key)
			if err := file.Validate(); err == nil || !strings.Contains(err.Error(), key) {
				t.Errorf("Validate() error = %v, want it to mention %q", err, key)
			}

			file.Shared[key] = json.RawMessage(`" "`)
			if err := file.Validate(); err == nil {
				t.Errorf("an empty %s must be rejected", key)
			}
			file.Shared[key] = json.RawMessage(`5`)
			if err := file.Validate(); err == nil {
				t.Errorf("a non-string %s must be rejected", key)
			}
		})
	}
}

func TestClusterConfigFile_ValidateRejectsNodeKeysInSharedSection(t *testing.T) {
	nodeType := reflect.TypeOf(marmotd.NodeConfig{})
	checked := 0
	for i := 0; i < nodeType.NumField(); i++ {
		key, _, _ := strings.Cut(nodeType.Field(i).Tag.Get("json"), ",")
		if key == etcdURLKey || key == storageClassKey {
			continue // 共有側にも書ける（参照値、クラス名）
		}
		checked++
		t.Run(key, func(t *testing.T) {
			file := mustParse(t, withKeys(t, map[string]any{key: "x"}))
			err := file.Validate()
			if err == nil || !strings.Contains(err.Error(), `"`+key+`"`) {
				t.Errorf("Validate() error = %v, want the node key %q to be rejected", err, key)
			}
		})
	}
	if checked < 5 {
		t.Errorf("only %d node keys were checked; marmotd.NodeConfig changed?", checked)
	}
}

func TestClusterConfigFile_ValidateRejectsUnknownKeys(t *testing.T) {
	if err := mustParse(t, withKeys(t, map[string]any{"no_such_key": 1})).Validate(); err == nil {
		t.Error("an unknown key must be rejected")
	}
}

func TestClusterConfigFile_ValidateEtcdURL(t *testing.T) {
	if err := mustParse(t, withKeys(t, map[string]any{"etcd_url": 5})).Validate(); err == nil {
		t.Error("a non-string etcd_url must be rejected")
	}
	file := mustParse(t, validClusterConfigJSON)
	delete(file.Shared, etcdURLKey)
	if err := file.Validate(); err != nil {
		t.Errorf("etcd_url is optional: %v", err)
	}
}

func TestClusterConfigFile_ValidateStorageClasses(t *testing.T) {
	for name, classes := range map[string]any{
		"volume_group in shared": []map[string]string{{"name": "fast", "volume_group": "vg1"}},
		"no name":                []map[string]string{{"volume_group": "vg1"}},
		"empty name":             []map[string]string{{"name": ""}},
		"duplicate":              []map[string]string{{"name": "a"}, {"name": "a"}},
		"not an array":           "fast",
	} {
		t.Run(name, func(t *testing.T) {
			if err := mustParse(t, withKeys(t, map[string]any{storageClassKey: classes})).Validate(); err == nil {
				t.Error("Validate() error = nil, want an error")
			}
		})
	}
}

func TestClusterConfigFile_ValidateNodeOverrides(t *testing.T) {
	for name, override := range map[string]string{
		"node-only key":             `{"default_underlay_interface":"br1"}`,
		"dns_listen_addr":           `{"dns_listen_addr":"0.0.0.0:53"}`,
		"node_name":                 `{"node_name":"hv3"}`,
		"etcd_url":                  `{"etcd_url":"http://x:2379"}`,
		"storage_classes":           `{"storage_classes":[]}`,
		"host-bridge-ip-addr-start": `{"host-bridge-ip-addr-start":"192.168.1.200"}`,
		"host-bridge-ip-net-addr":   `{"host-bridge-ip-net-addr":"10.0.0.0/8"}`,
		"host-bridge-ip-addr-end":   `{"host-bridge-ip-addr-end":"192.168.1.250"}`,
		"host-bridge-default":       `{"host-bridge-default":{"netmasklen":16}}`,
		"unknown key":               `{"no_such_key":1}`,
		"invalid value":             `{"session_idle_timeout":"forever"}`,
		"non-boolean ceph_enabled":  `{"ceph_enabled":"yes"}`,
		"tls_cert_file":             `{"tls_cert_file":"/etc/marmot/x.crt"}`,
		"tls_key_file":              `{"tls_key_file":"/etc/marmot/x.key"}`,
	} {
		t.Run(name, func(t *testing.T) {
			file := mustParse(t, validClusterConfigJSON)
			parsed := map[string]json.RawMessage{}
			if err := json.Unmarshal([]byte(override), &parsed); err != nil {
				t.Fatal(err)
			}
			file.NodeOverrides["hv3"] = parsed
			err := file.Validate()
			if err == nil || !strings.Contains(err.Error(), `node_overrides["hv3"]`) {
				t.Errorf("Validate() error = %v, want an error naming node_overrides[\"hv3\"]", err)
			}
		})
	}
}

func TestClusterConfigFile_ValidateRejectsInvalidSharedValues(t *testing.T) {
	for name, extra := range map[string]map[string]any{
		"session_idle_timeout": {"session_idle_timeout": "forever"},
		"ceph_pool_by_class":   {"ceph_pool_by_class": "hdd"},
		"overlay_mtu type":     {"overlay_mtu": "big"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := mustParse(t, withKeys(t, extra)).Validate(); err == nil {
				t.Error("Validate() error = nil, want an error")
			}
		})
	}
}

func TestClusterConfigFile_ValidateAcceptsCephEnabledWithoutLocalCephFiles(t *testing.T) {
	// ceph_enabled=true でも、push を実行するノードの /etc/ceph の有無に左右されない（各ノードの起動時に検査する）
	file := mustParse(t, validClusterConfigJSON)
	if got := string(file.Shared[cephEnabledKey]); got != "true" {
		t.Fatalf("test data must enable Ceph, got %s", got)
	}
	if err := file.Validate(); err != nil {
		t.Errorf("Validate() error = %v", err)
	}
	if got := string(file.Shared[cephEnabledKey]); got != "true" {
		t.Error("Validate() must not modify the file's ceph_enabled")
	}
}

func TestWithoutCephEnabled(t *testing.T) {
	in := map[string]json.RawMessage{"ceph_enabled": json.RawMessage(`true`), "domain": json.RawMessage(`"d"`)}
	out, err := withoutCephEnabled(in)
	if err != nil {
		t.Fatalf("withoutCephEnabled() error = %v", err)
	}
	if _, ok := out[cephEnabledKey]; ok || string(out["domain"]) != `"d"` || len(out) != 1 {
		t.Errorf("out = %v, want only domain", out)
	}
	if _, ok := in[cephEnabledKey]; !ok {
		t.Error("the input must not be modified")
	}

	for _, bad := range []string{`"yes"`, `1`, `null`, `[]`} {
		if _, err := withoutCephEnabled(map[string]json.RawMessage{"ceph_enabled": json.RawMessage(bad)}); err == nil {
			t.Errorf("ceph_enabled=%s must be rejected", bad)
		}
	}
	none, err := withoutCephEnabled(map[string]json.RawMessage{"domain": json.RawMessage(`"d"`)})
	if err != nil || len(none) != 1 {
		t.Errorf("none=%v err=%v", none, err)
	}
}

func TestRemoveJSONKeys(t *testing.T) {
	in := []byte(`{"node_name":"hv1","domain":"labo.local","host-bridge-default":{"routes":[{"to":"default"}]},"etcd_url":"http://x:2379","overlay_mtu":1442}`)

	out, err := removeJSONKeys(in, []string{"domain", "overlay_mtu", "no_such_key"})
	if err != nil {
		t.Fatalf("removeJSONKeys() error = %v", err)
	}
	keys, values, err := parseJSONObject(out)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"node_name", "host-bridge-default", "etcd_url"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("keys = %v, want %v (order preserved, removed keys gone)", keys, want)
	}
	if string(values["node_name"]) != `"hv1"` || string(values["etcd_url"]) != `"http://x:2379"` {
		t.Errorf("remaining values changed: %v", values)
	}
	var nested struct {
		Routes []struct{ To string } `json:"routes"`
	}
	if err := json.Unmarshal(values["host-bridge-default"], &nested); err != nil || len(nested.Routes) != 1 || nested.Routes[0].To != "default" {
		t.Errorf("nested value changed: %s (%v)", values["host-bridge-default"], err)
	}
	if !strings.HasSuffix(string(out), "\n") || !strings.Contains(string(out), "\n  \"node_name\"") {
		t.Errorf("output must be indented and end with a newline:\n%s", out)
	}

	all, err := removeJSONKeys(in, []string{"node_name", "domain", "host-bridge-default", "etcd_url", "overlay_mtu"})
	if err != nil || strings.TrimSpace(string(all)) != "{}" {
		t.Errorf("removing every key: out=%q err=%v, want {}", all, err)
	}
	same, err := removeJSONKeys(in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if k, _, _ := parseJSONObject(same); len(k) != 5 {
		t.Errorf("removing nothing must keep all keys, got %v", k)
	}

	if _, err := removeJSONKeys([]byte(`[]`), []string{"a"}); err == nil {
		t.Error("a non-object must be an error")
	}
}
