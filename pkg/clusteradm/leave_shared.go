package clusteradm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sort"

	"github.com/takara9/marmot/pkg/marmotd"
)

// leaveSharedSuffix は、leave が離脱前の共有項目の実効値を保存する、状態ファイルの接尾辞（marmotd.json に付ける）。
// 離脱の途中で中断しても、再実行で書き戻せるように残す（node_overrides は、etcd から削除済みで、読み直せない）。
const leaveSharedSuffix = ".leave-shared"

// leaveSharedKeys は、leave が marmotd.json へ書き戻す、共有項目の実効値を返す。
//
// ノード固有のキー（etcd_url、storage_classes、dns_listen_addr を含む）は、書き戻さない。
// etcd_url は離脱後のローカル URL にし、storage_classes は、共有側がクラス名だけで、
// ノードの volume_group を壊すためである。
// 共有設定が登録されていないクラスタ（共有設定の導入前に作られたもの）は、nil を返す。
func leaveSharedKeys(store ClusterStore, nodeName string) (map[string]json.RawMessage, error) {
	shared, err := ReadClusterSharedConfig(store, nodeName)
	if err != nil || shared == nil {
		return nil, err
	}
	return effectiveClusterKeys(shared)
}

// effectiveClusterKeys は、marmotd が起動時に使う ApplyClusterConfig と同じ適用順・旧キー処理で、
// 共有設定に node_overrides を重ねた実効値を求め、LoadConfig で読み戻せる形式のキーに直す。
// ceph_enabled は、このノードの /etc/ceph を検査するため、適用から除き、実効値の真偽値を別に加える。
func effectiveClusterKeys(shared *ClusterSharedConfig) (map[string]json.RawMessage, error) {
	sharedObject, err := decodeObject(shared.Shared)
	if err != nil {
		return nil, err
	}
	cephEnabled := sharedObject[cephEnabledKey]
	if sharedObject, err = withoutCephEnabled(sharedObject); err != nil {
		return nil, err
	}
	sharedJSON, err := json.Marshal(sharedObject)
	if err != nil {
		return nil, err
	}
	var overridesJSON json.RawMessage
	if len(shared.Overrides) > 0 {
		overrideObject, err := decodeObject(shared.Overrides)
		if err != nil {
			return nil, err
		}
		if raw, ok := overrideObject[cephEnabledKey]; ok {
			cephEnabled = raw
		}
		if overrideObject, err = withoutCephEnabled(overrideObject); err != nil {
			return nil, err
		}
		if overridesJSON, err = json.Marshal(overrideObject); err != nil {
			return nil, err
		}
	}
	result, err := marmotd.ApplyClusterConfig(&marmotd.MarmotdConfig{}, nil, sharedJSON, overridesJSON)
	if err != nil {
		return nil, err
	}

	data, err := json.Marshal(result.Config.ClusterConfig)
	if err != nil {
		return nil, err
	}
	keys, err := decodeObject(data)
	if err != nil {
		return nil, err
	}
	if len(cephEnabled) == 0 {
		cephEnabled = json.RawMessage("false")
	}
	keys[cephEnabledKey] = cephEnabled

	// ceph_pool_by_class は、marmotd.json では配列形式で読むため、map のまま書かない
	classes := make([]string, 0, len(result.Config.CephPoolByClass))
	for class := range result.Config.CephPoolByClass {
		classes = append(classes, class)
	}
	sort.Strings(classes)
	entries := make([]map[string]string, 0, len(classes))
	for _, class := range classes {
		entries = append(entries, map[string]string{"storageClass": class, "pool": result.Config.CephPoolByClass[class]})
	}
	if keys["ceph_pool_by_class"], err = json.Marshal(entries); err != nil {
		return nil, err
	}
	return keys, nil
}

func writeLeaveShared(path string, keys map[string]json.RawMessage) error {
	data, err := json.MarshalIndent(keys, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(data, '\n'), 0o600)
}

// readLeaveShared は、状態ファイルを読む。無ければ nil を返す。
func readLeaveShared(path string) (map[string]json.RawMessage, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return nil, fmt.Errorf("%s を解析できません: %w", path, err)
	}
	return keys, nil
}

// applyLeaveShared は、共有項目の実効値を、marmotd.json の内容へ書き込む。キーの順序は保つ。
// 既存のキーは値を置き換え、無いキーは末尾へ追加する。
func applyLeaveShared(data []byte, keys map[string]json.RawMessage) ([]byte, error) {
	order, values, err := parseJSONObject(data)
	if err != nil {
		return nil, err
	}
	sharedKeys := toSet(jsonKeysOf(reflect.TypeOf(marmotd.ClusterConfig{})), legacySharedKeys)
	kept := order[:0:0]
	for _, key := range order {
		if inSet(sharedKeys, key) {
			if _, exists := keys[key]; !exists {
				delete(values, key)
				continue
			}
		}
		kept = append(kept, key)
	}
	order = kept
	names := make([]string, 0, len(keys))
	for key := range keys {
		names = append(names, key)
	}
	sort.Strings(names)
	for _, key := range names {
		if _, exists := values[key]; !exists {
			order = append(order, key)
		}
		values[key] = keys[key]
	}
	return renderJSONObject(order, values)
}
