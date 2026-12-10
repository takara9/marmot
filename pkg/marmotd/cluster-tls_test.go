package marmotd

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/takara9/marmot/pkg/db"
)

type fakeTLSSource struct {
	tls *db.ClusterTLS
	err error
}

func (f *fakeTLSSource) GetClusterTLS() (*db.ClusterTLS, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.tls, nil
}

func newTestTLSPair() (string, string) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "marmot-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

var testTLSCert, testTLSKey = newTestTLSPair()
var renewedTLSCert, renewedTLSKey = newTestTLSPair()

func tlsSource() *fakeTLSSource {
	return &fakeTLSSource{tls: &db.ClusterTLS{CertPEM: testTLSCert, KeyPEM: testTLSKey}}
}

func TestMaterializeClusterTLS_WritesFilesWithSafePermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")

	result, err := MaterializeClusterTLS(tlsSource(), dir)
	if err != nil {
		t.Fatalf("MaterializeClusterTLS() error = %v", err)
	}
	if result == nil || !result.Written {
		t.Fatalf("result = %+v, want a written result", result)
	}
	if result.CertFile != filepath.Join(dir, "cluster.crt") || result.KeyFile != filepath.Join(dir, "cluster.key") {
		t.Errorf("paths = %q, %q", result.CertFile, result.KeyFile)
	}

	for path, want := range map[string]string{result.CertFile: testTLSCert, result.KeyFile: testTLSKey} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Errorf("%s: content mismatch (err=%v)", path, err)
		}
	}
	assertMode(t, result.KeyFile, 0o600)
	assertMode(t, result.CertFile, 0o644)
	assertMode(t, dir, 0o700)

	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Errorf("temporary files were left behind: %v", entries)
	}
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%s) error = %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s: mode = %o, want %o", path, got, want)
	}
}

func TestMaterializeClusterTLS_DoesNotRewriteUnchangedFiles(t *testing.T) {
	dir := t.TempDir()
	first, err := MaterializeClusterTLS(tlsSource(), dir)
	if err != nil || !first.Written {
		t.Fatalf("first write: result=%+v err=%v", first, err)
	}
	before, _ := os.Stat(first.KeyFile)

	second, err := MaterializeClusterTLS(tlsSource(), dir)
	if err != nil {
		t.Fatalf("second write error = %v", err)
	}
	if second.Written {
		t.Error("an unchanged TLS must not be rewritten")
	}
	after, _ := os.Stat(first.KeyFile)
	if !os.SameFile(before, after) {
		t.Error("the key file was replaced although its content is unchanged")
	}
}

func TestMaterializeClusterTLS_UpdatesChangedContent(t *testing.T) {
	dir := t.TempDir()
	if _, err := MaterializeClusterTLS(tlsSource(), dir); err != nil {
		t.Fatal(err)
	}

	renewed := &fakeTLSSource{tls: &db.ClusterTLS{CertPEM: renewedTLSCert, KeyPEM: renewedTLSKey}}
	result, err := MaterializeClusterTLS(renewed, dir)
	if err != nil || !result.Written {
		t.Fatalf("result=%+v err=%v, want a rewrite", result, err)
	}
	got, _ := os.ReadFile(result.CertFile)
	if string(got) != renewedTLSCert {
		t.Errorf("the certificate was not updated: %q", got)
	}
}

func TestMaterializeClusterTLS_RestoresKeyPermissionWithoutRewriting(t *testing.T) {
	dir := t.TempDir()
	result, err := MaterializeClusterTLS(tlsSource(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(result.KeyFile, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := MaterializeClusterTLS(tlsSource(), dir); err != nil {
		t.Fatal(err)
	}
	assertMode(t, result.KeyFile, 0o600)
}

func TestMaterializeClusterTLS_NothingToDoWhenNotShared(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	result, err := MaterializeClusterTLS(&fakeTLSSource{err: db.ErrNotFound}, dir)
	if err != nil || result != nil {
		t.Fatalf("result=%+v err=%v, want nil, nil", result, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the directory must not be created: %v", err)
	}
}

func TestMaterializeClusterTLS_Errors(t *testing.T) {
	dir := t.TempDir()
	tests := map[string]ClusterTLSSource{
		"unreachable": &fakeTLSSource{err: errors.New("connection refused")},
		"empty key":   &fakeTLSSource{tls: &db.ClusterTLS{CertPEM: testTLSCert}},
		"empty cert":  &fakeTLSSource{tls: &db.ClusterTLS{KeyPEM: testTLSKey}},
	}
	for name, src := range tests {
		t.Run(name, func(t *testing.T) {
			result, err := MaterializeClusterTLS(src, dir)
			if err == nil || result != nil {
				t.Errorf("result=%+v err=%v, want an error", result, err)
			}
		})
	}
	if _, err := MaterializeClusterTLS(nil, dir); err == nil {
		t.Error("a nil source must be an error")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("nothing must be written on errors: %v", entries)
	}
}

func TestMaterializeClusterTLS_ErrorsNeverContainTheKey(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// ディレクトリを作れない場所を指定して、書き込みのエラーを起こす
	_, err := MaterializeClusterTLS(tlsSource(), filepath.Join(blocker, "tls"))
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "PRIVATE KEY") || strings.Contains(err.Error(), "MIIE") {
		t.Errorf("the error leaks the key: %v", err)
	}
}

func TestClusterTLSFilesExist(t *testing.T) {
	dir := t.TempDir()
	if _, ok := ClusterTLSFilesExist(dir); ok {
		t.Error("no files yet")
	}
	if _, err := MaterializeClusterTLS(tlsSource(), dir); err != nil {
		t.Fatal(err)
	}
	result, ok := ClusterTLSFilesExist(dir)
	if !ok || result.CertFile != filepath.Join(dir, "cluster.crt") {
		t.Errorf("result=%+v ok=%v", result, ok)
	}

	if err := os.Remove(result.KeyFile); err != nil {
		t.Fatal(err)
	}
	if _, ok := ClusterTLSFilesExist(dir); ok {
		t.Error("a missing key must not count as existing TLS files")
	}
}

func TestApplyClusterTLSPaths(t *testing.T) {
	cfg := defaultConfig()
	cfg.TLSCertFile = "/old/cert"
	cfg.TLSKeyFile = "/old/key"

	ApplyClusterTLSPaths(cfg, nil)
	if cfg.TLSCertFile != "/old/cert" || cfg.TLSKeyFile != "/old/key" {
		t.Error("a nil result must not change the paths")
	}
	ApplyClusterTLSPaths(cfg, &ClusterTLSResult{CertFile: "/etc/marmot/tls/cluster.crt", KeyFile: "/etc/marmot/tls/cluster.key"})
	if cfg.TLSCertFile != "/etc/marmot/tls/cluster.crt" || cfg.TLSKeyFile != "/etc/marmot/tls/cluster.key" {
		t.Errorf("paths = %q, %q", cfg.TLSCertFile, cfg.TLSKeyFile)
	}
}

func clusterTLSTestConfig(certFile, keyFile string) *MarmotdConfig {
	cfg := clusterNodeConfig()
	cfg.TLSCertFile = certFile
	cfg.TLSKeyFile = keyFile
	return cfg
}

func tlsConnector(src ClusterTLSSource, err error) clusterTLSConnector {
	return func(string) (ClusterTLSSource, func(), error) {
		if err != nil {
			return nil, nil, err
		}
		return src, func() {}, nil
	}
}

func TestSetupClusterTLS_SkipsWhenNotInAClusterOrNotShared(t *testing.T) {
	dir := t.TempDir()
	never := tlsConnector(nil, errors.New("must not connect"))

	standalone := defaultConfig()
	standalone.TLSCertFile = "/own/cert"
	for name, loaded := range map[string]*ClusterConfigResult{
		"nil result":   nil,
		"local source": {Source: ClusterConfigSourceLocal},
	} {
		msg, err := setupClusterTLS(standalone, loaded, dir, never)
		if err != nil || msg != "" || standalone.TLSCertFile != "/own/cert" {
			t.Errorf("%s: msg=%q err=%v cert=%q, want no change", name, msg, err, standalone.TLSCertFile)
		}
	}

	notShared := clusterTLSTestConfig("", "")
	msg, err := setupClusterTLS(notShared, &ClusterConfigResult{Source: ClusterConfigSourceEtcd}, dir, tlsConnector(&fakeTLSSource{err: db.ErrNotFound}, nil))
	if err != nil || msg != "" || notShared.TLSCertFile != "" {
		t.Errorf("not shared: msg=%q err=%v cert=%q, want no change", msg, err, notShared.TLSCertFile)
	}
}

func TestSetupClusterTLS_WritesFilesAndPointsConfigAtThem(t *testing.T) {
	dir := t.TempDir()
	cfg := clusterTLSTestConfig("/root/certs/original.crt", "/root/certs/original.key")

	msg, err := setupClusterTLS(cfg, &ClusterConfigResult{Source: ClusterConfigSourceEtcd}, dir, tlsConnector(tlsSource(), nil))
	if err != nil || !strings.Contains(msg, "written") {
		t.Fatalf("msg=%q err=%v", msg, err)
	}
	if cfg.TLSCertFile != filepath.Join(dir, "cluster.crt") || cfg.TLSKeyFile != filepath.Join(dir, "cluster.key") {
		t.Errorf("paths = %q, %q", cfg.TLSCertFile, cfg.TLSKeyFile)
	}

	msg, err = setupClusterTLS(clusterTLSTestConfig("", ""), &ClusterConfigResult{Source: ClusterConfigSourceEtcd}, dir, tlsConnector(tlsSource(), nil))
	if err != nil || !strings.Contains(msg, "up to date") {
		t.Errorf("second run: msg=%q err=%v", msg, err)
	}
}

func TestSetupClusterTLS_UsesFilesWrittenEarlierWhenEtcdIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	if _, err := MaterializeClusterTLS(tlsSource(), dir); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		loaded  *ClusterConfigResult
		connect clusterTLSConnector
	}{
		"cached cluster config": {&ClusterConfigResult{Source: ClusterConfigSourceCache}, tlsConnector(nil, errors.New("must not connect"))},
		"connect failure":       {&ClusterConfigResult{Source: ClusterConfigSourceEtcd}, tlsConnector(nil, errors.New("refused"))},
		"read failure":          {&ClusterConfigResult{Source: ClusterConfigSourceEtcd}, tlsConnector(&fakeTLSSource{err: errors.New("timeout")}, nil)},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := clusterTLSTestConfig("/root/certs/original.crt", "/root/certs/original.key")
			msg, err := setupClusterTLS(cfg, tc.loaded, dir, tc.connect)
			if err != nil || !strings.Contains(msg, "written earlier") {
				t.Fatalf("msg=%q err=%v", msg, err)
			}
			if cfg.TLSCertFile != filepath.Join(dir, "cluster.crt") {
				t.Errorf("cert = %q, want the files written earlier", cfg.TLSCertFile)
			}
		})
	}
}

func TestSetupClusterTLS_WhenEtcdIsUnavailableAndNoFilesExist(t *testing.T) {
	unavailable := tlsConnector(nil, errors.New("refused"))
	loaded := &ClusterConfigResult{Source: ClusterConfigSourceCache}

	// TLS を使う構成（共有設定に tls_* がある）では、HTTP で起動しないよう、失敗にする
	usesTLS := clusterTLSTestConfig("/etc/marmot/tls/cluster.crt", "/etc/marmot/tls/cluster.key")
	if _, err := setupClusterTLS(usesTLS, loaded, t.TempDir(), unavailable); err == nil {
		t.Error("a node that should use TLS must not start without the files")
	}

	// TLS を使わない構成は、続行する
	noTLS := clusterTLSTestConfig("", "")
	msg, err := setupClusterTLS(noTLS, loaded, t.TempDir(), unavailable)
	if err != nil || !strings.Contains(msg, "could not be checked") {
		t.Errorf("msg=%q err=%v, want a warning and no error", msg, err)
	}
	if noTLS.TLSCertFile != "" {
		t.Errorf("cert = %q, want it unchanged", noTLS.TLSCertFile)
	}
}

func TestMaterializeClusterTLS_RejectsMismatchedPair(t *testing.T) {
	dir := t.TempDir()
	src := &fakeTLSSource{tls: &db.ClusterTLS{CertPEM: testTLSCert, KeyPEM: renewedTLSKey}}
	if _, err := MaterializeClusterTLS(src, dir); err == nil {
		t.Fatal("a mismatched certificate and key must be rejected")
	}
	if _, ok := ClusterTLSFilesExist(dir); ok {
		t.Error("nothing must be written for a mismatched pair")
	}
}

func TestMaterializeClusterTLS_KeepsOldPairWhenCertWriteFails(t *testing.T) {
	dir := t.TempDir()
	if _, err := MaterializeClusterTLS(tlsSource(), dir); err != nil {
		t.Fatal(err)
	}
	// 証明書の置き換え先をディレクトリにして、書き込みを失敗させる
	certPath := filepath.Join(dir, clusterTLSCertFileName)
	if err := os.Remove(certPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(certPath, 0o700); err != nil {
		t.Fatal(err)
	}
	renewed := &fakeTLSSource{tls: &db.ClusterTLS{CertPEM: renewedTLSCert, KeyPEM: renewedTLSKey}}
	if _, err := MaterializeClusterTLS(renewed, dir); err == nil {
		t.Fatal("want an error")
	}
	got, _ := os.ReadFile(filepath.Join(dir, clusterTLSKeyFileName))
	if string(got) != testTLSKey {
		t.Error("the old key must be restored when the certificate cannot be written")
	}
}

func TestSetupClusterTLS_InvalidUpdatedAtIsNotTreatedAsUnavailable(t *testing.T) {
	var shared db.ClusterTLS
	timeErr := json.Unmarshal([]byte(`{"updated_at":"invalid"}`), &shared)
	if timeErr == nil {
		t.Fatal("expected a decode error")
	}
	loaded := &ClusterConfigResult{Source: ClusterConfigSourceEtcd}
	cfg := clusterTLSTestConfig("", "")
	_, err := setupClusterTLS(cfg, loaded, t.TempDir(), tlsConnector(&fakeTLSSource{err: timeErr}, nil))
	if err == nil {
		t.Error("an undecodable updated_at must fail the startup")
	}
}

func TestSetupClusterTLS_NonStringUpdatedAtIsNotTreatedAsUnavailable(t *testing.T) {
	for _, body := range []string{`{"updated_at":123}`, `{"updated_at":true}`} {
		var shared db.ClusterTLS
		rawErr := json.Unmarshal([]byte(body), &shared)
		if rawErr == nil {
			t.Fatal("expected a decode error")
		}
		decodeErr := fmt.Errorf("json unmarshal failed: %w: %w", db.ErrDecode, rawErr)
		loaded := &ClusterConfigResult{Source: ClusterConfigSourceEtcd}
		cfg := clusterTLSTestConfig("", "")
		_, err := setupClusterTLS(cfg, loaded, t.TempDir(), tlsConnector(&fakeTLSSource{err: decodeErr}, nil))
		if err == nil {
			t.Errorf("%s: an undecodable updated_at must fail the startup", body)
		}
	}
}
