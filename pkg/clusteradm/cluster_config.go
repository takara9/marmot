package clusteradm

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/takara9/marmot/pkg/marmotd"
)

// DefaultClusterConfigPath は、クラスタ共有設定の変更元（管理者が編集し、push で etcd へ反映する）。
const DefaultClusterConfigPath = "/etc/marmot/cluster-config.json"

const (
	nodeOverridesKey = "node_overrides"
	cephEnabledKey   = "ceph_enabled"
	etcdURLKey       = "etcd_url"
	storageClassKey  = "storage_classes"
)

// nodeOnlyKeys は、以前は共有項目だったが、ノードごとの項目へ移したキー。共有設定と node_overrides には書けない。
var nodeOnlyKeys = []string{"dns_listen_addr"}

// requiredClusterConfigKeys は、共有設定に無いと、動作に支障が出る項目。
// host-bridge の IP ネットワークは、この 3 項目が揃わないと作成できない（pkg/marmotd/server.go の
// ensureHostBridgeIPNetwork が、揃っていることを要求する）。
var requiredClusterConfigKeys = []string{
	"host-bridge-ip-net-addr",
	"host-bridge-ip-addr-start",
	"host-bridge-ip-addr-end",
}

// ClusterConfigFile は、cluster-config.json の内容。
// Shared は、node_overrides を除く、クラスタ共有の項目（TLS のパス、etcd_url を含む）。
// NodeOverrides は、ノード名をキーにした、共有項目の上書き。
type ClusterConfigFile struct {
	Shared        map[string]json.RawMessage
	NodeOverrides map[string]map[string]json.RawMessage
}

// ParseClusterConfigFile は、cluster-config.json の内容を読み、構造だけを確認する（値の検証は Validate）。
func ParseClusterConfigFile(data []byte) (*ClusterConfigFile, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil || top == nil {
		return nil, fmt.Errorf("cluster config is not a JSON object")
	}

	file := &ClusterConfigFile{Shared: top, NodeOverrides: map[string]map[string]json.RawMessage{}}
	raw, ok := top[nodeOverridesKey]
	if !ok {
		return file, nil
	}
	delete(top, nodeOverridesKey)

	var overrides map[string]map[string]json.RawMessage
	if err := json.Unmarshal(raw, &overrides); err != nil {
		return nil, fmt.Errorf("%s must be an object of objects keyed by node name: %w", nodeOverridesKey, err)
	}
	for node, override := range overrides {
		if err := validateNodeKey(node); err != nil {
			return nil, err
		}
		if override == nil {
			return nil, fmt.Errorf("%s[%q] must be a JSON object", nodeOverridesKey, node)
		}
	}
	if overrides != nil {
		file.NodeOverrides = overrides
	}
	return file, nil
}

func validateNodeKey(node string) error {
	if strings.TrimSpace(node) == "" || strings.Contains(node, "/") {
		return fmt.Errorf("%s: invalid node name %q", nodeOverridesKey, node)
	}
	return nil
}

// Marshal は、キーをソートした、インデント付きの JSON にする。node_overrides は、空でなければ末尾に置く。
func (f *ClusterConfigFile) Marshal() ([]byte, error) {
	keys := make([]string, 0, len(f.Shared)+1)
	for key := range f.Shared {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	values := make(map[string]json.RawMessage, len(f.Shared)+1)
	for key, raw := range f.Shared {
		values[key] = raw
	}
	if len(f.NodeOverrides) > 0 {
		raw, err := json.Marshal(f.NodeOverrides)
		if err != nil {
			return nil, err
		}
		keys = append(keys, nodeOverridesKey)
		values[nodeOverridesKey] = raw
	}
	return renderJSONObject(keys, values)
}

// ReadClusterConfigFile は、path のファイルを読む。
func ReadClusterConfigFile(path string) (*ClusterConfigFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", path, err)
	}
	file, err := ParseClusterConfigFile(data)
	if err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", path, err)
	}
	return file, nil
}

// WriteClusterConfigFile は、path へ、一時ファイル経由で原子的に、0600 で書き込む。内容の検証はしない
// （pull は、etcd の値を、そのまま書き出す）。
func WriteClusterConfigFile(path string, file *ClusterConfigFile) error {
	data, err := file.Marshal()
	if err != nil {
		return err
	}
	return writeFileAtomic(path, data, 0o600)
}

// Validate は、push の前の検証。キーの分類と値の検証は、marmotd の ApplyClusterConfig（起動時に使う処理）に
// 任せ、ここでは、それに先立つ、push に固有の検証だけを行う。
//
//   - 共有側に無いと動作に支障が出る項目（requiredClusterConfigKeys）があること。
//   - storage_classes は、名前だけであること（volume_group はノードごとに、marmotd.json に書く）。
//   - etcd_url が、文字列であること。
//
// ApplyClusterConfig は、ceph_enabled が true だと、実行したノードの /etc/ceph の存在を検査する。
// push を実行するノードは、Ceph を使うノードとは限らないため、検証では ceph_enabled を除く
// （真偽値であることは、withoutCephEnabled が確認する）。Ceph のファイルは、各ノードの起動時に検査される。
func (f *ClusterConfigFile) Validate() error {
	for _, key := range nodeOnlyKeys {
		if _, ok := f.Shared[key]; ok {
			return fmt.Errorf("%q は、ノードごとの項目です。共有設定には書けません（各ノードの marmotd.json に書いてください）", key)
		}
	}
	for _, key := range requiredClusterConfigKeys {
		if err := requireNonEmptyString(f.Shared, key); err != nil {
			return err
		}
	}
	if err := validateSharedStorageClasses(f.Shared); err != nil {
		return err
	}
	if raw, ok := f.Shared[etcdURLKey]; ok {
		var url string
		if err := json.Unmarshal(raw, &url); err != nil {
			return fmt.Errorf("%s must be a string", etcdURLKey)
		}
	}

	shared, err := withoutCephEnabled(f.Shared)
	if err != nil {
		return err
	}
	sharedJSON, err := json.Marshal(shared)
	if err != nil {
		return err
	}
	if _, err := marmotd.ApplyClusterConfig(&marmotd.MarmotdConfig{}, nil, sharedJSON, nil); err != nil {
		return err
	}

	nodes := make([]string, 0, len(f.NodeOverrides))
	for node := range f.NodeOverrides {
		nodes = append(nodes, node)
	}
	sort.Strings(nodes)
	for _, node := range nodes {
		for _, key := range nodeOnlyKeys {
			if _, ok := f.NodeOverrides[node][key]; ok {
				return fmt.Errorf("%s[%q]: %q は、ノードごとの項目です。node_overrides には書けません（そのノードの marmotd.json に書いてください）", nodeOverridesKey, node, key)
			}
		}
		for _, key := range []string{tlsCertKey, tlsKeyKey} {
			if _, ok := f.NodeOverrides[node][key]; ok {
				return fmt.Errorf("%s[%q]: %s は指定できません（TLS は、共有設定の tls_cert_file / tls_key_file だけで配布します）", nodeOverridesKey, node, key)
			}
		}
		override, err := withoutCephEnabled(f.NodeOverrides[node])
		if err != nil {
			return fmt.Errorf("%s[%q]: %w", nodeOverridesKey, node, err)
		}
		overrideJSON, err := json.Marshal(override)
		if err != nil {
			return err
		}
		if _, err := marmotd.ApplyClusterConfig(&marmotd.MarmotdConfig{}, nil, sharedJSON, overrideJSON); err != nil {
			return fmt.Errorf("%s[%q]: %w", nodeOverridesKey, node, err)
		}
	}
	return nil
}

func requireNonEmptyString(object map[string]json.RawMessage, key string) error {
	raw, ok := object[key]
	if !ok {
		return fmt.Errorf("%s is required in the cluster config", key)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s must be a non-empty string", key)
	}
	return nil
}

func validateSharedStorageClasses(shared map[string]json.RawMessage) error {
	raw, ok := shared[storageClassKey]
	if !ok {
		return nil
	}
	var classes []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &classes); err != nil {
		return fmt.Errorf("%s must be an array of objects with name: %w", storageClassKey, err)
	}
	for i, class := range classes {
		if _, hasName := class["name"]; !hasName || len(class) != 1 {
			return fmt.Errorf("%s[%d]: only \"name\" is allowed (volume_group is set per node in marmotd.json)", storageClassKey, i)
		}
	}
	return nil
}

// withoutCephEnabled は、ceph_enabled を除いたコピーを返す。値が真偽値でなければ、エラーにする。
func withoutCephEnabled(object map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	out := make(map[string]json.RawMessage, len(object))
	for key, raw := range object {
		if key == cephEnabledKey {
			var enabled bool
			// null は、json.Unmarshal がエラーにしないため、別に弾く
			if strings.TrimSpace(string(raw)) == "null" || json.Unmarshal(raw, &enabled) != nil {
				return nil, fmt.Errorf("%s must be true or false", cephEnabledKey)
			}
			continue
		}
		out[key] = raw
	}
	return out, nil
}
