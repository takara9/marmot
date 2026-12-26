package controller

import (
	"strings"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// createKubernetesEngineTestNodeServer は、KubernetesEngine のノードとしてラベル付けしたサーバーのエントリを作成する。
func createKubernetesEngineTestNodeServer(database *db.Database, ke api.KubernetesEngine, index int) api.Server {
	GinkgoHelper()
	id := api.KubernetesEngineID(ke)
	labels := map[string]interface{}{
		kubernetesEngineNodeLabelOwner: id,
		kubernetesEngineNodeLabelRole:  kubernetesEngineNodeRoleValue,
	}
	server, err := database.MakeServerEntry(api.Server{
		Metadata: api.Metadata{Name: kubernetesEngineNodeName(ke, index), Labels: &labels},
	})
	Expect(err).NotTo(HaveOccurred())
	return server
}

var _ = Describe("isKubernetesEngineInGracePeriod", func() {
	DescribeTable("削除の猶予期間内かどうかを判定する",
		func(build func() api.KubernetesEngine, want bool) {
			Expect(isKubernetesEngineInGracePeriod(build())).To(Equal(want))
		},
		Entry("ステータスがなければ、猶予期間内ではない",
			func() api.KubernetesEngine { return api.KubernetesEngine{} }, false),
		Entry("DeletionTimeStamp が nil なら、猶予期間内ではない",
			func() api.KubernetesEngine {
				return api.KubernetesEngine{Status: &api.Status{StatusCode: db.KUBERNETES_ENGINE_RUNNING}}
			}, false),
		Entry("タイムスタンプが猶予時間内なら、猶予期間内でありレコードを保持する",
			func() api.KubernetesEngine {
				withinDelay := time.Now().Add(-5 * time.Second)
				return api.KubernetesEngine{Status: &api.Status{
					StatusCode:        db.KUBERNETES_ENGINE_DELETING,
					DeletionTimeStamp: &withinDelay,
				}}
			}, true),
		Entry("タイムスタンプが猶予時間を過ぎていれば、猶予期間は終了し、レコードを物理削除してよい",
			func() api.KubernetesEngine {
				expiredDelay := time.Now().Add(-(KUBERNETES_ENGINE_DELETION_DELAY + time.Second))
				return api.KubernetesEngine{Status: &api.Status{
					StatusCode:        db.KUBERNETES_ENGINE_DELETING,
					DeletionTimeStamp: &expiredDelay,
				}}
			}, false),
	)
})

var _ = Describe("KubernetesEngine コントローラー reconcile", func() {
	var (
		database *db.Database
		ctrl     *kubernetesEngineController
	)

	BeforeEach(func() {
		database = newGatewayTestDatabase(GinkgoT())
		ctrl = &kubernetesEngineController{db: database, mkeConf: &marmotd.MKEConfig{}, etcdURL: "http://127.0.0.1:2379"}
	})

	// createEngine は、指定したバージョンとノード数の KubernetesEngine を作成する。
	createEngine := func(name, version string, nodes int) api.KubernetesEngine {
		GinkgoHelper()
		ke, err := database.CreateKubernetesEngine(api.KubernetesEngine{
			ApiVersion: "v1",
			Kind:       "KubernetesEngine",
			Metadata:   api.Metadata{Name: name},
			Spec:       api.KubernetesEngineSpec{Version: version, Nodes: nodes},
		})
		Expect(err).NotTo(HaveOccurred())
		return ke
	}

	setControlPlane := func(id, resolvedVersion string) {
		GinkgoHelper()
		Expect(database.UpdateKubernetesEngineControlPlaneStatus(id, "172.16.1.2", "172.16.1.3", 26443, resolvedVersion)).To(Succeed())
	}

	setStatus := func(id string, code int) {
		GinkgoHelper()
		Expect(database.UpdateKubernetesEngineStatusWithMessage(id, code, "")).To(Succeed())
	}

	setSpec := func(id, version string, nodes int) {
		GinkgoHelper()
		Expect(database.UpdateKubernetesEngineSpec(id, api.KubernetesEngineSpec{Version: version, Nodes: nodes})).To(Succeed())
	}

	getEngine := func(id string) api.KubernetesEngine {
		GinkgoHelper()
		ke, err := database.GetKubernetesEngineById(id)
		Expect(err).NotTo(HaveOccurred())
		return ke
	}

	expectStatus := func(id string, want int) {
		GinkgoHelper()
		updated := getEngine(id)
		Expect(updated.Status).NotTo(BeNil())
		Expect(updated.Status.StatusCode).To(Equal(want))
	}

	Describe("PROVISIONING", func() {
		It("コントロールプレーンとノードの準備が整えば、RUNNING に遷移する", func() {
			ke := createEngine("demo-ready", "1.36", 1)
			id := api.KubernetesEngineID(ke)
			setStatus(id, db.KUBERNETES_ENGINE_PROVISIONING)
			ke = getEngine(id)

			oldControlPlane := provisionKubernetesEngineControlPlane
			oldNodes := provisionKubernetesEngineNodes
			DeferCleanup(func() {
				provisionKubernetesEngineControlPlane = oldControlPlane
				provisionKubernetesEngineNodes = oldNodes
			})
			provisionKubernetesEngineControlPlane = func(database *db.Database, _ *marmotd.MKEConfig, _ string, current api.KubernetesEngine) error {
				return database.UpdateKubernetesEngineControlPlaneStatus(api.KubernetesEngineID(current), "172.16.1.2", "172.16.1.3", 26443, "v1.36.2")
			}
			provisionKubernetesEngineNodes = func(_ *db.Database, _ *marmotd.MKEConfig, current api.KubernetesEngine) (bool, error) {
				// コントロールプレーンの準備結果が、ノードの準備に反映されていること
				Expect(current.Status).NotTo(BeNil())
				Expect(current.Status.ControlPlaneIpAddress).NotTo(BeNil(), "ノードの準備が古いコントロールプレーンの状態を受け取っている")
				return true, nil
			}

			ctrl.reconcileKubernetesEngineProvisioning(ke)

			expectStatus(id, db.KUBERNETES_ENGINE_RUNNING)
		})
	})

	Describe("RUNNING のスケールアウト", func() {
		var (
			id string
			ke api.KubernetesEngine
		)

		// ノード数を1から2に増やした RUNNING のクラスターを用意する
		prepareScaleOut := func(name string) {
			GinkgoHelper()
			ke = createEngine(name, "1.36", 1)
			id = api.KubernetesEngineID(ke)
			setControlPlane(id, "v1.36.2")
			setStatus(id, db.KUBERNETES_ENGINE_RUNNING)
			setSpec(id, "1.36", 2)
			ke = getEngine(id)
		}

		It("ノード数が増えて、ノードの準備が完了すれば RUNNING のままになる", func() {
			prepareScaleOut("demo-scale-out")
			oldNodes := provisionKubernetesEngineNodes
			DeferCleanup(func() { provisionKubernetesEngineNodes = oldNodes })
			provisionKubernetesEngineNodes = func(_ *db.Database, _ *marmotd.MKEConfig, _ api.KubernetesEngine) (bool, error) {
				return true, nil
			}

			ctrl.reconcileKubernetesEngineRunning(ke)

			expectStatus(id, db.KUBERNETES_ENGINE_RUNNING)
		})

		It("ノードの準備が完了するまでは SCALING_OUT のままになる", func() {
			prepareScaleOut("demo-scale-out-pending")
			oldNodes := provisionKubernetesEngineNodes
			DeferCleanup(func() { provisionKubernetesEngineNodes = oldNodes })
			provisionKubernetesEngineNodes = func(_ *db.Database, _ *marmotd.MKEConfig, _ api.KubernetesEngine) (bool, error) {
				return false, nil
			}

			ctrl.reconcileKubernetesEngineRunning(ke)

			expectStatus(id, db.KUBERNETES_ENGINE_SCALING_OUT)
		})
	})

	Describe("RUNNING のスケールイン", func() {
		It("ノード数が減ったら、最大インデックスのノードを drain して削除対象にし、SCALING_IN に遷移する", func() {
			ke := createEngine("demo-scale-in", "1.36", 2)
			id := api.KubernetesEngineID(ke)
			createKubernetesEngineTestNodeServer(database, ke, 0)
			secondNode := createKubernetesEngineTestNodeServer(database, ke, 1)

			setControlPlane(id, "v1.36.2")
			setStatus(id, db.KUBERNETES_ENGINE_RUNNING)
			setSpec(id, "1.36", 1)
			ke = getEngine(id)

			oldDrain := drainAndDeleteKubernetesEngineNode
			DeferCleanup(func() { drainAndDeleteKubernetesEngineNode = oldDrain })
			var drainedNode string
			drainAndDeleteKubernetesEngineNode = func(_ api.KubernetesEngine, nodeName string) error {
				drainedNode = nodeName
				return nil
			}

			ctrl.reconcileKubernetesEngineRunning(ke)

			Expect(drainedNode).To(Equal(kubernetesEngineNodeName(ke, 1)), "最大インデックスのノードから先に drain する")
			updatedServer, err := database.GetServerById(api.ServerID(secondNode))
			Expect(err).NotTo(HaveOccurred())
			Expect(updatedServer.Status).NotTo(BeNil())
			Expect(updatedServer.Status.DeletionTimeStamp).NotTo(BeNil(), "スケールイン後にサーバー %q が削除対象になっていない", secondNode.Metadata.Name)
			// 削除対象のノードの VM 削除が完了するまでは SCALING_IN のまま
			expectStatus(id, db.KUBERNETES_ENGINE_SCALING_IN)
		})

		It("余剰ノードがすでに削除待ちの間は drain を呼ばず、SCALING_IN のままになる", func() {
			ke := createEngine("demo-scale-in-wait", "1.36", 1)
			id := api.KubernetesEngineID(ke)
			createKubernetesEngineTestNodeServer(database, ke, 0)
			secondNode := createKubernetesEngineTestNodeServer(database, ke, 1)
			Expect(database.SetDeleteTimestamp(api.ServerID(secondNode))).To(Succeed())

			setControlPlane(id, "v1.36.2")
			setStatus(id, db.KUBERNETES_ENGINE_SCALING_IN)
			ke = getEngine(id)

			oldDrain := drainAndDeleteKubernetesEngineNode
			DeferCleanup(func() { drainAndDeleteKubernetesEngineNode = oldDrain })
			drainAndDeleteKubernetesEngineNode = func(_ api.KubernetesEngine, _ string) error {
				Fail("余剰ノードがすでに削除待ちの間は、drain を呼んではならない")
				return nil
			}

			ctrl.reconcileKubernetesEngineRunning(ke)

			// サーバーが実際に削除されるまでは SCALING_IN のまま
			expectStatus(id, db.KUBERNETES_ENGINE_SCALING_IN)
		})

		It("余剰ノードのサーバーのレコードが消えたら、RUNNING に戻る", func() {
			ke := createEngine("demo-scale-in-done", "1.36", 1)
			id := api.KubernetesEngineID(ke)
			createKubernetesEngineTestNodeServer(database, ke, 0)

			setControlPlane(id, "v1.36.2")
			setStatus(id, db.KUBERNETES_ENGINE_SCALING_IN)
			ke = getEngine(id)

			ctrl.reconcileKubernetesEngineRunning(ke)

			expectStatus(id, db.KUBERNETES_ENGINE_RUNNING)
		})
	})

	Describe("バージョンのアップグレード", func() {
		It("spec.version が解決済みバージョンと異なれば、RUNNING から UPGRADING に遷移する", func() {
			ke := createEngine("demo-upgrade-trigger", "1.36", 1)
			id := api.KubernetesEngineID(ke)
			createKubernetesEngineTestNodeServer(database, ke, 0)
			setControlPlane(id, "v1.36.2")
			setStatus(id, db.KUBERNETES_ENGINE_RUNNING)
			setSpec(id, "1.37", 1)
			ke = getEngine(id)

			ctrl.reconcileKubernetesEngineRunning(ke)

			expectStatus(id, db.KUBERNETES_ENGINE_UPGRADING)
		})

		It("コントロールプレーンをノードより先にアップグレードする", func() {
			ke := createEngine("demo-upgrade-cp-first", "1.37", 1)
			id := api.KubernetesEngineID(ke)
			createKubernetesEngineTestNodeServer(database, ke, 0)
			setControlPlane(id, "v1.36.2")
			setStatus(id, db.KUBERNETES_ENGINE_UPGRADING)
			ke = getEngine(id)

			oldControlPlane := upgradeKubernetesEngineControlPlane
			oldNode := upgradeKubernetesEngineNode
			DeferCleanup(func() {
				upgradeKubernetesEngineControlPlane = oldControlPlane
				upgradeKubernetesEngineNode = oldNode
			})
			controlPlaneCalled := false
			upgradeKubernetesEngineControlPlane = func(database *db.Database, _ *marmotd.MKEConfig, _ string, current api.KubernetesEngine) error {
				controlPlaneCalled = true
				return database.UpdateKubernetesEngineControlPlaneStatus(api.KubernetesEngineID(current), "172.16.1.2", "172.16.1.3", 26443, "v1.37.0")
			}
			nodeCalled := false
			upgradeKubernetesEngineNode = func(_ *db.Database, _ *marmotd.MKEConfig, _ api.KubernetesEngine, _ api.Server) error {
				nodeCalled = true
				return nil
			}

			ctrl.reconcileKubernetesEngineUpgrading(id, ke)

			Expect(controlPlaneCalled).To(BeTrue(), "最初にコントロールプレーンのアップグレードが呼ばれる")
			Expect(nodeCalled).To(BeFalse(), "コントロールプレーンのアップグレードが完了するまで、ノードのアップグレードは呼ばない")
			// コントロールプレーンのアップグレード直後は UPGRADING のまま（ノードのアップグレードは次回以降の周期）
			expectStatus(id, db.KUBERNETES_ENGINE_UPGRADING)
			updated := getEngine(id)
			Expect(updated.Status.ResolvedKubernetesVersion).NotTo(BeNil())
			Expect(*updated.Status.ResolvedKubernetesVersion).To(Equal("v1.37.0"))
		})

		It("ノードをインデックスの昇順にアップグレードし、全ノードの完了後に RUNNING に戻る", func() {
			ke := createEngine("demo-upgrade-node-order", "1.37", 2)
			id := api.KubernetesEngineID(ke)
			createKubernetesEngineTestNodeServer(database, ke, 0)
			createKubernetesEngineTestNodeServer(database, ke, 1)
			// コントロールプレーンは既に spec.version へ更新済みとし、ノードのローリングのみを検証する。
			setControlPlane(id, "v1.37.0")
			setStatus(id, db.KUBERNETES_ENGINE_UPGRADING)
			ke = getEngine(id)

			oldNode := upgradeKubernetesEngineNode
			DeferCleanup(func() { upgradeKubernetesEngineNode = oldNode })
			var upgradedOrder []string
			upgradeKubernetesEngineNode = func(database *db.Database, _ *marmotd.MKEConfig, current api.KubernetesEngine, server api.Server) error {
				upgradedOrder = append(upgradedOrder, server.Metadata.Name)
				labels := map[string]interface{}{}
				if server.Metadata.Labels != nil {
					labels = *server.Metadata.Labels
				}
				labels[kubernetesEngineNodeLabelKubeletVersion] = strings.TrimSpace(*current.Status.ResolvedKubernetesVersion)
				return database.UpdateServer(server.Metadata.Id, api.Server{Metadata: api.Metadata{Labels: &labels}})
			}

			ctrl.reconcileKubernetesEngineUpgrading(id, ke) // 1台目（index0）をアップグレード
			ke = getEngine(id)
			ctrl.reconcileKubernetesEngineUpgrading(id, ke) // 2台目（index1）をアップグレード
			ke = getEngine(id)
			ctrl.reconcileKubernetesEngineUpgrading(id, ke) // 全ノード完了 → RUNNING へ戻る

			Expect(upgradedOrder).To(Equal([]string{kubernetesEngineNodeName(ke, 0), kubernetesEngineNodeName(ke, 1)}), "インデックスの昇順")
			expectStatus(id, db.KUBERNETES_ENGINE_RUNNING)
		})
	})
})
