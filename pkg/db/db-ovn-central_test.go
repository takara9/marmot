package db_test

import (
	"context"
	"net"
	"os/exec"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/pkg/db"
)

var _ = Describe("OvnCentral", func() {
	var d *db.Database

	BeforeEach(func() {
		binary, err := exec.LookPath("etcd")
		if err != nil {
			Skip("etcd binary not available")
		}
		freeAddress := func() string {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			Expect(err).NotTo(HaveOccurred())
			address := listener.Addr().String()
			Expect(listener.Close()).To(Succeed())
			return "http://" + address
		}
		clientURL, peerURL := freeAddress(), freeAddress()
		processCtx, stop := context.WithCancel(context.Background())
		cmd := exec.CommandContext(processCtx, binary,
			"--name", "ovn-central-test", "--data-dir", GinkgoT().TempDir(),
			"--listen-client-urls", clientURL, "--advertise-client-urls", clientURL,
			"--listen-peer-urls", peerURL, "--initial-advertise-peer-urls", peerURL,
			"--initial-cluster", "ovn-central-test="+peerURL,
			"--logger", "zap", "--log-level", "error")
		Expect(cmd.Start()).To(Succeed())
		DeferCleanup(func() {
			stop()
			_ = cmd.Wait()
		})
		Eventually(func() error {
			var err error
			d, err = db.NewDatabase(clientURL)
			return err
		}).WithTimeout(15 * time.Second).WithPolling(200 * time.Millisecond).Should(Succeed())
		DeferCleanup(func() { _ = d.Close() })
	})

	It("未登録なら ErrNotFound を返す", func() {
		_, err := d.GetOvnCentral()
		Expect(err).To(MatchError(db.ErrNotFound))
	})

	It("最初に登録したノードが central になり、後続の登録では上書きされない", func() {
		first, registered, err := d.RegisterOvnCentralIfAbsent(db.OvnCentral{NodeName: "hv1", IpAddress: "10.0.0.1"})
		Expect(err).NotTo(HaveOccurred())
		Expect(registered).To(BeTrue())
		Expect(first.NodeName).To(Equal("hv1"))

		second, registered, err := d.RegisterOvnCentralIfAbsent(db.OvnCentral{NodeName: "hv2", IpAddress: "10.0.0.2"})
		Expect(err).NotTo(HaveOccurred())
		Expect(registered).To(BeFalse())
		Expect(second.NodeName).To(Equal("hv1"))

		got, err := d.GetOvnCentral()
		Expect(err).NotTo(HaveOccurred())
		Expect(*got).To(Equal(db.OvnCentral{NodeName: "hv1", IpAddress: "10.0.0.1"}))
	})
})
