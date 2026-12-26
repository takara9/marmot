package controller

import (
	"errors"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// reconcileKubernetesEngineRunning の、RUNNING 状態の間の自動復旧を確認する。
var _ = Describe("KubernetesEngine RUNNING 状態の自動復旧", func() {
	var (
		database *db.Database
		ctrl     *kubernetesEngineController
	)

	BeforeEach(func() {
		database = newGatewayTestDatabase(GinkgoT())
		ctrl = &kubernetesEngineController{db: database, mkeConf: &marmotd.MKEConfig{}, etcdURL: "http://127.0.0.1:2379"}

		// 差し替える関数変数を退避し、テスト終了時に元へ戻す
		origNamespaceExists := controlPlaneNamespaceExists
		origProvisionControlPlane := provisionKubernetesEngineControlPlane
		origRunningRoutes := reconcileKubernetesEngineRunningRoutes
		DeferCleanup(func() {
			controlPlaneNamespaceExists = origNamespaceExists
			provisionKubernetesEngineControlPlane = origProvisionControlPlane
			reconcileKubernetesEngineRunningRoutes = origRunningRoutes
		})
	})

	// prepareRunningEngine は、ノード用サーバーを1台持つ RUNNING 状態の KubernetesEngine を作成して返す。
	prepareRunningEngine := func(name string) (string, api.KubernetesEngine) {
		GinkgoHelper()
		ke, err := database.CreateKubernetesEngine(api.KubernetesEngine{
			ApiVersion: "v1",
			Kind:       "KubernetesEngine",
			Metadata:   api.Metadata{Name: name},
			Spec:       api.KubernetesEngineSpec{Version: "1.36", Nodes: 1},
		})
		Expect(err).NotTo(HaveOccurred())
		id := api.KubernetesEngineID(ke)

		_, err = database.MakeServerEntry(api.Server{
			Metadata: api.Metadata{Name: "mke-" + name + "-node-1", Labels: &map[string]interface{}{
				kubernetesEngineNodeLabelOwner: id,
				kubernetesEngineNodeLabelRole:  kubernetesEngineNodeRoleValue,
			}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(database.UpdateKubernetesEngineStatusWithMessage(id, db.KUBERNETES_ENGINE_RUNNING, "")).To(Succeed())

		ke, err = database.GetKubernetesEngineById(id)
		Expect(err).NotTo(HaveOccurred())
		return id, ke
	}

	// expectRunningWithMessage は、ステータスが RUNNING のままで、エラーメッセージが記録されていることを確認する。
	expectRunningWithMessage := func(id string) {
		GinkgoHelper()
		updated, err := database.GetKubernetesEngineById(id)
		Expect(err).NotTo(HaveOccurred())
		Expect(updated.Status).NotTo(BeNil())
		Expect(updated.Status.StatusCode).To(Equal(db.KUBERNETES_ENGINE_RUNNING), "次の周期で再試行できるよう RUNNING のまま")
		Expect(updated.Status.Message).NotTo(BeNil(), "失敗のメッセージが記録されていない")
		Expect(*updated.Status.Message).NotTo(BeEmpty(), "失敗のメッセージが記録されていない")
	}

	Context("コントロールプレーンの namespace", func() {
		// marmotd ホストの再起動等で、コントロールプレーン専用のネットワーク namespace
		// （/run/netns 配下、tmpfs のため再起動で消える）が失われている場合に、
		// コントロールプレーンの再プロビジョニングで自動復旧を試みることを確認する。
		It("namespace が失われていれば、コントロールプレーンを再プロビジョニングして復旧する", func() {
			id, ke := prepareRunningEngine("ns-recover")

			controlPlaneNamespaceExists = func(string) bool { return false }
			recoverCalled := false
			provisionKubernetesEngineControlPlane = func(_ *db.Database, _ *marmotd.MKEConfig, _ string, _ api.KubernetesEngine) error {
				recoverCalled = true
				return nil
			}

			ctrl.reconcileKubernetesEngineRunning(ke)

			Expect(recoverCalled).To(BeTrue(), "失われた namespace を復旧するために、コントロールプレーンの構築が呼ばれていない")
			updated, err := database.GetKubernetesEngineById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(updated.Status).NotTo(BeNil())
			Expect(updated.Status.StatusCode).To(Equal(db.KUBERNETES_ENGINE_RUNNING), "復旧後も RUNNING のまま")
		})

		// namespace が健全な場合、不要な再プロビジョニングを避けるため
		// provisionKubernetesEngineControlPlane は呼び出されないことを確認する。
		It("namespace が健全なら、再プロビジョニングしない", func() {
			_, ke := prepareRunningEngine("ns-healthy")

			controlPlaneNamespaceExists = func(string) bool { return true }
			provisionKubernetesEngineControlPlane = func(_ *db.Database, _ *marmotd.MKEConfig, _ string, _ api.KubernetesEngine) error {
				Fail("namespace が健全なときは、コントロールプレーンの構築を呼んではならない")
				return nil
			}

			ctrl.reconcileKubernetesEngineRunning(ke)
		})

		// 復旧に失敗した場合はエラーメッセージを記録しつつ、StatusCode は RUNNING のまま
		// 次回の周期で再試行できるようにすることを確認する。
		It("復旧に失敗したら、メッセージを記録し、RUNNING のまま次回再試行する", func() {
			id, ke := prepareRunningEngine("ns-recover-fail")

			controlPlaneNamespaceExists = func(string) bool { return false }
			provisionKubernetesEngineControlPlane = func(_ *db.Database, _ *marmotd.MKEConfig, _ string, _ api.KubernetesEngine) error {
				return errors.New("simulated recovery failure")
			}

			ctrl.reconcileKubernetesEngineRunning(ke)

			expectRunningWithMessage(id)
		})
	})

	Context("ノードの経路", func() {
		// ノード VM の再起動で `ip route replace` により設定した経路が失われても、RUNNING 状態の間は
		// 毎周期 reconcileKubernetesEngineRunningRoutes が呼び出されて再設定が試みられることを確認する。
		It("RUNNING の間は、毎周期、ノードの経路の再設定を試みる", func() {
			id, ke := prepareRunningEngine("routes-recover")

			controlPlaneNamespaceExists = func(string) bool { return true }
			var reconciledID string
			reconcileKubernetesEngineRunningRoutes = func(_ *db.Database, targetKe api.KubernetesEngine) error {
				reconciledID = api.KubernetesEngineID(targetKe)
				return nil
			}

			ctrl.reconcileKubernetesEngineRunning(ke)

			Expect(reconciledID).To(Equal(id), "ID %q のクラスターに対して経路の再設定が呼ばれていない", id)
		})

		// 経路の再設定に失敗した場合はメッセージを記録しつつ、RUNNING のまま次回の周期で
		// 再試行できるようにすることを確認する。
		It("経路の再設定に失敗したら、メッセージを記録し、RUNNING のまま次回再試行する", func() {
			id, ke := prepareRunningEngine("routes-recover-fail")

			controlPlaneNamespaceExists = func(string) bool { return true }
			reconcileKubernetesEngineRunningRoutes = func(_ *db.Database, _ api.KubernetesEngine) error {
				return errors.New("simulated route reconciliation failure")
			}

			ctrl.reconcileKubernetesEngineRunning(ke)

			expectRunningWithMessage(id)
		})
	})
})
