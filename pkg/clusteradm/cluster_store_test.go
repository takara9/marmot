package clusteradm

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/pkg/db"
)

// ClusterStore の共有設定に関する操作の契約。fakeStore（push/diff/pull/init のテストで使う）が、
// 実際の dbStore と同じ振る舞いをすることを、同じ仕様で確認する。
// 2 つの Describe（fakeStore、実際の etcd の dbStore）から、同じ仕様を実行する。
func itBehavesLikeAClusterConfigStore(getStore func() ClusterStore) {
	// 仕様は、上から順に実行される前提で、前の仕様の結果（ModRevision など）を使う
	var firstRev int64

	It("共有設定は、未登録なら ErrNotFound を返す", func() {
		_, _, err := getStore().GetClusterConfig()
		Expect(err).To(MatchError(db.ErrNotFound))
	})

	It("expectedRev=0 で作成でき、ModRevision と更新者を取得できる", func() {
		store := getStore()
		Expect(store.PutClusterConfig(json.RawMessage(`{"domain":"a"}`), "hv1", 0)).To(Succeed())

		record, rev, err := store.GetClusterConfig()
		Expect(err).NotTo(HaveOccurred())
		Expect(rev).To(BeNumerically(">", 0))
		Expect(record.UpdatedBy).To(Equal("hv1"))
		Expect(string(record.Config)).To(Equal(`{"domain":"a"}`))
		firstRev = rev
	})

	It("競合は ErrUpdateConflict になる", func() {
		store := getStore()

		By("登録済みのキーを expectedRev=0 で作成しようとする")
		Expect(store.PutClusterConfig(json.RawMessage(`{"domain":"x"}`), "hv2", 0)).To(MatchError(db.ErrUpdateConflict))

		By("現在の ModRevision で更新する")
		Expect(store.PutClusterConfig(json.RawMessage(`{"domain":"b"}`), "hv2", firstRev)).To(Succeed())

		By("古い ModRevision で更新する")
		Expect(store.PutClusterConfig(json.RawMessage(`{"domain":"stale"}`), "hv3", firstRev)).To(MatchError(db.ErrUpdateConflict))

		By("拒否された更新は、レコードを変えない")
		record, rev, err := store.GetClusterConfig()
		Expect(err).NotTo(HaveOccurred())
		Expect(string(record.Config)).To(Equal(`{"domain":"b"}`))
		Expect(rev).To(BeNumerically(">", firstRev))
	})

	It("共有設定を削除すると、未登録に戻り、削除済みでもエラーにならず、再作成できる", func() {
		store := getStore()
		Expect(store.DeleteClusterConfig()).To(Succeed())
		_, _, err := store.GetClusterConfig()
		Expect(err).To(MatchError(db.ErrNotFound))

		Expect(store.DeleteClusterConfig()).To(Succeed(), "削除済みでも、エラーにならない")
		Expect(store.PutClusterConfig(json.RawMessage(`{"domain":"again"}`), "hv1", 0)).To(Succeed(), "削除後は、expectedRev=0 で再作成できる")
	})

	It("node_overrides は、保存、一覧、削除ができる", func() {
		store := getStore()

		all, err := store.ListNodeOverrides()
		Expect(err).NotTo(HaveOccurred())
		Expect(all).To(BeEmpty())

		Expect(store.PutNodeOverrides("hv3", json.RawMessage(`{"dns_listen_addr":"0.0.0.0:53"}`))).To(Succeed())
		Expect(store.PutNodeOverrides("hv4", json.RawMessage(`{"overlay_mtu":1400}`))).To(Succeed())
		all, err = store.ListNodeOverrides()
		Expect(err).NotTo(HaveOccurred())
		Expect(all).To(HaveLen(2))
		Expect(string(all["hv3"])).To(Equal(`{"dns_listen_addr":"0.0.0.0:53"}`))

		Expect(store.DeleteNodeOverrides("hv3")).To(Succeed())
		Expect(store.DeleteNodeOverrides("hv3")).To(Succeed(), "削除済みでも、エラーにならない")
		all, err = store.ListNodeOverrides()
		Expect(err).NotTo(HaveOccurred())
		Expect(all).To(HaveLen(1))
		Expect(all).To(HaveKey("hv4"))
	})

	It("TLS は、保存すると SHA-256 付きで取得でき、削除できる", func() {
		store := getStore()
		_, err := store.GetClusterTLS()
		Expect(err).To(MatchError(db.ErrNotFound))

		cert, key := []byte("CERT\n"), []byte("KEY\n")
		Expect(store.PutClusterTLS(cert, key, "hv1")).To(Succeed())
		tls, err := store.GetClusterTLS()
		Expect(err).NotTo(HaveOccurred())
		Expect(tls.CertPEM).To(Equal("CERT\n"))
		Expect(tls.KeyPEM).To(Equal("KEY\n"))
		Expect(tls.UpdatedBy).To(Equal("hv1"))
		Expect(tls.CertSHA256).To(Equal(db.SHA256Hex(cert)))
		Expect(tls.KeySHA256).To(Equal(db.SHA256Hex(key)))

		Expect(store.DeleteClusterTLS()).To(Succeed())
		Expect(store.DeleteClusterTLS()).To(Succeed(), "削除済みでも、エラーにならない")
		_, err = store.GetClusterTLS()
		Expect(err).To(MatchError(db.ErrNotFound))
	})
}

var _ = Describe("ClusterStore の共有設定", func() {
	Describe("fakeStore", Ordered, func() {
		var store ClusterStore

		BeforeAll(func() { store = &fakeStore{} })

		itBehavesLikeAClusterConfigStore(func() ClusterStore { return store })
	})

	// 実際の etcd（docker）で、dbStore が、同じ契約を満たすことを確認する。
	Describe("dbStore（実際の etcd）", Ordered, func() {
		const port = "18391"
		var (
			store       ClusterStore
			containerID string
		)

		BeforeAll(func(ctx SpecContext) {
			if _, err := exec.LookPath("docker"); err != nil {
				Skip("docker が無い")
			}
			out, err := exec.Command("docker", "run", "-d", "--rm", "-p", port+":2379", "ghcr.io/takara9/etcd:3.6.5").CombinedOutput()
			if err != nil {
				Skip(fmt.Sprintf("etcd のコンテナを起動できない: %s", strings.TrimSpace(string(out))))
			}
			containerID = strings.TrimSpace(string(out))

			Eventually(func() error {
				var openErr error
				store, openErr = openDBStore(fmt.Sprintf("http://127.0.0.1:%s", port))
				return openErr
			}).WithTimeout(40 * time.Second).WithPolling(time.Second).Should(Succeed())
		}, NodeTimeout(60*time.Second))

		AfterAll(func(ctx SpecContext) {
			if store != nil {
				_ = store.Close()
			}
			if containerID != "" {
				_, _ = exec.Command("docker", "stop", containerID).CombinedOutput()
			}
		}, NodeTimeout(30*time.Second))

		itBehavesLikeAClusterConfigStore(func() ClusterStore { return store })
	})
})
