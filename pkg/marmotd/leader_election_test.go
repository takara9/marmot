package marmotd_test

import (
	"context"
	"net"
	"os/exec"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/pkg/marmotd"
	etcd "go.etcd.io/etcd/client/v3"
)

var _ = Describe("LeaderElector", func() {
	const (
		electionKey = "/test/election/scheduler"
		ttlSeconds  = 2
	)

	var newClient func() *etcd.Client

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
			"--name", "leader-election-test", "--data-dir", GinkgoT().TempDir(),
			"--listen-client-urls", clientURL, "--advertise-client-urls", clientURL,
			"--listen-peer-urls", peerURL, "--initial-advertise-peer-urls", peerURL,
			"--initial-cluster", "leader-election-test="+peerURL,
			"--logger", "zap", "--log-level", "error")
		Expect(cmd.Start()).To(Succeed())
		DeferCleanup(func() {
			stop()
			_ = cmd.Wait()
		})

		newClient = func() *etcd.Client {
			cli, err := etcd.New(etcd.Config{Endpoints: []string{clientURL}, DialTimeout: time.Second})
			Expect(err).NotTo(HaveOccurred())
			return cli
		}
		probe := newClient()
		DeferCleanup(func() { _ = probe.Close() })
		Eventually(func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			defer cancel()
			_, err := probe.Get(ctx, "ready")
			return err
		}).WithTimeout(10 * time.Second).WithPolling(50 * time.Millisecond).Should(Succeed())
	})

	start := func(cli *etcd.Client, node string) *marmotd.LeaderElector {
		e, err := marmotd.NewLeaderElector(cli, node, electionKey, ttlSeconds)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(e.Stop)
		return e
	}

	It("elects exactly one leader and every node observes the same leader", func() {
		cli1, cli2 := newClient(), newClient()
		DeferCleanup(func() { _ = cli1.Close(); _ = cli2.Close() })
		e1 := start(cli1, "hv1")
		Eventually(e1.Leader).WithTimeout(10 * time.Second).Should(Equal("hv1"))
		e2 := start(cli2, "hv2")

		Eventually(e2.Leader).WithTimeout(10 * time.Second).Should(Equal("hv1"))
		Expect(e1.IsLeader()).To(BeTrue())
		Expect(e2.IsLeader()).To(BeFalse())
		Consistently(e1.Leader).WithTimeout(3 * time.Second).Should(Equal("hv1"))
	})

	It("hands leadership to another node immediately when the leader stops", func() {
		cli1, cli2 := newClient(), newClient()
		DeferCleanup(func() { _ = cli1.Close(); _ = cli2.Close() })
		e1 := start(cli1, "hv1")
		Eventually(e1.Leader).WithTimeout(10 * time.Second).Should(Equal("hv1"))
		e2 := start(cli2, "hv2")
		Eventually(e2.Leader).WithTimeout(10 * time.Second).Should(Equal("hv1"))

		e1.Stop()

		Eventually(e2.Leader).WithTimeout(2 * time.Second).Should(Equal("hv2"))
		Expect(e1.IsLeader()).To(BeFalse())
	})

	It("fails over after the leader loses its etcd connection and drops its own leadership", func() {
		cli1, cli2 := newClient(), newClient()
		DeferCleanup(func() { _ = cli2.Close() })
		e1 := start(cli1, "hv1")
		Eventually(e1.Leader).WithTimeout(10 * time.Second).Should(Equal("hv1"))
		e2 := start(cli2, "hv2")
		Eventually(e2.Leader).WithTimeout(10 * time.Second).Should(Equal("hv1"))

		Expect(cli1.Close()).To(Succeed())

		Eventually(e1.IsLeader).WithTimeout(10 * time.Second).Should(BeFalse())
		Eventually(e2.Leader).WithTimeout(15 * time.Second).Should(Equal("hv2"))
	})

	It("rejects an empty node name", func() {
		cli := newClient()
		DeferCleanup(func() { _ = cli.Close() })
		_, err := marmotd.NewLeaderElector(cli, " ", electionKey, ttlSeconds)
		Expect(err).To(HaveOccurred())
	})
})
