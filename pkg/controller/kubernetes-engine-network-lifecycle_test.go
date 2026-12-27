package controller

import (
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("KubernetesEngine コントローラー ネットワーク・ライフサイクル", func() {
	var (
		database *db.Database
		ctrl     *kubernetesEngineController
	)

	BeforeEach(func() {
		database = newGatewayTestDatabase(GinkgoT())
		ctrl = &kubernetesEngineController{db: database, node: "node-a"}
	})

	// createEngine は、テスト用の KubernetesEngine を作成する。
	createEngine := func(name string) api.KubernetesEngine {
		GinkgoHelper()
		ke, err := database.CreateKubernetesEngine(api.KubernetesEngine{
			ApiVersion: "v1",
			Kind:       "KubernetesEngine",
			Metadata:   api.Metadata{Name: name},
		})
		Expect(err).NotTo(HaveOccurred())
		return ke
	}

	getEngine := func(id string) api.KubernetesEngine {
		GinkgoHelper()
		ke, err := database.GetKubernetesEngineById(id)
		Expect(err).NotTo(HaveOccurred())
		return ke
	}

	getNetworkByName := func(name string) api.VirtualNetwork {
		GinkgoHelper()
		network, err := database.GetVirtualNetworkByName(name)
		Expect(err).NotTo(HaveOccurred(), "GetVirtualNetworkByName(%q)", name)
		return network
	}

	Context("Pending", func() {
		// 専用ネットワークが1つだけ作成され、node 割当・ラベルが正しく設定され、PROVISIONING へ遷移することを確認する。
		It("専用ネットワークを1つだけ作成して node とラベルを設定し、PROVISIONING に遷移する", func() {
			ke := createEngine("demo")
			id := api.KubernetesEngineID(ke)
			networkName := kubernetesEngineNetworkName(ke)

			ctrl.reconcileKubernetesEnginePending(ke)

			network := getNetworkByName(networkName)
			Expect(network.Metadata.NodeName).NotTo(BeNil())
			Expect(*network.Metadata.NodeName).To(Equal("node-a"))
			Expect(network.Metadata.Labels).NotTo(BeNil(), "ネットワークのラベルが nil")
			labels := *network.Metadata.Labels
			owner, _ := labels[db.KubernetesEngineNetworkLabelOwner].(string)
			Expect(owner).To(Equal(id), "所有者ラベル")
			managedBy, _ := labels[db.KubernetesEngineNetworkLabelManagedBy].(string)
			Expect(managedBy).To(Equal(db.KubernetesEngineNetworkLabelManagedByValue), "managedBy ラベル")
			Expect(db.GetNetworkSyncRole(labels)).To(Equal("head"), "syncRole ラベル")

			updated := getEngine(id)
			Expect(updated.Status).NotTo(BeNil())
			Expect(updated.Status.StatusCode).To(Equal(db.KUBERNETES_ENGINE_PROVISIONING))

			// 再実行しても同じネットワークが1つのままであること（冪等性）を確認する。
			ctrl.reconcileKubernetesEnginePending(ke)
			networks, err := database.GetVirtualNetworks()
			Expect(err).NotTo(HaveOccurred())
			count := 0
			for _, n := range networks {
				if n.Metadata.Name == networkName {
					count++
				}
			}
			Expect(count).To(Equal(1), "ネットワーク %q の数", networkName)
		})

		// 同名ネットワークが別所有者に使われている場合はネットワークを作成せず、
		// PENDING のまま留まる（次の周期で再試行）ことを確認する。
		It("同名のネットワークが別の所有者に使われていれば、PENDING のまま留まる", func() {
			ke := createEngine("collide")
			id := api.KubernetesEngineID(ke)
			networkName := kubernetesEngineNetworkName(ke)

			// 所有者ラベルの無い同名ネットワークを事前に作成しておく（名前の衝突を再現）。
			_, err := database.CreateVirtualNetwork(api.VirtualNetwork{
				ApiVersion: "v1",
				Kind:       "VirtualNetwork",
				Metadata:   api.Metadata{Name: networkName},
			})
			Expect(err).NotTo(HaveOccurred())

			ctrl.reconcileKubernetesEnginePending(ke)

			updated := getEngine(id)
			Expect(updated.Status).NotTo(BeNil())
			Expect(updated.Status.StatusCode).To(Equal(db.KUBERNETES_ENGINE_PENDING), "名前の衝突後は PENDING のまま")
		})
	})

	Context("Deleting", func() {
		// 削除タイムスタンプは1度だけ設定され（再実行してもリセットされない）、ネットワークが
		// 存在する間はクラスター本体は削除されず、ネットワークが ErrNotFound になって初めて実削除されることを確認する。
		It("ネットワークが消えるまでクラスターを削除せず、削除タイムスタンプも再設定しない", func() {
			ke := createEngine("teardown")
			id := api.KubernetesEngineID(ke)
			networkName := kubernetesEngineNetworkName(ke)

			ctrl.reconcileKubernetesEnginePending(ke)
			// Deleting の reconcile は DELETING 状態のクラスターだけを処理するため、削除状態にしておく
			Expect(database.UpdateKubernetesEngineStatusWithMessage(id, db.KUBERNETES_ENGINE_DELETING, "")).To(Succeed())
			ke = getEngine(id)

			ctrl.reconcileKubernetesEngineDeleting(ke)

			network := getNetworkByName(networkName)
			Expect(network.Status).NotTo(BeNil())
			Expect(network.Status.DeletionTimeStamp).NotTo(BeNil(), "1回目の Deleting 後にネットワークの DeletionTimeStamp が設定されていない")
			firstTimestamp := *network.Status.DeletionTimeStamp

			_, err := database.GetKubernetesEngineById(id)
			Expect(err).NotTo(HaveOccurred(), "ネットワークが残っている間にクラスターが削除された")

			// 2回目の reconcile でタイムスタンプがリセットされない（冪等）ことを確認する。
			ctrl.reconcileKubernetesEngineDeleting(ke)
			network = getNetworkByName(networkName)
			Expect(network.Status).NotTo(BeNil())
			Expect(network.Status.DeletionTimeStamp).NotTo(BeNil())
			Expect(network.Status.DeletionTimeStamp.Equal(firstTimestamp)).To(BeTrue(), "DeletionTimeStamp がリセットされた")

			// ネットワークコントローラーによる実削除完了を模擬する。
			Expect(database.DeleteVirtualNetworkById(api.VirtualNetworkID(network))).To(Succeed())

			ctrl.reconcileKubernetesEngineDeleting(ke)

			_, err = database.GetKubernetesEngineById(id)
			Expect(err).To(Equal(db.ErrNotFound), "ネットワーク削除後はクラスターも削除される")
		})

		// フォロワーエントリはヘッドの所有者ラベルを引き継ぐため、ヘッド削除後もフォロワーが
		// 残っている間はクラスター本体が削除されず、フォロワーも削除されて初めて実削除されることを確認する。
		It("ヘッドが消えてもフォロワーのネットワークが残っている間は、クラスターを削除しない", func() {
			ke := createEngine("teardown-follower")
			id := api.KubernetesEngineID(ke)
			networkName := kubernetesEngineNetworkName(ke)

			ctrl.reconcileKubernetesEnginePending(ke)
			// Deleting の reconcile は DELETING 状態のクラスターだけを処理するため、削除状態にしておく
			Expect(database.UpdateKubernetesEngineStatusWithMessage(id, db.KUBERNETES_ENGINE_DELETING, "")).To(Succeed())
			ke = getEngine(id)

			head := getNetworkByName(networkName)
			headID := api.VirtualNetworkID(head)

			followerID, err := database.MakeFollowerVirtualNetworkEntry(head, "node-b", headID)
			Expect(err).NotTo(HaveOccurred())

			follower, err := database.GetVirtualNetworkById(followerID)
			Expect(err).NotTo(HaveOccurred(), "GetVirtualNetworkById(%q)", followerID)
			Expect(follower.Metadata.Labels).NotTo(BeNil(), "フォロワーのラベルが nil")
			followerLabels := *follower.Metadata.Labels
			owner, _ := followerLabels[db.KubernetesEngineNetworkLabelOwner].(string)
			Expect(owner).To(Equal(id), "フォロワーの所有者ラベル")
			managedBy, _ := followerLabels[db.KubernetesEngineNetworkLabelManagedBy].(string)
			Expect(managedBy).To(Equal(db.KubernetesEngineNetworkLabelManagedByValue), "フォロワーの managedBy ラベル")

			// ヘッドネットワークを先に削除し、フォロワーのみが残っている状態を再現する。
			Expect(database.DeleteVirtualNetworkById(headID)).To(Succeed())

			ctrl.reconcileKubernetesEngineDeleting(ke)

			_, err = database.GetKubernetesEngineById(id)
			Expect(err).NotTo(HaveOccurred(), "フォロワーのネットワークが残っている間にクラスターが削除された")

			follower, err = database.GetVirtualNetworkById(followerID)
			Expect(err).NotTo(HaveOccurred(), "GetVirtualNetworkById(%q)", followerID)
			Expect(follower.Status).NotTo(BeNil())
			Expect(follower.Status.DeletionTimeStamp).NotTo(BeNil(), "Deleting 後にフォロワーの DeletionTimeStamp が設定されていない")

			// フォロワーの実削除完了を模擬する。
			Expect(database.DeleteVirtualNetworkById(followerID)).To(Succeed())

			ctrl.reconcileKubernetesEngineDeleting(ke)

			_, err = database.GetKubernetesEngineById(id)
			Expect(err).To(Equal(db.ErrNotFound), "フォロワー削除後はクラスターも削除される")
		})

		// このクラスターが所有するノード用仮想サーバーは、ネットワーク / コントロールプレーンの解体より
		// 先に削除要求され、サーバーが消えるまでクラスター本体は削除されないことを確認する。
		It("ノード用のサーバーを先に削除要求し、サーバーが消えるまでクラスターを削除しない", func() {
			ke := createEngine("teardown-node")
			id := api.KubernetesEngineID(ke)

			nodeLabels := map[string]interface{}{
				kubernetesEngineNodeLabelOwner: id,
				kubernetesEngineNodeLabelRole:  kubernetesEngineNodeRoleValue,
			}
			server, err := database.MakeServerEntry(api.Server{
				Metadata: api.Metadata{Name: "mke-teardown-node-node-1", Labels: &nodeLabels},
			})
			Expect(err).NotTo(HaveOccurred())
			serverID := api.ServerID(server)

			Expect(database.UpdateKubernetesEngineStatusWithMessage(id, db.KUBERNETES_ENGINE_DELETING, "")).To(Succeed())
			ke = getEngine(id)

			ctrl.reconcileKubernetesEngineDeleting(ke)

			updatedServer, err := database.GetServerById(serverID)
			Expect(err).NotTo(HaveOccurred())
			Expect(updatedServer.Status).NotTo(BeNil())
			Expect(updatedServer.Status.DeletionTimeStamp).NotTo(BeNil(), "1回目の Deleting 後にノードサーバーの DeletionTimeStamp が設定されていない")

			_, err = database.GetKubernetesEngineById(id)
			Expect(err).NotTo(HaveOccurred(), "ノードサーバーが残っている間にクラスターが削除された")

			// 2回目の reconcile でもタイムスタンプがリセットされず（冪等）、クラスター本体も削除されないことを確認する。
			ctrl.reconcileKubernetesEngineDeleting(ke)
			updatedServer, err = database.GetServerById(serverID)
			Expect(err).NotTo(HaveOccurred())
			Expect(updatedServer.Status).NotTo(BeNil())
			Expect(updatedServer.Status.DeletionTimeStamp).NotTo(BeNil(), "2回目の reconcile 後にノードサーバーの DeletionTimeStamp が失われた")
			_, err = database.GetKubernetesEngineById(id)
			Expect(err).NotTo(HaveOccurred(), "ノードサーバーが残っている間にクラスターが削除された（2回目の reconcile）")

			// ノードコントローラーによる仮想サーバーの実削除完了を模擬する。
			Expect(database.DeleteServerById(serverID)).To(Succeed())

			ctrl.reconcileKubernetesEngineDeleting(ke)

			// このテストではネットワークを一度も作成していないため、ノードサーバー削除完了後は
			// ネットワーク待ちに入らずクラスター本体が直ちに削除される。
			_, err = database.GetKubernetesEngineById(id)
			Expect(err).To(Equal(db.ErrNotFound), "ノードサーバー削除後はクラスターも削除される")
		})
	})
})
