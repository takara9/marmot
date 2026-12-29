package marmotd

import (
	"fmt"
	"reflect"
	"strings"
)

// 共有設定の変更を、再起動なしで反映できる項目。呼び出しのたびに CurrentConfig() を読むか、
// SetRuntimeConfig が更新するグローバル（セッションのタイムアウト、ストレージクラス、apt-cacher-ng）だけを使う。
// 新しいキーを ClusterConfig に追加したときは、どちらかの一覧へ入れる（分類は単体テストで検証する）。
var reloadableClusterConfigKeys = []string{
	"api-advertise-host-bridge-address",
	"session_idle_timeout",
	"image_create_from_vm_timeout_seconds",
	"image_create_from_url_timeout_seconds",
	"image_download_timeout_seconds",
	"image_resize_timeout_seconds",
	"image_delete_timeout_seconds",
	"ceph_volume_operation_timeout_seconds",
	"image_sync_http_allowed_heads",
	"ceph_enabled",
	"ceph_crush_rule_by_class",
	"ceph_pool_by_class",
	"storage_classes_enabled",
	"apt_cacher_ng_enabled",
}

// 反映に marmotd の再起動が必要な項目。起動時に値を取り込んで保持するもの（コントローラーへ渡す値、
// リスナー、TLS、起動時の取得）と、再適用の契機を確認できていないもの（management_network_acl_allow）。
var restartRequiredClusterConfigKeys = []string{
	"domain",
	"api_listen_addr",
	"dns_upstream",
	"dns_client_allow_cidrs",
	"overlay_mtu",
	"host-bridge-ip-net-addr",
	"host-bridge-ip-addr-start",
	"host-bridge-ip-addr-end",
	"host-bridge-default",
	"deletion_delay_seconds",
	"os_images",
	"loki_push_url",
	"tls_cert_file",
	"tls_key_file",
	"management_network_acl_allow",
	"management_network_cidr",
}

// storageClassesKey は、共有側のクラス名と、ノードの volume_group を結合した結果（NodeConfig のキー）。
// 共有設定のクラス名の変更で変わるため、反映できる項目として扱う。
const storageClassesKey = "storage_classes"

// ConfigReloadPlan は、実行中の設定と、新しい共有設定から作った設定の差分と、反映後の設定。
type ConfigReloadPlan struct {
	// 反映後の設定。反映できる項目だけを、新しい値にしたもの
	Config *MarmotdConfig
	// 反映する項目（JSON のキー）
	Applied []string
	// 変更されたが、再起動が必要なため、反映しない項目
	RestartRequired []string
}

// PlanConfigReload は、実行中の設定 current と、新しい共有設定を適用した設定 next（ApplyClusterConfig の結果）を比べ、
// 反映できる項目だけを next の値にした設定を返す。ノード固有の項目は current のままにする。
func PlanConfigReload(current, next *MarmotdConfig) (*ConfigReloadPlan, error) {
	reloadable := keySet(reloadableClusterConfigKeys)
	restart := keySet(restartRequiredClusterConfigKeys)

	merged := *current
	plan := &ConfigReloadPlan{}
	typ := reflect.TypeOf(ClusterConfig{})
	for i := 0; i < typ.NumField(); i++ {
		key, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if key == "" || key == "-" {
			continue
		}
		cur := reflect.ValueOf(current.ClusterConfig).Field(i)
		nxt := reflect.ValueOf(next.ClusterConfig).Field(i)
		if sameConfigValue(cur, nxt) {
			continue
		}
		switch {
		case inKeySet(reloadable, key):
			reflect.ValueOf(&merged.ClusterConfig).Elem().Field(i).Set(nxt)
			plan.Applied = append(plan.Applied, key)
		case inKeySet(restart, key):
			plan.RestartRequired = append(plan.RestartRequired, key)
		default:
			return nil, fmt.Errorf("cluster config key %q is neither reloadable nor restart-required", key)
		}
	}
	if !sameConfigValue(reflect.ValueOf(current.StorageClasses), reflect.ValueOf(next.StorageClasses)) {
		merged.StorageClasses = next.StorageClasses
		plan.Applied = append(plan.Applied, storageClassesKey)
	}
	plan.Config = &merged
	return plan, nil
}

// ReloadRuntimeConfig は、next を、実行中の設定へ反映する。反映できる項目だけを入れ替え、
// 再起動が必要な項目の変更は、反映せずに、計画で返す（呼び出し側が警告する）。
// 検証に失敗した場合は、現在の設定を保持して、エラーを返す。
func ReloadRuntimeConfig(next *MarmotdConfig) (*ConfigReloadPlan, error) {
	plan, err := PlanConfigReload(CurrentConfig(), next)
	if err != nil {
		return nil, err
	}
	if len(plan.Applied) == 0 {
		return plan, nil
	}
	// SetRuntimeConfig は、不正な session_idle_timeout で panic するため、先に検証する
	cfg := *plan.Config
	cfg.DNSUpstreamAllowCIDRs = append([]string(nil), cfg.DNSUpstreamAllowCIDRs...)
	cfg.StorageClasses = append([]StorageClassEntry(nil), cfg.StorageClasses...)
	if cfg.HostBridgeDefault != nil {
		defaults := *cfg.HostBridgeDefault
		defaults.Nameservers.Addresses = append([]string(nil), defaults.Nameservers.Addresses...)
		defaults.Nameservers.Search = append([]string(nil), defaults.Nameservers.Search...)
		defaults.Routes = append([]HostBridgeRouteConfig(nil), defaults.Routes...)
		cfg.HostBridgeDefault = &defaults
	}
	plan.Config = normalizeConfig(&cfg)
	if _, err := parseSessionIdleTimeout(plan.Config.SessionIdleTimeout); err != nil {
		return nil, err
	}
	SetRuntimeConfig(plan.Config)
	return plan, nil
}

func inKeySet(set map[string]struct{}, key string) bool {
	_, ok := set[key]
	return ok
}

// sameConfigValue は、nil と空のスライス・マップを、同じ値として比べる（正規化の結果の違いで、差分にしない）。
func sameConfigValue(a, b reflect.Value) bool {
	switch a.Kind() {
	case reflect.Slice, reflect.Map:
		if a.Len() == 0 && b.Len() == 0 {
			return true
		}
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}
