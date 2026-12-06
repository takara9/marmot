package marmotd

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/takara9/marmot/pkg/db"
	etcd "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/client/v3/concurrency"
)

const (
	// SchedulerElectionKey はスケジューラーリーダー選出に使う etcd のキープレフィックス
	SchedulerElectionKey = db.SchedulerElectionPrefix

	// LeaderElectionTTLSeconds はリーダーのリース TTL。リーダー異常時のフェイルオーバーまでの最大時間になる。
	LeaderElectionTTLSeconds = 15

	leaderElectionRetryInterval = 2 * time.Second
)

// schedulerLeaderResolver は現在のリーダーのノード名を返す関数。未設定の間はリーダー不在として扱う。
var schedulerLeaderResolver atomic.Pointer[func() string]

// SetSchedulerLeaderResolver は IsSchedulerLeader が参照するリーダー情報の取得元を設定する。nil で解除する。
func SetSchedulerLeaderResolver(resolver func() string) {
	if resolver == nil {
		schedulerLeaderResolver.Store(nil)
		return
	}
	schedulerLeaderResolver.Store(&resolver)
}

func currentSchedulerLeader() string {
	resolver := schedulerLeaderResolver.Load()
	if resolver == nil {
		return ""
	}
	return strings.TrimSpace((*resolver)())
}

// LeaderElector は etcd の concurrency.Election でリーダーを選出する。
// etcd との接続（セッション）が失効した場合は、リーダー情報を破棄して再度立候補する。
type LeaderElector struct {
	cli      *etcd.Client
	nodeName string
	key      string
	ttl      int

	leader atomic.Value // string

	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// NewLeaderElector は選挙を開始する。Stop() でリースを解放し、他ノードへ速やかにリーダーを譲る。
func NewLeaderElector(cli *etcd.Client, nodeName, key string, ttlSeconds int) (*LeaderElector, error) {
	nodeName = strings.TrimSpace(nodeName)
	if cli == nil {
		return nil, errors.New("leader election: etcd client is nil")
	}
	if nodeName == "" {
		return nil, errors.New("leader election: node name is empty")
	}
	if ttlSeconds <= 0 {
		ttlSeconds = LeaderElectionTTLSeconds
	}

	ctx, cancel := context.WithCancel(context.Background())
	e := &LeaderElector{
		cli:      cli,
		nodeName: nodeName,
		key:      key,
		ttl:      ttlSeconds,
		cancel:   cancel,
		done:     make(chan struct{}),
	}
	e.leader.Store("")
	go func() {
		defer close(e.done)
		e.run(ctx)
	}()
	return e, nil
}

// Leader は現在のリーダーのノード名を返す。不明な場合は空文字列を返す。
func (e *LeaderElector) Leader() string {
	if e == nil {
		return ""
	}
	v, _ := e.leader.Load().(string)
	return v
}

// IsLeader は自ノードがリーダーかを返す。
func (e *LeaderElector) IsLeader() bool {
	return e != nil && e.Leader() == e.nodeName
}

// Stop は選挙から退き、リースを解放して終了を待つ。
func (e *LeaderElector) Stop() {
	if e == nil {
		return
	}
	e.once.Do(e.cancel)
	<-e.done
}

func (e *LeaderElector) run(ctx context.Context) {
	for ctx.Err() == nil {
		err := e.runSession(ctx)
		e.leader.Store("")
		if ctx.Err() != nil {
			return
		}
		slog.Warn("leader election session ended; retrying", "node", e.nodeName, "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(leaderElectionRetryInterval):
		}
	}
}

// runSession は1つの etcd セッションの間、立候補とリーダー監視を行う。
func (e *LeaderElector) runSession(ctx context.Context) error {
	// セッション生成は Stop() で中断し、リース取消しは独立した期限付きコンテキストで行う。
	session, err := concurrency.NewSession(e.cli, concurrency.WithTTL(e.ttl), concurrency.WithContext(ctx))
	if err != nil {
		return err
	}
	defer func() {
		session.Orphan()
		revokeCtx, revokeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer revokeCancel()
		_, _ = e.cli.Revoke(revokeCtx, session.Lease())
	}()

	election := concurrency.NewElection(session, e.key)
	sessionCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// リーダー値の公開と無効化を同期する。無効化後は旧リーダー名を保存しない。
	var mu sync.Mutex
	expired := false
	invalidate := func() {
		mu.Lock()
		expired = true
		e.leader.Store("")
		mu.Unlock()
	}
	// ブロッキングするリース取消しより前に必ずリーダー情報を無効化する（defer は LIFO）。
	sessionMonitorDone := make(chan struct{})
	defer func() {
		invalidate()
		cancel()
		<-sessionMonitorDone
	}()

	// セッション失効時は即座にリーダー情報を破棄する（分断された旧リーダーが動き続けないようにする）
	go func() {
		defer close(sessionMonitorDone)
		select {
		case <-session.Done():
			invalidate()
			cancel()
		case <-sessionCtx.Done():
		}
	}()

	campaignErr := make(chan error, 1)
	go func() {
		campaignErr <- election.Campaign(sessionCtx, e.nodeName)
	}()

	observed := election.Observe(sessionCtx)
	for {
		select {
		case resp, ok := <-observed:
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				return errors.New("leader observation stopped")
			}
			if len(resp.Kvs) == 0 {
				continue
			}
			next := string(resp.Kvs[0].Value)
			mu.Lock()
			if expired || sessionCtx.Err() != nil {
				mu.Unlock()
				continue
			}
			if prev, _ := e.leader.Load().(string); prev != next {
				slog.Info("scheduler leader changed", "from", prev, "to", next, "node", e.nodeName)
			}
			e.leader.Store(next)
			mu.Unlock()
		case err := <-campaignErr:
			if err != nil && sessionCtx.Err() == nil {
				return err
			}
			// 当選済み。以降はリーダー監視を続ける。
			campaignErr = nil
		}
	}
}
