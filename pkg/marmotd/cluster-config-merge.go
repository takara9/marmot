package marmotd

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

// 共有設定のソース。
const (
	ClusterConfigSourceLocal = "local" // ローカルのファイルだけを使う（単独ノード、または共有設定が未登録）
	ClusterConfigSourceEtcd  = "etcd"  // etcd の共有設定を適用した
	ClusterConfigSourceCache = "cache" // etcd に届かず、キャッシュの共有設定を適用した
)

// 共有設定の JSON に、NodeConfig と ClusterConfig 以外で書けるキー。
const (
	sharedKeyStorageClasses = "storage_classes" // 共有側は、クラス名だけの一覧
	sharedKeyEtcdURL        = "etcd_url"        // クラスタの公式エンドポイントの参照値。適用はしない
)

// 後方互換のために、marmotd.json が受け付ける旧キー。共有設定でも受け付ける。
var legacyClusterConfigKeys = []string{"dns_upstream_allow_cidrs", "dns_client_allow_ciders"}

// 以前は共有項目だったが、ノード固有の項目へ移したキー。旧クラスタの共有設定と node_overrides に残っていても、
// 起動を妨げないよう受け付け、値は無視して警告する。
var movedToNodeConfigKeys = []string{"dns_listen_addr"}

// node_overrides で上書きできない共有項目。host-bridge の IP ネットワークと mgmt の IP ネットワークは、
// etcd 上の 1 つのオブジェクトとして管理されるため、ノードごとに異なる範囲で更新すると競合する。
var nonOverridableClusterConfigKeys = map[string]struct{}{
	"management_network_cidr":   {},
	"host-bridge-ip-net-addr":   {},
	"host-bridge-ip-addr-start": {},
	"host-bridge-ip-addr-end":   {},
	"host-bridge-default":       {},
}

// ClusterConfigResult は、共有設定を適用した結果。
type ClusterConfigResult struct {
	Config *MarmotdConfig
	Source string
	// 起動を妨げない問題（ローカルの共有項目の無視など）。呼び出し側がログに出す。
	Warnings []string
	// 共有側にあるが、このノードに volume_group の定義が無いストレージクラス。
	// このノードでは利用できない。
	UnavailableStorageClasses []string
}

// ClusterConfigSource は、共有設定の取得元（*db.Database が満たす）。
type ClusterConfigSource interface {
	GetClusterInfo() (*api.ClusterInfo, error)
	GetClusterConfig() (*db.ClusterConfigRecord, int64, error)
	GetNodeOverrides(node string) (json.RawMessage, error)
}

var _ ClusterConfigSource = (*db.Database)(nil)

type sharedStorageClass struct {
	Name string `json:"name"`
}

func configJSONKeys(typ reflect.Type) []string {
	keys := make([]string, 0, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" {
			keys = append(keys, name)
		}
	}
	return keys
}

func keySet(keys ...[]string) map[string]struct{} {
	set := make(map[string]struct{})
	for _, list := range keys {
		for _, key := range list {
			set[key] = struct{}{}
		}
	}
	return set
}

func sortedKeys(set map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func decodeJSONObject(name string, data json.RawMessage) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil || object == nil {
		return nil, fmt.Errorf("%s must be a JSON object", name)
	}
	return object, nil
}

// IsLocalEtcdURL は、etcd の URL が、このホスト自身（シングルノード構成）を指すかを返す。
// maadm cluster init / join は、クラスタ構成のノードの etcd_url を、ローカル以外にする。
func IsLocalEtcdURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}

// IgnoredLocalSharedKeys は、クラスタ構成で無視される、ローカルのファイルに書かれた共有項目を返す。
func IgnoredLocalSharedKeys(localRaw []byte) []string {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(localRaw, &object); err != nil {
		return nil
	}
	shared := keySet(configJSONKeys(reflect.TypeOf(ClusterConfig{})), legacyClusterConfigKeys)
	var ignored []string
	for _, key := range sortedKeys(object) {
		if _, ok := shared[key]; ok {
			ignored = append(ignored, key)
		}
	}
	return ignored
}

// nodeStorageClassesFromRaw は、ローカルのファイルから、ノードごとのストレージクラス（名前と Volume Group）を読む。
// LoadConfig は、storage_classes_enabled が無いと storage_classes を捨てる。クラスタ構成のノードの
// ファイルには、storage_classes_enabled が無い（共有設定にある）ため、生の JSON から読み直す。
func nodeStorageClassesFromRaw(localRaw []byte) ([]StorageClassEntry, error) {
	var holder struct {
		StorageClasses []StorageClassEntry `json:"storage_classes"`
	}
	if err := json.Unmarshal(localRaw, &holder); err != nil {
		return nil, fmt.Errorf("storage_classes: %w", err)
	}
	return holder.StorageClasses, nil
}

func validateOverlayKeys(name string, object map[string]json.RawMessage, allowed map[string]struct{}) error {
	for _, key := range sortedKeys(object) {
		if _, ok := allowed[key]; !ok {
			return fmt.Errorf("%s: key %q is not allowed", name, key)
		}
	}
	return nil
}

// overlayConfigJSON は、data の JSON に含まれるキーだけで cfg を上書きする。
// MarmotdConfig.UnmarshalJSON を通すため、旧キーや ceph_pool_by_class の配列形式を同じ規則で読む。
// storage_classes は、UnmarshalJSON が、storage_classes_enabled に応じて捨てるため、呼び出し側で扱う。
func overlayConfigJSON(cfg *MarmotdConfig, object map[string]json.RawMessage) error {
	data, err := json.Marshal(object)
	if err != nil {
		return err
	}
	stashed := cfg.StorageClasses
	cfg.StorageClasses = nil
	if _, ok := object["management_network_acl_allow"]; ok {
		cfg.ManagementNetworkACLAllow = nil
	}
	if _, ok := object["os_images"]; ok {
		cfg.OSImages = nil
	}
	err = json.Unmarshal(data, cfg)
	cfg.StorageClasses = stashed
	return err
}

// joinStorageClasses は、共有側のクラス名と、ノード側の Volume Group の対応を、クラス名で結合する。
func joinStorageClasses(sharedNames []string, nodeEntries []StorageClassEntry) (entries []StorageClassEntry, unavailable, warnings []string, err error) {
	if err := validateStorageClasses(nodeEntries); err != nil {
		return nil, nil, nil, fmt.Errorf("node %w", err)
	}
	byName := make(map[string]StorageClassEntry, len(nodeEntries))
	for _, entry := range nodeEntries {
		byName[strings.TrimSpace(entry.Name)] = entry
	}
	shared := make(map[string]struct{}, len(sharedNames))
	for _, name := range sharedNames {
		shared[name] = struct{}{}
		if entry, ok := byName[name]; ok {
			entries = append(entries, entry)
			continue
		}
		unavailable = append(unavailable, name)
		warnings = append(warnings, fmt.Sprintf("storage class %q has no volume_group on this node; it is unavailable here", name))
	}
	for _, entry := range nodeEntries {
		if _, ok := shared[strings.TrimSpace(entry.Name)]; !ok {
			warnings = append(warnings, fmt.Sprintf("node storage class %q is not defined in the cluster config; ignored", entry.Name))
		}
	}
	return entries, unavailable, warnings, nil
}

func sharedStorageClassNames(object map[string]json.RawMessage) ([]string, error) {
	raw, ok := object[sharedKeyStorageClasses]
	if !ok {
		return nil, nil
	}
	var classes []sharedStorageClass
	if err := json.Unmarshal(raw, &classes); err != nil {
		return nil, fmt.Errorf("%s: must be an array of objects with name: %w", sharedKeyStorageClasses, err)
	}
	seen := make(map[string]struct{}, len(classes))
	names := make([]string, 0, len(classes))
	for i, class := range classes {
		name := strings.TrimSpace(class.Name)
		if name == "" {
			return nil, fmt.Errorf("%s[%d]: name is required", sharedKeyStorageClasses, i)
		}
		if _, dup := seen[name]; dup {
			return nil, fmt.Errorf("%s[%d]: duplicate name %q", sharedKeyStorageClasses, i, name)
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	return names, nil
}

// validateSharedConfig は、共有設定の構造、許可キー、storage_classes の型を検証する。
func validateSharedConfig(shared json.RawMessage) (map[string]json.RawMessage, []string, error) {
	sharedObject, err := decodeJSONObject("cluster config", shared)
	if err != nil {
		return nil, nil, err
	}
	allowedShared := keySet(configJSONKeys(reflect.TypeOf(ClusterConfig{})), legacyClusterConfigKeys, movedToNodeConfigKeys, []string{sharedKeyStorageClasses, sharedKeyEtcdURL})
	if err := validateOverlayKeys("cluster config", sharedObject, allowedShared); err != nil {
		return nil, nil, err
	}
	sharedNames, err := sharedStorageClassNames(sharedObject)
	if err != nil {
		return nil, nil, fmt.Errorf("cluster config: %w", err)
	}
	return sharedObject, sharedNames, nil
}

// ApplyClusterConfig は、ローカルのノード固有項目に、共有設定と node_overrides を適用した設定を返す。
//
// 共有項目の値は、ローカルのファイルの値を使わず、既定値に、共有設定、node_overrides の順に重ねて決める。
// shared は共有設定の JSON オブジェクト、overrides はこのノードの上書き（無ければ nil）である。
// nodeStorageClasses は、ノードごとの storage_classes（名前と Volume Group）である。
func ApplyClusterConfig(local *MarmotdConfig, nodeStorageClasses []StorageClassEntry, shared, overrides json.RawMessage) (*ClusterConfigResult, error) {
	clusterKeys := configJSONKeys(reflect.TypeOf(ClusterConfig{}))

	sharedObject, sharedNames, err := validateSharedConfig(shared)
	if err != nil {
		return nil, err
	}

	var overridesObject map[string]json.RawMessage
	if len(overrides) > 0 {
		if overridesObject, err = decodeJSONObject("node overrides", overrides); err != nil {
			return nil, err
		}
		allowedOverrides := keySet(clusterKeys, legacyClusterConfigKeys, movedToNodeConfigKeys)
		for key := range nonOverridableClusterConfigKeys {
			delete(allowedOverrides, key)
		}
		if err := validateOverlayKeys("node overrides", overridesObject, allowedOverrides); err != nil {
			return nil, err
		}
	}

	result := &ClusterConfigResult{Source: ClusterConfigSourceEtcd}
	cfg := defaultConfig()
	cfg.NodeConfig = local.NodeConfig

	// ノード固有へ移したキーは、ローカルの値を優先するため、共有設定と node_overrides の値を捨てる
	for _, key := range movedToNodeConfigKeys {
		if _, ok := sharedObject[key]; ok {
			delete(sharedObject, key)
			result.Warnings = append(result.Warnings, fmt.Sprintf("%s in the cluster config is ignored: it is now a node setting; set it in the node's marmotd.json", key))
		}
		if _, ok := overridesObject[key]; ok {
			delete(overridesObject, key)
			result.Warnings = append(result.Warnings, fmt.Sprintf("%s in node_overrides is ignored: it is now a node setting; set it in the node's marmotd.json", key))
		}
	}

	// 共有項目の参照値で、適用しないキーを除く
	delete(sharedObject, sharedKeyStorageClasses)
	if refURL, ok := sharedObject[sharedKeyEtcdURL]; ok {
		var published string
		if json.Unmarshal(refURL, &published) == nil && strings.TrimSpace(published) != strings.TrimSpace(local.EtcdURL) {
			result.Warnings = append(result.Warnings, fmt.Sprintf("etcd_url differs from the cluster's published value (local %q, cluster %q)", local.EtcdURL, published))
		}
		delete(sharedObject, sharedKeyEtcdURL)
	}

	if err := overlayConfigJSON(cfg, sharedObject); err != nil {
		return nil, fmt.Errorf("cluster config: %w", err)
	}
	if overridesObject != nil {
		if err := overlayConfigJSON(cfg, overridesObject); err != nil {
			return nil, fmt.Errorf("node overrides: %w", err)
		}
	}

	cfg.StorageClasses = nil
	if cfg.StorageClassesEnabled {
		entries, unavailable, warnings, err := joinStorageClasses(sharedNames, nodeStorageClasses)
		if err != nil {
			return nil, err
		}
		cfg.StorageClasses = entries
		result.UnavailableStorageClasses = unavailable
		result.Warnings = append(result.Warnings, warnings...)
	}

	normalized := normalizeConfig(cfg)
	if _, err := parseSessionIdleTimeout(normalized.SessionIdleTimeout); err != nil {
		return nil, err
	}
	if err := validateCephConfig(normalized); err != nil {
		return nil, err
	}
	if err := validateManagementNetworkCIDR(normalized); err != nil {
		return nil, err
	}
	result.Config = normalized
	return result, nil
}

// ResolveClusterConfig は、起動時に使う設定を決める。
//
//   - etcd_url がローカルなら、シングルノードとして、ローカルのファイルだけを使う。
//   - etcd に共有設定が無い（クラスタが無効、または、共有設定の導入前に作られたクラスタ）ときは、
//     ローカルのファイルだけを使う。
//   - 共有設定があれば、適用し、キャッシュに保存する。
//   - etcd から読めないときは、キャッシュを適用する。キャッシュも使えなければ、エラーを返す
//     （共有項目が既定値のまま動作しないようにするため）。
//
// localRaw は、ローカルのファイルの生の JSON である（無ければ nil）。cachePath が空なら、キャッシュを使わない。
func ResolveClusterConfig(src ClusterConfigSource, local *MarmotdConfig, localRaw []byte, cachePath string) (*ClusterConfigResult, error) {
	localResult := &ClusterConfigResult{Config: local, Source: ClusterConfigSourceLocal}
	if IsLocalEtcdURL(local.EtcdURL) {
		return localResult, nil
	}

	nodeStorageClasses := local.StorageClasses
	if localRaw != nil {
		var err error
		if nodeStorageClasses, err = nodeStorageClassesFromRaw(localRaw); err != nil {
			return nil, err
		}
	}

	shared, overrides, readErr := readClusterConfig(src, local.NodeName)
	switch {
	case readErr == nil && shared == nil:
		return localResult, nil
	case readErr == nil:
		result, err := ApplyClusterConfig(local, nodeStorageClasses, shared, overrides)
		if err != nil {
			return nil, err
		}
		if cachePath != "" {
			if err := WriteClusterConfigCache(cachePath, ClusterConfigCache{NodeName: local.NodeName, Shared: shared, Overrides: overrides}); err != nil {
				result.Warnings = append(result.Warnings, fmt.Sprintf("failed to write the cluster config cache: %v", err))
			}
		}
		result.Warnings = append(result.Warnings, ignoredLocalSharedWarnings(localRaw)...)
		return result, nil
	}

	if errors.Is(readErr, errStoredConfigInvalid) {
		return nil, readErr
	}
	readErr = fmt.Errorf("%w: %w", errClusterConfigUnreadable, readErr)
	slog.Warn("failed to read the cluster config from etcd; trying the cache", "err", readErr)
	if cachePath == "" {
		return nil, fmt.Errorf("cannot read the cluster config from etcd and no cache is configured: %w", readErr)
	}
	cache, err := ReadClusterConfigCache(cachePath, local.NodeName)
	if err != nil {
		return nil, fmt.Errorf("cannot read the cluster config from etcd and the cache is unusable (%w): %w", readErr, err)
	}
	result, err := ApplyClusterConfig(local, nodeStorageClasses, cache.Shared, cache.Overrides)
	if err != nil {
		return nil, fmt.Errorf("the cluster config cache is invalid (%w): %w", err, readErr)
	}
	result.Source = ClusterConfigSourceCache
	result.Warnings = append(result.Warnings, fmt.Sprintf("using the cached cluster config because etcd is unreachable: %v", readErr))
	result.Warnings = append(result.Warnings, ignoredLocalSharedWarnings(localRaw)...)
	return result, nil
}

func ignoredLocalSharedWarnings(localRaw []byte) []string {
	if keys := IgnoredLocalSharedKeys(localRaw); len(keys) > 0 {
		return []string{fmt.Sprintf("shared keys in the local config are ignored in a cluster: %s", strings.Join(keys, ", "))}
	}
	return nil
}

// readClusterConfig は、etcd から、共有設定とこのノードの上書きを読む。
// クラスタが無効、または共有設定が未登録なら、shared を nil で返す。
func readClusterConfig(src ClusterConfigSource, node string) (shared, overrides json.RawMessage, err error) {
	if src == nil {
		return nil, nil, errors.New("no etcd connection")
	}
	if _, err := src.GetClusterInfo(); errors.Is(err, db.ErrNotFound) {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	record, _, err := src.GetClusterConfig()
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, markIfDecodeError(err)
	}
	if record != nil && len(record.Config) > 0 {
		// 後続の読み取りが失敗しても、不正な共有設定をキャッシュで隠さない。
		if _, _, err := validateSharedConfig(record.Config); err != nil {
			return nil, nil, fmt.Errorf("%w: %w", errStoredConfigInvalid, err)
		}
	}
	overrides, err = src.GetNodeOverrides(node)
	if errors.Is(err, db.ErrNotFound) {
		overrides = nil
	} else if err != nil {
		return nil, nil, markIfDecodeError(err)
	}
	if record == nil || len(record.Config) == 0 {
		// 未登録とは区別し、ApplyClusterConfig の検証でエラーにする。
		return json.RawMessage("null"), overrides, nil
	}
	return record.Config, overrides, nil
}

// errStoredConfigInvalid は、etcd の保存値が JSON として不正であることを示す。
// 取得不能（接続断など）と違い、キャッシュで隠さずにエラーとして返す。
var errStoredConfigInvalid = errors.New("the stored cluster config is invalid")

func markIfDecodeError(err error) error {
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	var timeErr *time.ParseError
	if errors.Is(err, db.ErrDecode) || errors.As(err, &syntaxErr) || errors.As(err, &typeErr) || errors.As(err, &timeErr) {
		return fmt.Errorf("%w: %w", errStoredConfigInvalid, err)
	}
	return err
}
