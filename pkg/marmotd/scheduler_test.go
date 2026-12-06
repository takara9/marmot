package marmotd_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"
)

// テスト用ヘルパー: HostStatus を生成する
func newHostStatus(nodeName, hostID string, totalVMs int, updatedSecondsAgo int) api.HostStatus {
	t := time.Now().Add(-time.Duration(updatedSecondsAgo) * time.Second)
	return api.HostStatus{
		NodeName:    util.StringPtr(nodeName),
		HostId:      util.StringPtr(hostID),
		LastUpdated: &t,
		Allocation: &api.HostAllocation{
			TotalVMs: util.IntPtrInt(totalVMs),
		},
	}
}

// テスト用ヘルパー: IscsiServer フラグ付き HostStatus を生成する
func newHostStatusWithIscsi(nodeName, hostID string, updatedSecondsAgo int, iscsiServer bool) api.HostStatus {
	s := newHostStatus(nodeName, hostID, 0, updatedSecondsAgo)
	if iscsiServer {
		s.IscsiServer = util.BoolPtr(true)
	}
	return s
}

var _ = Describe("スケジューラー", func() {

	Describe("IsSchedulerLeader", func() {
		AfterEach(func() {
			marmotd.SetSchedulerLeaderResolver(nil)
		})

		It("選挙で選ばれたノードのみがリーダーになる（hostId の大小に依存しない）", func() {
			statuses := []api.HostStatus{
				newHostStatus("hv1", "00000010", 0, 5),
				newHostStatus("hv2", "00000020", 0, 5),
				newHostStatus("hv3", "00000030", 0, 5),
			}
			marmotd.SetSchedulerLeaderResolver(func() string { return "hv3" })
			Expect(marmotd.IsSchedulerLeader("hv1", statuses)).To(BeFalse())
			Expect(marmotd.IsSchedulerLeader("hv2", statuses)).To(BeFalse())
			Expect(marmotd.IsSchedulerLeader("hv3", statuses)).To(BeTrue())
		})

		It("選挙が未開始の場合は、どのノードもリーダーではない", func() {
			statuses := []api.HostStatus{newHostStatus("hv1", "00000010", 0, 5)}
			Expect(marmotd.IsSchedulerLeader("hv1", statuses)).To(BeFalse())
		})

		It("リーダーが不明（空）の場合は、どのノードもリーダーではない", func() {
			statuses := []api.HostStatus{newHostStatus("hv1", "00000010", 0, 5)}
			marmotd.SetSchedulerLeaderResolver(func() string { return "" })
			Expect(marmotd.IsSchedulerLeader("hv1", statuses)).To(BeFalse())
			Expect(marmotd.IsSchedulerLeader("", statuses)).To(BeFalse())
		})
	})

	Describe("SelectNode", func() {
		Context("割り当て済みVM数(TotalVMs) が異なる複数のアクティブノードがある場合", func() {
			It("TotalVMs が最小のノードを選択する", func() {
				statuses := []api.HostStatus{
					newHostStatus("hv1", "00000001", 5, 5),
					newHostStatus("hv2", "00000002", 2, 5),
					newHostStatus("hv3", "00000003", 8, 5),
				}
				node, err := marmotd.SelectNode(statuses)
				Expect(err).NotTo(HaveOccurred())
				Expect(node).To(Equal("hv2"))
			})
		})

		Context("TotalVMs が同点の場合", func() {
			It("NodeName 辞書順で先頭のノードを選択する（決定的）", func() {
				statuses := []api.HostStatus{
					newHostStatus("hv3", "00000003", 3, 5),
					newHostStatus("hv1", "00000001", 3, 5),
					newHostStatus("hv2", "00000002", 3, 5),
				}
				node, err := marmotd.SelectNode(statuses)
				Expect(err).NotTo(HaveOccurred())
				Expect(node).To(Equal("hv1"))
			})
		})

		Context("Allocation が未設定のノードがある場合", func() {
			It("TotalVMs = 0 として扱い選択する", func() {
				t := time.Now().Add(-5 * time.Second)
				statuses := []api.HostStatus{
					{NodeName: util.StringPtr("hv1"), HostId: util.StringPtr("00000001"), LastUpdated: &t, Allocation: nil},
					newHostStatus("hv2", "00000002", 3, 5),
				}
				node, err := marmotd.SelectNode(statuses)
				Expect(err).NotTo(HaveOccurred())
				Expect(node).To(Equal("hv1"))
			})
		})

		Context("非アクティブなホストのみの場合", func() {
			It("ErrNoActiveHosts を返す", func() {
				statuses := []api.HostStatus{
					newHostStatus("hv1", "00000001", 0, 60),
				}
				_, err := marmotd.SelectNode(statuses)
				Expect(err).To(MatchError(marmotd.ErrNoActiveHosts))
			})
		})

		Context("HostStatus が空の場合", func() {
			It("ErrNoActiveHosts を返す", func() {
				_, err := marmotd.SelectNode(nil)
				Expect(err).To(MatchError(marmotd.ErrNoActiveHosts))
			})
		})
	})

	Describe("IsIscsiServer", func() {
		Context("IscsiServer=true を持つアクティブなホストが存在する場合", func() {
			It("IscsiServer=true のホストが true を返す", func() {
				statuses := []api.HostStatus{
					newHostStatusWithIscsi("hv1", "00000010", 5, true),
					newHostStatus("hv2", "00000020", 5, 5),
					newHostStatus("hv3", "00000030", 5, 5),
				}
				Expect(marmotd.IsIscsiServer("hv1", statuses)).To(BeTrue())
				Expect(marmotd.IsIscsiServer("hv2", statuses)).To(BeFalse())
				Expect(marmotd.IsIscsiServer("hv3", statuses)).To(BeFalse())
			})

			It("IscsiServer=true のホストが非アクティブなら、そのホストは候補外になりフォールバックする", func() {
				statuses := []api.HostStatus{
					newHostStatusWithIscsi("hv1", "00000010", 60, true), // 非アクティブ
					newHostStatus("hv2", "00000005", 5, 5),              // リーダー（選挙で選出）
					newHostStatus("hv3", "00000030", 5, 5),
				}
				// IscsiServer=true を持つアクティブなホストが存在しないため、リーダーの hv2 が担当
				marmotd.SetSchedulerLeaderResolver(func() string { return "hv2" })
				DeferCleanup(func() { marmotd.SetSchedulerLeaderResolver(nil) })
				Expect(marmotd.IsIscsiServer("hv1", statuses)).To(BeFalse())
				Expect(marmotd.IsIscsiServer("hv2", statuses)).To(BeTrue())
				Expect(marmotd.IsIscsiServer("hv3", statuses)).To(BeFalse())
			})
		})

		Context("IscsiServer=true を持つホストが存在しない場合（フォールバック）", func() {
			It("スケジューラーリーダーが担当する", func() {
				statuses := []api.HostStatus{
					newHostStatus("hv3", "00000030", 5, 5),
					newHostStatus("hv1", "00000010", 5, 5),
					newHostStatus("hv2", "00000020", 5, 5),
				}
				marmotd.SetSchedulerLeaderResolver(func() string { return "hv2" })
				DeferCleanup(func() { marmotd.SetSchedulerLeaderResolver(nil) })
				Expect(marmotd.IsIscsiServer("hv1", statuses)).To(BeFalse())
				Expect(marmotd.IsIscsiServer("hv2", statuses)).To(BeTrue())
				Expect(marmotd.IsIscsiServer("hv3", statuses)).To(BeFalse())
			})
		})

		Context("アクティブなホストが存在しない場合", func() {
			It("false を返す", func() {
				statuses := []api.HostStatus{
					newHostStatus("hv1", "00000010", 60, 60),
				}
				Expect(marmotd.IsIscsiServer("hv1", statuses)).To(BeFalse())
			})
		})

		Context("HostStatus が空の場合", func() {
			It("false を返す", func() {
				Expect(marmotd.IsIscsiServer("hv1", nil)).To(BeFalse())
			})
		})
	})
})
