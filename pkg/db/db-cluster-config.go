package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	etcd "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/client/v3/concurrency"
)

// クラスタ共有設定の保存先。
// 共有設定本体は ClusterConfigKey、ノードごとの上書きは ClusterConfigNodePrefix 配下、
// TLS の証明書と鍵の中身は ClusterTLSKey に保存する。
// ClusterTLSKey は、ClusterConfigKey を prefix とする watch の対象外になるよう、別の階層に置く。
const (
	ClusterConfigKey        = "/marmot/cluster/config"
	ClusterConfigNodePrefix = "/marmot/cluster/config/nodes/"
	ClusterTLSKey           = "/marmot/cluster/tls"
)

// ClusterConfigRecord は、etcd に保存する共有設定。
// Config は ClusterConfig の JSON オブジェクトで、型の解釈と検証は呼び出し側（pkg/marmotd）で行う。
// 楽観ロックには etcd の ModRevision を使うため、JSON には revision を持たない。
type ClusterConfigRecord struct {
	Config    json.RawMessage `json:"config"`
	UpdatedAt time.Time       `json:"updated_at"`
	UpdatedBy string          `json:"updated_by"`
}

// ClusterTLS は、クラスタ共有の TLS 証明書と秘密鍵の中身。
// SHA-256 は、設定ファイルとの差分比較に使う。この値をログや表示に出してはならない。
type ClusterTLS struct {
	CertPEM    string    `json:"cert_pem"`
	KeyPEM     string    `json:"key_pem"`
	CertSHA256 string    `json:"cert_sha256"`
	KeySHA256  string    `json:"key_sha256"`
	UpdatedAt  time.Time `json:"updated_at"`
	UpdatedBy  string    `json:"updated_by"`
}

// SHA256Hex は、data の SHA-256 を 16 進文字列で返す。
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validateJSONObject(name string, raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return fmt.Errorf("%s must be a JSON object", name)
	}
	return nil
}

func validateNodeName(node string) error {
	if strings.TrimSpace(node) == "" || strings.Contains(node, "/") {
		return fmt.Errorf("invalid node name %q", node)
	}
	return nil
}

// writeClusterConfig は、共有設定・node_overrides・TLS への書き込みを、1 つの Txn で行う。
// LockClusterConfig のロックを保持している間は、ロックのリースが失効して所有権を失った書き込みを拒否するため、
// mutex.IsOwner() の比較を Txn の条件に加える。所有権を失っていれば ErrUpdateConflict を返す。
func (d *Database) writeClusterConfig(cmps []etcd.Cmp, op etcd.Op) error {
	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer cancel()
	d.clusterConfigMu.Lock()
	lock := d.clusterConfigLock
	d.clusterConfigMu.Unlock()
	if lock != nil {
		cmps = append(cmps, lock.IsOwner())
	}
	resp, err := d.Cli.Txn(ctx).If(cmps...).Then(op).Commit()
	if err != nil {
		return fmt.Errorf("etcd txn failed: %w", err)
	}
	if !resp.Succeeded {
		return ErrUpdateConflict
	}
	return nil
}

func (d *Database) putClusterConfigJSON(key string, v interface{}, cmps ...etcd.Cmp) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("json marshal failed: %w", err)
	}
	return d.writeClusterConfig(cmps, etcd.OpPut(key, string(data)))
}

func (d *Database) deleteClusterConfigKey(key string) error {
	return d.writeClusterConfig(nil, etcd.OpDelete(key))
}

func nodeOverridesKey(node string) string {
	return ClusterConfigNodePrefix + node
}

// GetClusterConfig は、共有設定と、楽観ロックに使う ModRevision を返す。
// 未登録なら ErrNotFound を返す。
func (d *Database) GetClusterConfig() (*ClusterConfigRecord, int64, error) {
	var record ClusterConfigRecord
	resp, err := d.GetJSON(ClusterConfigKey, &record)
	if err != nil {
		return nil, 0, err
	}
	return &record, resp.Kvs[0].ModRevision, nil
}

// PutClusterConfig は、expectedRev と ModRevision が一致するときだけ、共有設定を更新する。
// 未登録のキーを作成するときは、expectedRev に 0 を指定する。
// 一致しない場合は ErrUpdateConflict を返す（読んでから書くまでの間に、別の更新があった）。
func (d *Database) PutClusterConfig(config json.RawMessage, updatedBy string, expectedRev int64) error {
	if err := validateJSONObject("cluster config", config); err != nil {
		return err
	}
	return d.putClusterConfigJSON(ClusterConfigKey, ClusterConfigRecord{
		Config:    config,
		UpdatedAt: time.Now().UTC(),
		UpdatedBy: updatedBy,
	}, etcd.Compare(etcd.ModRevision(ClusterConfigKey), "=", expectedRev))
}

// DeleteClusterConfig は、共有設定を削除する。ノードごとの上書きと TLS は削除しない。
func (d *Database) DeleteClusterConfig() error {
	return d.deleteClusterConfigKey(ClusterConfigKey)
}

// GetNodeOverrides は、ノードごとの上書き（共有項目のうち、上書きするキーだけの JSON オブジェクト）を返す。
// 未登録なら ErrNotFound を返す。
func (d *Database) GetNodeOverrides(node string) (json.RawMessage, error) {
	if err := validateNodeName(node); err != nil {
		return nil, err
	}
	var overrides json.RawMessage
	if _, err := d.GetJSON(nodeOverridesKey(node), &overrides); err != nil {
		return nil, err
	}
	return overrides, nil
}

// PutNodeOverrides は、ノードごとの上書きを保存する。
func (d *Database) PutNodeOverrides(node string, overrides json.RawMessage) error {
	if err := validateNodeName(node); err != nil {
		return err
	}
	if err := validateJSONObject("node overrides", overrides); err != nil {
		return err
	}
	return d.putClusterConfigJSON(nodeOverridesKey(node), overrides)
}

// DeleteNodeOverrides は、ノードごとの上書きを削除する。存在しなくてもエラーにしない。
func (d *Database) DeleteNodeOverrides(node string) error {
	if err := validateNodeName(node); err != nil {
		return err
	}
	return d.deleteClusterConfigKey(nodeOverridesKey(node))
}

// ListNodeOverrides は、すべてのノードの上書きを、ノード名をキーにして返す。1 件も無ければ空のマップを返す。
func (d *Database) ListNodeOverrides() (map[string]json.RawMessage, error) {
	resp, err := d.GetByPrefix(ClusterConfigNodePrefix)
	if errors.Is(err, ErrNotFound) {
		return map[string]json.RawMessage{}, nil
	} else if err != nil {
		return nil, err
	}
	overrides := make(map[string]json.RawMessage, len(resp.Kvs))
	for _, kv := range resp.Kvs {
		node := strings.TrimPrefix(string(kv.Key), ClusterConfigNodePrefix)
		overrides[node] = json.RawMessage(append([]byte(nil), kv.Value...))
	}
	return overrides, nil
}

// GetClusterTLS は、クラスタ共有の TLS 証明書と秘密鍵を返す。未登録なら ErrNotFound を返す。
func (d *Database) GetClusterTLS() (*ClusterTLS, error) {
	var tls ClusterTLS
	if _, err := d.GetJSON(ClusterTLSKey, &tls); err != nil {
		return nil, err
	}
	return &tls, nil
}

// PutClusterTLS は、TLS の証明書と秘密鍵を保存し、それぞれの SHA-256 も保存する。
func (d *Database) PutClusterTLS(certPEM, keyPEM []byte, updatedBy string) error {
	if len(bytes.TrimSpace(certPEM)) == 0 || len(bytes.TrimSpace(keyPEM)) == 0 {
		return errors.New("tls certificate and key must not be empty")
	}
	return d.putClusterConfigJSON(ClusterTLSKey, ClusterTLS{
		CertPEM:    string(certPEM),
		KeyPEM:     string(keyPEM),
		CertSHA256: SHA256Hex(certPEM),
		KeySHA256:  SHA256Hex(keyPEM),
		UpdatedAt:  time.Now().UTC(),
		UpdatedBy:  updatedBy,
	})
}

// DeleteClusterTLS は、TLS の証明書と秘密鍵を削除する。存在しなくてもエラーにしない。
func (d *Database) DeleteClusterTLS() error {
	return d.deleteClusterConfigKey(ClusterTLSKey)
}

// LockClusterConfig は、共有設定、node_overrides、TLS を更新する操作を直列化する etcd のロックを取得する。
// 戻り値の関数でロックを解放する。
func (d *Database) LockClusterConfig() (func(), error) {
	session, err := concurrency.NewSession(d.Cli, concurrency.WithContext(d.Ctx))
	if err != nil {
		return nil, fmt.Errorf("failed to create etcd session: %w", err)
	}
	lockName := "/marmot/lock/cluster-config"
	mutex := concurrency.NewMutex(session, lockName)
	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer cancel()
	if err := mutex.Lock(ctx); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("failed to acquire lock %s: %w", lockName, err)
	}
	d.clusterConfigMu.Lock()
	d.clusterConfigLock = mutex
	d.clusterConfigMu.Unlock()
	return func() {
		d.clusterConfigMu.Lock()
		if d.clusterConfigLock == mutex {
			d.clusterConfigLock = nil
		}
		d.clusterConfigMu.Unlock()
		_ = mutex.Unlock(d.Ctx)
		_ = session.Close()
	}, nil
}

// WatchClusterConfig は、共有設定（ClusterConfigKey と、ClusterConfigNodePrefix 配下の node_overrides）の
// 変更を通知するチャネルを返す。通知に内容は含まない（受け取った側が、読み直す）。
// 通知が溜まっているときは、まとめる。監視が途切れたとき（接続断、コンパクション）は、
// 再接続して通知を 1 回送る（途切れの間の変更を、取りこぼさないため）。
// watch が成立した時点でも通知を 1 回送る（初回の読み込みから watch 登録までの間の変更を、取りこぼさないため）。ctx が終わると、チャネルを閉じる。
func (d *Database) WatchClusterConfig(ctx context.Context) <-chan struct{} {
	changes := make(chan struct{}, 1)
	notify := func() {
		select {
		case changes <- struct{}{}:
		default:
		}
	}
	go func() {
		defer close(changes)
		for ctx.Err() == nil {
			// 他のキーの変更は、/marmot/cluster/tls の別階層にあるため、対象にならない
			for resp := range d.Cli.Watch(etcd.WithRequireLeader(ctx), ClusterConfigKey, etcd.WithPrefix(), etcd.WithCreatedNotify()) {
				if resp.Err() != nil {
					break
				}
				notify()
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
				notify()
			}
		}
	}()
	return changes
}
