package controller

import (
	"errors"
	"os"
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

var _ = Describe("ApplicationLoadBalancer コントローラー", func() {
	var (
		database *db.Database
		ctrl     *albController
	)

	BeforeEach(func() {
		database = newGatewayTestDatabase(GinkgoT())
		ctrl = &albController{
			db:            database,
			marmot:        &marmotd.Marmot{NodeName: "hvc", Db: database},
			deletionDelay: 15 * time.Second,
		}
	})

	// 指定した ID のロードバランサーを取得して返す。
	getLoadBalancer := func(lbID string) api.ApplicationLoadBalancer {
		GinkgoHelper()
		lb, err := database.GetLoadBalancerById(lbID)
		Expect(err).NotTo(HaveOccurred())
		return lb
	}

	// ロードバランサーが期待するステータスコードであることを検証する。
	expectStatus := func(lb api.ApplicationLoadBalancer, want int) {
		GinkgoHelper()
		Expect(lb.Status).NotTo(BeNil())
		Expect(lb.Status.StatusCode).To(Equal(want))
	}

	// Pending → Provisioning の reconcile を実行し、管理対象サーバーを RUNNING にして
	// Configuring 状態のロードバランサーを返す。
	reconcileToConfiguring := func(created api.ApplicationLoadBalancer) api.ApplicationLoadBalancer {
		GinkgoHelper()
		lbID := api.LoadBalancerID(created)
		ctrl.reconcileApplicationLoadBalancerPending(created)
		afterPending := getLoadBalancer(lbID)
		serverID := applicationLoadBalancerManagedServerID(afterPending)
		Expect(database.UpdateServerStatus(serverID, db.SERVER_RUNNING, "")).To(Succeed())
		ctrl.reconcileApplicationLoadBalancerProvisioning(afterPending)
		return getLoadBalancer(lbID)
	}

	// 現在のバックエンドから期待される desired 構成ハッシュを計算する。
	calcDesiredHash := func(lb api.ApplicationLoadBalancer) string {
		GinkgoHelper()
		listenerBackends, err := ctrl.resolveApplicationLoadBalancerListenerBackends(lb)
		Expect(err).NotTo(HaveOccurred())
		hash, err := desiredApplicationLoadBalancerConfigHash(lb, listenerBackends)
		Expect(err).NotTo(HaveOccurred())
		return hash
	}

	Describe("状態遷移", func() {
		It("Pending から Active まで遷移する", func() {
			var desiredHash string
			setupApplicationLoadBalancerAnsibleTestHooks(func(playbookPath, targetAddress, privateKeyPath string) error {
				if _, err := os.Stat(playbookPath); err != nil {
					return err
				}
				Expect(strings.TrimSpace(targetAddress)).NotTo(BeEmpty())
				Expect(strings.TrimSpace(privateKeyPath)).NotTo(BeEmpty())
				return nil
			}, func(targetAddress, privateKeyPath string) (applicationLoadBalancerAgentState, error) {
				return applicationLoadBalancerAgentState{LastAppliedHash: desiredHash, LastAppliedAt: time.Now().UTC().Add(time.Hour)}, nil
			})

			_ = mustCreateVirtualNetwork(GinkgoT(), database, "web-servers")
			mustCreateLoadBalancerBackendServer(database, "web-a", "web-servers", "172.16.10.11")
			created := mustCreateLoadBalancer(database, "lb-unit", "web-servers", "192.168.1.120")
			lbID := api.LoadBalancerID(created)

			ctrl.reconcileApplicationLoadBalancerPending(created)
			afterPending := getLoadBalancer(lbID)
			expectStatus(afterPending, db.LOAD_BALANCER_PROVISIONING)

			serverID := applicationLoadBalancerManagedServerID(afterPending)
			Expect(serverID).NotTo(BeEmpty())
			_, err := database.GetServerById(serverID)
			Expect(err).NotTo(HaveOccurred())
			Expect(database.UpdateServerStatus(serverID, db.SERVER_RUNNING, "")).To(Succeed())

			ctrl.reconcileApplicationLoadBalancerProvisioning(getLoadBalancer(lbID))
			afterProvisioning := getLoadBalancer(lbID)
			expectStatus(afterProvisioning, db.LOAD_BALANCER_CONFIGURING)

			desiredHash = calcDesiredHash(afterProvisioning)
			ctrl.reconcileApplicationLoadBalancerConfiguring(afterProvisioning)
			expectStatus(getLoadBalancer(lbID), db.LOAD_BALANCER_ACTIVE)
		})

		It("エージェントの適用完了を待つ間は Configuring のままで、適用済みハッシュは空である", func() {
			setupApplicationLoadBalancerAnsibleTestHooks(func(playbookPath, targetAddress, privateKeyPath string) error {
				return nil
			}, func(targetAddress, privateKeyPath string) (applicationLoadBalancerAgentState, error) {
				return applicationLoadBalancerAgentState{}, nil
			})

			_ = mustCreateVirtualNetwork(GinkgoT(), database, "web-servers")
			mustCreateLoadBalancerBackendServer(database, "web-a", "web-servers", "172.16.10.11")
			created := mustCreateLoadBalancer(database, "lb-wait", "web-servers", "192.168.1.124")
			lbID := api.LoadBalancerID(created)

			ctrl.reconcileApplicationLoadBalancerConfiguring(reconcileToConfiguring(created))

			afterConfiguring := getLoadBalancer(lbID)
			expectStatus(afterConfiguring, db.LOAD_BALANCER_CONFIGURING)
			// エージェントが適用を確認するまで applied は空、プレイブック配備後なので staged は設定済み。
			Expect(applicationLoadBalancerAppliedConfigHash(afterConfiguring)).To(BeEmpty())
			Expect(applicationLoadBalancerStagedConfigHash(afterConfiguring)).NotTo(BeEmpty())
		})

		It("エージェントの適用結果が古い場合は Configuring のままである", func() {
			var desiredHash string
			setupApplicationLoadBalancerAnsibleTestHooks(func(playbookPath, targetAddress, privateKeyPath string) error {
				return nil
			}, func(targetAddress, privateKeyPath string) (applicationLoadBalancerAgentState, error) {
				return applicationLoadBalancerAgentState{LastAppliedHash: desiredHash, LastAppliedAt: time.Time{}}, nil
			})

			_ = mustCreateVirtualNetwork(GinkgoT(), database, "web-servers")
			mustCreateLoadBalancerBackendServer(database, "web-a", "web-servers", "172.16.10.11")
			created := mustCreateLoadBalancer(database, "lb-stale", "web-servers", "192.168.1.125")
			lbID := api.LoadBalancerID(created)

			configuring := reconcileToConfiguring(created)
			desiredHash = calcDesiredHash(configuring)
			ctrl.reconcileApplicationLoadBalancerConfiguring(configuring)

			expectStatus(getLoadBalancer(lbID), db.LOAD_BALANCER_CONFIGURING)
		})

		It("エージェント状態の読み取り失敗が上限に達すると Degraded になる", func() {
			setupApplicationLoadBalancerAnsibleTestHooks(func(playbookPath, targetAddress, privateKeyPath string) error {
				return nil
			}, func(targetAddress, privateKeyPath string) (applicationLoadBalancerAgentState, error) {
				return applicationLoadBalancerAgentState{}, errors.New("agent state read failed")
			})

			_ = mustCreateVirtualNetwork(GinkgoT(), database, "web-servers")
			mustCreateLoadBalancerBackendServer(database, "web-a", "web-servers", "172.16.10.11")
			created := mustCreateLoadBalancer(database, "lb-agent-failure", "web-servers", "192.168.1.126")
			lbID := api.LoadBalancerID(created)

			reconcileToConfiguring(created)
			for i := 0; i < applicationLoadBalancerAgentStateReadMaxFailures; i++ {
				ctrl.reconcileApplicationLoadBalancerConfiguring(getLoadBalancer(lbID))
			}

			after := getLoadBalancer(lbID)
			expectStatus(after, db.LOAD_BALANCER_DEGRADED)
			Expect(after.Metadata.Labels).NotTo(BeNil())
			Expect(db.GetLoadBalancerAgentStateReadFailures(*after.Metadata.Labels)).To(Equal(applicationLoadBalancerAgentStateReadMaxFailures))
		})

		It("エージェント状態の読み取りが連続成功すると Degraded から Active に復帰する", func() {
			var failReads bool
			var desiredHash string
			setupApplicationLoadBalancerAnsibleTestHooks(func(playbookPath, targetAddress, privateKeyPath string) error {
				return nil
			}, func(targetAddress, privateKeyPath string) (applicationLoadBalancerAgentState, error) {
				if failReads {
					return applicationLoadBalancerAgentState{}, errors.New("agent state read failed")
				}
				return applicationLoadBalancerAgentState{LastAppliedHash: desiredHash, LastAppliedAt: time.Now().UTC().Add(time.Hour)}, nil
			})

			_ = mustCreateVirtualNetwork(GinkgoT(), database, "web-servers")
			mustCreateLoadBalancerBackendServer(database, "web-a", "web-servers", "172.16.10.11")
			created := mustCreateLoadBalancer(database, "lb-recover", "web-servers", "192.168.1.127")
			lbID := api.LoadBalancerID(created)

			configuring := reconcileToConfiguring(created)
			desiredHash = calcDesiredHash(configuring)
			ctrl.reconcileApplicationLoadBalancerConfiguring(configuring)
			expectStatus(getLoadBalancer(lbID), db.LOAD_BALANCER_ACTIVE)

			// 読み取り失敗を上限回数まで繰り返して Degraded にする。
			failReads = true
			for i := 0; i < applicationLoadBalancerAgentStateReadMaxFailures; i++ {
				ctrl.reconcileApplicationLoadBalancerActive(getLoadBalancer(lbID))
			}
			expectStatus(getLoadBalancer(lbID), db.LOAD_BALANCER_DEGRADED)

			// 復帰には連続成功が必要なため、1 回目の成功ではまだ Degraded のままである。
			failReads = false
			ctrl.reconcileApplicationLoadBalancerActive(getLoadBalancer(lbID))
			expectStatus(getLoadBalancer(lbID), db.LOAD_BALANCER_DEGRADED)

			ctrl.reconcileApplicationLoadBalancerActive(getLoadBalancer(lbID))
			expectStatus(getLoadBalancer(lbID), db.LOAD_BALANCER_ACTIVE)
		})

		It("バックエンドが一致すると Degraded から Configuring に戻る", func() {
			setupApplicationLoadBalancerAnsibleTestHooks(func(playbookPath, targetAddress, privateKeyPath string) error {
				return nil
			}, func(targetAddress, privateKeyPath string) (applicationLoadBalancerAgentState, error) {
				return applicationLoadBalancerAgentState{}, nil
			})

			_ = mustCreateVirtualNetwork(GinkgoT(), database, "web-servers")
			created := mustCreateLoadBalancer(database, "lb-degraded", "web-servers", "192.168.1.122")
			lbID := api.LoadBalancerID(created)

			// バックエンドが存在しない状態では Degraded になる。
			ctrl.reconcileApplicationLoadBalancerConfiguring(reconcileToConfiguring(created))
			degraded := getLoadBalancer(lbID)
			expectStatus(degraded, db.LOAD_BALANCER_DEGRADED)

			mustCreateLoadBalancerBackendServer(database, "web-a", "web-servers", "172.16.10.11")
			ctrl.reconcileApplicationLoadBalancerActive(degraded)

			expectStatus(getLoadBalancer(lbID), db.LOAD_BALANCER_CONFIGURING)
		})
	})

	Describe("削除", func() {
		It("Deleting フェーズでロードバランサーと desired 構成ファイルを削除する", func() {
			setupApplicationLoadBalancerAnsibleTestHooks(func(playbookPath, targetAddress, privateKeyPath string) error {
				return nil
			}, func(targetAddress, privateKeyPath string) (applicationLoadBalancerAgentState, error) {
				return applicationLoadBalancerAgentState{}, nil
			})

			_ = mustCreateVirtualNetwork(GinkgoT(), database, "web-servers")
			mustCreateLoadBalancerBackendServer(database, "web-a", "web-servers", "172.16.10.11")
			created := mustCreateLoadBalancer(database, "lb-del", "web-servers", "192.168.1.121")
			ctrl.reconcileApplicationLoadBalancerPending(created)

			lbID := api.LoadBalancerID(created)
			serverID := applicationLoadBalancerManagedServerID(getLoadBalancer(lbID))
			Expect(serverID).NotTo(BeEmpty())

			desiredConfigPath := applicationLoadBalancerDesiredConfigPath(lbID)
			Expect(os.MkdirAll(filepath.Dir(desiredConfigPath), 0o755)).To(Succeed())
			Expect(os.WriteFile(desiredConfigPath, []byte("dummy"), 0o644)).To(Succeed())

			Expect(database.SetDeleteTimestampLoadBalancer(lbID)).To(Succeed())

			// 管理対象サーバーが残っている間は、ロードバランサーは削除されない。
			ctrl.reconcileApplicationLoadBalancerDeleting(getLoadBalancer(lbID))
			Expect(database.DeleteServerById(serverID)).To(Succeed())

			// サーバーが消えた後の reconcile で、ロードバランサーと構成ファイルが削除される。
			ctrl.reconcileApplicationLoadBalancerDeleting(getLoadBalancer(lbID))

			_, err := database.GetLoadBalancerById(lbID)
			Expect(errors.Is(err, db.ErrNotFound)).To(BeTrue(), "GetLoadBalancerById() error = %v, want ErrNotFound", err)
			_, err = os.Stat(desiredConfigPath)
			Expect(errors.Is(err, os.ErrNotExist)).To(BeTrue(), "desired config file still exists after delete reconcile: %v", err)
		})
	})

	Describe("buildApplicationLoadBalancerServerSpec", func() {
		// IP ネットワーク付きの仮想ネットワークを作成する。
		createNetworkWithIpNetwork := func(name, cidr string) {
			GinkgoHelper()
			vnet, err := database.CreateVirtualNetwork(api.VirtualNetwork{
				ApiVersion: "v1",
				Kind:       "VirtualNetwork",
				Metadata:   api.Metadata{Name: name},
				Spec:       api.VirtualNetworkSpec{IPNetworkAddress: util.StringPtr(cidr)},
			})
			Expect(err).NotTo(HaveOccurred())
			ipNetID, err := database.CreateIpNetwork(api.VirtualNetworkID(vnet), &api.IPNetwork{AddressMaskLen: util.StringPtr(cidr)})
			Expect(err).NotTo(HaveOccurred())
			vnet.Spec.IpNetworkId = util.StringPtr(ipNetID)
			Expect(database.UpdateVirtualNetworkById(api.VirtualNetworkID(vnet), vnet)).To(Succeed())
		}

		// IP ネットワークを持たない内部用の仮想ネットワークを作成する。
		createInternalNetwork := func(name, cidr string) {
			GinkgoHelper()
			_, err := database.CreateVirtualNetwork(api.VirtualNetwork{
				ApiVersion: "v1",
				Kind:       "VirtualNetwork",
				Metadata:   api.Metadata{Name: name},
				Spec:       api.VirtualNetworkSpec{IPNetworkAddress: util.StringPtr(cidr)},
			})
			Expect(err).NotTo(HaveOccurred())
		}

		It("リソースの nodeName を VM にコピーせず、スケジューラーに配置を任せる", func() {
			server, err := ctrl.buildApplicationLoadBalancerServerSpec(api.ApplicationLoadBalancer{
				Metadata: api.Metadata{Name: "alb-web", NodeName: util.StringPtr("hvc")},
				Spec: api.ApplicationLoadBalancerSpec{
					BindPublicIpAddress:    "192.168.1.10",
					InternalVirtualNetwork: "missing-net",
				},
			}, "lb-alb-web")
			Expect(err).NotTo(HaveOccurred())
			Expect(server.Metadata.NodeName).To(BeNil())
		})

		It("パブリック NIC にネットワークのゲートウェイをデフォルトルートとして設定する", func() {
			createNetworkWithIpNetwork("host-bridge", "10.10.0.0/24")
			createInternalNetwork("app-net", "172.16.9.0/24")

			lb := api.ApplicationLoadBalancer{
				ApiVersion: "v1",
				Kind:       "ApplicationLoadBalancer",
				Metadata:   api.Metadata{Name: "alb-web"},
				Spec: api.ApplicationLoadBalancerSpec{
					BindPublicIpAddress:    "10.10.0.70",
					InternalVirtualNetwork: "app-net",
				},
			}

			serverSpec, err := ctrl.buildApplicationLoadBalancerServerSpec(lb, "lb-alb-web")
			Expect(err).NotTo(HaveOccurred())
			Expect(serverSpec.Spec.NetworkInterface).NotTo(BeNil())
			Expect(*serverSpec.Spec.NetworkInterface).NotTo(BeEmpty())

			publicNIC := (*serverSpec.Spec.NetworkInterface)[0]
			Expect(publicNIC.Routes).NotTo(BeNil())
			Expect(*publicNIC.Routes).NotTo(BeEmpty())
			route := (*publicNIC.Routes)[0]
			Expect(route.To).NotTo(BeNil())
			Expect(strings.TrimSpace(*route.To)).To(Equal("default"))
			Expect(route.Via).NotTo(BeNil())
			Expect(strings.TrimSpace(*route.Via)).To(Equal("10.10.0.1"))
		})

		It("カスタムのパブリックネットワークとルートを指定した場合はそれを使う", func() {
			createNetworkWithIpNetwork("pub-net", "10.10.0.0/24")
			createInternalNetwork("app-net", "172.16.9.0/24")

			to := "default"
			via := "10.10.0.254"
			pubNetName := "pub-net"
			lb := api.ApplicationLoadBalancer{
				ApiVersion: "v1",
				Kind:       "ApplicationLoadBalancer",
				Metadata:   api.Metadata{Name: "alb-web"},
				Spec: api.ApplicationLoadBalancerSpec{
					BindPublicNetworkName:  &pubNetName,
					BindPublicIpAddress:    "10.10.0.70/24",
					Routes:                 &[]api.Route{{To: &to, Via: &via}},
					InternalVirtualNetwork: "app-net",
				},
			}

			serverSpec, err := ctrl.buildApplicationLoadBalancerServerSpec(lb, "lb-alb-web")
			Expect(err).NotTo(HaveOccurred())

			publicNIC := (*serverSpec.Spec.NetworkInterface)[0]
			Expect(publicNIC.Networkname).To(Equal("pub-net"))
			Expect(publicNIC.Address).NotTo(BeNil())
			Expect(strings.TrimSpace(*publicNIC.Address)).To(Equal("10.10.0.70"))
			Expect(publicNIC.Netmasklen).NotTo(BeNil())
			Expect(*publicNIC.Netmasklen).To(Equal(24))
			Expect(publicNIC.Routes).NotTo(BeNil())
			Expect(*publicNIC.Routes).To(HaveLen(1))
			Expect(strings.TrimSpace(util.OrDefault((*publicNIC.Routes)[0].Via, ""))).To(Equal(via))
		})
	})
})

var _ = Describe("applicationLoadBalancerAgentApplyResultIsStale", func() {
	stagedAt := time.Date(2026, 6, 25, 10, 0, 0, 0, time.UTC)

	It("ずれが 3 秒未満なら古い結果とみなさない", func() {
		lastAppliedAt := stagedAt.Add(-2999 * time.Millisecond)
		Expect(applicationLoadBalancerAgentApplyResultIsStale(lastAppliedAt, stagedAt)).To(BeFalse())
	})

	It("ずれが 3 秒以上なら古い結果とみなす", func() {
		lastAppliedAt := stagedAt.Add(-3 * time.Second)
		Expect(applicationLoadBalancerAgentApplyResultIsStale(lastAppliedAt, stagedAt)).To(BeTrue())
	})
})

var _ = Describe("applicationLoadBalancerControllerSettingsFromEnv", func() {
	It("環境変数から設定値を読み込む", func() {
		oldInterval := applicationLoadBalancerControllerInterval
		oldMaxFailures := applicationLoadBalancerAgentStateReadMaxFailures
		oldRecovery := applicationLoadBalancerAgentStateRecoverySuccessRequired
		DeferCleanup(func() {
			applicationLoadBalancerControllerInterval = oldInterval
			applicationLoadBalancerAgentStateReadMaxFailures = oldMaxFailures
			applicationLoadBalancerAgentStateRecoverySuccessRequired = oldRecovery
		})

		GinkgoT().Setenv("MARMOT_LB_CONTROLLER_INTERVAL_SECONDS", "9")
		GinkgoT().Setenv("MARMOT_LB_AGENT_STATE_READ_MAX_FAILURES", "5")
		GinkgoT().Setenv("MARMOT_LB_AGENT_RECOVERY_SUCCESS_REQUIRED", "4")

		applicationLoadBalancerControllerSettingsFromEnv()

		Expect(applicationLoadBalancerControllerInterval).To(Equal(9 * time.Second))
		Expect(applicationLoadBalancerAgentStateReadMaxFailures).To(Equal(5))
		Expect(applicationLoadBalancerAgentStateRecoverySuccessRequired).To(Equal(4))
	})
})

func mustCreateLoadBalancer(database *db.Database, name, internalNetwork, publicIP string) api.ApplicationLoadBalancer {
	GinkgoHelper()
	item, err := database.CreateLoadBalancer(api.ApplicationLoadBalancer{
		ApiVersion: "v1",
		Kind:       "ApplicationLoadBalancer",
		Metadata: api.Metadata{
			Name:     name,
			NodeName: util.StringPtr("hvc"),
		},
		Spec: api.ApplicationLoadBalancerSpec{
			BindPublicIpAddress:    publicIP,
			InternalVirtualNetwork: internalNetwork,
			RemoteCIDR:             "0.0.0.0/0",
			Listeners: []api.ApplicationLoadBalancerListener{{
				Name:        "http",
				Protocol:    "HTTP",
				VipPort:     80,
				BackendPort: 8080,
				BackendSelector: api.ApplicationLoadBalancerLabelSelector{
					MatchLabels: map[string]string{"app": "web"},
				},
				LoadBalancingAlgorithm: "roundrobin",
			}},
		},
	})
	Expect(err).NotTo(HaveOccurred())
	Expect(api.LoadBalancerID(item)).NotTo(BeEmpty())
	return item
}

func mustCreateLoadBalancerBackendServer(database *db.Database, name, networkName, ipAddress string) api.Server {
	GinkgoHelper()
	labels := map[string]interface{}{"app": "web"}
	server, err := database.MakeServerEntry(api.Server{
		ApiVersion: "v1",
		Kind:       "Server",
		Metadata: api.Metadata{
			Name:     name,
			NodeName: util.StringPtr("hvc"),
			Labels:   &labels,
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

// setupApplicationLoadBalancerAnsibleTestHooks は ansible 実行とエージェント状態取得をテスト用に差し替え、
// スペック終了時に元へ戻す。
func setupApplicationLoadBalancerAnsibleTestHooks(runner func(playbookPath, targetAddress, privateKeyPath string) error, stateReader func(targetAddress, privateKeyPath string) (applicationLoadBalancerAgentState, error)) {
	GinkgoHelper()
	oldRunner := runApplicationLoadBalancerPlaybook
	oldDir := applicationLoadBalancerPlaybookDir
	oldDesiredDir := applicationLoadBalancerDesiredDir
	oldKey := applicationLoadBalancerPrivateKeyPath
	oldStateReader := readApplicationLoadBalancerAgentState
	oldDesiredHashReader := readApplicationLoadBalancerDesiredConfigHash

	tempDir := GinkgoT().TempDir()
	keyPath := filepath.Join(tempDir, "private.key")
	Expect(os.WriteFile(keyPath, []byte("dummy-private-key"), 0o600)).To(Succeed())

	runApplicationLoadBalancerPlaybook = runner
	applicationLoadBalancerPlaybookDir = filepath.Join(tempDir, "playbooks")
	applicationLoadBalancerDesiredDir = filepath.Join(tempDir, "desired-configs")
	applicationLoadBalancerPrivateKeyPath = keyPath
	readApplicationLoadBalancerAgentState = stateReader
	readApplicationLoadBalancerDesiredConfigHash = func(targetAddress, privateKeyPath, desiredConfigPath string) (string, error) {
		return fileSHA256Hex(desiredConfigPath)
	}

	DeferCleanup(func() {
		runApplicationLoadBalancerPlaybook = oldRunner
		applicationLoadBalancerPlaybookDir = oldDir
		applicationLoadBalancerDesiredDir = oldDesiredDir
		applicationLoadBalancerPrivateKeyPath = oldKey
		readApplicationLoadBalancerAgentState = oldStateReader
		readApplicationLoadBalancerDesiredConfigHash = oldDesiredHashReader
	})
}
