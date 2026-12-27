package controller

import (
	"time"

	"github.com/takara9/marmot/api"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("isGeneveOverlay", func() {
	It("overlay モードが geneve のネットワークを、geneve オーバーレイとして検出する", func() {
		mode := api.Geneve
		vnet := api.VirtualNetwork{Spec: api.VirtualNetworkSpec{OverlayMode: &mode}}
		Expect(isGeneveOverlay(vnet)).To(BeTrue())
	})

	It("overlay モードが none や未設定のネットワークは、geneve として扱わない", func() {
		none := api.None
		vnet := api.VirtualNetwork{Spec: api.VirtualNetworkSpec{OverlayMode: &none}}
		Expect(isGeneveOverlay(vnet)).To(BeFalse(), "none は geneve として扱ってはならない")

		vnet.Spec.OverlayMode = nil
		Expect(isGeneveOverlay(vnet)).To(BeFalse(), "未設定（nil）は geneve として扱ってはならない")
	})
})

var _ = Describe("collectClusterMemberNodes", func() {
	It("ノード名の重複を除き、昇順に並べて返す。ノード名のない HostStatus は無視する", func() {
		now := time.Now()
		marmot1 := "marmot1"
		marmot2 := "marmot2"
		statuses := []api.HostStatus{
			{NodeName: &marmot2, LastUpdated: &now},
			{NodeName: &marmot1, LastUpdated: &now},
			{NodeName: &marmot2, LastUpdated: &now},
			{},
		}

		Expect(collectClusterMemberNodes(statuses)).To(Equal([]string{"marmot1", "marmot2"}))
	})
})

var _ = Describe("clusterMemberSignature", func() {
	It("HostStatus の並び順に依存しない", func() {
		now := time.Now()
		marmot1 := "marmot1"
		marmot2 := "marmot2"
		statusesA := []api.HostStatus{{NodeName: &marmot1, LastUpdated: &now}, {NodeName: &marmot2, LastUpdated: &now}}
		statusesB := []api.HostStatus{{NodeName: &marmot2, LastUpdated: &now}, {NodeName: &marmot1, LastUpdated: &now}}

		Expect(clusterMemberSignature(statusesA)).To(Equal(clusterMemberSignature(statusesB)))
	})
})
