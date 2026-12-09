package marmotd

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/takara9/marmot/pkg/db"
	etcd "go.etcd.io/etcd/client/v3"
)

// clusterConfigDialTimeout は、起動時に共有設定を読むための etcd への接続の待ち時間。
// 届かないときは、待たずにキャッシュへ切り替える。
const clusterConfigDialTimeout = 5 * time.Second

// clusterConfigConnector は、共有設定の取得元を開く。戻り値の関数で閉じる。
type clusterConfigConnector func(etcdURL string) (ClusterConfigSource, func(), error)

// LoadEffectiveConfig は、path の設定ファイルに、etcd の共有設定を適用した設定を返す。
//
// nodeName が空でなければ、ファイルの node_name の代わりに使う。node_overrides の照合名は、
// marmotd が実際に使うノード名（OS のホスト名で上書きした後の値）でなければならないため、
// 呼び出し側が渡す。適用の規則は ResolveClusterConfig を参照。
func LoadEffectiveConfig(path, nodeName string) (*ClusterConfigResult, error) {
	return loadEffectiveConfig(path, nodeName, DefaultClusterConfigCachePath, connectClusterConfigSource)
}

func loadEffectiveConfig(path, nodeName, cachePath string, connect clusterConfigConnector) (*ClusterConfigResult, error) {
	local, err := LoadConfig(path)
	if err != nil {
		return nil, err
	}
	localRaw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if nodeName != "" {
		local.NodeName = nodeName
	}

	var src ClusterConfigSource
	if !IsLocalEtcdURL(local.EtcdURL) {
		// 接続できなくても、ここでは失敗にしない。ResolveClusterConfig がキャッシュを試す。
		opened, closeSrc, err := connect(local.EtcdURL)
		if err == nil {
			defer closeSrc()
			src = opened
		}
	}
	return ResolveClusterConfig(src, local, localRaw, cachePath)
}

// connectClusterConfigSource は、etcd のクライアントだけを作る。db.NewDatabase は、セッションの
// 作成で、etcd に届かないかぎり待ち続けるため、キャッシュへ切り替えられなくなる。
func connectClusterConfigSource(etcdURL string) (ClusterConfigSource, func(), error) {
	cli, err := etcd.New(etcd.Config{
		Endpoints:   []string{etcdURL},
		DialTimeout: clusterConfigDialTimeout,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create the etcd client: %w", err)
	}
	database := &db.Database{Cli: cli, Ctx: context.Background()}
	return database, func() { _ = cli.Close() }, nil
}
