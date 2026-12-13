package db_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	etcd "go.etcd.io/etcd/client/v3"
)

var _ = Describe("ClusterConfig", Ordered, func() {
	port := "18379"
	url := fmt.Sprintf("http://127.0.0.1:%s", port)
	var containerID string
	var d *db.Database

	BeforeAll(func(ctx SpecContext) {
		cmd := exec.Command("docker", "run", "-d", "--rm", "-p", fmt.Sprintf("%s:2379", port), "ghcr.io/takara9/etcd:3.6.5")
		output, err := cmd.CombinedOutput()
		if err != nil {
			Fail(fmt.Sprintf("Failed to start container: %s, %v", string(output), err))
		}
		containerID = strings.TrimSpace(string(output))
		time.Sleep(10 * time.Second)

		d, err = db.NewDatabase(url)
		Expect(err).NotTo(HaveOccurred())
	}, NodeTimeout(30*time.Second))

	AfterAll(func(ctx SpecContext) {
		_, _ = exec.Command("docker", "stop", containerID).CombinedOutput()
	}, NodeTimeout(20*time.Second))

	Describe("共有設定", Ordered, func() {
		var firstRev int64

		It("未登録なら ErrNotFound を返す", func() {
			_, _, err := d.GetClusterConfig()
			Expect(err).To(MatchError(db.ErrNotFound))
		})

		It("expectedRev=0 で作成でき、設定と更新メタデータと ModRevision を取得できる", func() {
			Expect(d.PutClusterConfig(json.RawMessage(`{"domain":"labo.local","overlay_mtu":1442}`), "hv1", 0)).To(Succeed())

			record, rev, err := d.GetClusterConfig()
			Expect(err).NotTo(HaveOccurred())
			Expect(rev).To(BeNumerically(">", 0))
			Expect(record.UpdatedBy).To(Equal("hv1"))
			Expect(record.UpdatedAt).To(BeTemporally("~", time.Now(), time.Minute))
			Expect(record.Config).To(MatchJSON(`{"domain":"labo.local","overlay_mtu":1442}`))
			firstRev = rev
		})

		It("登録済みのキーを expectedRev=0 で作成しようとすると、競合になる", func() {
			err := d.PutClusterConfig(json.RawMessage(`{"domain":"other"}`), "hv2", 0)
			Expect(err).To(MatchError(db.ErrUpdateConflict))
		})

		It("ModRevision が一致するときだけ更新でき、古い ModRevision では競合になる", func() {
			Expect(d.PutClusterConfig(json.RawMessage(`{"domain":"updated"}`), "hv2", firstRev)).To(Succeed())

			record, rev, err := d.GetClusterConfig()
			Expect(err).NotTo(HaveOccurred())
			Expect(rev).To(BeNumerically(">", firstRev))
			Expect(record.UpdatedBy).To(Equal("hv2"))
			Expect(record.Config).To(MatchJSON(`{"domain":"updated"}`))

			err = d.PutClusterConfig(json.RawMessage(`{"domain":"stale"}`), "hv3", firstRev)
			Expect(err).To(MatchError(db.ErrUpdateConflict))

			record, _, err = d.GetClusterConfig()
			Expect(err).NotTo(HaveOccurred())
			Expect(record.Config).To(MatchJSON(`{"domain":"updated"}`))
		})

		It("JSON オブジェクトでない設定は、保存しない", func() {
			_, rev, err := d.GetClusterConfig()
			Expect(err).NotTo(HaveOccurred())

			for _, invalid := range []string{``, `[]`, `"text"`, `{"domain":`, `null`} {
				Expect(d.PutClusterConfig(json.RawMessage(invalid), "hv1", rev)).NotTo(Succeed(), invalid)
			}

			record, gotRev, err := d.GetClusterConfig()
			Expect(err).NotTo(HaveOccurred())
			Expect(gotRev).To(Equal(rev))
			Expect(record.Config).To(MatchJSON(`{"domain":"updated"}`))
		})

		It("クラスタ情報（/marmot/cluster）と共存できる", func() {
			now := time.Now().UTC().Truncate(time.Second)
			Expect(d.PutClusterInfo(api.ClusterInfo{ClusterId: "6f1c0c0e-0000-4000-8000-000000000000", MasterNode: "hv1", CreationTimeStamp: &now})).To(Succeed())

			info, err := d.GetClusterInfo()
			Expect(err).NotTo(HaveOccurred())
			Expect(info.MasterNode).To(Equal("hv1"))

			record, _, err := d.GetClusterConfig()
			Expect(err).NotTo(HaveOccurred())
			Expect(record.Config).To(MatchJSON(`{"domain":"updated"}`))
		})

		It("削除すると、未登録に戻り、削除済みでもエラーにならない", func() {
			Expect(d.DeleteClusterConfig()).To(Succeed())
			_, _, err := d.GetClusterConfig()
			Expect(err).To(MatchError(db.ErrNotFound))
			Expect(d.DeleteClusterConfig()).To(Succeed())
		})
	})

	Describe("ノードごとの上書き", Ordered, func() {
		It("1 件も無ければ、空のマップを返す", func() {
			overrides, err := d.ListNodeOverrides()
			Expect(err).NotTo(HaveOccurred())
			Expect(overrides).To(BeEmpty())
		})

		It("未登録のノードは ErrNotFound を返す", func() {
			_, err := d.GetNodeOverrides("hv3")
			Expect(err).To(MatchError(db.ErrNotFound))
		})

		It("保存した上書きを、ノードごとに取得でき、一覧にも現れる", func() {
			Expect(d.PutNodeOverrides("hv3", json.RawMessage(`{"dns_listen_addr":"0.0.0.0:53"}`))).To(Succeed())
			Expect(d.PutNodeOverrides("hv4", json.RawMessage(`{"dns_upstream":"10.245.0.1:53"}`))).To(Succeed())

			got, err := d.GetNodeOverrides("hv3")
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(MatchJSON(`{"dns_listen_addr":"0.0.0.0:53"}`))

			all, err := d.ListNodeOverrides()
			Expect(err).NotTo(HaveOccurred())
			Expect(all).To(HaveLen(2))
			Expect(all["hv3"]).To(MatchJSON(`{"dns_listen_addr":"0.0.0.0:53"}`))
			Expect(all["hv4"]).To(MatchJSON(`{"dns_upstream":"10.245.0.1:53"}`))
		})

		It("上書きしても、共有設定のキーには影響しない", func() {
			_, _, err := d.GetClusterConfig()
			Expect(err).To(MatchError(db.ErrNotFound))
		})

		It("同じノードへの保存は、上書きになる", func() {
			Expect(d.PutNodeOverrides("hv3", json.RawMessage(`{"overlay_mtu":1400}`))).To(Succeed())
			got, err := d.GetNodeOverrides("hv3")
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(MatchJSON(`{"overlay_mtu":1400}`))
		})

		It("削除したノードだけが消え、削除済みでもエラーにならない", func() {
			Expect(d.DeleteNodeOverrides("hv3")).To(Succeed())
			Expect(d.DeleteNodeOverrides("hv3")).To(Succeed())

			_, err := d.GetNodeOverrides("hv3")
			Expect(err).To(MatchError(db.ErrNotFound))
			all, err := d.ListNodeOverrides()
			Expect(err).NotTo(HaveOccurred())
			Expect(all).To(HaveLen(1))
			Expect(all).To(HaveKey("hv4"))
		})

		It("不正なノード名と、JSON オブジェクトでない上書きは、保存しない", func() {
			Expect(d.PutNodeOverrides("", json.RawMessage(`{}`))).NotTo(Succeed())
			Expect(d.PutNodeOverrides("a/b", json.RawMessage(`{}`))).NotTo(Succeed())
			Expect(d.PutNodeOverrides("hv5", json.RawMessage(`[]`))).NotTo(Succeed())
			Expect(d.PutNodeOverrides("hv5", json.RawMessage(`{"a":`))).NotTo(Succeed())
			_, err := d.GetNodeOverrides("a/b")
			Expect(err).To(HaveOccurred())

			all, err := d.ListNodeOverrides()
			Expect(err).NotTo(HaveOccurred())
			Expect(all).To(HaveLen(1))
		})
	})

	Describe("TLS の証明書と鍵", Ordered, func() {
		const cert = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
		const key = "-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----\n"

		It("未登録なら ErrNotFound を返す", func() {
			_, err := d.GetClusterTLS()
			Expect(err).To(MatchError(db.ErrNotFound))
		})

		It("保存した中身と、それぞれの SHA-256 を取得できる", func() {
			Expect(d.PutClusterTLS([]byte(cert), []byte(key), "hv1")).To(Succeed())

			got, err := d.GetClusterTLS()
			Expect(err).NotTo(HaveOccurred())
			Expect(got.CertPEM).To(Equal(cert))
			Expect(got.KeyPEM).To(Equal(key))
			Expect(got.CertSHA256).To(Equal(db.SHA256Hex([]byte(cert))))
			Expect(got.KeySHA256).To(Equal(db.SHA256Hex([]byte(key))))
			Expect(got.CertSHA256).NotTo(Equal(got.KeySHA256))
			Expect(got.UpdatedBy).To(Equal("hv1"))
		})

		It("既知の入力の SHA-256 が、期待値と一致する", func() {
			Expect(db.SHA256Hex([]byte("abc"))).To(Equal("ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"))
		})

		It("空の証明書または鍵は、保存しない", func() {
			Expect(d.PutClusterTLS(nil, []byte(key), "hv1")).NotTo(Succeed())
			Expect(d.PutClusterTLS([]byte(cert), []byte(" \n"), "hv1")).NotTo(Succeed())

			got, err := d.GetClusterTLS()
			Expect(err).NotTo(HaveOccurred())
			Expect(got.CertPEM).To(Equal(cert))
		})

		It("共有設定の prefix（/marmot/cluster/config）の外に保存される", func() {
			Expect(db.ClusterTLSKey).NotTo(HavePrefix(db.ClusterConfigKey))
		})

		It("削除すると未登録に戻り、削除済みでもエラーにならない", func() {
			Expect(d.DeleteClusterTLS()).To(Succeed())
			_, err := d.GetClusterTLS()
			Expect(err).To(MatchError(db.ErrNotFound))
			Expect(d.DeleteClusterTLS()).To(Succeed())
		})
	})
	Describe("ロックの所有権", Ordered, func() {
		It("ロックを失った書き込みは、何も書かずに ErrUpdateConflict になる", func() {
			unlock, err := d.LockClusterConfig()
			Expect(err).NotTo(HaveOccurred())
			defer unlock()

			Expect(d.PutNodeOverrides("hv9", json.RawMessage(`{"overlay_mtu":1400}`))).To(Succeed())

			_, err = d.Cli.Delete(d.Ctx, "/marmot/lock/cluster-config", etcd.WithPrefix())
			Expect(err).NotTo(HaveOccurred())

			Expect(d.PutNodeOverrides("hv9", json.RawMessage(`{"overlay_mtu":1500}`))).To(MatchError(db.ErrUpdateConflict))
			Expect(d.DeleteNodeOverrides("hv9")).To(MatchError(db.ErrUpdateConflict))
			Expect(d.DeleteClusterTLS()).To(MatchError(db.ErrUpdateConflict))

			got, err := d.GetNodeOverrides("hv9")
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(MatchJSON(`{"overlay_mtu":1400}`))
		})
	})

	Describe("共有設定の変更の監視", Ordered, func() {
		It("共有設定と node_overrides の変更を通知し、TLS の変更は通知しない", func(ctx SpecContext) {
			watchCtx, cancel := context.WithCancel(ctx)
			DeferCleanup(cancel)
			changes := d.WatchClusterConfig(watchCtx)
			Eventually(changes, 5*time.Second).Should(Receive())
			time.Sleep(500 * time.Millisecond)

			Expect(d.PutClusterConfig(json.RawMessage(`{"domain":"watch.local"}`), "hv1", 0)).To(Or(Succeed(), MatchError(db.ErrUpdateConflict)))
			Eventually(changes, 5*time.Second).Should(Receive())

			Expect(d.PutNodeOverrides("watch-node", json.RawMessage(`{"overlay_mtu":1400}`))).To(Succeed())
			Eventually(changes, 5*time.Second).Should(Receive())

			Expect(d.PutClusterTLS([]byte("cert"), []byte("key"), "hv1")).To(Succeed())
			Consistently(changes, time.Second).ShouldNot(Receive())

			cancel()
			Eventually(changes, 5*time.Second).Should(BeClosed())
		}, SpecTimeout(30*time.Second))
	})
})
