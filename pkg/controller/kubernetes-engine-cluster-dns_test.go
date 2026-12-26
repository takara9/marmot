package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("kubernetesEngineClusterDNSManifests", func() {
	It("applyKubernetesEngineManifestObject が対応している CoreDNS のマニフェストを返す", func() {
		docs := kubernetesEngineClusterDNSManifests()
		Expect(docs).To(HaveLen(6))
		for _, doc := range docs {
			// 存在しないネームスペースへの適用は失敗するが、マニフェスト自体の不備によるエラーではないこと
			err := applyKubernetesEngineManifestObject("nonexistent-ns", "/ca", "/cert", "/key", "https://127.0.0.1:6443", []byte(doc))
			Expect(err).NotTo(MatchError(ContainSubstring("unsupported manifest resource")))
			Expect(err).NotTo(MatchError(ContainSubstring("missing metadata.name")))
		}
	})

	It("kube-dns Service に、kubelet の clusterDNS が指す ClusterIP を設定する", func() {
		svc := kubernetesEngineClusterDNSServiceYAML()
		Expect(svc).To(ContainSubstring("name: kube-dns"))
		Expect(svc).To(ContainSubstring("namespace: kube-system"))
		Expect(svc).To(ContainSubstring("clusterIP: 10.96.0.10"))
	})

	It("Corefile の ConfigMap を coredns Deployment にマウントする", func() {
		deployment := kubernetesEngineClusterDNSDeploymentYAML()
		Expect(deployment).To(ContainSubstring("name: coredns"))
		Expect(deployment).To(ContainSubstring("serviceAccountName: coredns"))
		Expect(deployment).To(ContainSubstring(kubernetesEngineClusterDNSImage))
		Expect(deployment).To(ContainSubstring("name: coredns"))
		Expect(deployment).To(ContainSubstring("path: Corefile"))
	})

	It("ノード自身の resolv.conf を使い、自己参照による forward ループを避ける", func() {
		deployment := kubernetesEngineClusterDNSDeploymentYAML()
		Expect(deployment).To(ContainSubstring("dnsPolicy: Default"))
	})

	It("kubernetes プラグインに EndpointSlice の watch 権限を付与する", func() {
		clusterRole := kubernetesEngineClusterDNSClusterRoleYAML()
		Expect(clusterRole).To(ContainSubstring("discovery.k8s.io"))
		Expect(clusterRole).To(ContainSubstring("endpointslices"))
	})
})
