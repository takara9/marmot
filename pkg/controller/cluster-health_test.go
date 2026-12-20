package controller

import (
	"testing"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/marmotd"
)

var healthTestNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func healthHost(name string, age time.Duration, state *api.HostStatusHealthState) api.HostStatus {
	hb := healthTestNow.Add(-age)
	return api.HostStatus{NodeName: &name, LastUpdated: &hb, HealthState: state}
}

func statePtr(s api.HostStatusHealthState) *api.HostStatusHealthState { return &s }

func verdictOf(t *testing.T, j healthJudgement, name string) healthVerdict {
	t.Helper()
	for _, v := range j.Verdicts {
		if v.NodeName == name {
			return v
		}
	}
	t.Fatalf("no verdict for %s in %+v", name, j)
	return healthVerdict{}
}

// step は、判定ループを 5 秒進めて、1回判定する。
func stepJudge(j *clusterHealthJudge, self string, hosts []api.HostStatus, now time.Time) healthJudgement {
	return j.Judge(self, hosts, now, 5*time.Second)
}

func TestJudgeActiveAndSuspect(t *testing.T) {
	j := newClusterHealthJudge()
	now := healthTestNow

	got := verdictOf(t, j.Judge("node1", []api.HostStatus{healthHost("node2", 5*time.Second, nil)}, now, 0), "node2")
	if got.State != api.Active || !got.Changed || got.Previous != nil {
		t.Fatalf("a fresh heartbeat must be Active and newly judged: %+v", got)
	}

	now = now.Add(5 * time.Second)
	got = verdictOf(t, stepJudge(j, "node1", []api.HostStatus{healthHost("node2", marmotd.SuspectHostThreshold+time.Second, statePtr(api.Active))}, now), "node2")
	if got.State != api.Suspect || !got.Changed {
		t.Fatalf("a heartbeat older than 30 seconds must be Suspect: %+v", got)
	}

	now = now.Add(5 * time.Second)
	got = verdictOf(t, stepJudge(j, "node1", []api.HostStatus{healthHost("node2", 3*time.Second, statePtr(api.Suspect))}, now), "node2")
	if got.State != api.Active || !got.Changed {
		t.Fatalf("a Suspect node with a fresh heartbeat must return to Active at once: %+v", got)
	}
}

func TestJudgeDownNeedsTwoConsecutiveConfirmations(t *testing.T) {
	j := newClusterHealthJudge()
	now := healthTestNow
	stale := marmotd.DownHostThreshold + time.Second

	got := verdictOf(t, j.Judge("node1", []api.HostStatus{healthHost("node2", stale, statePtr(api.Active))}, now, 0), "node2")
	if got.State != api.Suspect {
		t.Fatalf("the first confirmation must not be Down: %+v", got)
	}

	now = now.Add(5 * time.Second)
	got = verdictOf(t, stepJudge(j, "node1", []api.HostStatus{healthHost("node2", stale+5*time.Second, statePtr(api.Suspect))}, now), "node2")
	if got.State != api.Down || !got.Changed {
		t.Fatalf("the second consecutive confirmation must be Down: %+v", got)
	}
}

func TestJudgeDownCountResetsWhenTheHeartbeatReturns(t *testing.T) {
	j := newClusterHealthJudge()
	now := healthTestNow
	stale := marmotd.DownHostThreshold + time.Second

	j.Judge("node1", []api.HostStatus{healthHost("node2", stale, statePtr(api.Active))}, now, 0)
	now = now.Add(5 * time.Second)
	stepJudge(j, "node1", []api.HostStatus{healthHost("node2", 2*time.Second, statePtr(api.Suspect))}, now)
	now = now.Add(5 * time.Second)
	got := verdictOf(t, stepJudge(j, "node1", []api.HostStatus{healthHost("node2", stale, statePtr(api.Active))}, now), "node2")
	if got.State == api.Down {
		t.Fatalf("a broken streak must not confirm Down: %+v", got)
	}
}

func TestJudgeDownRecoveryNeedsTwoNewHeartbeats(t *testing.T) {
	j := newClusterHealthJudge()
	now := healthTestNow
	down := statePtr(api.Down)

	got := verdictOf(t, j.Judge("node1", []api.HostStatus{healthHost("node2", 2*time.Second, down)}, now, 0), "node2")
	if got.State != api.Down {
		t.Fatalf("one fresh heartbeat must not recover a Down node: %+v", got)
	}

	// 同じハートビートを再び見ても、数えない
	now = now.Add(time.Second)
	same := healthHost("node2", 3*time.Second, down)
	hb := healthTestNow.Add(-2 * time.Second)
	same.LastUpdated = &hb
	got = verdictOf(t, stepJudge(j, "node1", []api.HostStatus{same}, now), "node2")
	if got.State != api.Down {
		t.Fatalf("the same heartbeat must not be counted twice: %+v", got)
	}

	now = now.Add(10 * time.Second)
	got = verdictOf(t, stepJudge(j, "node1", []api.HostStatus{healthHost("node2", 1*time.Second, down)}, now), "node2")
	if got.State != api.Active || !got.Changed {
		t.Fatalf("two distinct fresh heartbeats must recover to Active: %+v", got)
	}
}

func TestJudgeDownRecoveryRestartsAfterAStaleHeartbeat(t *testing.T) {
	j := newClusterHealthJudge()
	now := healthTestNow
	down := statePtr(api.Down)

	j.Judge("node1", []api.HostStatus{healthHost("node2", 2*time.Second, down)}, now, 0)
	now = now.Add(60 * time.Second)
	stepJudge(j, "node1", []api.HostStatus{healthHost("node2", 50*time.Second, down)}, now)
	now = now.Add(10 * time.Second)
	got := verdictOf(t, stepJudge(j, "node1", []api.HostStatus{healthHost("node2", 1*time.Second, down)}, now), "node2")
	if got.State != api.Down {
		t.Fatalf("an interrupted recovery must start over: %+v", got)
	}
}

func TestJudgeNewLeaderCountsAgain(t *testing.T) {
	stale := marmotd.DownHostThreshold + time.Second
	hosts := []api.HostStatus{healthHost("node2", stale, statePtr(api.Active))}

	first := newClusterHealthJudge()
	if got := verdictOf(t, first.Judge("node1", hosts, healthTestNow, 0), "node2"); got.State == api.Down {
		t.Fatalf("a new leader must not confirm Down in its first loop: %+v", got)
	}
}

func TestJudgeSelfIsAlwaysActive(t *testing.T) {
	j := newClusterHealthJudge()
	got := verdictOf(t, j.Judge("node1", []api.HostStatus{healthHost("node1", time.Hour, statePtr(api.Down))}, healthTestNow, 0), "node1")
	if got.State != api.Active || !got.Changed {
		t.Fatalf("the judging node must be recorded as Active: %+v", got)
	}
}

func TestJudgeMissingHeartbeatIsStale(t *testing.T) {
	j := newClusterHealthJudge()
	name := "node2"
	got := verdictOf(t, j.Judge("node1", []api.HostStatus{{NodeName: &name}}, healthTestNow, 0), "node2")
	if got.State != api.Suspect {
		t.Fatalf("a node without a heartbeat must be Suspect at first: %+v", got)
	}
}

func TestJudgeSkipsWhenAllOtherNodesLookStale(t *testing.T) {
	stale := marmotd.DownHostThreshold + time.Second

	t.Run("three other nodes all stale means a judging side problem", func(t *testing.T) {
		j := newClusterHealthJudge()
		hosts := []api.HostStatus{
			healthHost("node1", time.Second, nil),
			healthHost("node2", stale, nil), healthHost("node3", stale, nil), healthHost("node4", stale, nil),
		}
		got := j.Judge("node1", hosts, healthTestNow, 0)
		if got.SkipReason != healthSkipAllOthersStale || len(got.Verdicts) != 0 {
			t.Fatalf("expected a skip: %+v", got)
		}
	})

	t.Run("one fresh node among three others is a normal failure", func(t *testing.T) {
		j := newClusterHealthJudge()
		hosts := []api.HostStatus{
			healthHost("node2", stale, nil), healthHost("node3", stale, nil), healthHost("node4", time.Second, nil),
		}
		if got := j.Judge("node1", hosts, healthTestNow, 0); got.SkipReason != "" {
			t.Fatalf("unexpected skip: %+v", got)
		}
	})

	t.Run("a two node cluster can still detect the other node going down", func(t *testing.T) {
		j := newClusterHealthJudge()
		now := healthTestNow
		hosts := func(age time.Duration, state *api.HostStatusHealthState) []api.HostStatus {
			return []api.HostStatus{healthHost("node1", time.Second, nil), healthHost("node2", age, state)}
		}
		if got := j.Judge("node1", hosts(stale, statePtr(api.Active)), now, 0); got.SkipReason != "" {
			t.Fatalf("unexpected skip: %+v", got)
		}
		now = now.Add(5 * time.Second)
		got := stepJudge(j, "node1", hosts(stale+5*time.Second, statePtr(api.Suspect)), now)
		if got.SkipReason != "" || verdictOf(t, got, "node2").State != api.Down {
			t.Fatalf("the second node must become Down: %+v", got)
		}
	})

	t.Run("a skip resets the confirmation counts", func(t *testing.T) {
		j := newClusterHealthJudge()
		now := healthTestNow
		j.Judge("node1", []api.HostStatus{healthHost("node2", stale, statePtr(api.Active))}, now, 0)

		now = now.Add(5 * time.Second)
		skipHosts := []api.HostStatus{
			healthHost("node2", stale, statePtr(api.Suspect)), healthHost("node3", stale, nil), healthHost("node4", stale, nil),
		}
		if got := stepJudge(j, "node1", skipHosts, now); got.SkipReason == "" {
			t.Fatalf("expected a skip: %+v", got)
		}

		now = now.Add(5 * time.Second)
		got := stepJudge(j, "node1", []api.HostStatus{healthHost("node2", stale, statePtr(api.Suspect))}, now)
		if verdictOf(t, got, "node2").State == api.Down {
			t.Fatalf("a streak interrupted by a skip must not confirm Down: %+v", got)
		}
	})
}

func TestJudgeSkipsOnClockProblems(t *testing.T) {
	t.Run("a heartbeat far in the future means a clock skew", func(t *testing.T) {
		j := newClusterHealthJudge()
		future := healthHost("node2", -(clusterHealthClockFutureTolerance + time.Second), nil)
		if got := j.Judge("node1", []api.HostStatus{future}, healthTestNow, 0); got.SkipReason != healthSkipClockSkew {
			t.Fatalf("expected a clock skew skip: %+v", got)
		}
	})

	t.Run("a small future heartbeat is tolerated", func(t *testing.T) {
		j := newClusterHealthJudge()
		near := healthHost("node2", -(clusterHealthClockFutureTolerance - time.Second), nil)
		if got := j.Judge("node1", []api.HostStatus{near}, healthTestNow, 0); got.SkipReason != "" {
			t.Fatalf("unexpected skip: %+v", got)
		}
	})

	t.Run("a clock jump between loops is detected", func(t *testing.T) {
		j := newClusterHealthJudge()
		hosts := []api.HostStatus{healthHost("node2", time.Second, nil)}
		j.Judge("node1", hosts, healthTestNow, 0)
		jumped := healthTestNow.Add(time.Hour)
		if got := j.Judge("node1", hosts, jumped, 5*time.Second); got.SkipReason != healthSkipClockJump {
			t.Fatalf("expected a clock jump skip: %+v", got)
		}
		// 次のループは、新しい時刻を基準にするため、判定を再開する
		if got := j.Judge("node1", hosts, jumped.Add(5*time.Second), 5*time.Second); got.SkipReason != "" {
			t.Fatalf("the judgement must resume after the jump: %+v", got)
		}
	})

	t.Run("a normal loop interval is not a jump", func(t *testing.T) {
		j := newClusterHealthJudge()
		hosts := []api.HostStatus{healthHost("node2", time.Second, nil)}
		j.Judge("node1", hosts, healthTestNow, 0)
		if got := j.Judge("node1", hosts, healthTestNow.Add(5*time.Second+clusterHealthClockJumpTolerance), 5*time.Second); got.SkipReason != "" {
			t.Fatalf("a drift within the tolerance must not skip: %+v", got)
		}
	})
}

func TestJudgeForgetsRemovedNodes(t *testing.T) {
	j := newClusterHealthJudge()
	j.Judge("node1", []api.HostStatus{healthHost("node2", 3*time.Second, nil)}, healthTestNow, 0)
	if len(j.nodes) != 1 {
		t.Fatalf("nodes = %d, want 1", len(j.nodes))
	}
	stepJudge(j, "node1", []api.HostStatus{healthHost("node3", 3*time.Second, nil)}, healthTestNow.Add(5*time.Second))
	if _, ok := j.nodes["node2"]; ok || len(j.nodes) != 1 {
		t.Fatalf("a removed node must be forgotten: %+v", j.nodes)
	}
}

func TestShouldWriteHealth(t *testing.T) {
	now := healthTestNow
	by := "node1"
	judged := func(ago time.Duration, by string) api.HostStatus {
		at := now.Add(-ago)
		return api.HostStatus{HealthJudgedAt: &at, HealthJudgedBy: &by}
	}

	tests := []struct {
		name string
		host api.HostStatus
		v    healthVerdict
		want bool
	}{
		{"never judged", api.HostStatus{}, healthVerdict{}, true},
		{"state changed", judged(time.Second, by), healthVerdict{Changed: true}, true},
		{"judged by another node (leader change)", judged(time.Second, "node9"), healthVerdict{}, true},
		{"judgement is getting old", judged(clusterHealthJudgedRefresh, by), healthVerdict{}, true},
		{"recently judged and unchanged", judged(5*time.Second, by), healthVerdict{}, false},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldWriteHealth(tc.host, tc.v, by, now); got != tc.want {
				t.Fatalf("shouldWriteHealth() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestJudgeAfterClockJumpUsesMonotonicObservation(t *testing.T) {
	j := newClusterHealthJudge()
	hb := healthTestNow
	mk := func() []api.HostStatus {
		n := "node2"
		h := hb
		return []api.HostStatus{{NodeName: &n, LastUpdated: &h}}
	}
	j.Judge("node1", mk(), healthTestNow, 0)
	now := healthTestNow.Add(time.Hour)
	if j.Judge("node1", mk(), now, 5*time.Second).SkipReason != healthSkipClockJump {
		t.Fatal("jump")
	}
	for i := 0; i < 10; i++ {
		now = now.Add(5 * time.Second)
		hb = hb.Add(5 * time.Second)
		g := j.Judge("node1", mk(), now, 5*time.Second)
		if g.SkipReason != "" || g.Verdicts[0].State != api.Active {
			t.Fatalf("%d %+v", i, g)
		}
	}
	for i := 0; i < 40; i++ {
		now = now.Add(5 * time.Second)
		g := j.Judge("node1", mk(), now, 5*time.Second)
		if i == 39 && g.Verdicts[0].State != api.Down {
			t.Fatalf("expected down %+v", g)
		}
	}
}
