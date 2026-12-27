package controller

import (
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("KubernetesEngine ロードバランサーの VIP 解放", func() {
	var database *db.Database

	BeforeEach(func() {
		database = newGatewayTestDatabase(GinkgoT())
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

	// Deleting: クラスターが払い出した VIP（host-bridge の IPAM）と内部 DNS エントリーが解放され、
	// 他クラスター・他ホストのエントリーには影響しないことを確認する。
	It("クラスターが払い出した VIP と DNS エントリーだけを解放する（再実行しても冪等）", func() {
		ke := createEngine("vip-cleanup")
		ke.Metadata.NodeName = util.StringPtr("host-a")

		hostBridge, err := database.CreateVirtualNetwork(api.VirtualNetwork{
			ApiVersion: "v1",
			Kind:       "VirtualNetwork",
			Metadata:   api.Metadata{Name: "host-bridge"},
		})
		Expect(err).NotTo(HaveOccurred())
		vnetID := api.VirtualNetworkID(hostBridge)
		ipNetID, err := database.CreateIpNetwork(vnetID, &api.IPNetwork{
			AddressMaskLen: util.StringPtr("192.168.50.0/24"),
		})
		Expect(err).NotTo(HaveOccurred())
		hostBridge.Spec.IpNetworkId = util.StringPtr(ipNetID)
		Expect(database.UpdateVirtualNetworkById(vnetID, hostBridge)).To(Succeed())

		// このクラスターの VIP と DNS エントリー
		vip, _, err := database.AllocateIP(vnetID, ipNetID, "svcA.nsA.vip-cleanup.host-a.labo.local")
		Expect(err).NotTo(HaveOccurred())
		Expect(database.PutDnsEntryFQDN("svcA.nsA.vip-cleanup.host-a.labo.local", vip)).To(Succeed())

		// 他のクラスターの VIP と DNS エントリー（解放されてはならない）
		otherVip, _, err := database.AllocateIP(vnetID, ipNetID, "svcC.nsC.other-cluster.host-a.labo.local")
		Expect(err).NotTo(HaveOccurred())
		Expect(database.PutDnsEntryFQDN("svcC.nsC.other-cluster.host-a.labo.local", otherVip)).To(Succeed())

		Expect(releaseKubernetesEngineLoadBalancerVips(database, ke)).To(Succeed())

		_, err = database.GetDnsEntryFQDN("svcA.nsA.vip-cleanup.host-a.labo.local")
		Expect(err).To(HaveOccurred(), "解放後もこのクラスターの DNS エントリーが残っている")
		_, err = database.GetDnsEntryFQDN("svcC.nsC.other-cluster.host-a.labo.local")
		Expect(err).NotTo(HaveOccurred(), "他のクラスターの DNS エントリーが誤って削除された")

		// 冪等性: 対象が無くなった後に再実行してもエラーにならない。
		Expect(releaseKubernetesEngineLoadBalancerVips(database, ke)).To(Succeed(), "2回目の呼び出し")
	})

	// NodeName が未設定の場合は何もせず成功として扱う。
	It("NodeName が未設定なら、何もせず成功として扱う", func() {
		ke := createEngine("no-node-name")

		Expect(releaseKubernetesEngineLoadBalancerVips(database, ke)).To(Succeed())
	})
})
