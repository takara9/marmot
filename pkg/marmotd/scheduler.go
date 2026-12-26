package marmotd

import (
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/takara9/marmot/api"
)

const (
	// アクティブとみなすHostStatusの最終更新からの許容時間
	// HostControllerが10秒間隔で更新するため、3サイクル分を許容する
	ActiveHostThreshold = 30 * time.Second

	// SuspectHostThreshold は、ハートビートがこの時間を超えて更新されないノードを、疑い（Suspect）と判定する閾値。
	// スケジューラーの配置対象の判定（ActiveHostThreshold）と同じ値を共有する。
	SuspectHostThreshold = ActiveHostThreshold

	// DownHostThreshold は、ハートビートがこの時間を超えて更新されないノードを、停止（Down）と判定する閾値。
	// ハートビートの約9回分。収集の詰まりや etcd の一時的な遅延、時計のずれで、誤って確定しない値にしている。
	DownHostThreshold = 90 * time.Second
)

var ErrNoActiveHosts = errors.New("scheduler: no active hosts available")

// filterActiveHosts は LastUpdated が ActiveHostThreshold 以内のホストのみを返す
func filterActiveHosts(statuses []api.HostStatus) []api.HostStatus {
	cutoff := time.Now().Add(-ActiveHostThreshold)
	var active []api.HostStatus
	for _, s := range statuses {
		if s.LastUpdated != nil && s.LastUpdated.After(cutoff) {
			active = append(active, s)
		}
	}
	return active
}

// IsSchedulerLeader は nodeName が選挙で選ばれたスケジューラーリーダーか判定する。
// リーダーは LeaderElector（etcd の選挙）が決め、SetSchedulerLeaderResolver で登録された取得元から参照する。
// 選挙が未開始、またはリーダー不明の間は、どのノードもリーダーではない。
func IsSchedulerLeader(nodeName string, _ []api.HostStatus) bool {
	nodeName = strings.TrimSpace(nodeName)
	if nodeName == "" {
		return false
	}
	leader := currentSchedulerLeader()
	return leader != "" && leader == nodeName
}

// SelectNode はアクティブなホスト群からスコアが最良のノード名を返す。
// スコアは割り当て済みVM数（TotalVMs, 少ないほど優先）。同点の場合は NodeName 昇順。
func SelectNode(statuses []api.HostStatus) (string, error) {
	active := filterActiveHosts(statuses)
	if len(active) == 0 {
		return "", ErrNoActiveHosts
	}

	// NodeName が設定されているホストのみ対象
	var candidates []api.HostStatus
	for _, s := range active {
		if s.NodeName != nil && *s.NodeName != "" {
			candidates = append(candidates, s)
		}
	}
	if len(candidates) == 0 {
		return "", ErrNoActiveHosts
	}

	sort.Slice(candidates, func(i, j int) bool {
		allocatedI := allocatedVMs(candidates[i])
		allocatedJ := allocatedVMs(candidates[j])
		if allocatedI != allocatedJ {
			return allocatedI < allocatedJ
		}
		// 同点の場合はノード名昇順（決定的な選択）
		return *candidates[i].NodeName < *candidates[j].NodeName
	})

	return *candidates[0].NodeName, nil
}

// allocatedVMs は HostAllocation.TotalVMs の値を返す。未設定の場合は 0。
func allocatedVMs(s api.HostStatus) int {
	if s.Allocation != nil && s.Allocation.TotalVMs != nil {
		return *s.Allocation.TotalVMs
	}
	return 0
}

// IsIscsiServer は nodeName が iSCSI ターゲットサーバーを担当するホストかを判定する。
//
// 判定ルール:
//  1. アクティブなホストの HostStatus に IscsiServer=true が存在する場合、
//     そのホストが担当する（nodeName の IscsiServer が true であれば true を返す）。
//  2. どのホストにも IscsiServer=true が設定されていない場合は、
//     スケジューラーリーダー（選挙で選ばれたノード）が担当する。
func IsIscsiServer(nodeName string, statuses []api.HostStatus) bool {
	active := filterActiveHosts(statuses)
	if len(active) == 0 {
		return false
	}

	// IscsiServer=true を持つアクティブなホストが存在するか確認する
	for _, s := range active {
		if s.IscsiServer != nil && *s.IscsiServer {
			// 明示的に指定されているので、自ノードが指定されているかを返す
			for _, as := range active {
				if as.NodeName != nil && *as.NodeName == nodeName {
					return as.IscsiServer != nil && *as.IscsiServer
				}
			}
			return false
		}
	}

	// フォールバック: スケジューラーリーダーが担当
	return IsSchedulerLeader(nodeName, statuses)
}
