package marmotd

import (
	"bytes"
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
	tls, err := src.GetClusterTLS()
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("failed to read the cluster TLS from etcd: %w: %w", errClusterTLSUnreadable, err)
	}
	if tls.CertPEM == "" || tls.KeyPEM == "" {
		return nil, errors.New("the cluster TLS in etcd has no certificate or key")
	}

	if err := os.MkdirAll(dir, clusterTLSDirPermission); err != nil {
		return nil, fmt.Errorf("failed to create %s: %w", dir, err)
	}
	result := &ClusterTLSResult{
		CertFile: filepath.Join(dir, clusterTLSCertFileName),
		KeyFile:  filepath.Join(dir, clusterTLSKeyFileName),
	}
	// 鍵を先に書く。証明書だけが新しい状態で、API サーバーが起動することを避ける
	keyWritten, err := writeFileIfChanged(result.KeyFile, []byte(tls.KeyPEM), clusterTLSKeyPermission)
	if err != nil {
		return nil, fmt.Errorf("failed to write the TLS key: %w", err)
	}
	certWritten, err := writeFileIfChanged(result.CertFile, []byte(tls.CertPEM), clusterTLSCertPermission)
	if err != nil {
		return nil, fmt.Errorf("failed to write the TLS certificate: %w", err)
	}
	result.Written = keyWritten || certWritten
	return result, nil
}

// ClusterTLSFilesExist は、dir 配下に、書き出し済みの証明書と秘密鍵があれば、そのパスを返す。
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

// writeFileIfChanged は、内容が異なるときだけ、一時ファイルを経由して path へ書き込む。
// 既存のファイルの権限が perm と異なる場合は、内容が同じでも、権限を直す。
func writeFileIfChanged(path string, data []byte, perm os.FileMode) (bool, error) {
	if current, err := os.ReadFile(path); err == nil && bytes.Equal(current, data) {
		if info, err := os.Stat(path); err == nil && info.Mode().Perm() != perm {
			if err := os.Chmod(path, perm); err != nil {
				return false, err
			}
		}
		return false, nil
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), clusterTLSTempFilePattern)
	if err != nil {
		return false, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return false, err
	}
	return true, nil
}
