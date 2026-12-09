package marmotd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// DefaultClusterConfigCachePath は、etcd に届かない場合に備えた、共有設定のキャッシュの保存先。
const DefaultClusterConfigCachePath = "/var/lib/marmot/cluster-config.cache.json"

// ClusterConfigCache は、最後に etcd から取得した共有設定と、このノードの上書き。
// 効果は同じだが、実効値ではなく、取得した入力を保存する（MarmotdConfig を JSON にすると、
// ceph_pool_by_class が読み戻せない形式になるため）。TLS の証明書と鍵の中身は含めない。
type ClusterConfigCache struct {
	NodeName  string          `json:"node_name"`
	Shared    json.RawMessage `json:"shared"`
	Overrides json.RawMessage `json:"overrides,omitempty"`
	CachedAt  time.Time       `json:"cached_at"`
}

// WriteClusterConfigCache は、キャッシュを、一時ファイルを経由して原子的に書き込む（0600）。
func WriteClusterConfigCache(path string, cache ClusterConfigCache) error {
	cache.CachedAt = time.Now().UTC()
	data, err := json.Marshal(cache)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".cluster-config.cache-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ReadClusterConfigCache は、キャッシュを読む。別のノード名で保存されたキャッシュ
// （ノード名の変更、他ノードからのコピー）は、node_overrides が一致しないため、エラーにする。
func ReadClusterConfigCache(path, nodeName string) (*ClusterConfigCache, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cache ClusterConfigCache
	if err := json.Unmarshal(data, &cache); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if len(cache.Shared) == 0 {
		return nil, errors.New("the cache has no cluster config")
	}
	if cache.NodeName != nodeName {
		return nil, fmt.Errorf("the cache was saved for node %q, not %q", cache.NodeName, nodeName)
	}
	return &cache, nil
}
