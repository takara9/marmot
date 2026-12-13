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
	nodeKeys := toSet(jsonKeysOf(reflect.TypeOf(marmotd.NodeConfig{})))
	keys := make(map[string]json.RawMessage, len(shared.Effective))
	for key, raw := range shared.Effective {
		if !inSet(nodeKeys, key) {
			keys[key] = raw
		}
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
