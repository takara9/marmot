package controller

import (
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("clusterHasNode", func() {
	statuses := []api.HostStatus{
		{NodeName: util.StringPtr("hvc")},
		{NodeName: util.StringPtr("ws1")},
		{},
	}

	DescribeTable("ノード名がクラスターに存在するかを判定する",
		func(nodeName string, want bool) {
			Expect(clusterHasNode(statuses, nodeName)).To(Equal(want))
		},
		Entry("存在するノード", "hvc", true),
		Entry("前後に空白があっても、存在するノードとして扱う", " ws1 ", true),
		Entry("存在しないノード", "not-found", false),
		Entry("空のノード名", "", false),
		Entry("空白だけのノード名", "   ", false),
	)
})

var _ = Describe("nodesMatchingCPUModel", func() {
	ryzen := "AMD Ryzen 5 3600 6-Core Processor"
	statuses := []api.HostStatus{
		{NodeName: util.StringPtr("hv0"), Capacity: &api.HostCapacity{CpuModel: util.StringPtr(ryzen)}},
		{NodeName: util.StringPtr("hv1"), Capacity: &api.HostCapacity{CpuModel: util.StringPtr(" amd ryzen 5 3600 6-core processor ")}},
		{NodeName: util.StringPtr("hv2"), Capacity: &api.HostCapacity{CpuModel: util.StringPtr("Intel(R) Xeon(R) CPU E5-2650")}},
		{NodeName: util.StringPtr("hv3")}, // 古い marmotd: CPU モデル未記録
	}
	candidates := []string{"hv0", "hv1", "hv2", "hv3"}

	DescribeTable("CPU モデルが一致するノードだけに絞り込む",
		func(cpuModel string, want []string) {
			got := nodesMatchingCPUModel(candidates, statuses, cpuModel)
			Expect(got).To(HaveLen(len(want)))
			for i := range got {
				Expect(got[i]).To(Equal(want[i]))
			}
		},
		Entry("大文字小文字を区別せず、完全一致で絞り込む", ryzen, []string{"hv0", "hv1"}),
		Entry("前後の空白は無視する", "  "+ryzen+"  ", []string{"hv0", "hv1"}),
		Entry("部分一致は受け付けない", "Ryzen 5 3600", []string{}),
		Entry("該当するノードがなければ、空になる", "Unknown CPU", []string{}),
		Entry("CPU モデルが未指定なら、すべての候補を残す", "", candidates),
	)
})

var _ = Describe("selectLeastLoadedNode", func() {
	It("負荷が最も小さいノードを選ぶ（同じ負荷なら先に並んだものを選ぶ）", func() {
		activeNodes := []string{"marmot1", "marmot2", "marmot3"}
		loads := map[string]int{
			"marmot1": 2,
			"marmot2": 0,
			"marmot3": 0,
		}

		node, err := selectLeastLoadedNode(activeNodes, loads)
		Expect(err).NotTo(HaveOccurred())
		Expect(node).To(Equal("marmot2"))
	})
})

var _ = Describe("buildNodeLoads", func() {
	It("稼働ノードごとに、削除中でないサーバーの数を数える", func() {
		activeNodes := []string{"marmot1", "marmot2"}
		statusDeleting := &api.Status{StatusCode: db.SERVER_DELETING}
		statusRunning := &api.Status{StatusCode: db.SERVER_RUNNING}

		servers := []api.Server{
			{Metadata: api.Metadata{Name: "s1", NodeName: util.StringPtr("marmot1")}, Status: statusRunning},
			{Metadata: api.Metadata{Name: "s2", NodeName: util.StringPtr("marmot1")}, Status: statusRunning},
			// 削除中のサーバーは数えない
			{Metadata: api.Metadata{Name: "s3", NodeName: util.StringPtr("marmot2")}, Status: statusDeleting},
			// 稼働ノードではないノードのサーバーは対象外
			{Metadata: api.Metadata{Name: "s4", NodeName: util.StringPtr("other")}, Status: statusRunning},
		}

		loads := buildNodeLoads(activeNodes, servers)
		Expect(loads["marmot1"]).To(Equal(2))
		Expect(loads["marmot2"]).To(BeZero())
	})
})

var _ = Describe("activeNodeNames", func() {
	It("ハートビートが新しいノードだけを、稼働ノードとして返す", func() {
		now := time.Now()
		old := now.Add(-marmotd.ActiveHostThreshold - time.Second)

		statuses := []api.HostStatus{
			{NodeName: util.StringPtr("marmot1"), LastUpdated: &now},
			{NodeName: util.StringPtr("marmot2"), LastUpdated: &now},
			{NodeName: util.StringPtr("stale"), LastUpdated: &old},
			{},
		}

		Expect(activeNodeNames(statuses)).To(HaveLen(2))
	})
})
