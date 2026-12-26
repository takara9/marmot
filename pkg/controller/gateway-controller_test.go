package controller

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Describe 名は、make test-gateway の focus（InternetGateway コントローラー）に一致させている。
var _ = Describe("InternetGateway コントローラー 状態遷移・Ansible 設定", func() {
	var (
		database *db.Database
		ctrl     *gwController
	)

	BeforeEach(func() {
		database = newGatewayTestDatabase(GinkgoT())
		ctrl = &gwController{
			db:            database,
			marmot:        &marmotd.Marmot{NodeName: "hvc", Db: database},
			deletionDelay: 15 * time.Second,
		}
	})

	getGateway := func(id string) api.Gateway {
		GinkgoHelper()
		gateway, err := database.GetGatewayById(id)
		Expect(err).NotTo(HaveOccurred())
		return gateway
	}

	// setRunning は、ゲートウェイの管理サーバーを RUNNING にする。
	setRunning := func(serverID string) {
		GinkgoHelper()
		Expect(database.UpdateServerStatus(serverID, db.SERVER_RUNNING, "")).To(Succeed())
	}

	// backdateConfiguringSince は、SSH 待機の猶予時間が経過した状態を作る。
	backdateConfiguringSince := func(gatewayID string) {
		GinkgoHelper()
		err := ctrl.updateGatewayLabels(gatewayID, func(labels map[string]interface{}) {
			db.SetGatewayConfiguringSince(labels, time.Now().Add(-2*gatewaySSHReadinessTimeout))
		})
		Expect(err).NotTo(HaveOccurred())
	}

	// prepareGateway は、仮想ネットワーク、内部サーバー、ゲートウェイを作成して返す。
	prepareGateway := func(name, publicIP string) api.Gateway {
		GinkgoHelper()
		_ = mustCreateVirtualNetwork(GinkgoT(), database, "web-servers")
		mustCreateInternalServer(database, "server-10", "web-servers", "172.16.10.2")
		return mustCreateGateway(database, name, "web-servers", publicIP)
	}

	// toConfiguring は、PENDING から PROVISIONING を経て CONFIGURING になるまで進める。
	toConfiguring := func(created api.Gateway) (gatewayID, serverID string, configuring api.Gateway) {
		GinkgoHelper()
		gatewayID = api.GatewayID(created)
		ctrl.reconcileGatewayPending(created)
		afterPending := getGateway(gatewayID)
		serverID = gatewayManagedServerID(afterPending)
		setRunning(serverID)
		ctrl.reconcileGatewayProvisioning(afterPending)
		configuring = getGateway(gatewayID)
		return gatewayID, serverID, configuring
	}

	It("PENDING から ACTIVE まで、各 reconcile で状態が遷移する", func() {
		setupGatewayAnsibleTestHooks(func(playbookPath, gatewayAddress, privateKeyPath string) error {
			_, err := os.Stat(playbookPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.TrimSpace(gatewayAddress)).NotTo(BeEmpty())
			Expect(strings.TrimSpace(privateKeyPath)).NotTo(BeEmpty())
			return nil
		})
		createdGateway := prepareGateway("igw-unit", "192.168.1.110")
		gatewayID := api.GatewayID(createdGateway)

		ctrl.reconcileGatewayPending(createdGateway)
		afterPending := getGateway(gatewayID)
		Expect(afterPending.Status).NotTo(BeNil())
		Expect(afterPending.Status.StatusCode).To(Equal(db.GATEWAY_PROVISIONING))

		serverID := gatewayManagedServerID(afterPending)
		Expect(strings.TrimSpace(serverID)).NotTo(BeEmpty(), "管理サーバー ID が空")
		_, err := database.GetServerById(serverID)
		Expect(err).NotTo(HaveOccurred())
		setRunning(serverID)

		ctrl.reconcileGatewayProvisioning(getGateway(gatewayID))
		afterProvisioning := getGateway(gatewayID)
		Expect(afterProvisioning.Status).NotTo(BeNil())
		Expect(afterProvisioning.Status.StatusCode).To(Equal(db.GATEWAY_CONFIGURING))

		ctrl.reconcileGatewayConfiguring(afterProvisioning)
		afterConfiguring := getGateway(gatewayID)
		Expect(afterConfiguring.Status).NotTo(BeNil())
		Expect(afterConfiguring.Status.StatusCode).To(Equal(db.GATEWAY_ACTIVE))
		if afterConfiguring.Status.Message != nil {
			Expect(strings.TrimSpace(*afterConfiguring.Status.Message)).To(BeEmpty())
		}
	})

	It("制御ループを3回実行すると、作成から ACTIVE まで遷移する", func() {
		setupGatewayAnsibleTestHooks(func(playbookPath, gatewayAddress, privateKeyPath string) error {
			_, err := os.Stat(playbookPath)
			return err
		})
		createdGateway := prepareGateway("igw-int", "192.168.1.111")
		gatewayID := api.GatewayID(createdGateway)

		ctrl.gatewayControllerLoop()
		afterFirstLoop := getGateway(gatewayID)
		Expect(afterFirstLoop.Status).NotTo(BeNil())
		Expect(afterFirstLoop.Status.StatusCode).To(Equal(db.GATEWAY_PROVISIONING))

		serverID := gatewayManagedServerID(afterFirstLoop)
		Expect(strings.TrimSpace(serverID)).NotTo(BeEmpty(), "1回目のループ後に管理サーバー ID が空")
		setRunning(serverID)

		ctrl.gatewayControllerLoop()
		afterSecondLoop := getGateway(gatewayID)
		Expect(afterSecondLoop.Status).NotTo(BeNil())
		Expect(afterSecondLoop.Status.StatusCode).To(Equal(db.GATEWAY_CONFIGURING))

		ctrl.gatewayControllerLoop()
		afterThirdLoop := getGateway(gatewayID)
		Expect(afterThirdLoop.Status).NotTo(BeNil())
		Expect(afterThirdLoop.Status.StatusCode).To(Equal(db.GATEWAY_ACTIVE))
		if afterThirdLoop.Status.Message != nil {
			Expect(strings.TrimSpace(*afterThirdLoop.Status.Message)).To(BeEmpty())
		}
	})

	It("ansible の失敗が上限回数に達すると FAILED になる", func() {
		setupGatewayAnsibleTestHooks(func(playbookPath, gatewayAddress, privateKeyPath string) error {
			return fmt.Errorf("simulated ansible failure")
		})
		createdGateway := prepareGateway("igw-retry", "192.168.1.112")
		gatewayID, _, _ := toConfiguring(createdGateway)

		for i := 0; i < gatewayAnsibleMaxRetryCount; i++ {
			ctrl.reconcileGatewayConfiguring(getGateway(gatewayID))
		}

		failedGateway := getGateway(gatewayID)
		Expect(failedGateway.Status).NotTo(BeNil())
		Expect(failedGateway.Status.StatusCode).To(Equal(db.GATEWAY_FAILED))
		Expect(failedGateway.Metadata.Labels).NotTo(BeNil())
		Expect(db.GetGatewayAnsibleRetries(*failedGateway.Metadata.Labels)).To(Equal(gatewayAnsibleMaxRetryCount))
	})

	Context("SSH の到達性を待つとき", func() {
		var (
			playbookCalls int
			reachable     bool
		)

		BeforeEach(func() {
			playbookCalls = 0
			reachable = false
			setupGatewayAnsibleTestHooks(func(playbookPath, gatewayAddress, privateKeyPath string) error {
				playbookCalls++
				return nil
			})

			// このコンテキストでは SSH の到達性を個別に制御する
			oldProbe := isGatewaySSHReachable
			isGatewaySSHReachable = func(string) bool { return reachable }
			DeferCleanup(func() { isGatewaySSHReachable = oldProbe })
		})

		// SSH 未応答の間は ansibleRetries を消費せず CONFIGURING で待機し、
		// 待機時間の超過後は通常のリトライ経路へ移ることを確認する。
		It("SSH 未応答の間は CONFIGURING で待機し、タイムアウト後にリトライを数え、到達すると ACTIVE になる", func() {
			createdGateway := prepareGateway("igw-readiness", "192.168.1.120")
			gatewayID, _, afterProvisioning := toConfiguring(createdGateway)
			Expect(afterProvisioning.Status).NotTo(BeNil())
			Expect(afterProvisioning.Status.StatusCode).To(Equal(db.GATEWAY_CONFIGURING))

			// SSH が未応答の間は、ansible を実行せず、リトライも消費せずに CONFIGURING のまま待つ
			ctrl.reconcileGatewayConfiguring(afterProvisioning)
			afterFirstWait := getGateway(gatewayID)
			Expect(afterFirstWait.Status).NotTo(BeNil())
			Expect(afterFirstWait.Status.StatusCode).To(Equal(db.GATEWAY_CONFIGURING))
			Expect(playbookCalls).To(BeZero(), "SSH 未応答の間は ansible を実行しない")
			Expect(db.GetGatewayAnsibleRetries(*afterFirstWait.Metadata.Labels)).To(BeZero(), "SSH 待機中はリトライを消費しない")
			_, hasSince := db.GetGatewayConfiguringSince(*afterFirstWait.Metadata.Labels)
			Expect(hasSince).To(BeTrue(), "configuringSince ラベルが記録されていない")

			// 待機の猶予時間が経過した状態にする
			backdateConfiguringSince(gatewayID)
			ctrl.reconcileGatewayConfiguring(getGateway(gatewayID))
			afterTimeout := getGateway(gatewayID)
			Expect(playbookCalls).To(BeZero(), "タイムアウト後も ansible は実行しない")
			Expect(db.GetGatewayAnsibleRetries(*afterTimeout.Metadata.Labels)).To(Equal(1), "タイムアウト後は通常のリトライとして数える")
			Expect(afterTimeout.Status).NotTo(BeNil())
			Expect(afterTimeout.Status.StatusCode).To(Equal(db.GATEWAY_CONFIGURING))

			// SSH に到達できるようになったら、ansible を実行して ACTIVE になる
			reachable = true
			ctrl.reconcileGatewayConfiguring(afterTimeout)
			afterActive := getGateway(gatewayID)
			Expect(afterActive.Status).NotTo(BeNil())
			Expect(afterActive.Status.StatusCode).To(Equal(db.GATEWAY_ACTIVE))
			Expect(playbookCalls).To(Equal(1))
			if afterActive.Metadata.Labels != nil {
				_, hasSince := db.GetGatewayConfiguringSince(*afterActive.Metadata.Labels)
				Expect(hasSince).To(BeFalse(), "ACTIVE になったら configuringSince ラベルは消える")
			}
		})

		It("管理サーバーが再作成されたら、SSH 待機の計測をやり直す", func() {
			createdGateway := prepareGateway("igw-recreate", "192.168.1.121")
			gatewayID, oldServerID, afterProvisioning := toConfiguring(createdGateway)

			ctrl.reconcileGatewayConfiguring(afterProvisioning)
			afterFirstWait := getGateway(gatewayID)
			Expect(afterFirstWait.Status).NotTo(BeNil())
			Expect(afterFirstWait.Status.StatusCode).To(Equal(db.GATEWAY_CONFIGURING))
			_, hasSince := db.GetGatewayConfiguringSince(*afterFirstWait.Metadata.Labels)
			Expect(hasSince).To(BeTrue(), "管理サーバーの再作成前に configuringSince が記録されていない")
			backdateConfiguringSince(gatewayID)

			// 管理サーバーを削除して、置き換えのサーバーを作成する
			Expect(database.DeleteServerById(oldServerID)).To(Succeed())
			newServerID, err := ctrl.ensureGatewayServerEntry(afterFirstWait)
			Expect(err).NotTo(HaveOccurred())
			Expect(newServerID).NotTo(Equal(oldServerID), "管理サーバー ID が置き換わっていない")
			Expect(ctrl.ensureGatewayManagedServerLabel(gatewayID, newServerID)).To(Succeed())

			afterReassign := getGateway(gatewayID)
			if afterReassign.Metadata.Labels != nil {
				_, hasSince := db.GetGatewayConfiguringSince(*afterReassign.Metadata.Labels)
				Expect(hasSince).To(BeFalse(), "置き換えのサーバーを割り当てた後は configuringSince がクリアされたまま")
			}

			setRunning(newServerID)
			ctrl.reconcileGatewayConfiguring(afterReassign)
			afterReplacementWait := getGateway(gatewayID)
			Expect(afterReplacementWait.Status).NotTo(BeNil())
			Expect(afterReplacementWait.Status.StatusCode).To(Equal(db.GATEWAY_CONFIGURING))
			Expect(playbookCalls).To(BeZero(), "置き換えのサーバーに SSH 未到達の間は ansible を実行しない")
			Expect(db.GetGatewayAnsibleRetries(*afterReplacementWait.Metadata.Labels)).To(BeZero(), "置き換えのサーバーの SSH 待機中はリトライを消費しない")
			_, hasSince = db.GetGatewayConfiguringSince(*afterReplacementWait.Metadata.Labels)
			Expect(hasSince).To(BeTrue(), "置き換えのサーバーで configuringSince が再記録されていない")
		})
	})

	It("内部サーバーが存在しなくなったゲートウェイを削除する", func() {
		setupGatewayAnsibleTestHooks(func(playbookPath, gatewayAddress, privateKeyPath string) error {
			return nil
		})
		_ = mustCreateVirtualNetwork(GinkgoT(), database, "web-servers")
		internalServer := mustCreateInternalServer(database, "server-10", "web-servers", "172.16.10.2")
		createdGateway := mustCreateGateway(database, "igw-missing-target", "web-servers", "192.168.1.113")

		ctrl.reconcileGatewayPending(createdGateway)
		Expect(database.DeleteServerById(api.ServerID(internalServer))).To(Succeed())

		ctrl.gatewayControllerLoop()

		_, err := database.GetGatewayById(api.GatewayID(createdGateway))
		Expect(errors.Is(err, db.ErrNotFound)).To(BeTrue(), "GetGatewayById() error = %v, want ErrNotFound", err)
	})
})

var _ = Describe("InternetGateway コントローラー firstHostAddressFromCIDR", func() {
	It("IPv4 の CIDR から先頭のホストアドレスを返す", func() {
		got, err := firstHostAddressFromCIDR("172.16.30.0/24")
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal("172.16.30.1"))
	})

	It("IPv6 の CIDR は拒否する", func() {
		_, err := firstHostAddressFromCIDR("2001:db8::/64")
		Expect(err).To(HaveOccurred())
	})
})

// testingT は *testing.T と Ginkgo の GinkgoT() の両方を受け取れるテストヘルパー用の最小インターフェース。
type testingT interface {
	Helper()
	Fatalf(format string, args ...any)
	Skip(args ...any)
	Skipf(format string, args ...any)
	Cleanup(func())
}

func mustCreateVirtualNetwork(t testingT, database *db.Database, name string) api.VirtualNetwork {
	t.Helper()
	vnet, err := database.CreateVirtualNetwork(api.VirtualNetwork{
		ApiVersion: "v1",
		Kind:       "VirtualNetwork",
		Metadata: api.Metadata{
			Name: name,
		},
		Spec: api.VirtualNetworkSpec{},
	})
	if err != nil {
		t.Fatalf("CreateVirtualNetwork() failed: %v", err)
	}
	return vnet
}

func mustCreateGateway(database *db.Database, name, internalNetwork, publicIP string) api.Gateway {
	GinkgoHelper()
	gateway, err := database.CreateGateway(api.Gateway{
		ApiVersion: "v1",
		Kind:       "Gateway",
		Metadata: api.Metadata{
			Name:     name,
			NodeName: util.StringPtr("hvc"),
		},
		Spec: api.GatewaySpec{
			BindPublicIpAddress:    publicIP,
			InternalServerName:     "server-10",
			InternalVirtualNetwork: internalNetwork,
			ServerPorts:            []string{"80/tcp"},
		},
	})
	Expect(err).NotTo(HaveOccurred())
	Expect(strings.TrimSpace(api.GatewayID(gateway))).NotTo(BeEmpty(), "CreateGateway() returned empty gateway id")
	return gateway
}

func mustCreateInternalServer(database *db.Database, name, networkName, ipAddress string) api.Server {
	GinkgoHelper()
	server, err := database.MakeServerEntry(api.Server{
		ApiVersion: "v1",
		Kind:       "Server",
		Metadata: api.Metadata{
			Name:     name,
			NodeName: util.StringPtr("hvc"),
		},
		Spec: api.ServerSpec{
			NetworkInterface: &[]api.NetworkInterface{{
				Networkname: networkName,
				Address:     util.StringPtr(ipAddress),
			}},
		},
	})
	Expect(err).NotTo(HaveOccurred())
	Expect(database.UpdateServerStatus(api.ServerID(server), db.SERVER_RUNNING, "")).To(Succeed())
	return server
}

// setupGatewayAnsibleTestHooks は、ansible の実行、プレイブックの出力先、秘密鍵、SSH 到達性の確認を
// テスト用に差し替え、テスト終了時に元へ戻す。
func setupGatewayAnsibleTestHooks(runner func(playbookPath, gatewayAddress, privateKeyPath string) error) {
	GinkgoHelper()
	oldRunner := runGatewayPlaybook
	oldDir := gatewayPlaybookDir
	oldKey := gatewayPrivateKeyPath
	oldProbe := isGatewaySSHReachable

	tempDir := GinkgoT().TempDir()
	keyPath := filepath.Join(tempDir, "private.key")
	Expect(os.WriteFile(keyPath, []byte("dummy-private-key"), 0o600)).To(Succeed())

	runGatewayPlaybook = runner
	gatewayPlaybookDir = filepath.Join(tempDir, "playbooks")
	gatewayPrivateKeyPath = keyPath
	// SSH 到達性は「SSH の到達性を待つとき」のコンテキストで個別に検証するため、
	// 既存のシナリオでは常に到達済み扱いにしてゲートをバイパスする。
	isGatewaySSHReachable = func(string) bool { return true }

	DeferCleanup(func() {
		runGatewayPlaybook = oldRunner
		gatewayPlaybookDir = oldDir
		gatewayPrivateKeyPath = oldKey
		isGatewaySSHReachable = oldProbe
	})
}

func newGatewayTestDatabase(t testingT) *db.Database {
	t.Helper()
	endpoint := strings.TrimSpace(os.Getenv("MARMOT_TEST_ETCD_ENDPOINT"))
	if endpoint == "" {
		endpoint = startGatewayTestEtcdContainer(t)
	}

	database, err := db.NewDatabase(endpoint)
	if err != nil {
		t.Fatalf("NewDatabase(%q) failed: %v", endpoint, err)
	}
	t.Cleanup(func() {
		_ = database.Close()
	})

	return database
}

func startGatewayTestEtcdContainer(t testingT) string {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker command not found; set MARMOT_TEST_ETCD_ENDPOINT to run gateway controller tests without docker")
	}

	port := getFreeTCPPort(t)
	portMapping := fmt.Sprintf("%d:2379", port)
	cmd := exec.Command("docker", "run", "-d", "--rm", "-p", portMapping, "ghcr.io/takara9/etcd:3.6.5")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Skipf("failed to start etcd test container: %v, output=%s", err, strings.TrimSpace(string(out)))
	}
	containerID := strings.TrimSpace(string(out))
	if len(containerID) > 12 {
		containerID = containerID[:12]
	}
	t.Cleanup(func() {
		stopCmd := exec.Command("docker", "stop", containerID)
		_, _ = stopCmd.CombinedOutput()
	})

	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		database, err := db.NewDatabase(endpoint)
		if err == nil {
			_ = database.Close()
			return endpoint
		}
		time.Sleep(300 * time.Millisecond)
	}

	t.Fatalf("timed out waiting for etcd container at %s", endpoint)
	return ""
}

func getFreeTCPPort(t testingT) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen() failed while reserving test port: %v", err)
	}
	defer func() {
		_ = listener.Close()
	}()
	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address is not TCP")
	}
	return addr.Port
}
