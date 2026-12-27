package controller

import (
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// mgmtTestNetwork は、指定した ID・所有ノード・同期ロールを持つ mgmt ネットワークを返す。
func mgmtTestNetwork(id, node, role string) api.VirtualNetwork {
	labels := map[string]interface{}{}
	db.SetNetworkSyncLabels(labels, role, "", node)
	n := api.VirtualNetwork{Metadata: api.Metadata{Name: "mgmt", NodeName: util.StringPtr(node), Labels: &labels}}
	api.SetVirtualNetworkID(&n, id)
	return n
}

var _ = Describe("managementHeadToHandOver", func() {
	// クラスターのメンバーは node-b と node-c
	statuses := []api.HostStatus{{NodeName: util.StringPtr("node-c")}, {NodeName: util.StringPtr("node-b")}}

	It("head のノードがクラスタに居なければ引き継ぎ対象", func() {
		vnets := []api.VirtualNetwork{
			mgmtTestNetwork("f1", "node-b", "follower"),
			mgmtTestNetwork("h1", "node-a", "head"),
		}
		id, members, ok := managementHeadToHandOver(vnets, statuses)
		Expect(ok).To(BeTrue())
		Expect(id).To(Equal("h1"))
		Expect(members).To(Equal([]string{"node-b", "node-c"}))
	})

	It("head のノードがメンバーなら対象外", func() {
		vnets := []api.VirtualNetwork{mgmtTestNetwork("h1", "node-b", "head")}
		_, _, ok := managementHeadToHandOver(vnets, statuses)
		Expect(ok).To(BeFalse(), "head のノードがメンバーである間は引き継いではならない")
	})

	It("mgmt 以外のネットワークと HostStatus が空の場合は対象外", func() {
		// mgmt 以外のネットワークは対象外
		other := mgmtTestNetwork("h2", "node-a", "head")
		other.Metadata.Name = "user-net"
		_, _, ok := managementHeadToHandOver([]api.VirtualNetwork{other}, statuses)
		Expect(ok).To(BeFalse(), "引き継ぎ対象は mgmt だけ")

		// クラスターのメンバーがいなければ対象外
		_, _, ok = managementHeadToHandOver([]api.VirtualNetwork{mgmtTestNetwork("h1", "node-a", "head")}, nil)
		Expect(ok).To(BeFalse(), "クラスターのメンバーがいない場合は引き継いではならない")
	})
})
