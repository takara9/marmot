package controller

import (
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("KubernetesEngine 所有ホストのガード", func() {
	DescribeTable("isKubernetesEngineOwnerHost は、このホストが所有ホストかどうかを判定する",
		func(node string, nodeName *string, want bool) {
			ctrl := &kubernetesEngineController{node: node}
			ke := api.KubernetesEngine{Metadata: api.Metadata{NodeName: nodeName}}
			Expect(ctrl.isKubernetesEngineOwnerHost(ke)).To(Equal(want))
		},
		Entry("NodeName が未設定なら、所有ホストとして扱う（後方互換）", "hv3", nil, true),
		Entry("NodeName が一致すれば、所有ホストである", "hv3", util.StringPtr("hv3"), true),
		Entry("NodeName が異なれば、所有ホストではない", "hv3", util.StringPtr("hv4"), false),
	)

	// marmot クラスター内の別ホストが所有する KubernetesEngine に対しては、
	// このホストがコントロールプレーンを重複して構築しないことを確認する（スプリットブレイン防止）。
	It("別のホストが所有する KubernetesEngine では、コントロールプレーンを構築しない", func() {
		database := newGatewayTestDatabase(GinkgoT())
		ke, err := database.CreateKubernetesEngine(api.KubernetesEngine{
			ApiVersion: "v1",
			Kind:       "KubernetesEngine",
			Metadata:   api.Metadata{Name: "demo-owner-guard", NodeName: util.StringPtr("hv4")},
			Spec:       api.KubernetesEngineSpec{Version: "1.36", Nodes: 1},
		})
		Expect(err).NotTo(HaveOccurred())
		id := api.KubernetesEngineID(ke)
		Expect(database.UpdateKubernetesEngineStatusWithMessage(id, db.KUBERNETES_ENGINE_PROVISIONING, "")).To(Succeed())
		ke, err = database.GetKubernetesEngineById(id)
		Expect(err).NotTo(HaveOccurred())

		oldControlPlane := provisionKubernetesEngineControlPlane
		DeferCleanup(func() { provisionKubernetesEngineControlPlane = oldControlPlane })
		called := false
		provisionKubernetesEngineControlPlane = func(*db.Database, *marmotd.MKEConfig, string, api.KubernetesEngine) error {
			called = true
			return nil
		}

		// このホストは "hv3" だが、KubernetesEngine の所有ホストは "hv4" なので何もしてはいけない。
		ctrl := &kubernetesEngineController{node: "hv3", db: database, mkeConf: &marmotd.MKEConfig{}, etcdURL: "http://127.0.0.1:2379"}
		ctrl.reconcileKubernetesEngineProvisioning(ke)

		Expect(called).To(BeFalse(), "所有ホストではないホストで、コントロールプレーンの構築が呼ばれた")
		updated, err := database.GetKubernetesEngineById(id)
		Expect(err).NotTo(HaveOccurred())
		Expect(updated.Status).NotTo(BeNil())
		Expect(updated.Status.StatusCode).To(Equal(db.KUBERNETES_ENGINE_PROVISIONING), "ステータスは PROVISIONING のまま変わらない")
	})
})
