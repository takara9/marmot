package controller

import (
	"log/slog"
	"strings"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

// reconcileApplicationLoadBalancerUnknown は、自ノードに割り当てられた UNKNOWN の ALB を、戻す。
// 自ノードが Active と判定されるまでは何もしない。ハートビートが遅れているだけのノードで、
// UNKNOWN と実状態が、短い周期で入れ替わるのを防ぐため。
// バックエンドのサーバーが UNKNOWN のままの間は、UNKNOWN を維持する。UNKNOWN でなくなったら、ACTIVE に戻し、
// その後の状態（DEGRADED、CONFIGURING、FAILED など）は、既存の ACTIVE の照合に任せる。
// UNKNOWN になる前が DEGRADED だった場合は、いったん ACTIVE に戻り、次の照合で DEGRADED に戻る。
func (c *albController) reconcileApplicationLoadBalancerUnknown(loadBalancer api.ApplicationLoadBalancer) {
	loadBalancerID := api.LoadBalancerID(loadBalancer)

	active, err := c.marmot.NodeIsActive()
	if err != nil {
		slog.Warn("自ノードのホスト情報を取得できないため、UNKNOWN の ALB の復帰をスキップ", "id", loadBalancerID, "node", c.marmot.NodeName, "err", err)
		return
	}
	if !active {
		slog.Debug("自ノードが Active と判定されるまで、UNKNOWN の ALB の復帰を待機", "id", loadBalancerID, "node", c.marmot.NodeName)
		return
	}

	serverID := applicationLoadBalancerManagedServerID(loadBalancer)
	if strings.TrimSpace(serverID) == "" {
		c.recoverApplicationLoadBalancer(loadBalancerID, db.LOAD_BALANCER_PENDING, "load balancer server reference is missing")
		return
	}
	server, lookupErr := c.db.GetServerById(serverID)
	decision, err := decideUnknownBackendRecovery(server, lookupErr)
	if err != nil {
		slog.Warn("バックエンドのサーバーを取得できないため、UNKNOWN の ALB の復帰をスキップ", "id", loadBalancerID, "serverId", serverID, "err", err)
		return
	}
	switch decision {
	case backendRecovered:
		c.recoverApplicationLoadBalancer(loadBalancerID, db.LOAD_BALANCER_ACTIVE, "")
	case backendMissing:
		c.recoverApplicationLoadBalancer(loadBalancerID, db.LOAD_BALANCER_PENDING, "load balancer server disappeared")
	}
}

// recoverApplicationLoadBalancer は、現在も UNKNOWN の場合だけ、ALB の状態を更新する。
func (c *albController) recoverApplicationLoadBalancer(loadBalancerID string, status int, message string) {
	applied, err := c.db.UpdateLoadBalancerStatusIfCode(loadBalancerID, db.LOAD_BALANCER_UNKNOWN, status, message)
	if err != nil {
		slog.Error("UpdateLoadBalancerStatusIfCode() failed; 次の周期で再試行します", "id", loadBalancerID, "err", err)
		return
	}
	if !applied {
		slog.Info("ALB の状態が照合中に変更されたため、UNKNOWN の復帰をスキップ", "id", loadBalancerID)
		return
	}
	slog.Info("UNKNOWN の ALB を戻した", "id", loadBalancerID, "status", db.LoadBalancerStatus[status])
}

// markApplicationLoadBalancerUnknownForBackend は、ACTIVE または DEGRADED の ALB を、バックエンドのサーバーが
// UNKNOWN のために、UNKNOWN にする。現在も同じ状態の場合だけ更新する。
func (c *albController) markApplicationLoadBalancerUnknownForBackend(loadBalancer api.ApplicationLoadBalancer) {
	if loadBalancer.Status == nil {
		return
	}
	loadBalancerID := api.LoadBalancerID(loadBalancer)
	applied, err := c.db.UpdateLoadBalancerStatusIfCode(loadBalancerID, loadBalancer.Status.StatusCode, db.LOAD_BALANCER_UNKNOWN, backendUnknownMessage)
	if err != nil {
		slog.Error("UpdateLoadBalancerStatusIfCode() failed; 次の周期で再試行します", "id", loadBalancerID, "err", err)
		return
	}
	if applied {
		slog.Warn("バックエンドのサーバーが UNKNOWN のため、ALB を UNKNOWN にしました", "id", loadBalancerID)
	}
}
