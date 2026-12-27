package controller

import (
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/util"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("parsePortFromEndpoint", func() {
	DescribeTable("エンドポイントの文字列からポート番号を取り出す",
		func(endpoint string, wantPort int, wantOk bool) {
			port, ok := parsePortFromEndpoint(endpoint)
			Expect(ok).To(Equal(wantOk))
			Expect(port).To(Equal(wantPort))
		},
		Entry("http の URL", "http://127.0.0.1:2379", 2379, true),
		Entry("ホストとポート", "127.0.0.1:2380", 2380, true),
		Entry("空文字列", "", 0, false),
		Entry("ポートなし", "127.0.0.1", 0, false),
	)
})

var _ = Describe("AllocateKubernetesEngineEtcdPorts", func() {
	It("自身の etcd のポートと、他のクラスターに割り当て済みのポートを避ける", func() {
		rangeStart, rangeEnd := 40000, 40010

		// 他のクラスターが 40000（client）と 40001（peer）を使用済みとする
		existing := api.KubernetesEngine{
			Status: &api.Status{
				EtcdClientPort: util.IntPtrInt(40000),
				EtcdPeerPort:   util.IntPtrInt(40001),
			},
		}

		// 自身の etcd のエンドポイントが 40002 を使っていること、peer は client の次のポートであること
		clientPort, peerPort, err := AllocateKubernetesEngineEtcdPorts([]api.KubernetesEngine{existing}, "http://127.0.0.1:40002", rangeStart, rangeEnd)
		Expect(err).NotTo(HaveOccurred())
		Expect(clientPort).NotTo(Equal(40000))
		Expect(clientPort).NotTo(Equal(40001))
		Expect(clientPort).NotTo(Equal(40002))
		Expect(peerPort).NotTo(Equal(40002))
		Expect(peerPort).To(Equal(clientPort + 1))
	})

	It("ローカルで空いていないポートを飛ばす", func() {
		rangeStart, rangeEnd := 41000, 41010

		origProbe := kubernetesEnginePortProbe
		DeferCleanup(func() { kubernetesEnginePortProbe = origProbe })
		kubernetesEnginePortProbe = func(port int) bool {
			// 最初の候補ペアだけ使用中（bind 不可）を模擬する。
			return port != 41000 && port != 41001
		}

		clientPort, peerPort, err := AllocateKubernetesEngineEtcdPorts(nil, "", rangeStart, rangeEnd)
		Expect(err).NotTo(HaveOccurred())
		Expect(clientPort).To(Equal(41002))
		Expect(peerPort).To(Equal(41003))
	})

	It("空いているポートのペアがなければ、エラーを返す", func() {
		origProbe := kubernetesEnginePortProbe
		DeferCleanup(func() { kubernetesEnginePortProbe = origProbe })
		kubernetesEnginePortProbe = func(int) bool { return false }

		_, _, err := AllocateKubernetesEngineEtcdPorts(nil, "", 42000, 42004)
		Expect(err).To(HaveOccurred())
	})
})
