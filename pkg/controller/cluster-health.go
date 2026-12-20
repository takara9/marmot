package controller

import (
	"strings"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/marmotd"
)

const (
	// Down は、判定ループで連続してこの回数、閾値超過を確認してから確定する。
	clusterHealthDownConfirmations = 2
	// Down からの復帰は、新しいハートビートをこの回数、連続して確認してから確定する。
	clusterHealthRecoverConfirmations = 2
	// 自ノード以外のノードがこの台数以上のときだけ、「自ノード以外の全ノードが同時に閾値超過した場合は、
	// 判定側の異常とみなす」条件を適用する。2ノードのクラスタで、相手が1台停止しただけの場合に、
	// Down が永久に確定しなくなるのを防ぐため。
	clusterHealthMinOthersForAllStale = 3
	// 他ノードの LastUpdated が、判定側の現在時刻より、この時間を超えて未来の場合は、時計のずれとみなす。
	clusterHealthClockFutureTolerance = 15 * time.Second
	// 判定ループの間隔について、時計の進みと実経過時間（単調時計）の差が、この時間を超えた場合は、
	// 時刻の飛びとみなす。
	clusterHealthClockJumpTolerance = 5 * time.Second
	// 最終判定時刻は、状態が変わらなくても、この間隔以上経過したら更新する。
	clusterHealthJudgedRefresh = 10 * time.Second
)

const (
	healthSkipClockJump      = "clock_jump"
	healthSkipClockSkew      = "clock_skew"
	healthSkipAllOthersStale = "all_others_stale"
)

// nodeHealthMemory は、ノードごとの連続確認の回数。メモリだけに持つため、リーダーが交代すると、
// 新しいリーダーで数え直す。
type nodeHealthMemory struct {
	downStreak    int
	freshStreak   int
	lastHeartbeat time.Time
	// observedHB と observedAt は、単調時計での観測用。ハートビートが更新されたのを観測した時点を記録する。
	observedHB time.Time
	observedAt time.Duration
	observed   bool
}

// healthVerdict は、1ノードの判定結果。
type healthVerdict struct {
	NodeName string
	State    api.HostStatusHealthState
	// Previous は、保存されていた状態。未判定なら nil。
	Previous *api.HostStatusHealthState
	// Changed は、保存されていた状態から変わった場合に true。未判定からの判定も含む。
	Changed       bool
	LastHeartbeat *time.Time
}

// healthJudgement は、1回の判定ループの結果。
type healthJudgement struct {
	// SkipReason が空でない場合は、判定側の異常の疑いがあるため、どのノードも処置しない。
	SkipReason string
	Verdicts   []healthVerdict
}

// clusterHealthJudge は、ハートビート（LastUpdated）の新しさから、ノードの状態を判定する。
// 時刻は引数で受け取り、etcd や時計に依存しない。
type clusterHealthJudge struct {
	nodes   map[string]*nodeHealthMemory
	lastNow time.Time
	// mono は、判定ループの実経過時間（単調時計）の累計。
	mono time.Duration
	// monoMode は、時刻の飛びを検出した後に true になる。壁時計と他ノードの時計が整合しているとは限らないため、
	// ハートビートの経過時間を、更新を観測してからの単調時計の経過で判定する。
	monoMode bool
}

func newClusterHealthJudge() *clusterHealthJudge {
	return &clusterHealthJudge{nodes: make(map[string]*nodeHealthMemory)}
}

func (j *clusterHealthJudge) memory(name string) *nodeHealthMemory {
	m := j.nodes[name]
	if m == nil {
		m = &nodeHealthMemory{}
		j.nodes[name] = m
	}
	return m
}

// nodeAge は、ハートビートの経過時間を返す。時刻の飛びを検出した後は、壁時計ではなく、
// ハートビートの更新を観測してからの単調時計の経過時間を返す。
func (j *clusterHealthJudge) nodeAge(m *nodeHealthMemory, h api.HostStatus, now time.Time) time.Duration {
	if !j.monoMode {
		return heartbeatAge(now, h)
	}
	if h.LastUpdated == nil {
		return time.Duration(1<<63 - 1)
	}
	if !m.observed || !h.LastUpdated.Equal(m.observedHB) {
		m.observed = true
		m.observedHB = *h.LastUpdated
		m.observedAt = j.mono
	}
	return j.mono - m.observedAt
}

func (j *clusterHealthJudge) resetStreaks() {
	for _, m := range j.nodes {
		m.downStreak = 0
		m.freshStreak = 0
	}
}

// heartbeatAge は、ハートビートの経過時間を返す。未記録の場合は、最大値を返す。
func heartbeatAge(now time.Time, h api.HostStatus) time.Duration {
	if h.LastUpdated == nil {
		return time.Duration(1<<63 - 1)
	}
	return now.Sub(*h.LastUpdated)
}

// Judge は、全ノードの状態を判定する。
// self は、判定するノード（リーダー）自身の名前で、ハートビートを書いているため、常に Active とする。
// monoSinceLast は、前回の判定からの実経過時間（単調時計）。初回は 0 を渡す。
func (j *clusterHealthJudge) Judge(self string, hosts []api.HostStatus, now time.Time, monoSinceLast time.Duration) healthJudgement {
	self = strings.TrimSpace(self)

	j.mono += monoSinceLast
	if !j.lastNow.IsZero() {
		drift := now.Sub(j.lastNow) - monoSinceLast
		if drift < 0 {
			drift = -drift
		}
		if drift > clusterHealthClockJumpTolerance {
			j.lastNow = now
			j.monoMode = true
			j.nodes = make(map[string]*nodeHealthMemory)
			return healthJudgement{SkipReason: healthSkipClockJump}
		}
	}
	j.lastNow = now

	var named []api.HostStatus
	var others []api.HostStatus
	seen := make(map[string]struct{})
	for _, h := range hosts {
		if h.NodeName == nil || strings.TrimSpace(*h.NodeName) == "" {
			continue
		}
		name := strings.TrimSpace(*h.NodeName)
		seen[name] = struct{}{}
		named = append(named, h)
		if name != self {
			others = append(others, h)
		}
	}
	for name := range j.nodes {
		if _, ok := seen[name]; !ok {
			delete(j.nodes, name)
		}
	}

	for _, h := range others {
		if !j.monoMode && h.LastUpdated != nil && h.LastUpdated.Sub(now) > clusterHealthClockFutureTolerance {
			j.resetStreaks()
			return healthJudgement{SkipReason: healthSkipClockSkew}
		}
	}

	if len(others) >= clusterHealthMinOthersForAllStale {
		allStale := true
		for _, h := range others {
			if j.nodeAge(j.memory(strings.TrimSpace(*h.NodeName)), h, now) <= marmotd.DownHostThreshold {
				allStale = false
				break
			}
		}
		if allStale {
			j.resetStreaks()
			return healthJudgement{SkipReason: healthSkipAllOthersStale}
		}
	}

	verdicts := make([]healthVerdict, 0, len(named))
	for _, h := range named {
		name := strings.TrimSpace(*h.NodeName)
		var state api.HostStatusHealthState
		if name == self {
			state = api.Active
		} else {
			state = j.judgeNode(name, h, now)
		}
		verdicts = append(verdicts, healthVerdict{
			NodeName:      name,
			State:         state,
			Previous:      h.HealthState,
			Changed:       h.HealthState == nil || *h.HealthState != state,
			LastHeartbeat: h.LastUpdated,
		})
	}
	return healthJudgement{Verdicts: verdicts}
}

// judgeNode は、自ノード以外の1ノードの状態を判定する。
//
//	Active / Suspect → Down : 閾値（90秒）の超過を、連続して2回確認
//	Active → Suspect        : 閾値（30秒）の超過
//	Suspect → Active        : ハートビートが30秒以内に更新された
//	Down → Active           : 新しいハートビートを、連続して2回確認（Suspect は経由しない）
func (j *clusterHealthJudge) judgeNode(name string, h api.HostStatus, now time.Time) api.HostStatusHealthState {
	m := j.memory(name)
	age := j.nodeAge(m, h, now)

	if age > marmotd.DownHostThreshold {
		m.downStreak++
	} else {
		m.downStreak = 0
	}
	if h.LastUpdated != nil && age <= marmotd.SuspectHostThreshold {
		if !h.LastUpdated.Equal(m.lastHeartbeat) {
			m.freshStreak++
			m.lastHeartbeat = *h.LastUpdated
		}
	} else {
		m.freshStreak = 0
	}

	current := api.Active
	if h.HealthState != nil {
		current = *h.HealthState
	}

	if current == api.Down {
		if m.freshStreak >= clusterHealthRecoverConfirmations {
			m.freshStreak = 0
			return api.Active
		}
		return api.Down
	}
	if m.downStreak >= clusterHealthDownConfirmations {
		return api.Down
	}
	if age > marmotd.SuspectHostThreshold {
		return api.Suspect
	}
	return api.Active
}

// shouldWriteHealth は、判定結果を HostStatus に書く必要があるかを返す。
// 状態が変わったとき、最終判定時刻が古くなったとき、別のノードが判定したとき（リーダーの交代）に書く。
// 判定ループ（5秒）ごとに全ノードのレコードを書くと、ノードの定期更新との衝突と、etcd への
// 書き込みが増えるため、それ以外では書かない。
func shouldWriteHealth(h api.HostStatus, v healthVerdict, judgedBy string, now time.Time) bool {
	if v.Changed || h.HealthJudgedAt == nil {
		return true
	}
	if h.HealthJudgedBy == nil || *h.HealthJudgedBy != judgedBy {
		return true
	}
	return now.Sub(*h.HealthJudgedAt) >= clusterHealthJudgedRefresh
}
