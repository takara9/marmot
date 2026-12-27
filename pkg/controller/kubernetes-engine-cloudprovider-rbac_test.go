package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("kubernetesEngineCloudControllerManagerRBACManifests", func() {
	It("applyKubernetesEngineManifestObject が対応しているマニフェストだけを返す", func() {
		docs := kubernetesEngineCloudControllerManagerRBACManifests()
		Expect(docs).To(HaveLen(2))
		for _, doc := range docs {
			// 存在しないネームスペースへの適用は失敗するが、マニフェスト自体の不備によるエラーではないこと
			err := applyKubernetesEngineManifestObject("nonexistent-ns", "/ca", "/cert", "/key", "https://127.0.0.1:6443", []byte(doc))
			Expect(err).NotTo(MatchError(ContainSubstring("unsupported manifest resource")))
			Expect(err).NotTo(MatchError(ContainSubstring("missing metadata.name")))
		}
	})

	It("cmd/mke-node-controller の reconcile ループが必要とする nodes/services へのアクセス権を付与する", func() {
		clusterRole := kubernetesEngineCloudControllerManagerClusterRoleYAML()
		Expect(clusterRole).To(ContainSubstring("name: system:cloud-controller-manager"))
		Expect(clusterRole).To(ContainSubstring(`resources: ["nodes"]`))
		Expect(clusterRole).To(ContainSubstring(`resources: ["nodes/status"]`))
		Expect(clusterRole).To(ContainSubstring(`resources: ["services"]`))
		Expect(clusterRole).To(ContainSubstring(`resources: ["services/status"]`))
	})

	It("ClusterRole を cloud-controller-manager のクライアント証明書のユーザーに紐づける", func() {
		binding := kubernetesEngineCloudControllerManagerClusterRoleBindingYAML()
		Expect(binding).To(ContainSubstring("name: system:cloud-controller-manager"))
		Expect(binding).To(ContainSubstring("kind: User"))
		Expect(binding).To(ContainSubstring("name: " + kubernetesEngineCloudControllerManagerUserName))
	})
})
