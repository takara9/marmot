package clusteradm

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/takara9/marmot/pkg/db"
)

var syncCert, syncKey = newSyncKeyPair()

func newSyncKeyPair() (string, string) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "marmot-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		panic(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

type syncFixture struct {
	*leaveFixture
	file     string
	certPath string
	keyPath  string
}

func newSyncFixture(t *testing.T) *syncFixture {
	t.Helper()
	f := &syncFixture{leaveFixture: newLeaveFixture(t)}
	dir := t.TempDir()
	f.file = filepath.Join(dir, "cluster-config.json")
	f.certPath = filepath.Join(dir, "marmot.crt")
	f.keyPath = filepath.Join(dir, "marmot.key")
	for path, content := range map[string]string{f.certPath: syncCert, f.keyPath: syncKey} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// configJSON は、有効な cluster-config.json に、追加のキーを加えた JSON を返す（nil の値は、キーの削除）。
func (f *syncFixture) writeConfig(t *testing.T, extra map[string]any) {
	t.Helper()
	doc := map[string]any{
		"domain":                            "labo.local",
		"api-advertise-host-bridge-address": "192.168.1.8",
		"host-bridge-ip-net-addr":           "192.168.1.0/24",
		"host-bridge-ip-addr-start":         "192.168.1.170",
		"host-bridge-ip-addr-end":           "192.168.1.189",
	}
	for key, value := range extra {
		if value == nil {
			delete(doc, key)
		} else {
			doc[key] = value
		}
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.file, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *syncFixture) push(opts ClusterConfigPushOptions) (string, error) {
	opts.File = f.file
	var out bytes.Buffer
	err := ClusterConfigPush(context.Background(), f.env, opts, &out)
	return out.String(), err
}

func (f *syncFixture) diff() (string, error) {
	var out bytes.Buffer
	err := ClusterConfigDiff(context.Background(), f.env, ClusterConfigDiffOptions{File: f.file}, &out)
	return out.String(), err
}

func (f *syncFixture) storedShared(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	record, _, err := f.master.GetClusterConfig()
	if err != nil {
		t.Fatalf("GetClusterConfig() error = %v", err)
	}
	var shared map[string]json.RawMessage
	if err := json.Unmarshal(record.Config, &shared); err != nil {
		t.Fatal(err)
	}
	return shared
}

func TestClusterConfigPush_CreatesSharedConfigAndOverrides(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, map[string]any{
		"node_overrides": map[string]any{"hv3": map[string]any{"dns_upstream": "0.0.0.0:53"}},
	})

	out, err := f.push(ClusterConfigPushOptions{})
	if err != nil {
		t.Fatalf("push error = %v\n%s", err, out)
	}
	shared := f.storedShared(t)
	if string(shared["domain"]) != `"labo.local"` {
		t.Errorf("stored shared = %v", shared)
	}
	if _, ok := shared["node_overrides"]; ok {
		t.Error("node_overrides must be stored under its own keys, not in the shared config")
	}
	if got := string(f.master.nodeOverrides["hv3"]); got != `{"dns_upstream":"0.0.0.0:53"}` {
		t.Errorf("stored overrides = %v", f.master.nodeOverrides)
	}
	record, _, _ := f.master.GetClusterConfig()
	if record.UpdatedBy != "hv3" {
		t.Errorf("UpdatedBy = %q, want the node name from marmotd.json", record.UpdatedBy)
	}
	if !strings.Contains(out, "反映しました") {
		t.Errorf("output = %s", out)
	}
}

func TestClusterConfigPush_IsIdempotentAndReportsNoDifference(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, map[string]any{"node_overrides": map[string]any{"hv3": map[string]any{"overlay_mtu": 1400}}})
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}
	writes := len(f.master.configWrites)
	rev := f.master.clusterConfigRev

	out, err := f.push(ClusterConfigPushOptions{})
	if err != nil {
		t.Fatalf("second push error = %v", err)
	}
	if !strings.Contains(out, "差分はありません") {
		t.Errorf("output = %s", out)
	}
	if len(f.master.configWrites) != writes || f.master.clusterConfigRev != rev {
		t.Errorf("an unchanged push must not write: writes %d -> %d, rev %d -> %d", writes, len(f.master.configWrites), rev, f.master.clusterConfigRev)
	}
}

func TestClusterConfigPush_DryRunShowsDifferenceAndChangesNothing(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, map[string]any{"node_overrides": map[string]any{"hv3": map[string]any{"overlay_mtu": 1400}}})

	out, err := f.push(ClusterConfigPushOptions{DryRun: true})
	if err != nil {
		t.Fatalf("push --dry-run error = %v", err)
	}
	if !strings.Contains(out, "+ domain") || !strings.Contains(out, "+ hv3（新規）") || !strings.Contains(out, "--dry-run") {
		t.Errorf("output = %s", out)
	}
	if len(f.master.configWrites) != 0 || f.master.clusterConfig != nil {
		t.Errorf("dry-run must not write: %v", f.master.configWrites)
	}
}

func TestClusterConfigPush_ConfirmDeclinedChangesNothing(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, nil)
	var asked string
	_, err := f.push(ClusterConfigPushOptions{Confirm: func(summary string) bool { asked = summary; return false }})
	if err == nil || !strings.Contains(err.Error(), "中止") {
		t.Errorf("error = %v, want an abort", err)
	}
	if !strings.Contains(asked, "domain") || len(f.master.configWrites) != 0 {
		t.Errorf("asked=%q writes=%v", asked, f.master.configWrites)
	}
}

func TestClusterConfigPush_NoConfirmPromptWhenThereIsNoDifference(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, nil)
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}
	asked := false
	if _, err := f.push(ClusterConfigPushOptions{Confirm: func(string) bool { asked = true; return false }}); err != nil {
		t.Fatalf("push error = %v", err)
	}
	if asked {
		t.Error("an empty change must not ask for confirmation")
	}
}

func TestClusterConfigPush_SynchronizesNodeOverrides(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, map[string]any{"node_overrides": map[string]any{
		"hv3": map[string]any{"overlay_mtu": 1400},
		"hv4": map[string]any{"dns_upstream": "10.245.0.1:53"},
	}})
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}
	f.master.configWrites = nil

	// hv4 を削除し、hv3 を変更し、hv5 を追加する
	f.writeConfig(t, map[string]any{"node_overrides": map[string]any{
		"hv3": map[string]any{"overlay_mtu": 1300},
		"hv5": map[string]any{"overlay_mtu": 1200},
	}})
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.master.nodeOverrides["hv4"]; ok {
		t.Error("an override absent from the file must be deleted from etcd")
	}
	if string(f.master.nodeOverrides["hv3"]) != `{"overlay_mtu":1300}` || string(f.master.nodeOverrides["hv5"]) != `{"overlay_mtu":1200}` {
		t.Errorf("overrides = %v", f.master.nodeOverrides)
	}
	if strings.Contains(strings.Join(f.master.configWrites, ","), "config") {
		t.Errorf("the shared config did not change, so it must not be rewritten: %v", f.master.configWrites)
	}
}

func TestClusterConfigPush_RemovesAllOverridesWhenFileHasNone(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, map[string]any{"node_overrides": map[string]any{"hv3": map[string]any{"overlay_mtu": 1400}}})
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}
	f.writeConfig(t, nil)
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(f.master.nodeOverrides) != 0 {
		t.Errorf("overrides = %v, want none", f.master.nodeOverrides)
	}
}

func TestClusterConfigPush_RejectsInvalidFileWithoutTouchingEtcd(t *testing.T) {
	for name, extra := range map[string]map[string]any{
		"node-only key":             {"default_underlay_interface": "br1"},
		"missing host-bridge range": {"host-bridge-ip-addr-end": nil},
		"override of host-bridge":   {"node_overrides": map[string]any{"hv3": map[string]any{"host-bridge-ip-addr-start": "192.168.1.200"}}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSyncFixture(t)
			f.writeConfig(t, extra)
			if _, err := f.push(ClusterConfigPushOptions{}); err == nil {
				t.Fatal("push error = nil, want a validation error")
			}
			if len(f.master.configWrites) != 0 || f.master.clusterConfig != nil {
				t.Errorf("etcd must not be touched: %v", f.master.configWrites)
			}
		})
	}
}

func TestClusterConfigPush_Prechecks(t *testing.T) {
	t.Run("not root", func(t *testing.T) {
		f := newSyncFixture(t)
		f.writeConfig(t, nil)
		f.root = false
		if _, err := f.push(ClusterConfigPushOptions{}); err == nil || !strings.Contains(err.Error(), "root") {
			t.Errorf("error = %v", err)
		}
	})
	t.Run("not a cluster member", func(t *testing.T) {
		f := newSyncFixture(t)
		f.writeConfig(t, nil)
		f.master.info = nil
		if _, err := f.push(ClusterConfigPushOptions{}); err == nil || !strings.Contains(err.Error(), "メンバーではありません") {
			t.Errorf("error = %v", err)
		}
	})
	t.Run("missing file", func(t *testing.T) {
		f := newSyncFixture(t)
		if _, err := f.push(ClusterConfigPushOptions{}); err == nil || !strings.Contains(err.Error(), f.file) {
			t.Errorf("error = %v, want it to name the file", err)
		}
	})
	t.Run("etcd unreachable", func(t *testing.T) {
		f := newSyncFixture(t)
		f.writeConfig(t, nil)
		f.env.OpenStore = func(string) (ClusterStore, error) { return nil, errors.New("connection refused") }
		if _, err := f.push(ClusterConfigPushOptions{}); err == nil || !strings.Contains(err.Error(), "接続できません") {
			t.Errorf("error = %v", err)
		}
	})
}

func TestClusterConfigPush_DetectsConcurrentUpdate(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, nil)
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}

	// 読み込み後、書き込み前に、別の管理者が更新した状況を、Confirm の中で再現する
	f.writeConfig(t, map[string]any{"domain": "changed.local"})
	_, err := f.push(ClusterConfigPushOptions{Confirm: func(string) bool {
		_ = f.master.PutClusterConfig(json.RawMessage(`{"domain":"someone-else"}`), "hv9", f.master.clusterConfigRev)
		return true
	}})
	if !errors.Is(err, db.ErrUpdateConflict) || !strings.Contains(err.Error(), "diff") {
		t.Fatalf("error = %v, want a conflict that points to diff", err)
	}
	if got := string(f.storedShared(t)["domain"]); got != `"someone-else"` {
		t.Errorf("the other update must be kept, got domain=%s", got)
	}
}

func TestClusterConfigPush_DetectsConcurrentOverridesUpdate(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, nil)
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}

	// 共有設定が変わらない push でも、確認待ち中の別の更新を検出し、何も書かない
	f.master.nodeOverrides = map[string]json.RawMessage{"hv9": json.RawMessage(`{"a":"b"}`)}
	f.master.configWrites = nil
	_, err := f.push(ClusterConfigPushOptions{Confirm: func(string) bool {
		f.master.nodeOverrides["hv10"] = json.RawMessage(`{"a":"b"}`)
		return true
	}})
	if !errors.Is(err, db.ErrUpdateConflict) {
		t.Fatalf("error = %v, want a conflict", err)
	}
	if len(f.master.configWrites) != 0 {
		t.Errorf("nothing must be written, got %v", f.master.configWrites)
	}
}

func TestClusterConfigPush_DetectsConcurrentUpdateOfDeletedOverride(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, nil)
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}

	// 削除対象のノードの値だけが、確認待ち中に更新される（削除の表示は変わらない）
	f.master.nodeOverrides = map[string]json.RawMessage{"hv4": json.RawMessage(`{"a":"b"}`)}
	f.master.configWrites = nil
	_, err := f.push(ClusterConfigPushOptions{Confirm: func(string) bool {
		f.master.nodeOverrides["hv4"] = json.RawMessage(`{"a":"c"}`)
		return true
	}})
	if !errors.Is(err, db.ErrUpdateConflict) {
		t.Fatalf("error = %v, want a conflict", err)
	}
	if got := string(f.master.nodeOverrides["hv4"]); got != `{"a":"c"}` {
		t.Errorf("the updated override must be kept, got %s", got)
	}
	if len(f.master.configWrites) != 0 {
		t.Errorf("nothing must be written, got %v", f.master.configWrites)
	}
}

func TestClusterConfigPush_ClearTLSDetectsConcurrentTLSUpdate(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, f.tlsConfig())
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}

	f.writeConfig(t, nil)
	f.master.configWrites = nil
	_, err := f.push(ClusterConfigPushOptions{ClearTLS: true, Confirm: func(string) bool {
		f.master.clusterTLS.CertPEM += "# renewed\n"
		f.master.clusterTLS.CertSHA256 = db.SHA256Hex([]byte(f.master.clusterTLS.CertPEM))
		return true
	}})
	if !errors.Is(err, db.ErrUpdateConflict) {
		t.Fatalf("error = %v, want a conflict", err)
	}
	if f.master.clusterTLS == nil {
		t.Error("the updated TLS must be kept")
	}
	if len(f.master.configWrites) != 0 {
		t.Errorf("nothing must be written, got %v", f.master.configWrites)
	}
}

func TestClusterConfigPush_ShowsLastUpdate(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, nil)
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}
	f.writeConfig(t, map[string]any{"domain": "changed.local"})
	out, err := f.push(ClusterConfigPushOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "最終更新") || !strings.Contains(out, "hv3") {
		t.Errorf("output must show who updated etcd last: %s", out)
	}
}

func (f *syncFixture) tlsConfig() map[string]any {
	return map[string]any{"tls_cert_file": f.certPath, "tls_key_file": f.keyPath}
}

func TestClusterConfigPush_SavesTLSAndRewritesPathsToDestination(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, f.tlsConfig())

	out, err := f.push(ClusterConfigPushOptions{})
	if err != nil {
		t.Fatalf("push error = %v\n%s", err, out)
	}
	if f.master.clusterTLS == nil || f.master.clusterTLS.CertPEM != syncCert || f.master.clusterTLS.KeyPEM != syncKey {
		t.Fatalf("stored TLS = %+v", f.master.clusterTLS)
	}
	shared := f.storedShared(t)
	if string(shared["tls_cert_file"]) != `"/etc/marmot/tls/cluster.crt"` || string(shared["tls_key_file"]) != `"/etc/marmot/tls/cluster.key"` {
		t.Errorf("etcd must hold the destination paths, not the local ones: %s %s", shared["tls_cert_file"], shared["tls_key_file"])
	}
	for _, leak := range []string{"PRIVATE KEY", "MIIE", f.keyPath} {
		if strings.Contains(out, leak) {
			t.Errorf("the output leaks %q:\n%s", leak, out)
		}
	}
	if got := f.master.configWrites; len(got) < 2 || got[0] != "put-tls" || got[len(got)-1] != "config" {
		t.Errorf("TLS must be written before the shared config: %v", got)
	}
}

func TestClusterConfigPush_OmittedTLSLeavesEtcdUnchanged(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, f.tlsConfig())
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}
	f.master.configWrites = nil

	f.writeConfig(t, map[string]any{"domain": "changed.local"}) // tls_* を省略
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}
	if f.master.clusterTLS == nil {
		t.Error("omitting tls_* must not delete the TLS")
	}
	shared := f.storedShared(t)
	if string(shared["tls_cert_file"]) != `"/etc/marmot/tls/cluster.crt"` || string(shared["domain"]) != `"changed.local"` {
		t.Errorf("etcd must keep its tls_* and update the rest: %v", shared)
	}
	for _, w := range f.master.configWrites {
		if strings.Contains(w, "tls") {
			t.Errorf("TLS must not be rewritten: %v", f.master.configWrites)
		}
	}
}

func TestClusterConfigPush_ClearTLS(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, f.tlsConfig())
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}

	f.writeConfig(t, nil)
	if _, err := f.push(ClusterConfigPushOptions{ClearTLS: true}); err != nil {
		t.Fatalf("push --clear-tls error = %v", err)
	}
	if f.master.clusterTLS != nil {
		t.Error("the TLS must be deleted")
	}
	shared := f.storedShared(t)
	if _, ok := shared["tls_cert_file"]; ok {
		t.Errorf("tls_* must be removed from the shared config: %v", shared)
	}

	f.writeConfig(t, f.tlsConfig())
	if _, err := f.push(ClusterConfigPushOptions{ClearTLS: true}); err == nil {
		t.Error("--clear-tls with tls_* in the file must be rejected")
	}
}

func TestClusterConfigPush_TLSFileErrors(t *testing.T) {
	f := newSyncFixture(t)
	for name, extra := range map[string]map[string]any{
		"only the certificate": {"tls_cert_file": f.certPath},
		"only the key":         {"tls_key_file": f.keyPath},
		"missing key file":     {"tls_cert_file": f.certPath, "tls_key_file": filepath.Join(t.TempDir(), "none.key")},
	} {
		t.Run(name, func(t *testing.T) {
			f.writeConfig(t, extra)
			if _, err := f.push(ClusterConfigPushOptions{}); err == nil {
				t.Error("push error = nil, want an error")
			}
			if len(f.master.configWrites) != 0 {
				t.Errorf("nothing must be written: %v", f.master.configWrites)
			}
		})
	}
	empty := filepath.Join(t.TempDir(), "empty.crt")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.writeConfig(t, map[string]any{"tls_cert_file": empty, "tls_key_file": f.keyPath})
	if _, err := f.push(ClusterConfigPushOptions{}); err == nil {
		t.Error("an empty certificate file must be rejected")
	}
}

func TestClusterConfigDiff_ComparesTLSByContentNotPath(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, f.tlsConfig())
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}

	// 元のパスと、etcd 上の書き出し先のパスは異なるが、中身が同じなので、差分は無い
	out, err := f.diff()
	if err != nil || !strings.Contains(out, "差分はありません") {
		t.Fatalf("diff = %q, err = %v, want no difference", out, err)
	}

	if err := os.WriteFile(f.keyPath, []byte(syncKey+"# rotated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = f.diff()
	if err != nil || !strings.Contains(out, "TLS:") || !strings.Contains(out, "秘密鍵") || strings.Contains(out, "証明書") {
		t.Errorf("diff = %q, want only the key to differ (err=%v)", out, err)
	}
	if strings.Contains(out, "rotated") || strings.Contains(out, "PRIVATE KEY") {
		t.Errorf("the diff leaks TLS content: %s", out)
	}
}

func TestClusterConfigDiff_ShowsAddedChangedRemoved(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, map[string]any{"overlay_mtu": 1442, "node_overrides": map[string]any{"hv3": map[string]any{"overlay_mtu": 1400}}})
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}

	f.writeConfig(t, map[string]any{"domain": "changed.local", "overlay_mtu": nil, "dns_upstream": "9.9.9.9:53"})
	out, err := f.diff()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`~ domain: "labo.local" -> "changed.local"`, "- overlay_mtu: 1442", `+ dns_upstream: "9.9.9.9:53"`, "- hv3（etcd から削除）"} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if len(f.master.configWrites) > 3 {
		t.Errorf("diff must not write: %v", f.master.configWrites)
	}
}

func TestClusterConfigDiff_DoesNotDependOnKeyOrderOrWhitespace(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, map[string]any{"host-bridge-default": map[string]any{"netmasklen": 24, "routes": []any{map[string]any{"to": "default", "via": "192.168.1.1"}}}})
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}
	reordered := `{"host-bridge-default": {"routes": [ {"via": "192.168.1.1", "to": "default"} ], "netmasklen": 24},
  "host-bridge-ip-addr-end": "192.168.1.189", "host-bridge-ip-addr-start": "192.168.1.170",
  "host-bridge-ip-net-addr": "192.168.1.0/24", "api-advertise-host-bridge-address": "192.168.1.8", "domain": "labo.local"}`
	if err := os.WriteFile(f.file, []byte(reordered), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := f.diff()
	if err != nil || !strings.Contains(out, "差分はありません") {
		t.Errorf("diff = %q, err = %v, want no difference", out, err)
	}
}

func TestClusterConfigPull_WritesSharedConfigAndAllOverridesWithoutTLS(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, mergeMaps(f.tlsConfig(), map[string]any{
		"node_overrides": map[string]any{"hv3": map[string]any{"overlay_mtu": 1400}, "hv4": map[string]any{"overlay_mtu": 1300}},
	}))
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}

	pulled := filepath.Join(t.TempDir(), "pulled.json")
	var out bytes.Buffer
	if err := ClusterConfigPull(context.Background(), f.env, ClusterConfigPullOptions{File: pulled}, &out); err != nil {
		t.Fatalf("pull error = %v", err)
	}
	info, err := os.Stat(pulled)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("pulled file: %v, %v", info, err)
	}
	data, _ := os.ReadFile(pulled)
	for _, leak := range []string{"tls_cert_file", "tls_key_file", "PRIVATE KEY", "MIIE"} {
		if strings.Contains(string(data), leak) {
			t.Errorf("the pulled file must not contain %q:\n%s", leak, data)
		}
	}
	file, err := ReadClusterConfigFile(pulled)
	if err != nil {
		t.Fatal(err)
	}
	if len(file.NodeOverrides) != 2 || string(file.NodeOverrides["hv4"]["overlay_mtu"]) != "1300" || string(file.Shared["domain"]) != `"labo.local"` {
		t.Errorf("pulled = %+v", file)
	}
	if !strings.Contains(out.String(), "TLS") {
		t.Errorf("pull must tell that TLS is not written: %s", out.String())
	}
}

func mergeMaps(a, b map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

func TestClusterConfigPull_ThenPushReportsNoDifference(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, mergeMaps(f.tlsConfig(), map[string]any{"node_overrides": map[string]any{"hv3": map[string]any{"overlay_mtu": 1400}}}))
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}

	if err := ClusterConfigPull(context.Background(), f.env, ClusterConfigPullOptions{File: f.file, Force: true}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	// pull したファイルには tls_* が無い。省略は「変更しない」なので、etcd の TLS は、維持される
	out, err := f.push(ClusterConfigPushOptions{})
	if err != nil || !strings.Contains(out, "差分はありません") {
		t.Fatalf("push after pull = %q, err = %v, want no difference", out, err)
	}
	if f.master.clusterTLS == nil {
		t.Error("a pulled file (no tls_*) must not delete the TLS")
	}
}

func TestClusterConfigPull_Errors(t *testing.T) {
	t.Run("refuses to overwrite without --force", func(t *testing.T) {
		f := newSyncFixture(t)
		f.writeConfig(t, nil)
		if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
			t.Fatal(err)
		}
		before, _ := os.ReadFile(f.file)
		err := ClusterConfigPull(context.Background(), f.env, ClusterConfigPullOptions{File: f.file}, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "--force") {
			t.Errorf("error = %v", err)
		}
		if after, _ := os.ReadFile(f.file); !bytes.Equal(before, after) {
			t.Error("the existing file must not be modified")
		}
	})
	t.Run("nothing registered in etcd", func(t *testing.T) {
		f := newSyncFixture(t)
		err := ClusterConfigPull(context.Background(), f.env, ClusterConfigPullOptions{File: filepath.Join(t.TempDir(), "x.json")}, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "登録されていません") {
			t.Errorf("error = %v", err)
		}
	})
	t.Run("not root", func(t *testing.T) {
		f := newSyncFixture(t)
		f.root = false
		if err := ClusterConfigPull(context.Background(), f.env, ClusterConfigPullOptions{File: filepath.Join(t.TempDir(), "x.json")}, &bytes.Buffer{}); err == nil {
			t.Error("error = nil, want root error")
		}
	})
}

func TestClusterConfigDiff_DetectsCertificateOnlyChange(t *testing.T) {
	f := newSyncFixture(t)
	f.writeConfig(t, f.tlsConfig())
	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(f.certPath, []byte(syncCert+"# renewed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := f.diff()
	if err != nil || !strings.Contains(out, "証明書") || strings.Contains(out, "秘密鍵") {
		t.Errorf("diff = %q, want only the certificate to differ (err=%v)", out, err)
	}

	if _, err := f.push(ClusterConfigPushOptions{}); err != nil {
		t.Fatal(err)
	}
	if f.master.clusterTLS.CertPEM != syncCert+"# renewed\n" || f.master.clusterTLS.KeyPEM != syncKey {
		t.Errorf("stored TLS = %+v, want the renewed certificate and the same key", f.master.clusterTLS)
	}
}
