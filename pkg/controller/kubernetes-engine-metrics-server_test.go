package controller

import (
	"github.com/takara9/marmot/api"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("EnsureKubernetesEngineMetricsServer", func() {
	It("コントロールプレーンの状態が不完全なときは、エラーを返す", func() {
		ke := api.KubernetesEngine{Metadata: api.Metadata{Name: "demo"}}
		err := EnsureKubernetesEngineMetricsServer(ke)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("control plane status is incomplete"))
	})

	It("コントロールプレーンが動いていなくて metrics-server を適用できないときは、エラーを返す", func() {
		// IP アドレスと API サーバーのポートはあるが、実際には応答するコントロールプレーンがない
		ip := "172.16.90.100"
		port := 6443
		ke := api.KubernetesEngine{
			Metadata: api.Metadata{Name: "demo"},
			Status: &api.Status{
				ControlPlaneIpAddress: &ip,
				ApiServerPort:         &port,
			},
		}
		err := EnsureKubernetesEngineMetricsServer(ke)
		Expect(err).To(HaveOccurred())
	})
})
