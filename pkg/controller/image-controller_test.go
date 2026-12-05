package controller

import (
	"context"
	"encoding/pem"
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
	It("returns a CREATING follower to WAITING only when no sync is running", func() {
		binary, err := exec.LookPath("etcd")
		if err != nil {
			Skip("etcd binary not available")
		}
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

		running := putImage("running", "follower")
		c.syncingFollowers.Store("running", struct{}{})
		Expect(c.retryOrphanedFollowerSync(running)).To(Succeed())
		Expect(statusOf("running")).To(Equal(db.IMAGE_CREATING))

		head := putImage("head", "")
		Expect(c.retryOrphanedFollowerSync(head)).To(Succeed())
		Expect(statusOf("head")).To(Equal(db.IMAGE_CREATING))

		orphan := putImage("orphan", "follower")
		Expect(c.retryOrphanedFollowerSync(orphan)).To(Succeed())
		Expect(statusOf("orphan")).To(Equal(db.IMAGE_WAITING))
	})
})

var _ = Describe("downloadImageFromHeadWithContext", func() {
	It("tries HTTPS first regardless of the follower's own TLS configuration", func() {
		orig := marmotd.CurrentConfig()
		marmotd.SetRuntimeConfig(&marmotd.MarmotdConfig{APIListenAddr: "0.0.0.0:9443"})
		defer marmotd.SetRuntimeConfig(orig)

		Expect(buildHeadImageDownloadURL("10.0.0.2", "image-123")).To(Equal("https://10.0.0.2:9443/api/v1/image/image-123/qcow2"))
	})

	It("does not fall back to HTTP when the head node is not explicitly allowed", func() {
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

	It("falls back to HTTP when the head node only serves HTTP and is explicitly allowed", func() {
		orig := marmotd.CurrentConfig()
		marmotd.SetRuntimeConfig(&marmotd.MarmotdConfig{ImageSyncHTTPAllowedHeads: []string{"127.0.0.1"}})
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

	It("rejects a head node whose certificate is not trusted", func() {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("qcow2-bytes"))
		}))
		defer server.Close()

		destPath := filepath.Join(GinkgoT().TempDir(), "image.qcow2")
		Expect(downloadImageFromHeadWithContext(context.Background(), server.URL, destPath, "test-token")).NotTo(Succeed())
		_, err := os.Stat(destPath)
		Expect(os.IsNotExist(err)).To(BeTrue())
	})

	It("downloads from a head node whose certificate is trusted via image_sync_ca_file", func() {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("qcow2-bytes"))
		}))
		defer server.Close()

		dir := GinkgoT().TempDir()
		caPath := filepath.Join(dir, "ca.crt")
		pemData := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
		Expect(os.WriteFile(caPath, pemData, 0o600)).To(Succeed())

		orig := marmotd.CurrentConfig()
		marmotd.SetRuntimeConfig(&marmotd.MarmotdConfig{ImageSyncCAFile: caPath})
		defer marmotd.SetRuntimeConfig(orig)

		destPath := filepath.Join(dir, "image.qcow2")
		Expect(downloadImageFromHeadWithContext(context.Background(), server.URL, destPath, "test-token")).To(Succeed())

		data, err := os.ReadFile(destPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("qcow2-bytes"))
	})

	It("sends the auth token as a Bearer header", func() {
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

	It("returns an error when the head node rejects the request as unauthorized", func() {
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
