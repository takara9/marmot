package controller

import (
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/marmotd"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var healthTestNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func healthHost(name string, age time.Duration, state *api.HostStatusHealthState) api.HostStatus {
	hb := healthTestNow.Add(-age)
	return api.HostStatus{NodeName: &name, LastUpdated: &hb, HealthState: state}
}

func statePtr(s api.HostStatusHealthState) *api.HostStatusHealthState { return &s }

// verdictOf は、判定結果から指定したノードの判定を取り出す。見つからなければテストを失敗させる。
func verdictOf(j healthJudgement, name string) healthVerdict {
	GinkgoHelper()
	for _, v := range j.Verdicts {
		if v.NodeName == name {
			return v
		}
	}
	Fail("no verdict for " + name)
	return healthVerdict{}
}

// stepJudge は、判定ループを 5 秒進めた想定で、1回判定する。
func stepJudge(j *clusterHealthJudge, self string, hosts []api.HostStatus, now time.Time) healthJudgement {
	return j.Judge(self, hosts, now, 5*time.Second)
}

var _ = Describe("クラスターヘルス判定", func() {
	var (
		j   *clusterHealthJudge
		now time.Time
	)

	BeforeEach(func() {
		j = newClusterHealthJudge()
		now = healthTestNow
	})

	Describe("Active と Suspect の判定", func() {
		It("ハートビートの鮮度に応じて Active と Suspect を切り替える", func() {
			got := verdictOf(j.Judge("node1", []api.HostStatus{healthHost("node2", 5*time.Second, nil)}, now, 0), "node2")
			Expect(got.State).To(Equal(api.Active), "新しいハートビートは Active")
			Expect(got.Changed).To(BeTrue())
			Expect(got.Previous).To(BeNil())

			now = now.Add(5 * time.Second)
			got = verdictOf(stepJudge(j, "node1", []api.HostStatus{healthHost("node2", marmotd.SuspectHostThreshold+time.Second, statePtr(api.Active))}, now), "node2")
			Expect(got.State).To(Equal(api.Suspect), "30秒より古いハートビートは Suspect")
			Expect(got.Changed).To(BeTrue())

			now = now.Add(5 * time.Second)
			got = verdictOf(stepJudge(j, "node1", []api.HostStatus{healthHost("node2", 3*time.Second, statePtr(api.Suspect))}, now), "node2")
			Expect(got.State).To(Equal(api.Active), "Suspect のノードは新しいハートビートで直ちに Active に戻る")
			Expect(got.Changed).To(BeTrue())
		})

		It("ハートビートがないノードは、最初は Suspect とする", func() {
			name := "node2"
			got := verdictOf(j.Judge("node1", []api.HostStatus{{NodeName: &name}}, now, 0), "node2")
			Expect(got.State).To(Equal(api.Suspect))
		})

		It("判定するノード自身は常に Active とする", func() {
			got := verdictOf(j.Judge("node1", []api.HostStatus{healthHost("node1", time.Hour, statePtr(api.Down))}, now, 0), "node1")
			Expect(got.State).To(Equal(api.Active))
			Expect(got.Changed).To(BeTrue())
		})
	})

	Describe("Down の判定", func() {
		stale := marmotd.DownHostThreshold + time.Second

		It("2回連続で確認できたときに Down とする", func() {
			got := verdictOf(j.Judge("node1", []api.HostStatus{healthHost("node2", stale, statePtr(api.Active))}, now, 0), "node2")
			Expect(got.State).NotTo(Equal(api.Down), "1回目の確認では Down にしない")

			now = now.Add(5 * time.Second)
			got = verdictOf(stepJudge(j, "node1", []api.HostStatus{healthHost("node2", stale+5*time.Second, statePtr(api.Suspect))}, now), "node2")
			Expect(got.State).To(Equal(api.Down))
			Expect(got.Changed).To(BeTrue())
		})

		It("ハートビートが戻ると確認の回数をリセットする", func() {
			j.Judge("node1", []api.HostStatus{healthHost("node2", stale, statePtr(api.Active))}, now, 0)
			now = now.Add(5 * time.Second)
			stepJudge(j, "node1", []api.HostStatus{healthHost("node2", 2*time.Second, statePtr(api.Suspect))}, now)
			now = now.Add(5 * time.Second)
			got := verdictOf(stepJudge(j, "node1", []api.HostStatus{healthHost("node2", stale, statePtr(api.Active))}, now), "node2")

			Expect(got.State).NotTo(Equal(api.Down), "連続が途切れたら Down にしない")
		})

		It("新しいリーダーは、最初のループでは Down にしない", func() {
			hosts := []api.HostStatus{healthHost("node2", stale, statePtr(api.Active))}

			got := verdictOf(newClusterHealthJudge().Judge("node1", hosts, healthTestNow, 0), "node2")
			Expect(got.State).NotTo(Equal(api.Down))
		})

		It("削除されたノードの判定状態を忘れる", func() {
			j.Judge("node1", []api.HostStatus{healthHost("node2", 3*time.Second, nil)}, now, 0)
			Expect(j.nodes).To(HaveLen(1))

			stepJudge(j, "node1", []api.HostStatus{healthHost("node3", 3*time.Second, nil)}, now.Add(5*time.Second))
			Expect(j.nodes).To(HaveLen(1))
			Expect(j.nodes).NotTo(HaveKey("node2"))
		})
	})

	Describe("Down からの復帰", func() {
		var down *api.HostStatusHealthState

		BeforeEach(func() {
			down = statePtr(api.Down)
		})

		It("異なる新しいハートビートを2回確認して、Active に戻る", func() {
			got := verdictOf(j.Judge("node1", []api.HostStatus{healthHost("node2", 2*time.Second, down)}, now, 0), "node2")
			Expect(got.State).To(Equal(api.Down), "1回のハートビートでは復帰しない")

			// 同じハートビートを再び見ても、数えない
			now = now.Add(time.Second)
			same := healthHost("node2", 3*time.Second, down)
			hb := healthTestNow.Add(-2 * time.Second)
			same.LastUpdated = &hb
			got = verdictOf(stepJudge(j, "node1", []api.HostStatus{same}, now), "node2")
			Expect(got.State).To(Equal(api.Down), "同じハートビートを2回数えない")

			now = now.Add(10 * time.Second)
			got = verdictOf(stepJudge(j, "node1", []api.HostStatus{healthHost("node2", 1*time.Second, down)}, now), "node2")
			Expect(got.State).To(Equal(api.Active))
			Expect(got.Changed).To(BeTrue())
		})

		It("古いハートビートを挟むと、復帰の確認をやり直す", func() {
			j.Judge("node1", []api.HostStatus{healthHost("node2", 2*time.Second, down)}, now, 0)
			now = now.Add(60 * time.Second)
			stepJudge(j, "node1", []api.HostStatus{healthHost("node2", 50*time.Second, down)}, now)
			now = now.Add(10 * time.Second)
			got := verdictOf(stepJudge(j, "node1", []api.HostStatus{healthHost("node2", 1*time.Second, down)}, now), "node2")

			Expect(got.State).To(Equal(api.Down), "中断した復帰は最初からやり直す")
		})
	})

	Describe("判定のスキップ", func() {
		stale := marmotd.DownHostThreshold + time.Second

		Context("他のノードがすべて古く見えるとき", func() {
			It("他の3ノードがすべて古い場合は、判定側の問題としてスキップする", func() {
				hosts := []api.HostStatus{
					healthHost("node1", time.Second, nil),
					healthHost("node2", stale, nil), healthHost("node3", stale, nil), healthHost("node4", stale, nil),
				}
				got := j.Judge("node1", hosts, now, 0)
				Expect(got.SkipReason).To(Equal(healthSkipAllOthersStale))
				Expect(got.Verdicts).To(BeEmpty())
			})

			It("他の3ノードのうち1つが新しければ、通常の障害として扱う", func() {
				hosts := []api.HostStatus{
					healthHost("node2", stale, nil), healthHost("node3", stale, nil), healthHost("node4", time.Second, nil),
				}
				Expect(j.Judge("node1", hosts, now, 0).SkipReason).To(BeEmpty())
			})

			It("2ノード構成では、相手ノードの Down を検出できる", func() {
				hosts := func(age time.Duration, state *api.HostStatusHealthState) []api.HostStatus {
					return []api.HostStatus{healthHost("node1", time.Second, nil), healthHost("node2", age, state)}
				}
				Expect(j.Judge("node1", hosts(stale, statePtr(api.Active)), now, 0).SkipReason).To(BeEmpty())

				now = now.Add(5 * time.Second)
				got := stepJudge(j, "node1", hosts(stale+5*time.Second, statePtr(api.Suspect)), now)
				Expect(got.SkipReason).To(BeEmpty())
				Expect(verdictOf(got, "node2").State).To(Equal(api.Down))
			})

			It("スキップすると確認の回数をリセットする", func() {
				j.Judge("node1", []api.HostStatus{healthHost("node2", stale, statePtr(api.Active))}, now, 0)

				now = now.Add(5 * time.Second)
				skipHosts := []api.HostStatus{
					healthHost("node2", stale, statePtr(api.Suspect)), healthHost("node3", stale, nil), healthHost("node4", stale, nil),
				}
				Expect(stepJudge(j, "node1", skipHosts, now).SkipReason).NotTo(BeEmpty())

				now = now.Add(5 * time.Second)
				got := stepJudge(j, "node1", []api.HostStatus{healthHost("node2", stale, statePtr(api.Suspect))}, now)
				Expect(verdictOf(got, "node2").State).NotTo(Equal(api.Down), "スキップで途切れた連続では Down にしない")
			})
		})

		Context("時計に問題があるとき", func() {
			It("遠い未来のハートビートは、時計のずれとしてスキップする", func() {
				future := healthHost("node2", -(clusterHealthClockFutureTolerance + time.Second), nil)
				Expect(j.Judge("node1", []api.HostStatus{future}, now, 0).SkipReason).To(Equal(healthSkipClockSkew))
			})

			It("わずかな未来のハートビートは許容する", func() {
				near := healthHost("node2", -(clusterHealthClockFutureTolerance - time.Second), nil)
				Expect(j.Judge("node1", []api.HostStatus{near}, now, 0).SkipReason).To(BeEmpty())
			})

			It("ループ間の時計の飛びを検出し、次のループで判定を再開する", func() {
				hosts := []api.HostStatus{healthHost("node2", time.Second, nil)}
				j.Judge("node1", hosts, now, 0)
				jumped := now.Add(time.Hour)
				Expect(j.Judge("node1", hosts, jumped, 5*time.Second).SkipReason).To(Equal(healthSkipClockJump))

				// 次のループは、新しい時刻を基準にするため、判定を再開する
				Expect(j.Judge("node1", hosts, jumped.Add(5*time.Second), 5*time.Second).SkipReason).To(BeEmpty())
			})

			It("通常のループ間隔の誤差は、時計の飛びとして扱わない", func() {
				hosts := []api.HostStatus{healthHost("node2", time.Second, nil)}
				j.Judge("node1", hosts, now, 0)
				drifted := now.Add(5*time.Second + clusterHealthClockJumpTolerance)
				Expect(j.Judge("node1", hosts, drifted, 5*time.Second).SkipReason).To(BeEmpty())
			})

			It("時計が飛んだ後は、単調増加する観測時刻でハートビートの停止を判定する", func() {
				hb := healthTestNow
				mk := func() []api.HostStatus {
					n := "node2"
					h := hb
					return []api.HostStatus{{NodeName: &n, LastUpdated: &h}}
				}
				j.Judge("node1", mk(), now, 0)
				now = now.Add(time.Hour)
				Expect(j.Judge("node1", mk(), now, 5*time.Second).SkipReason).To(Equal(healthSkipClockJump))

				// ハートビートが更新され続ける間は Active のまま
				for i := 0; i < 10; i++ {
					now = now.Add(5 * time.Second)
					hb = hb.Add(5 * time.Second)
					g := j.Judge("node1", mk(), now, 5*time.Second)
					Expect(g.SkipReason).To(BeEmpty(), "i=%d", i)
					Expect(g.Verdicts[0].State).To(Equal(api.Active), "i=%d", i)
				}

				// ハートビートが止まったまま時間が進むと、最終的に Down になる
				var g healthJudgement
				for i := 0; i < 40; i++ {
					now = now.Add(5 * time.Second)
					g = j.Judge("node1", mk(), now, 5*time.Second)
				}
				Expect(g.Verdicts[0].State).To(Equal(api.Down), "%+v", g)
			})
		})
	})

	Describe("shouldWriteHealth", func() {
		const by = "node1"

		judged := func(ago time.Duration, by string) api.HostStatus {
			at := healthTestNow.Add(-ago)
			return api.HostStatus{HealthJudgedAt: &at, HealthJudgedBy: &by}
		}

		DescribeTable("判定結果を etcd に書き込むか決める",
			func(host api.HostStatus, v healthVerdict, want bool) {
				Expect(shouldWriteHealth(host, v, by, healthTestNow)).To(Equal(want))
			},
			Entry("一度も判定されていない場合は書き込む", api.HostStatus{}, healthVerdict{}, true),
			Entry("状態が変わった場合は書き込む", judged(time.Second, by), healthVerdict{Changed: true}, true),
			Entry("別のノードが判定していた場合（リーダー交代）は書き込む", judged(time.Second, "node9"), healthVerdict{}, true),
			Entry("判定が古くなってきた場合は書き込む", judged(clusterHealthJudgedRefresh, by), healthVerdict{}, true),
			Entry("最近判定済みで変化がない場合は書き込まない", judged(5*time.Second, by), healthVerdict{}, false),
		)
	})
})
