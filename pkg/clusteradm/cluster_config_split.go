package clusteradm

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/takara9/marmot/pkg/marmotd"
)

// 旧キー（pkg/marmotd の MarmotdConfig.UnmarshalJSON が、受け付ける）。共有項目として扱う。
var legacySharedKeys = []string{"dns_upstream_allow_cidrs", "dns_client_allow_ciders"}

// SplitResult は、marmotd.json を、ノード固有の項目と、クラスタ共有の項目に分けた結果。
type SplitResult struct {
	// ノード側に残す JSON オブジェクト（キーの順序は、元のファイルの順）。
	// etcd_url は、元の値のまま。呼び出し側が、公開 URL に差し替える
	Node []byte
	// cluster-config.json の内容。storage_classes は、名前だけにする。etcd_url は含めない
	Shared *ClusterConfigFile
	// 分類できず、ノード側に残したキー（marmotd のキーの一覧に無い。タイプミスや、新しいバージョンのキー）
	Unclassified []string
	// 共有側へ移した（ノード側から取り除いた）キー。ファイルの順
	MovedKeys []string
}

// jsonKeysOf は、構造体の json タグのキー名を返す。
func jsonKeysOf(typ reflect.Type) []string {
	keys := make([]string, 0, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" {
			keys = append(keys, name)
		}
	}
	return keys
}

func toSet(keys ...[]string) map[string]struct{} {
	set := make(map[string]struct{})
	for _, list := range keys {
		for _, key := range list {
			set[key] = struct{}{}
		}
	}
	return set
}

// SplitMarmotdConfig は、marmotd.json の生の JSON を、ノード固有の項目と、クラスタ共有の項目に分ける。
//
// 分類は、marmotd.NodeConfig と marmotd.ClusterConfig の json タグで決める（キーを追加しても、追従する）。
//   - NodeConfig のキー（etcd_url を含む）は、ノード側に残す。
//   - ClusterConfig のキーと、旧キーは、共有側へ移す。
//   - storage_classes は、共有側には名前だけを移し、ノード側には、名前と volume_group を残す。
//   - どちらにも無いキーは、取りこぼさないよう、ノード側に残し、Unclassified に入れる。
func SplitMarmotdConfig(data []byte) (*SplitResult, error) {
	keys, values, err := parseJSONObject(data)
	if err != nil {
		return nil, err
	}

	nodeKeys := toSet(jsonKeysOf(reflect.TypeOf(marmotd.NodeConfig{})))
	sharedKeys := toSet(jsonKeysOf(reflect.TypeOf(marmotd.ClusterConfig{})), legacySharedKeys)

	result := &SplitResult{Shared: &ClusterConfigFile{Shared: map[string]json.RawMessage{}, NodeOverrides: map[string]map[string]json.RawMessage{}}}
	var nodeOrder []string
	nodeValues := map[string]json.RawMessage{}

	for _, key := range keys {
		raw := values[key]
		switch {
		case key == storageClassKey:
			names, err := storageClassNames(raw)
			if err != nil {
				return nil, err
			}
			nodeOrder = append(nodeOrder, key)
			nodeValues[key] = raw
			if len(names) > 0 {
				result.Shared.Shared[key] = mustMarshal(names)
				result.MovedKeys = append(result.MovedKeys, key)
			}
		case inSet(nodeKeys, key):
			nodeOrder = append(nodeOrder, key)
			nodeValues[key] = raw
		case inSet(sharedKeys, key):
			result.Shared.Shared[key] = raw
			result.MovedKeys = append(result.MovedKeys, key)
		default:
			nodeOrder = append(nodeOrder, key)
			nodeValues[key] = raw
			result.Unclassified = append(result.Unclassified, key)
		}
	}

	if result.Node, err = renderJSONObject(nodeOrder, nodeValues); err != nil {
		return nil, err
	}
	sort.Strings(result.Unclassified)
	return result, nil
}

func inSet(set map[string]struct{}, key string) bool {
	_, ok := set[key]
	return ok
}

// storageClassNames は、storage_classes の配列から、共有側に保存する、name だけの配列を作る。
func storageClassNames(raw json.RawMessage) ([]map[string]string, error) {
	var entries []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("%s は、name と volume_group を持つオブジェクトの配列で指定してください: %w", storageClassKey, err)
	}
	names := make([]map[string]string, 0, len(entries))
	for i, entry := range entries {
		var name string
		if err := json.Unmarshal(entry["name"], &name); err != nil || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("%s[%d]: name が必要です", storageClassKey, i)
		}
		names = append(names, map[string]string{"name": name})
	}
	return names, nil
}
