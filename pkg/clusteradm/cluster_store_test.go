package clusteradm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/takara9/marmot/pkg/db"
)

// ClusterStore の共有設定に関する操作の契約。fakeStore（push/diff/pull のテストで使う）が、
// 実際の dbStore と同じ振る舞いをすることを、同じテストで確認する。
func runClusterConfigStoreContract(t *testing.T, store ClusterStore) {
	t.Helper()

	t.Run("共有設定は未登録なら ErrNotFound", func(t *testing.T) {
		if _, _, err := store.GetClusterConfig(); !errors.Is(err, db.ErrNotFound) {
			t.Fatalf("GetClusterConfig() error = %v, want ErrNotFound", err)
		}
	})

	var firstRev int64
	t.Run("expectedRev=0 で作成でき、ModRevision と更新者を取得できる", func(t *testing.T) {
		if err := store.PutClusterConfig(json.RawMessage(`{"domain":"a"}`), "hv1", 0); err != nil {
			t.Fatalf("PutClusterConfig() error = %v", err)
		}
		record, rev, err := store.GetClusterConfig()
		if err != nil || rev <= 0 {
			t.Fatalf("GetClusterConfig() rev=%d err=%v", rev, err)
		}
		if record.UpdatedBy != "hv1" || string(record.Config) != `{"domain":"a"}` {
			t.Errorf("record = %+v", record)
		}
		firstRev = rev
	})

	t.Run("競合は ErrUpdateConflict になる", func(t *testing.T) {
		if err := store.PutClusterConfig(json.RawMessage(`{"domain":"x"}`), "hv2", 0); !errors.Is(err, db.ErrUpdateConflict) {
			t.Errorf("create over an existing record: error = %v, want ErrUpdateConflict", err)
		}
		if err := store.PutClusterConfig(json.RawMessage(`{"domain":"b"}`), "hv2", firstRev); err != nil {
			t.Fatalf("update with the current revision: %v", err)
		}
		if err := store.PutClusterConfig(json.RawMessage(`{"domain":"stale"}`), "hv3", firstRev); !errors.Is(err, db.ErrUpdateConflict) {
			t.Errorf("update with a stale revision: error = %v, want ErrUpdateConflict", err)
		}
		record, rev, _ := store.GetClusterConfig()
		if string(record.Config) != `{"domain":"b"}` || rev <= firstRev {
			t.Errorf("a rejected update must not change the record: %+v rev=%d", record, rev)
		}
	})

	t.Run("共有設定を削除すると、未登録に戻り、削除済みでもエラーにならず、再作成できる", func(t *testing.T) {
		if err := store.DeleteClusterConfig(); err != nil {
			t.Fatalf("DeleteClusterConfig() error = %v", err)
		}
		if _, _, err := store.GetClusterConfig(); !errors.Is(err, db.ErrNotFound) {
			t.Fatalf("after delete: error = %v, want ErrNotFound", err)
		}
		if err := store.DeleteClusterConfig(); err != nil {
			t.Errorf("deleting an absent config must not fail: %v", err)
		}
		if err := store.PutClusterConfig(json.RawMessage(`{"domain":"again"}`), "hv1", 0); err != nil {
			t.Errorf("a deleted config must be creatable again with expectedRev=0: %v", err)
		}
	})

	t.Run("node_overrides は、保存、一覧、削除ができる", func(t *testing.T) {
		if all, err := store.ListNodeOverrides(); err != nil || len(all) != 0 {
			t.Fatalf("ListNodeOverrides() = %v, %v, want empty", all, err)
		}
		if err := store.PutNodeOverrides("hv3", json.RawMessage(`{"dns_listen_addr":"0.0.0.0:53"}`)); err != nil {
			t.Fatal(err)
		}
		if err := store.PutNodeOverrides("hv4", json.RawMessage(`{"overlay_mtu":1400}`)); err != nil {
			t.Fatal(err)
		}
		all, err := store.ListNodeOverrides()
		if err != nil || len(all) != 2 || string(all["hv3"]) != `{"dns_listen_addr":"0.0.0.0:53"}` {
			t.Fatalf("ListNodeOverrides() = %v, %v", all, err)
		}
		if err := store.DeleteNodeOverrides("hv3"); err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteNodeOverrides("hv3"); err != nil {
			t.Errorf("deleting an absent entry must not fail: %v", err)
		}
		if all, _ := store.ListNodeOverrides(); len(all) != 1 || all["hv4"] == nil {
			t.Errorf("after delete: %v", all)
		}
	})

	t.Run("TLS は、保存すると SHA-256 付きで取得でき、削除できる", func(t *testing.T) {
		if _, err := store.GetClusterTLS(); !errors.Is(err, db.ErrNotFound) {
			t.Fatalf("GetClusterTLS() error = %v, want ErrNotFound", err)
		}
		cert, key := []byte("CERT\n"), []byte("KEY\n")
		if err := store.PutClusterTLS(cert, key, "hv1"); err != nil {
			t.Fatal(err)
		}
		tls, err := store.GetClusterTLS()
		if err != nil || tls.CertPEM != "CERT\n" || tls.KeyPEM != "KEY\n" || tls.UpdatedBy != "hv1" {
			t.Fatalf("GetClusterTLS() = %+v, %v", tls, err)
		}
		if tls.CertSHA256 != db.SHA256Hex(cert) || tls.KeySHA256 != db.SHA256Hex(key) {
			t.Errorf("SHA-256 mismatch: %+v", tls)
		}
		if err := store.DeleteClusterTLS(); err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteClusterTLS(); err != nil {
			t.Errorf("deleting an absent TLS must not fail: %v", err)
		}
		if _, err := store.GetClusterTLS(); !errors.Is(err, db.ErrNotFound) {
			t.Errorf("after delete: error = %v, want ErrNotFound", err)
		}
	})
}

func TestFakeStore_ClusterConfigContract(t *testing.T) {
	runClusterConfigStoreContract(t, &fakeStore{})
}

// 実際の etcd（docker）で、dbStore が、同じ契約を満たすことを確認する。
func TestDBStore_ClusterConfigContract(t *testing.T) {
	if testing.Short() {
		t.Skip("docker の etcd を使うため、-short では実行しない")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker が無い")
	}
	const port = "18391"
	out, err := exec.Command("docker", "run", "-d", "--rm", "-p", port+":2379", "ghcr.io/takara9/etcd:3.6.5").CombinedOutput()
	if err != nil {
		t.Skipf("etcd のコンテナを起動できない: %s", strings.TrimSpace(string(out)))
	}
	containerID := strings.TrimSpace(string(out))
	t.Cleanup(func() { _, _ = exec.Command("docker", "stop", containerID).CombinedOutput() })

	var store ClusterStore
	deadline := time.Now().Add(40 * time.Second)
	for {
		store, err = openDBStore(fmt.Sprintf("http://127.0.0.1:%s", port))
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("etcd に接続できない: %v", err)
		}
		time.Sleep(time.Second)
	}
	t.Cleanup(func() { _ = store.Close() })

	runClusterConfigStoreContract(t, store)
}
