package clusteradm

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
)

const (
	tlsCertKey = "tls_cert_file"
	tlsKeyKey  = "tls_key_file"

	// marmotd が、起動時に、共有 TLS を書き出す先（pkg/marmotd/cluster-tls.go）。
	// etcd の共有設定の tls_cert_file / tls_key_file には、この値を保存する。
	clusterTLSCertDest = marmotd.DefaultClusterTLSDir + "/cluster.crt"
	clusterTLSKeyDest  = marmotd.DefaultClusterTLSDir + "/cluster.key"
)

// ClusterConfigPushOptions は、cluster config push のオプション。
type ClusterConfigPushOptions struct {
	// 設定ファイルのパス。空なら DefaultClusterConfigPath
	File   string
	DryRun bool
	// TLS の削除（HTTP への切り替え）を明示する。ファイルの tls_* が空のときだけ有効
	ClearTLS bool
	// nil でなければ、変更の実行前に呼び出し、false なら何も変更せず中止する
	Confirm func(summary string) bool
}

// ClusterConfigDiffOptions は、cluster config diff のオプション。
type ClusterConfigDiffOptions struct {
	File string
}

// ClusterConfigPullOptions は、cluster config pull のオプション。
type ClusterConfigPullOptions struct {
	File string
	// ファイルが既にある場合に、上書きする
	Force bool
}

// tlsMaterial は、push するファイルの TLS の中身。
type tlsMaterial struct {
	cert, key []byte
}

func (t *tlsMaterial) certSHA() string { return db.SHA256Hex(t.cert) }
func (t *tlsMaterial) keySHA() string  { return db.SHA256Hex(t.key) }

func filePath(file string) string {
	if file == "" {
		return DefaultClusterConfigPath
	}
	return file
}

// clusterConfigChange は、ファイルと etcd の差分。
type clusterConfigChange struct {
	// 共有設定の、キーごとの差分（追加 +、削除 -、変更 ~）
	shared []string
	// node_overrides の、ノードごとの差分
	overrides []string
	// TLS の差分の説明。空なら差分なし
	tls string

	// 差分の比較元にした、etcd の共有設定の最終更新（未登録なら nil）と ModRevision。
	// 表示と競合の検出に、同じ 1 回の取得を使う（別々に取得すると、表示が比較元とずれる）
	baseRecord *db.ClusterConfigRecord
	baseRev    int64

	// 反映する内容
	sharedJSON       json.RawMessage
	sharedChanged    bool
	overridesToPut   map[string]json.RawMessage
	overridesToClear []string
	tlsToPut         *tlsMaterial
	tlsToDelete      bool

	// 削除の比較元にした、node_overrides の値と TLS の完全な値のダイジェスト。
	// 削除の表示は値によらず一定なので、確認後に値が更新されたことを、表示だけでは検出できない
	deleteBase []string
}

func (c *clusterConfigChange) empty() bool {
	return !c.sharedChanged && len(c.overridesToPut) == 0 && len(c.overridesToClear) == 0 && c.tlsToPut == nil && !c.tlsToDelete
}

func (c *clusterConfigChange) render() string {
	var b strings.Builder
	section := func(title string, lines []string) {
		if len(lines) == 0 {
			return
		}
		b.WriteString(title + "\n")
		for _, line := range lines {
			b.WriteString("  " + line + "\n")
		}
	}
	section("共有設定:", c.shared)
	section("node_overrides:", c.overrides)
	if c.tls != "" {
		b.WriteString("TLS:\n  " + c.tls + "\n")
	}
	if c.empty() {
		return "差分はありません。\n"
	}
	return b.String()
}

// readTLSMaterial は、ファイルの tls_cert_file と tls_key_file の指す、証明書と鍵を読む。
// どちらも省略または空なら nil を返す（「変更しない」を意味する）。片方だけの指定は、エラーにする。
func readTLSMaterial(shared map[string]json.RawMessage) (*tlsMaterial, error) {
	certPath, err := optionalString(shared, tlsCertKey)
	if err != nil {
		return nil, err
	}
	keyPath, err := optionalString(shared, tlsKeyKey)
	if err != nil {
		return nil, err
	}
	switch {
	case certPath == "" && keyPath == "":
		return nil, nil
	case certPath == "" || keyPath == "":
		return nil, fmt.Errorf("%s と %s は、両方を指定するか、両方を省略してください", tlsCertKey, tlsKeyKey)
	}
	cert, err := os.ReadFile(certPath)
	if err != nil {
		return nil, fmt.Errorf("TLS 証明書を読めません: %w", err)
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("TLS 秘密鍵を読めません: %w", err)
	}
	if len(bytes.TrimSpace(cert)) == 0 || len(bytes.TrimSpace(key)) == 0 {
		return nil, fmt.Errorf("TLS の証明書または秘密鍵のファイルが空です")
	}
	if _, err := tls.X509KeyPair(cert, key); err != nil {
		return nil, errors.New("TLS の証明書と秘密鍵が、有効な PEM のペアではありません")
	}
	return &tlsMaterial{cert: cert, key: key}, nil
}

func optionalString(object map[string]json.RawMessage, key string) (string, error) {
	raw, ok := object[key]
	if !ok {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("%s は文字列で指定してください", key)
	}
	return strings.TrimSpace(value), nil
}

// sharedForEtcd は、etcd に保存する共有設定（node_overrides を含まない）を返す。
// tls_cert_file / tls_key_file は、ファイルの値（push を実行するノードの、元のパス）ではなく、
// 各ノードの書き出し先に書き換える。TLS を push しない（省略）ときは、キーを含めない。
func sharedForEtcd(shared map[string]json.RawMessage, tls *tlsMaterial) (json.RawMessage, error) {
	out := make(map[string]json.RawMessage, len(shared))
	for key, raw := range shared {
		if key == tlsCertKey || key == tlsKeyKey {
			continue
		}
		out[key] = raw
	}
	if tls != nil {
		out[tlsCertKey] = mustMarshal(clusterTLSCertDest)
		out[tlsKeyKey] = mustMarshal(clusterTLSKeyDest)
	}
	return json.Marshal(out)
}

func mustMarshal(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

// canonicalJSON は、キーの順序と空白の違いを無くした、比較用の JSON にする。
func canonicalJSON(raw json.RawMessage) (string, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", err
	}
	out, err := json.Marshal(v)
	return string(out), err
}

func diffObjects(label string, want, have map[string]json.RawMessage) ([]string, error) {
	keys := map[string]struct{}{}
	for key := range want {
		keys[key] = struct{}{}
	}
	for key := range have {
		keys[key] = struct{}{}
	}
	sorted := make([]string, 0, len(keys))
	for key := range keys {
		sorted = append(sorted, key)
	}
	sort.Strings(sorted)

	var lines []string
	for _, key := range sorted {
		w, inWant := want[key]
		h, inHave := have[key]
		switch {
		case inWant && !inHave:
			lines = append(lines, fmt.Sprintf("+ %s%s: %s", label, key, w))
		case !inWant && inHave:
			lines = append(lines, fmt.Sprintf("- %s%s: %s", label, key, h))
		default:
			cw, err := canonicalJSON(w)
			if err != nil {
				return nil, err
			}
			ch, err := canonicalJSON(h)
			if err != nil {
				return nil, err
			}
			if cw != ch {
				lines = append(lines, fmt.Sprintf("~ %s%s: %s -> %s", label, key, h, w))
			}
		}
	}
	return lines, nil
}

func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, fmt.Errorf("etcd の設定が JSON オブジェクトではありません")
	}
	return object, nil
}

// planClusterConfigChange は、ファイルの内容と、etcd の現在の状態から、反映する内容を決める。
func planClusterConfigChange(file *ClusterConfigFile, store ClusterStore, clearTLS bool) (*clusterConfigChange, error) {
	change := &clusterConfigChange{}

	tls, err := readTLSMaterial(file.Shared)
	if err != nil {
		return nil, err
	}
	if clearTLS && tls != nil {
		return nil, fmt.Errorf("--clear-tls は、ファイルの %s と %s が空のときだけ指定できます", tlsCertKey, tlsKeyKey)
	}

	sharedJSON, err := sharedForEtcd(file.Shared, tls)
	if err != nil {
		return nil, err
	}

	record, rev, err := store.GetClusterConfig()
	have := map[string]json.RawMessage{}
	switch {
	case errors.Is(err, db.ErrNotFound):
		rev = 0
	case err != nil:
		return nil, fmt.Errorf("etcd の共有設定を取得できません: %w", err)
	default:
		change.baseRecord = record
		if have, err = decodeObject(record.Config); err != nil {
			return nil, err
		}
	}
	change.baseRev = rev

	want, err := decodeObject(sharedJSON)
	if err != nil {
		return nil, err
	}
	// TLS を push しない（省略）ときは、etcd の tls_* を、変更しない
	if tls == nil && !clearTLS {
		for _, key := range []string{tlsCertKey, tlsKeyKey} {
			if v, ok := have[key]; ok {
				want[key] = v
			}
		}
	}
	if clearTLS {
		delete(want, tlsCertKey)
		delete(want, tlsKeyKey)
	}
	if change.shared, err = diffObjects("", want, have); err != nil {
		return nil, err
	}
	change.sharedChanged = len(change.shared) > 0
	if change.sharedJSON, err = json.Marshal(want); err != nil {
		return nil, err
	}

	if err := planOverrides(change, file, store); err != nil {
		return nil, err
	}
	if err := planTLS(change, tls, clearTLS, store); err != nil {
		return nil, err
	}
	return change, nil
}

func planOverrides(change *clusterConfigChange, file *ClusterConfigFile, store ClusterStore) error {
	stored, err := store.ListNodeOverrides()
	if err != nil {
		return fmt.Errorf("etcd の node_overrides を取得できません: %w", err)
	}
	change.overridesToPut = map[string]json.RawMessage{}

	nodes := map[string]struct{}{}
	for node := range file.NodeOverrides {
		nodes[node] = struct{}{}
	}
	for node := range stored {
		nodes[node] = struct{}{}
	}
	sorted := make([]string, 0, len(nodes))
	for node := range nodes {
		sorted = append(sorted, node)
	}
	sort.Strings(sorted)

	for _, node := range sorted {
		want, inFile := file.NodeOverrides[node]
		haveRaw, inEtcd := stored[node]
		var have map[string]json.RawMessage
		if inEtcd {
			if have, err = decodeObject(haveRaw); err != nil {
				return fmt.Errorf("node_overrides[%q]: %w", node, err)
			}
		}
		if !inFile {
			change.overridesToClear = append(change.overridesToClear, node)
			change.deleteBase = append(change.deleteBase, fmt.Sprintf("node_overrides[%s]:%s", node, db.SHA256Hex(haveRaw)))
			change.overrides = append(change.overrides, fmt.Sprintf("- %s（etcd から削除）", node))
			continue
		}
		lines, err := diffObjects(node+".", want, have)
		if err != nil {
			return err
		}
		if inEtcd && len(lines) == 0 {
			continue
		}
		if !inEtcd {
			change.overrides = append(change.overrides, fmt.Sprintf("+ %s（新規）", node))
		}
		change.overrides = append(change.overrides, lines...)
		raw, err := json.Marshal(want)
		if err != nil {
			return err
		}
		change.overridesToPut[node] = raw
	}
	return nil
}

func planTLS(change *clusterConfigChange, tls *tlsMaterial, clearTLS bool, store ClusterStore) error {
	// 未登録のとき、GetClusterTLS は nil と db.ErrNotFound を返す。stored が nil なら、未登録として扱う
	stored, err := store.GetClusterTLS()
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		return fmt.Errorf("etcd の TLS を取得できません: %w", err)
	}

	switch {
	case clearTLS:
		if stored != nil {
			change.tlsToDelete = true
			change.deleteBase = append(change.deleteBase, fmt.Sprintf("tls:%s:%s", db.SHA256Hex([]byte(stored.CertPEM)), db.SHA256Hex([]byte(stored.KeyPEM))))
			change.tls = "etcd から削除（HTTP へ切り替わります）"
		}
	case tls == nil:
		// 変更しない
	case stored == nil:
		change.tlsToPut = tls
		change.tls = fmt.Sprintf("新規（証明書 sha256:%.12s、秘密鍵 sha256:%.12s）", tls.certSHA(), tls.keySHA())
	default:
		var changed []string
		if stored.CertSHA256 != tls.certSHA() {
			changed = append(changed, fmt.Sprintf("証明書 sha256:%.12s -> %.12s", stored.CertSHA256, tls.certSHA()))
		}
		if stored.KeySHA256 != tls.keySHA() {
			changed = append(changed, fmt.Sprintf("秘密鍵 sha256:%.12s -> %.12s", stored.KeySHA256, tls.keySHA()))
		}
		if len(changed) > 0 {
			change.tlsToPut = tls
			change.tls = strings.Join(changed, "、")
		}
	}
	return nil
}

// loadValidatedClusterConfig は、ファイルを読み、検証する。
func loadValidatedClusterConfig(path string) (*ClusterConfigFile, error) {
	file, err := ReadClusterConfigFile(path)
	if err != nil {
		return nil, err
	}
	if err := file.Validate(); err != nil {
		return nil, fmt.Errorf("%s の検証に失敗しました: %w", path, err)
	}
	return file, nil
}

// openClusterConfigStore は、cluster config 系コマンドの事前チェックを行い、クラスタの etcd へ接続する。
func (e *Env) openClusterConfigStore() (*nodeConfig, ClusterStore, error) {
	if !e.IsRoot() {
		return nil, nil, fmt.Errorf("root 権限で実行してください")
	}
	cfg, err := readNodeConfig(e.ConfigPath)
	if err != nil {
		return nil, nil, err
	}
	currentURL := cfg.EtcdURL
	if currentURL == "" {
		currentURL = etcdURL("127.0.0.1")
	}
	store, err := e.OpenStore(currentURL)
	if err != nil {
		return nil, nil, fmt.Errorf("etcd (%s) へ接続できません: %w", currentURL, err)
	}
	if _, err := store.GetClusterInfo(); isNotFound(err) {
		_ = store.Close()
		return nil, nil, fmt.Errorf("このノードは、クラスタのメンバーではありません（maadm cluster init で、クラスタを作成してください）")
	} else if err != nil {
		_ = store.Close()
		return nil, nil, fmt.Errorf("クラスタ情報を取得できません: %w", err)
	}
	return cfg, store, nil
}

func updatedBy(cfg *nodeConfig) string {
	if name := strings.TrimSpace(cfg.NodeName); name != "" {
		return name
	}
	if host, err := os.Hostname(); err == nil {
		return host
	}
	return "maadm"
}

// ClusterConfigDiff は、ファイルと etcd の差分を表示する。何も変更しない。
func ClusterConfigDiff(ctx context.Context, env *Env, opts ClusterConfigDiffOptions, out io.Writer) error {
	_, store, err := env.openClusterConfigStore()
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	file, err := loadValidatedClusterConfig(filePath(opts.File))
	if err != nil {
		return err
	}
	change, err := planClusterConfigChange(file, store, false)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprint(out, change.render())
	return nil
}

// ClusterConfigPush は、ファイルの内容を、etcd の共有設定と node_overrides に反映する。
//
// 反映の順序は、TLS、node_overrides、共有設定の順である。marmotd は、共有設定を読んで、TLS を使うため、
// TLS を先に書く。書き込みは、etcd のロックで直列化し、ロック取得後に差分を再計算して、
// 確認時と異なれば、何も書かずに競合として失敗する。共有設定は、書き込み時にも ModRevision で競合を検出する。
// 途中で失敗しても、再度 push すれば、同じ状態に収束する。
func ClusterConfigPush(ctx context.Context, env *Env, opts ClusterConfigPushOptions, out io.Writer) error {
	path := filePath(opts.File)
	file, err := loadValidatedClusterConfig(path)
	if err != nil {
		return err
	}
	cfg, store, err := env.openClusterConfigStore()
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	change, err := planClusterConfigChange(file, store, opts.ClearTLS)
	if err != nil {
		return err
	}

	if record := change.baseRecord; record != nil {
		_, _ = fmt.Fprintf(out, "etcd の共有設定の最終更新: %s（%s）\n", record.UpdatedAt.Local().Format("2006-01-02 15:04:05"), record.UpdatedBy)
	}
	summary := change.render()
	_, _ = fmt.Fprint(out, summary)
	if change.empty() {
		return nil
	}
	_, _ = fmt.Fprintln(out, "注意: 値の意味の検証は、各ノードの marmotd の起動時にも行われます。不正な値は、そのノードの起動を失敗させます。")

	if opts.DryRun {
		_, _ = fmt.Fprintln(out, "--dry-run が指定されたため、何も変更しません。")
		return nil
	}
	if opts.Confirm != nil && !opts.Confirm(summary) {
		return fmt.Errorf("中止しました")
	}

	// 全 push を etcd のロックで直列化し、ロック取得後に計画全体を再検証してから、書き込みを始める
	unlock, err := store.LockClusterConfig()
	if err != nil {
		return fmt.Errorf("クラスタ共有設定のロックを取得できません: %w", err)
	}
	defer unlock()
	latest, err := planClusterConfigChange(file, store, opts.ClearTLS)
	if err != nil {
		return err
	}
	if latest.baseRev != change.baseRev || latest.render() != summary || !slices.Equal(latest.deleteBase, change.deleteBase) {
		return fmt.Errorf("etcd の設定が、読み込み後に別の更新で変更されました。maadm cluster config diff で差分を確認して、再度 push してください: %w", db.ErrUpdateConflict)
	}

	by := updatedBy(cfg)
	switch {
	case change.tlsToPut != nil:
		if err := store.PutClusterTLS(change.tlsToPut.cert, change.tlsToPut.key, by); err != nil {
			return fmt.Errorf("TLS を保存できません: %w", err)
		}
	case change.tlsToDelete:
		if err := store.DeleteClusterTLS(); err != nil {
			return fmt.Errorf("TLS を削除できません: %w", err)
		}
	}
	nodes := make([]string, 0, len(change.overridesToPut))
	for node := range change.overridesToPut {
		nodes = append(nodes, node)
	}
	sort.Strings(nodes)
	for _, node := range nodes {
		if err := store.PutNodeOverrides(node, change.overridesToPut[node]); err != nil {
			return fmt.Errorf("node_overrides[%q] を保存できません: %w", node, err)
		}
	}
	for _, node := range change.overridesToClear {
		if err := store.DeleteNodeOverrides(node); err != nil {
			return fmt.Errorf("node_overrides[%q] を削除できません: %w", node, err)
		}
	}
	if change.sharedChanged {
		if err := store.PutClusterConfig(change.sharedJSON, by, change.baseRev); errors.Is(err, db.ErrUpdateConflict) {
			return fmt.Errorf("etcd の共有設定が、読み込み後に別の更新で変更されました。maadm cluster config diff で差分を確認して、再度 push してください: %w", err)
		} else if err != nil {
			return fmt.Errorf("共有設定を保存できません: %w", err)
		}
	}
	_, _ = fmt.Fprintln(out, "反映しました。")
	return nil
}

// ClusterConfigPull は、etcd の共有設定と、すべてのノードの node_overrides を、ファイルへ書き出す。
// TLS の証明書と秘密鍵は、書き出さない（tls_cert_file と tls_key_file は、書き出さず、省略する）。
func ClusterConfigPull(ctx context.Context, env *Env, opts ClusterConfigPullOptions, out io.Writer) error {
	path := filePath(opts.File)
	if _, err := os.Stat(path); err == nil && !opts.Force {
		return fmt.Errorf("%s は既に存在します。上書きする場合は --force を指定してください", path)
	}
	_, store, err := env.openClusterConfigStore()
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	unlock, err := store.LockClusterConfig()
	if err != nil {
		return fmt.Errorf("クラスタ共有設定のロックを取得できません: %w", err)
	}
	defer unlock()

	record, _, err := store.GetClusterConfig()
	if errors.Is(err, db.ErrNotFound) {
		return fmt.Errorf("etcd に共有設定が登録されていません。cluster-config.json を作成して、maadm cluster config push で登録してください")
	} else if err != nil {
		return fmt.Errorf("etcd の共有設定を取得できません: %w", err)
	}
	shared, err := decodeObject(record.Config)
	if err != nil {
		return err
	}
	delete(shared, tlsCertKey)
	delete(shared, tlsKeyKey)

	overrides, err := store.ListNodeOverrides()
	if err != nil {
		return fmt.Errorf("etcd の node_overrides を取得できません: %w", err)
	}
	result := &ClusterConfigFile{Shared: shared, NodeOverrides: map[string]map[string]json.RawMessage{}}
	for node, raw := range overrides {
		object, err := decodeObject(raw)
		if err != nil {
			return fmt.Errorf("node_overrides[%q]: %w", node, err)
		}
		result.NodeOverrides[node] = object
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := WriteClusterConfigFile(path, result); err != nil {
		return fmt.Errorf("%s を書き込めません: %w", path, err)
	}
	_, _ = fmt.Fprintf(out, "%s へ書き出しました（最終更新: %s、%s）。\n", path, record.UpdatedAt.Local().Format("2006-01-02 15:04:05"), record.UpdatedBy)
	if tls, err := store.GetClusterTLS(); err == nil && tls != nil {
		_, _ = fmt.Fprintln(out, "注意: TLS の証明書と秘密鍵は、書き出しません。push するときは、tls_cert_file と tls_key_file に、元のファイルのパスを追記してください。")
	}
	return nil
}
