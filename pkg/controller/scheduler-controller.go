package controller

import (
	"context"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
)

const (
	SCHEDULER_CONTROLLER_INTERVAL = 5 * time.Second

	schedulerWatchMinInterval   = time.Second
	schedulerWatchRetryInterval = time.Second
)

type schedulerController struct {
	marmot   *marmotd.Marmot
	elector  *marmotd.LeaderElector
	stopChan chan struct{}
	doneChan chan struct{}
	stopOnce sync.Once
}

// StartSchedulerController はスケジューラーコントローラーを起動する。
// リーダーノードのみが実際のスケジューリングを実行する。
func StartSchedulerController(node string, etcdUrl string) (*schedulerController, error) {
	var c schedulerController
	var err error

	c.stopChan = make(chan struct{})
	c.doneChan = make(chan struct{})
	c.marmot, err = marmotd.NewMarmot(node, etcdUrl)
	if err != nil {
		slog.Error("Failed to create marmot instance for scheduler controller", "err", err)
		return nil, err
	}

	// 全コントローラーが参照するリーダー判定の取得元として、etcd の選挙を開始する
	c.elector, err = marmotd.NewLeaderElector(c.marmot.Db.Cli, node, marmotd.SchedulerElectionKey, marmotd.LeaderElectionTTLSeconds)
	if err != nil {
		slog.Error("Failed to start scheduler leader election", "err", err)
		return nil, err
	}
	marmotd.SetSchedulerLeaderResolver(c.elector.Leader)

	go func() {
		defer close(c.doneChan)
		ctx, cancel := context.WithCancel(context.Background())
		notifications := make(chan struct{}, 1)
		watchDone := make(chan struct{})
		go func() {
			defer close(watchDone)
			watchResourceChanges(ctx, c.marmot.Db.Cli.Watch, db.ServerPrefix, "Scheduler", notifications, schedulerWatchRetryInterval)
		}()
		runServerController(c.stopChan, notifications, SCHEDULER_CONTROLLER_INTERVAL, schedulerWatchMinInterval, c.schedulerControllerLoop)
		cancel()
		<-watchDone
		slog.Debug("スケジューラーコントローラー停止")
	}()
	return &c, nil
}

// Stop はスケジューラーコントローラーを停止する。
func (c *schedulerController) Stop() {
	if c == nil {
		return
	}
	c.stopOnce.Do(func() {
		if c.stopChan != nil {
			close(c.stopChan)
		}
	})
	if c.doneChan != nil {
		<-c.doneChan
	}
	// リースを解放して、他ノードへ速やかにリーダーを譲る
	marmotd.SetSchedulerLeaderResolver(nil)
	c.elector.Stop()
}

// schedulerControllerLoop はリーダーノードで未割り当ての PENDING サーバーにノードを割り当てる。
func (c *schedulerController) schedulerControllerLoop() {
	slog.Debug("スケジューラーコントローラーの制御ループ実行", "node", c.marmot.NodeName, "time", time.Now().Format("2006-01-02 15:04:05"))

	// 全ホストステータスを取得してアクティブなホスト一覧を構築
	statuses, err := c.marmot.Db.GetAllHostStatus()
	if err != nil {
		slog.Error("GetAllHostStatus() failed", "err", err)
		return
	}

	// リーダーでなければスケジューリングをスキップ
	if !marmotd.IsSchedulerLeader(c.marmot.NodeName, statuses) {
		slog.Debug("スケジューラーリーダーではないためスキップ", "node", c.marmot.NodeName)
		return
	}
	slog.Debug("スケジューラーリーダーとして動作中", "node", c.marmot.NodeName)

	// 全サーバーを取得して未割り当て PENDING サーバーを検出
	servers, err := c.marmot.Db.GetServers()
	if err != nil {
		slog.Error("GetServers() failed", "err", err)
		return
	}

	activeNodes := activeNodeNames(statuses)
	if len(activeNodes) == 0 {
		slog.Warn("スケジューリング対象のアクティブノードが見つかりません")
		return
	}

	nodeLoads := buildNodeLoads(activeNodes, servers)

	for _, server := range servers {
		// PENDING 状態でない場合はスキップ
		if server.Status == nil || server.Status.StatusCode != db.SERVER_PENDING {
			continue
		}

		assignedNode := ""
		if server.Metadata.NodeName != nil {
			assignedNode = strings.TrimSpace(*server.Metadata.NodeName)
		}
		cpuModel := ""
		if server.Spec.CpuModel != nil {
			cpuModel = strings.TrimSpace(*server.Spec.CpuModel)
		}

		// metadata.nodeName が指定済みの場合は存在チェックのみ行い、未知ノードなら ERROR に更新する。
		// spec.cpuModel も指定されている場合は、そのノードの CPU モデルが一致しなければ ERROR に更新する。
		if assignedNode != "" {
			if !clusterHasNode(statuses, assignedNode) {
				msg := "metadata.nodeName=" + assignedNode + " はクラスタ内に存在しません"
				slog.Warn("存在しない nodeName が指定されたサーバーを ERROR に更新", "serverId", api.ServerID(server), "nodeName", assignedNode)
					if dbErr := c.marmot.Db.UpdateServerStatus(api.ServerID(server), db.SERVER_ERROR, msg); dbErr != nil {
						slog.Error("UpdateServerStatus() failed", "serverId", api.ServerID(server), "err", dbErr)
					}
			} else if cpuModel != "" && !strings.EqualFold(nodeCPUModel(statuses, assignedNode), cpuModel) {
				msg := "metadata.nodeName=" + assignedNode + " の CPU モデルが spec.cpuModel=" + cpuModel + " と一致しません"
				slog.Warn("nodeName の CPU モデルが cpuModel と一致しないサーバーを ERROR に更新", "serverId", api.ServerID(server), "nodeName", assignedNode, "cpuModel", cpuModel)
				if _, dbErr := c.marmot.Db.UpdateServerStatusIfCode(api.ServerID(server), db.SERVER_PENDING, db.SERVER_ERROR, msg); dbErr != nil {
					slog.Error("UpdateServerStatus() failed", "serverId", api.ServerID(server), "err", dbErr)
				}
			}
			continue
		}

		// spec.cpuModel が指定された場合は、CPU モデルが一致するノードだけを配置候補にする。
		// 一致するアクティブなノードが無い間は PENDING のまま待機する。
		candidates := nodesMatchingCPUModel(activeNodes, statuses, cpuModel)
		if len(candidates) == 0 {
			slog.Warn("spec.cpuModel に一致するアクティブなノードが無いため PENDING のまま待機", "serverId", api.ServerID(server), "cpuModel", cpuModel)
			continue
		}

		// 同一ループ内で均等化するため、ローカルの負荷カウントを使って選定する。
		targetNode, err := selectLeastLoadedNode(candidates, nodeLoads)
		if err != nil {
			slog.Error("selectLeastLoadedNode() failed", "err", err, "serverId", api.ServerID(server))
			continue
		}

		// ノードを割り当て
		if err := c.marmot.Db.AssignNodeToServer(api.ServerID(server), targetNode); err != nil {
			slog.Warn("AssignNodeToServer() failed", "err", err, "serverId", api.ServerID(server), "targetNode", targetNode)
			continue
		}
		nodeLoads[targetNode]++
		slog.Debug("サーバーにノードを割り当てました", "serverId", api.ServerID(server), "targetNode", targetNode)
	}
}

func activeNodeNames(statuses []api.HostStatus) []string {
	active := make([]string, 0)
	cutoff := time.Now().Add(-marmotd.ActiveHostThreshold)
	for _, st := range statuses {
		if st.LastUpdated == nil || !st.LastUpdated.After(cutoff) {
			continue
		}
		if st.NodeName == nil {
			continue
		}
		if st.Unschedulable != nil && *st.Unschedulable {
			continue
		}
		nodeName := strings.TrimSpace(*st.NodeName)
		if nodeName == "" {
			continue
		}
		active = append(active, nodeName)
	}
	return active
}

func buildNodeLoads(activeNodes []string, servers []api.Server) map[string]int {
	loads := make(map[string]int, len(activeNodes))
	for _, node := range activeNodes {
		loads[node] = 0
	}

	for _, server := range servers {
		if server.Metadata.NodeName == nil {
			continue
		}
		nodeName := strings.TrimSpace(*server.Metadata.NodeName)
		if nodeName == "" {
			continue
		}
		if _, exists := loads[nodeName]; !exists {
			continue
		}
		if server.Status != nil && server.Status.StatusCode == db.SERVER_DELETING {
			continue
		}
		loads[nodeName]++
	}

	return loads
}

func selectLeastLoadedNode(activeNodes []string, nodeLoads map[string]int) (string, error) {
	if len(activeNodes) == 0 {
		return "", marmotd.ErrNoActiveHosts
	}

	candidates := append([]string(nil), activeNodes...)
	sort.Slice(candidates, func(i, j int) bool {
		loadI := nodeLoads[candidates[i]]
		loadJ := nodeLoads[candidates[j]]
		if loadI != loadJ {
			return loadI < loadJ
		}
		return candidates[i] < candidates[j]
	})

	return candidates[0], nil
}

// nodeCPUModel は、指定ノードの HostStatus に記録された CPU モデルを返す。未記録の場合は空文字。
func nodeCPUModel(statuses []api.HostStatus, nodeName string) string {
	target := strings.TrimSpace(nodeName)
	for _, st := range statuses {
		if st.NodeName == nil || strings.TrimSpace(*st.NodeName) != target {
			continue
		}
		if st.Capacity == nil || st.Capacity.CpuModel == nil {
			return ""
		}
		return strings.TrimSpace(*st.Capacity.CpuModel)
	}
	return ""
}

// nodesMatchingCPUModel は、cpuModel と CPU モデルが一致する(大文字小文字を無視した完全一致)ノードだけを返す。
// cpuModel が空の場合は candidates をそのまま返す。
func nodesMatchingCPUModel(candidates []string, statuses []api.HostStatus, cpuModel string) []string {
	want := strings.TrimSpace(cpuModel)
	if want == "" {
		return candidates
	}
	matched := make([]string, 0, len(candidates))
	for _, node := range candidates {
		if strings.EqualFold(nodeCPUModel(statuses, node), want) {
			matched = append(matched, node)
		}
	}
	return matched
}

func clusterHasNode(statuses []api.HostStatus, nodeName string) bool {
	target := strings.TrimSpace(nodeName)
	if target == "" {
		return false
	}

	for _, st := range statuses {
		if st.NodeName == nil {
			continue
		}
		if strings.TrimSpace(*st.NodeName) == target {
			return true
		}
	}

	return false
}
