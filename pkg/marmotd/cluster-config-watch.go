package marmotd

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"time"
)

// clusterConfigReloadDebounce は、push が共有設定と node_overrides を続けて書くため、変更の通知を受けてから、
// 読み直すまで待つ時間。
const clusterConfigReloadDebounce = 500 * time.Millisecond

// 再読み込みの再試行の待ち時間の、最小と最大
const (
	clusterConfigRetryMin = time.Second
	clusterConfigRetryMax = 30 * time.Second
)

// errClusterConfigUnreadable は、共有設定を etcd から読めなかったことを示す。変更なしや、設定の検証エラーとは区別して、再試行する。
var errClusterConfigUnreadable = errors.New("cluster config is unreadable from etcd")

// ClusterConfigReloader は、etcd の共有設定の変更を、実行中の設定へ反映する。
type ClusterConfigReloader struct {
	// 起動時に読んだ、ローカルの設定ファイルのパス（ノード固有の項目と storage_classes の volume_group を読む）
	ConfigPath string
	NodeName   string
	CachePath  string
	Source     ClusterConfigSource
	// 共有設定の変更の通知
	Changes  <-chan struct{}
	Debounce time.Duration
}

// ReloadOnce は、共有設定を etcd から読み直して、反映できる項目を実行中の設定へ入れ替える。
// etcd から読めない場合（errClusterConfigUnreadable）や、検証に失敗した場合は、現在の設定を保持して、エラーを返す
// （起動時と違い、キャッシュは使わない）。変更が無ければ、nil の計画を返す。
func (r *ClusterConfigReloader) ReloadOnce() (*ConfigReloadPlan, error) {
	local, err := LoadConfig(r.ConfigPath)
	if err != nil {
		return nil, err
	}
	local.NodeName = r.NodeName
	localRaw, err := readFileIfExists(r.ConfigPath)
	if err != nil {
		return nil, err
	}
	result, err := ResolveClusterConfig(r.Source, local, localRaw, r.CachePath)
	if err != nil {
		return nil, err
	}
	if result.Source == ClusterConfigSourceCache {
		// etcd から読めない。実行中の設定を変えず、呼び出し元が再試行する
		return nil, errClusterConfigUnreadable
	}
	if result.Source != ClusterConfigSourceEtcd {
		// 共有設定が無い。実行中の設定を変えない
		return nil, nil
	}
	return ReloadRuntimeConfig(result.Config)
}

func readFileIfExists(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return data, nil
}

// reloadAndLog は、再読み込みする。etcd から読めない場合は、キャンセル可能なバックオフで再試行する。
// ctx が終わった場合は、false を返す。
func (r *ClusterConfigReloader) reloadAndLog(ctx context.Context) bool {
	backoff := clusterConfigRetryMin
	for {
		plan, err := r.ReloadOnce()
		if err == nil {
			r.logPlan(plan)
			return true
		}
		if !errors.Is(err, errClusterConfigUnreadable) {
			slog.Error("Failed to reload the cluster config; keeping the current config", "err", err)
			return true
		}
		slog.Error("Failed to read the cluster config from etcd; keeping the current config and retrying", "err", err, "retry_in", backoff)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		if backoff *= 2; backoff > clusterConfigRetryMax {
			backoff = clusterConfigRetryMax
		}
	}
}

func (r *ClusterConfigReloader) logPlan(plan *ConfigReloadPlan) {
	if plan == nil {
		return
	}
	if len(plan.Applied) > 0 {
		slog.Info("Cluster config reloaded", "applied", strings.Join(plan.Applied, ","))
	}
	if len(plan.RestartRequired) > 0 {
		slog.Warn("Cluster config changed, but a marmotd restart is required to apply it", "keys", strings.Join(plan.RestartRequired, ","))
	}
}

// Run は、ctx が終わるか、Changes が閉じるまで、変更の通知を受けて、設定を反映する。
func (r *ClusterConfigReloader) Run(ctx context.Context) {
	debounce := r.Debounce
	if debounce <= 0 {
		debounce = clusterConfigReloadDebounce
	}
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-r.Changes:
			if !ok {
				return
			}
		}
		// 続けて届く通知を、まとめる
		timer := time.NewTimer(debounce)
	drain:
		for {
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-r.Changes:
			case <-timer.C:
				break drain
			}
		}
		if !r.reloadAndLog(ctx) {
			return
		}
	}
}

// StartClusterConfigReloader は、クラスタ構成のノード（etcd_url がローカル以外）で、共有設定の変更の監視を始める。
// 単独ノードでは、何もしない。戻り値の関数で、監視を止める。
func StartClusterConfigReloader(ctx context.Context, configPath, nodeName, etcdURL string) (stop func(), err error) {
	if IsLocalEtcdURL(etcdURL) {
		return func() {}, nil
	}
	src, closeSrc, err := connectClusterConfigSource(etcdURL)
	if err != nil {
		return nil, err
	}
	database, ok := src.(interface {
		WatchClusterConfig(context.Context) <-chan struct{}
	})
	if !ok {
		closeSrc()
		return func() {}, nil
	}
	watchCtx, cancel := context.WithCancel(ctx)
	reloader := &ClusterConfigReloader{
		ConfigPath: configPath,
		NodeName:   nodeName,
		CachePath:  DefaultClusterConfigCachePath,
		Source:     src,
		Changes:    database.WatchClusterConfig(watchCtx),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		reloader.Run(watchCtx)
	}()
	return func() {
		cancel()
		<-done
		closeSrc()
	}, nil
}
