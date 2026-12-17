package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	etcd "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/client/v3/concurrency"
)

const (
	// ETCD Keyのプレフィックス
	OsTemplateImagePrefix     = "/marmot/osTemplateImage"
	VolumePrefix              = "/marmot/volume"
	ServerPrefix              = "/marmot/server"
	ImagePrefix               = "/marmot/image"
	NetworkPrefix             = "/marmot/network"
	GatewayPrefix             = "/marmot/gateway"
	VpnGatewayPrefix          = "/marmot/vpn-gateway"
	LoadBalancerPrefix        = "/marmot/application-load-balancer"
	NetworkLoadBalancerPrefix = "/marmot/network-load-balancer"
	KubernetesEnginePrefix    = "/marmot/kubernetes-engine"
	SeqPrefix                 = "/marmot/sequence"
	VersionKey                = "/marmot/version"
	JobPrefix                 = "/marmot/job"
	InternalDNSPrefix         = "/marmot/dns"
	// エラーメッセージ
	ErrAlreadyExists           = "Network with the same AddressMaskLen already exists"
	ErrOverlapsExistingNetwork = "overlaps with an existing network"
)

var (
	ErrNotFound       = errors.New("not found")
	ErrDecode         = errors.New("stored value could not be decoded")
	ErrUpdateConflict = errors.New("update conflict")
	ErrFound          = errors.New("found")
	// ErrInvalidStorageClass は、storageClass の指定がボリュームの種別や設定と整合しないことを表す。
	ErrInvalidStorageClass = errors.New("invalid storage class")
)

const (
	DefaultOSVolumeGroup   = "vg1"
	DefaultDataVolumeGroup = "vg2"
)

var defaultVolumeGroups = struct {
	mu   sync.RWMutex
	os   string
	data string
}{
	os:   DefaultOSVolumeGroup,
	data: DefaultDataVolumeGroup,
}

func SetDefaultVolumeGroups(osVolumeGroup, dataVolumeGroup string) {
	osVolumeGroup = strings.TrimSpace(osVolumeGroup)
	dataVolumeGroup = strings.TrimSpace(dataVolumeGroup)
	if osVolumeGroup == "" {
		osVolumeGroup = DefaultOSVolumeGroup
	}
	if dataVolumeGroup == "" {
		dataVolumeGroup = DefaultDataVolumeGroup
	}

	defaultVolumeGroups.mu.Lock()
	defaultVolumeGroups.os = osVolumeGroup
	defaultVolumeGroups.data = dataVolumeGroup
	defaultVolumeGroups.mu.Unlock()
}

// storageClassVolumeGroups は、LVM ストレージクラス名から Volume Group 名への対応を保持する。
var storageClassVolumeGroups = struct {
	mu sync.RWMutex
	m  map[string]string
}{
	m: map[string]string{},
}

// storageClassesEnabled は、marmotd.json の storage_classes_enabled を保持する。false の間は storageClass を受け付けない。
var storageClassesEnabled = struct {
	mu      sync.RWMutex
	enabled bool
}{}

// SetStorageClassesEnabled は、marmotd.json の storage_classes_enabled を反映する。
func SetStorageClassesEnabled(enabled bool) {
	storageClassesEnabled.mu.Lock()
	storageClassesEnabled.enabled = enabled
	storageClassesEnabled.mu.Unlock()
}

// StorageClassesEnabled は、LVM ストレージクラスの機能が有効かどうかを返す。
func StorageClassesEnabled() bool {
	storageClassesEnabled.mu.RLock()
	defer storageClassesEnabled.mu.RUnlock()
	return storageClassesEnabled.enabled
}

// SetStorageClassVolumeGroups は、marmotd.json の storage_classes を反映する。
func SetStorageClassVolumeGroups(classes map[string]string) {
	copied := make(map[string]string, len(classes))
	for name, vg := range classes {
		name = strings.TrimSpace(name)
		vg = strings.TrimSpace(vg)
		if name == "" || vg == "" {
			continue
		}
		copied[name] = vg
	}

	storageClassVolumeGroups.mu.Lock()
	storageClassVolumeGroups.m = copied
	storageClassVolumeGroups.mu.Unlock()
}

func volumeGroupForStorageClass(name string) (string, bool) {
	storageClassVolumeGroups.mu.RLock()
	defer storageClassVolumeGroups.mu.RUnlock()
	vg, ok := storageClassVolumeGroups.m[strings.TrimSpace(name)]
	return vg, ok
}

func defaultOSVolumeGroup() string {
	defaultVolumeGroups.mu.RLock()
	defer defaultVolumeGroups.mu.RUnlock()
	return defaultVolumeGroups.os
}

func defaultDataVolumeGroup() string {
	defaultVolumeGroups.mu.RLock()
	defer defaultVolumeGroups.mu.RUnlock()
	return defaultVolumeGroups.data
}

type Database struct {
	Cli       *etcd.Client
	Ctx       context.Context
	Session   *concurrency.Session
	Mutex     *concurrency.Mutex
	sessionMu sync.Mutex

	// LockClusterConfig で取得中のロック。保持している間、共有設定・node_overrides・TLS の書き込みは、
	// このロックの所有権を条件にした etcd の Txn で行う。
	clusterConfigMu   sync.Mutex
	clusterConfigLock *concurrency.Mutex
}

func NewDatabase(url string) (*Database, error) {
	ctx := context.Background()
	cli, err := etcd.New(etcd.Config{
		Endpoints:   []string{url},
		DialTimeout: 10 * time.Second,
	})
	if err != nil {
		slog.Error("failed to connect to etcd", "err", err)
		return nil, fmt.Errorf("failed to connect to etcd: %w", err)
	}

	// セッションの生成、分散ロックの有効化のため
	session, err := concurrency.NewSession(cli, concurrency.WithContext(ctx))
	if err != nil {
		_ = cli.Close()
		slog.Error("failed to create etcd session", "err", err)
		return nil, fmt.Errorf("failed to create etcd session: %w", err)
	}

	return &Database{
		Cli:     cli,
		Ctx:     ctx,
		Session: session,
		Mutex:   nil,
	}, nil
}

func (d *Database) Close() error {
	if d.Session != nil {
		_ = d.Session.Close()
	}
	if d.Cli != nil {
		return d.Cli.Close()
	}
	return nil
}

// LockKey: 指定キーに対する分散ロックを取得
// etcdのリース失効等でSessionが失効している場合、再生成してから取得する
// (再生成しないと、以後LockKeyを使う全てのリコンサイルが恒久的に失敗し続ける)。
func (d *Database) LockKey(lockName string) (*concurrency.Mutex, error) {
	if err := d.ensureLiveSession(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer cancel()
	d.Mutex = concurrency.NewMutex(d.Session, lockName)
	if err := d.Mutex.Lock(ctx); err != nil {
		return nil, fmt.Errorf("failed to acquire lock %s: %w", lockName, err)
	}
	return d.Mutex, nil
}

// ensureLiveSession は、現在のSessionが失効(Done()がclose済み)していれば
// 新しいSessionへ再生成する。呼び出し元が並行してLockKeyを呼んでも二重生成
// しないよう、専用のミューテックスで保護する。
func (d *Database) ensureLiveSession() error {
	d.sessionMu.Lock()
	defer d.sessionMu.Unlock()

	if d.Session != nil {
		select {
		case <-d.Session.Done():
			// 失効しているので再生成に進む
		default:
			return nil
		}
	}

	slog.Warn("etcd session is stale, recreating")
	newSession, err := concurrency.NewSession(d.Cli, concurrency.WithContext(d.Ctx))
	if err != nil {
		return fmt.Errorf("failed to recreate etcd session: %w", err)
	}
	if d.Session != nil {
		_ = d.Session.Close()
	}
	d.Session = newSession
	return nil
}

// UnlockKey は分散ロックを解放し、失敗した場合はログに記録する。
func (d *Database) UnlockKey(m *concurrency.Mutex) {
	// etcd への RPC が完了しない場合に、呼び出し元のコントローラーのループが停止し続けないよう期限を付ける
	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer cancel()
	key := m.Key()
	if err := m.Unlock(ctx); err != nil {
		slog.Error("failed to release etcd lock", "key", key, "err", err)
	}
}

// 単純 Put（ロック前提・上書きで良い場合）
func (d *Database) PutJSON(key string, v interface{}) error {
	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer cancel()
	byteJSON, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("json marshal failed: %w", err)
	}
	_, err = d.Cli.Put(ctx, key, string(byteJSON))
	if err != nil {
		return fmt.Errorf("etcd put failed: %w", err)
	}
	return nil
}

// 生データ取得
func (d *Database) getRaw(key string) (*etcd.GetResponse, error) {
	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer cancel()
	resp, err := d.Cli.Get(ctx, key, etcd.WithLimit(1))
	if err != nil {
		return nil, fmt.Errorf("etcd get failed: %w", err)
	}
	if resp.Count == 0 {
		return nil, ErrNotFound
	}
	return resp, nil
}

// JSONデコードして取得
func (d *Database) GetJSON(key string, out interface{}) (*etcd.GetResponse, error) {
	resp, err := d.getRaw(key)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(resp.Kvs[0].Value, out); err != nil {
		return nil, fmt.Errorf("json unmarshal failed: %w: %w", ErrDecode, err)
	}
	return resp, nil
}

// プレフィックス検索で取得
func (d *Database) GetByPrefix(prefix string) (*etcd.GetResponse, error) {
	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer cancel()
	resp, err := d.Cli.Get(ctx, prefix, etcd.WithPrefix())
	if err != nil {
		return nil, fmt.Errorf("etcd get prefix failed: %w", err)
	}
	if resp.Count == 0 {
		return nil, ErrNotFound
	}

	return resp, nil
}

// PutJSONCAS: ModRevision が expectedRev の時だけ更新する
func (d *Database) PutJSONCAS(key string, expectedRev int64, v interface{}) error {
	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer cancel()

	byteData, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("json marshal failed: %w", err)
	}

	txn := d.Cli.Txn(ctx)
	txnResp, err := txn.
		If(etcd.Compare(etcd.ModRevision(key), "=", expectedRev)).
		Then(etcd.OpPut(key, string(byteData))).
		Else(etcd.OpGet(key)).
		Commit()
	if err != nil {
		return fmt.Errorf("etcd txn failed: %w", err)
	}
	if !txnResp.Succeeded {
		return ErrUpdateConflict
	}
	return nil
}

func (d *Database) DeleteJSON(key string) error {
	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer cancel()
	_, err := d.Cli.Delete(ctx, key)
	if err != nil {
		slog.Error("DeleteJSON() failed", "err", err, "key", key)
		return err
	}
	return nil
}
