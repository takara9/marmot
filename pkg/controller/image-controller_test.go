package controller

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("retryOrphanedFollowerSync", func() {
	It("同期が実行中でないときだけ、CREATING のフォロワーを WAITING に戻す", func() {
		binary, err := exec.LookPath("etcd")
		if err != nil {
			Skip("etcd バイナリが見つからないためスキップ")
		}
		// 空きポートを取得して、テスト用の etcd の URL を作る
		listener := func() string {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			Expect(err).NotTo(HaveOccurred())
			address := l.Addr().String()
			Expect(l.Close()).To(Succeed())
			return "http://" + address
		}
		clientURL, peerURL := listener(), listener()
		processCtx, stopProcess := context.WithCancel(context.Background())
		cmd := exec.CommandContext(processCtx, binary,
			"--name", "orphan-sync-test", "--data-dir", GinkgoT().TempDir(),
			"--listen-client-urls", clientURL, "--advertise-client-urls", clientURL,
			"--listen-peer-urls", peerURL, "--initial-advertise-peer-urls", peerURL,
			"--initial-cluster", "orphan-sync-test="+peerURL,
			"--logger", "zap", "--log-level", "error")
		Expect(cmd.Start()).To(Succeed())
		DeferCleanup(func() {
			stopProcess()
			_ = cmd.Wait()
		})

		var database *db.Database
		Eventually(func() error {
			database, err = db.NewDatabase(clientURL)
			return err
		}).WithTimeout(10 * time.Second).WithPolling(100 * time.Millisecond).Should(Succeed())
		DeferCleanup(func() { _ = database.Close() })

		putImage := func(id, syncRole string) api.Image {
			labels := map[string]interface{}{}
			if syncRole != "" {
				labels[db.ImageLabelSyncRole] = syncRole
			}
			img := api.Image{
				Metadata: api.Metadata{Id: id, Name: "ubuntu24.04", Labels: &labels},
				Status:   &api.Status{StatusCode: db.IMAGE_CREATING, Status: &[]string{db.ImageStatus[db.IMAGE_CREATING]}[0]},
			}
			Expect(database.PutJSON(db.ImagePrefix+"/"+id, img)).To(Succeed())
			return img
		}
		statusOf := func(id string) int {
			img, err := database.GetImage(id)
			Expect(err).NotTo(HaveOccurred())
			return img.Status.StatusCode
		}

		c := &imageController{marmot: &marmotd.Marmot{NodeName: "node-3", Db: database}}

		// 同期中のフォロワーは CREATING のまま
		running := putImage("running", "follower")
		c.syncingFollowers.Store("running", struct{}{})
		Expect(c.retryOrphanedFollowerSync(running)).To(Succeed())
		Expect(statusOf("running")).To(Equal(db.IMAGE_CREATING))

		// フォロワーではないイメージ（ヘッド）は対象外
		head := putImage("head", "")
		Expect(c.retryOrphanedFollowerSync(head)).To(Succeed())
		Expect(statusOf("head")).To(Equal(db.IMAGE_CREATING))

		// 同期が実行されていない孤立したフォロワーは WAITING に戻す
		orphan := putImage("orphan", "follower")
		Expect(c.retryOrphanedFollowerSync(orphan)).To(Succeed())
		Expect(statusOf("orphan")).To(Equal(db.IMAGE_WAITING))
	})
})

var _ = Describe("downloadImageFromHeadWithContext", func() {
	It("フォロワー自身の TLS 設定にかかわらず、HTTPS を先に試す", func() {
		orig := marmotd.CurrentConfig()
		runtimeConfig := &marmotd.MarmotdConfig{}
		runtimeConfig.APIListenAddr = "0.0.0.0:9443"
		marmotd.SetRuntimeConfig(runtimeConfig)
		defer marmotd.SetRuntimeConfig(orig)

		Expect(buildHeadImageDownloadURL("10.0.0.2", "image-123")).To(Equal("https://10.0.0.2:9443/api/v1/image/image-123/qcow2"))
	})

	It("ヘッドノードが明示的に許可されていなければ、HTTP にフォールバックしない", func() {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		destPath := filepath.Join(GinkgoT().TempDir(), "image.qcow2")
		httpsURL := "https://" + strings.TrimPrefix(server.URL, "http://")
		Expect(downloadImageFromHeadWithContext(context.Background(), httpsURL, destPath, "test-token")).NotTo(Succeed())
		_, err := os.Stat(destPath)
		Expect(os.IsNotExist(err)).To(BeTrue())
	})

	It("ヘッドノードが HTTP のみで、明示的に許可されていれば、HTTP にフォールバックする", func() {
		orig := marmotd.CurrentConfig()
		runtimeConfig := &marmotd.MarmotdConfig{}
		runtimeConfig.ImageSyncHTTPAllowedHeads = []string{"127.0.0.1"}
		marmotd.SetRuntimeConfig(runtimeConfig)
		defer marmotd.SetRuntimeConfig(orig)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("qcow2-bytes"))
		}))
		defer server.Close()

		destPath := filepath.Join(GinkgoT().TempDir(), "image.qcow2")
		httpsURL := "https://" + strings.TrimPrefix(server.URL, "http://")
		Expect(downloadImageFromHeadWithContext(context.Background(), httpsURL, destPath, "test-token")).To(Succeed())

		data, err := os.ReadFile(destPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("qcow2-bytes"))
	})

	It("自己署名証明書を使うヘッドノードからもダウンロードできる", func() {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("qcow2-bytes"))
		}))
		defer server.Close()

		destPath := filepath.Join(GinkgoT().TempDir(), "image.qcow2")
		Expect(downloadImageFromHeadWithContext(context.Background(), server.URL, destPath, "test-token")).To(Succeed())

		data, err := os.ReadFile(destPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("qcow2-bytes"))
	})

	It("認証トークンを Bearer ヘッダーで送信する", func() {
		var gotAuthz string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuthz = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("qcow2-bytes"))
		}))
		defer server.Close()

		destPath := filepath.Join(GinkgoT().TempDir(), "image.qcow2")
		err := downloadImageFromHeadWithContext(context.Background(), server.URL, destPath, "test-token")
		Expect(err).NotTo(HaveOccurred())
		Expect(gotAuthz).To(Equal("Bearer test-token"))

		data, err := os.ReadFile(destPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("qcow2-bytes"))
	})

	It("ヘッドノードが認証エラー（401）で拒否したときは、エラーを返す", func() {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer server.Close()

		destPath := filepath.Join(GinkgoT().TempDir(), "image.qcow2")
		err := downloadImageFromHeadWithContext(context.Background(), server.URL, destPath, "")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("401"))
	})
})
