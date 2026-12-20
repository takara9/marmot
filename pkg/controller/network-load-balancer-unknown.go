package controller

import (
	"log/slog"
	"strings"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

// reconcileNetworkLoadBalancerUnknown は、自ノードに割り当てられた UNKNOWN の NLB を、戻す。
// 自ノードが Active と判定されるまでは何もしない。ハートビートが遅れているだけのノードで、
// UNKNOWN と実状態が、短い周期で入れ替わるのを防ぐため。
// バックエンドのサーバーが UNKNOWN のままの間は、UNKNOWN を維持する。UNKNOWN でなくなったら、ACTIVE に戻し、
// その後の状態（DEGRADED、CONFIGURING、FAILED など）は、既存の ACTIVE の照合に任せる。
func (c *nlbController) reconcileNetworkLoadBalancerUnknown(loadBalancer api.NetworkLoadBalancer) {
	loadBalancerID := api.NetworkLoadBalancerID(loadBalancer)

	active, err := c.marmot.NodeIsActive()
	if err != nil {
		slog.Warn("自ノードのホスト情報を取得できないため、UNKNOWN の NLB の復帰をスキップ", "id", loadBalancerID, "node", c.marmot.NodeName, "err", err)
		return
	}
	if !active {
		slog.Debug("自ノードが Active と判定されるまで、UNKNOWN の NLB の復帰を待機", "id", loadBalancerID, "node", c.marmot.NodeName)
		return
	}

	serverID := networkLoadBalancerManagedServerID(loadBalancer)
	if strings.TrimSpace(serverID) == "" {
		c.recoverNetworkLoadBalancer(loadBalancerID, db.NETWORK_LOAD_BALANCER_PENDING, "network load balancer server reference is missing")
		return
	}
	server, lookupErr := c.db.GetServerById(serverID)
	decision, err := decideUnknownBackendRecovery(server, lookupErr)
	if err != nil {
		slog.Warn("バックエンドのサーバーを取得できないため、UNKNOWN の NLB の復帰をスキップ", "id", loadBalancerID, "serverId", serverID, "err", err)
		return
	}
	switch decision {
	case backendRecovered:
		c.recoverNetworkLoadBalancer(loadBalancerID, db.NETWORK_LOAD_BALANCER_ACTIVE, "")
	case backendMissing:
		c.recoverNetworkLoadBalancer(loadBalancerID, db.NETWORK_LOAD_BALANCER_PENDING, "network load balancer server disappeared")
	}
}

// recoverNetworkLoadBalancer は、現在も UNKNOWN の場合だけ、NLB の状態を更新する。
func (c *nlbController) recoverNetworkLoadBalancer(loadBalancerID string, status int, message string) {
	applied, err := c.db.UpdateNetworkLoadBalancerStatusIfCode(loadBalancerID, db.NETWORK_LOAD_BALANCER_UNKNOWN, status, message)
	if err != nil {
		slog.Error("UpdateNetworkLoadBalancerStatusIfCode() failed; 次の周期で再試行します", "id", loadBalancerID, "err", err)
		return
	}
	if !applied {
		slog.Info("NLB の状態が照合中に変更されたため、UNKNOWN の復帰をスキップ", "id", loadBalancerID)
		return
	}
	slog.Info("UNKNOWN の NLB を戻した", "id", loadBalancerID, "status", db.NetworkLoadBalancerStatus[status])
}

// markNetworkLoadBalancerUnknownForBackend は、ACTIVE の NLB を、バックエンドのサーバーが UNKNOWN のために、
// UNKNOWN にする。現在も同じ状態の場合だけ更新する。
func (c *nlbController) markNetworkLoadBalancerUnknownForBackend(loadBalancer api.NetworkLoadBalancer) {
	if loadBalancer.Status == nil {
		return
	}
	loadBalancerID := api.NetworkLoadBalancerID(loadBalancer)
	applied, err := c.db.UpdateNetworkLoadBalancerStatusIfCode(loadBalancerID, loadBalancer.Status.StatusCode, db.NETWORK_LOAD_BALANCER_UNKNOWN, backendUnknownMessage)
	if err != nil {
		slog.Error("UpdateNetworkLoadBalancerStatusIfCode() failed; 次の周期で再試行します", "id", loadBalancerID, "err", err)
		return
	}
	if applied {
		slog.Warn("バックエンドのサーバーが UNKNOWN のため、NLB を UNKNOWN にしました", "id", loadBalancerID)
	}
}
