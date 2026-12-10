package marmotd

import (
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/takara9/marmot/pkg/db"
)

// クラスタ共有の TLS 証明書と秘密鍵を、各ノードへ書き出す先。
const (
	DefaultClusterTLSDir      = "/etc/marmot/tls"
	clusterTLSCertFileName    = "cluster.crt"
	clusterTLSKeyFileName     = "cluster.key"
	clusterTLSDirPermission   = 0o700
	clusterTLSCertPermission  = 0o644
	clusterTLSKeyPermission   = 0o600
	clusterTLSTempFilePattern = ".cluster-tls-*"
)

// ClusterTLSSource は、クラスタ共有の TLS の取得元（*db.Database が満たす）。
type ClusterTLSSource interface {
	GetClusterTLS() (*db.ClusterTLS, error)
}

// errClusterTLSUnreadable は、etcd から共有 TLS を取得できなかったことを表す。
var errClusterTLSUnreadable = errors.New("cluster TLS is unreadable")

var _ ClusterTLSSource = (*db.Database)(nil)

// SetupClusterTLS は、クラスタ構成のノードで、共有の TLS を書き出し、cfg のパスを書き出し先にする。
// クラスタ構成でない（etcd_url がローカル）、または TLS が共有されていないときは、何も変更しない。
//
// etcd から読めないときは、書き出し済みのファイルがあれば、それを使う。無ければ、エラーを返す
// （共有の TLS を使うはずのノードが、HTTP で起動することを避けるため）。
// 戻り値の文字列は、起動時にログへ出す、状況の説明である（秘密鍵の中身を含まない）。
func SetupClusterTLS(cfg *MarmotdConfig, loaded *ClusterConfigResult) (string, error) {
	return setupClusterTLS(cfg, loaded, DefaultClusterTLSDir, connectClusterTLSSource)
}

type clusterTLSConnector func(etcdURL string) (ClusterTLSSource, func(), error)

func connectClusterTLSSource(etcdURL string) (ClusterTLSSource, func(), error) {
	src, closeSrc, err := connectClusterConfigSource(etcdURL)
	if err != nil {
		return nil, nil, err
	}
	database, ok := src.(*db.Database)
	if !ok {
		closeSrc()
		return nil, nil, errors.New("unexpected cluster config source type")
	}
	return database, closeSrc, nil
}

func setupClusterTLS(cfg *MarmotdConfig, loaded *ClusterConfigResult, dir string, connect clusterTLSConnector) (string, error) {
	if loaded == nil || loaded.Source == ClusterConfigSourceLocal || IsLocalEtcdURL(cfg.EtcdURL) {
		return "", nil
	}

	var src ClusterTLSSource
	var readErr error
	if loaded.Source == ClusterConfigSourceCache {
		readErr = errors.New("etcd is unreachable (the cluster config came from the cache)")
	} else if opened, closeSrc, err := connect(cfg.EtcdURL); err != nil {
		readErr = err
	} else {
		defer closeSrc()
		src = opened
	}

	if src != nil {
		result, err := MaterializeClusterTLS(src, dir)
		if err == nil {
			if result == nil {
				return "", nil
			}
			ApplyClusterTLSPaths(cfg, result)
			if result.Written {
				return "cluster TLS written from etcd", nil
			}
			return "cluster TLS is up to date", nil
		}
		if !errors.Is(err, errClusterTLSUnreadable) {
			// 取得できた TLS の検証・書き出しの失敗は、tls_* の値にかかわらず起動エラーにする
			return "", fmt.Errorf("the cluster TLS cannot be set up: %w", err)
		}
		readErr = err
	}

	if existing, ok := ClusterTLSFilesExist(dir); ok {
		if err := os.Chmod(dir, clusterTLSDirPermission); err != nil {
			return "", fmt.Errorf("failed to set permissions of %s: %w", dir, err)
		}
		if err := os.Chmod(existing.KeyFile, clusterTLSKeyPermission); err != nil {
			return "", fmt.Errorf("failed to set permissions of %s: %w", existing.KeyFile, err)
		}
		if err := os.Chmod(existing.CertFile, clusterTLSCertPermission); err != nil {
			return "", fmt.Errorf("failed to set permissions of %s: %w", existing.CertFile, err)
		}
		ApplyClusterTLSPaths(cfg, existing)
		return fmt.Sprintf("using the cluster TLS files written earlier because etcd is unavailable: %v", readErr), nil
	}
	if cfg.TLSCertFile == "" && cfg.TLSKeyFile == "" {
		// 共有の TLS を使うか、判断できない。共有していない構成（TLS なし）を、失敗させないために、続行する
		return fmt.Sprintf("cluster TLS could not be checked (etcd unavailable and no files written earlier): %v", readErr), nil
	}
	return "", fmt.Errorf("the cluster TLS cannot be set up: %w", readErr)
}

// ClusterTLSResult は、TLS の書き出しの結果。パスだけを持ち、中身は持たない。
type ClusterTLSResult struct {
	CertFile string
	KeyFile  string
	// 書き出した（内容が変わった）か。false なら、書き出し済みのファイルと同じ内容だった
	Written bool
}

// MaterializeClusterTLS は、etcd の共有 TLS の証明書と秘密鍵を、dir 配下へ書き出す。
//
//   - etcd に TLS が登録されていなければ、何もせず nil を返す（TLS を共有しない構成）。
//   - 書き出し済みのファイルと内容が同じなら、書き直さない。
//   - etcd から読めない場合は、エラーを返す。呼び出し側は、書き出し済みのファイルがあれば、それを使う
//     （ClusterTLSFilesExist）。
//
// 秘密鍵は 0600、ディレクトリは 0700 で、一時ファイルを経由して原子的に書き込む。
// 秘密鍵の中身を、ログやエラーメッセージに含めない。
func MaterializeClusterTLS(src ClusterTLSSource, dir string) (*ClusterTLSResult, error) {
	if src == nil {
		return nil, errors.New("no etcd connection")
	}
	shared, err := src.GetClusterTLS()
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		if errors.Is(markIfDecodeError(err), errStoredConfigInvalid) {
			return nil, errors.New("the cluster TLS in etcd could not be decoded")
		}
		return nil, fmt.Errorf("failed to read the cluster TLS from etcd: %w: %w", errClusterTLSUnreadable, err)
	}
	if shared.CertPEM == "" || shared.KeyPEM == "" {
		return nil, errors.New("the cluster TLS in etcd has no certificate or key")
	}

	if _, err := tls.X509KeyPair([]byte(shared.CertPEM), []byte(shared.KeyPEM)); err != nil {
		return nil, errors.New("the cluster TLS in etcd is not a valid certificate and key pair")
	}

	if err := os.MkdirAll(dir, clusterTLSDirPermission); err != nil {
		return nil, fmt.Errorf("failed to create %s: %w", dir, err)
	}
	if err := os.Chmod(dir, clusterTLSDirPermission); err != nil {
		return nil, fmt.Errorf("failed to set permissions of %s: %w", dir, err)
	}
	result := &ClusterTLSResult{
		CertFile: filepath.Join(dir, clusterTLSCertFileName),
		KeyFile:  filepath.Join(dir, clusterTLSKeyFileName),
	}
	written, err := writeTLSPair(result, []byte(shared.CertPEM), []byte(shared.KeyPEM))
	if err != nil {
		return nil, err
	}
	result.Written = written
	return result, nil
}

// ClusterTLSFilesExist は、dir 配下に、書き出し済みの、対応する証明書と秘密鍵があれば、そのパスを返す。
func ClusterTLSFilesExist(dir string) (*ClusterTLSResult, bool) {
	result := &ClusterTLSResult{
		CertFile: filepath.Join(dir, clusterTLSCertFileName),
		KeyFile:  filepath.Join(dir, clusterTLSKeyFileName),
	}
	for _, path := range []string{result.CertFile, result.KeyFile} {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return nil, false
		}
	}
	if _, err := tls.LoadX509KeyPair(result.CertFile, result.KeyFile); err != nil {
		return nil, false
	}
	return result, true
}

// ApplyClusterTLSPaths は、cfg の tls_cert_file と tls_key_file を、書き出したファイルのパスにする。
func ApplyClusterTLSPaths(cfg *MarmotdConfig, tls *ClusterTLSResult) {
	if cfg == nil || tls == nil {
		return
	}
	cfg.TLSCertFile = tls.CertFile
	cfg.TLSKeyFile = tls.KeyFile
}

// writeTLSPair は、証明書と鍵の両方を一時ファイルへ用意してから、置き換える。
// 置き換えの途中で失敗したときは、鍵を元に戻し、旧ペアを保持する。
func writeTLSPair(result *ClusterTLSResult, certPEM, keyPEM []byte) (bool, error) {
	certSame := fileHasContent(result.CertFile, certPEM)
	keySame := fileHasContent(result.KeyFile, keyPEM)
	if certSame && keySame {
		for path, perm := range map[string]os.FileMode{result.CertFile: clusterTLSCertPermission, result.KeyFile: clusterTLSKeyPermission} {
			if info, err := os.Stat(path); err == nil && info.Mode().Perm() != perm {
				if err := os.Chmod(path, perm); err != nil {
					return false, fmt.Errorf("failed to set permissions of %s: %w", path, err)
				}
			}
		}
		return false, nil
	}

	dir := filepath.Dir(result.KeyFile)
	newKey, err := stageFile(dir, keyPEM, clusterTLSKeyPermission)
	if err != nil {
		return false, fmt.Errorf("failed to write the TLS key: %w", err)
	}
	defer func() { _ = os.Remove(newKey) }()
	newCert, err := stageFile(dir, certPEM, clusterTLSCertPermission)
	if err != nil {
		return false, fmt.Errorf("failed to write the TLS certificate: %w", err)
	}
	defer func() { _ = os.Remove(newCert) }()

	oldKey, oldKeyErr := os.ReadFile(result.KeyFile)
	if err := os.Rename(newKey, result.KeyFile); err != nil {
		return false, fmt.Errorf("failed to write the TLS key: %w", err)
	}
	if err := os.Rename(newCert, result.CertFile); err != nil {
		if oldKeyErr == nil {
			if restore, rerr := stageFile(dir, oldKey, clusterTLSKeyPermission); rerr == nil {
				if rerr = os.Rename(restore, result.KeyFile); rerr != nil {
					_ = os.Remove(restore)
				}
			}
		}
		return false, fmt.Errorf("failed to write the TLS certificate: %w", err)
	}
	return true, nil
}

func fileHasContent(path string, data []byte) bool {
	current, err := os.ReadFile(path)
	return err == nil && bytes.Equal(current, data)
}

// stageFile は、dir に、perm の一時ファイルを作り、data を書いて、そのパスを返す。
func stageFile(dir string, data []byte, perm os.FileMode) (string, error) {
	tmp, err := os.CreateTemp(dir, clusterTLSTempFilePattern)
	if err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return "", err
	}
	if err := tmp.Chmod(perm); err != nil {
		return fail(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return "", err
	}
	return tmp.Name(), nil
}
