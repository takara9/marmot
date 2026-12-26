package controller

import (
	"log/slog"
	"strings"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

// reconcileGatewayUnknown は、自ノードに割り当てられた UNKNOWN のゲートウェイを、戻す。
// 自ノードが Active と判定されるまでは何もしない。ハートビートが遅れているだけのノードで、
// UNKNOWN と実状態が、短い周期で入れ替わるのを防ぐため。
// バックエンドのサーバーが UNKNOWN のままの間は、UNKNOWN を維持する。UNKNOWN でなくなったら、ACTIVE に戻し、
// その後の状態は、既存の ACTIVE の照合（構成の差異の検出など）に任せる。
func (c *gwController) reconcileGatewayUnknown(gateway api.Gateway) {
	gatewayID := api.GatewayID(gateway)

	active, err := c.marmot.NodeIsActive()
	if err != nil {
		slog.Warn("自ノードのホスト情報を取得できないため、UNKNOWN のゲートウェイの復帰をスキップ", "gatewayId", gatewayID, "node", c.marmot.NodeName, "err", err)
		return
	}
	if !active {
		slog.Debug("自ノードが Active と判定されるまで、UNKNOWN のゲートウェイの復帰を待機", "gatewayId", gatewayID, "node", c.marmot.NodeName)
		return
	}

	serverID := gatewayManagedServerID(gateway)
	if strings.TrimSpace(serverID) == "" {
		c.recoverGateway(gatewayID, db.GATEWAY_PENDING, "gateway server reference is missing")
		return
	}
	server, lookupErr := c.db.GetServerById(serverID)
	decision, err := decideUnknownBackendRecovery(server, lookupErr)
	if err != nil {
		slog.Warn("バックエンドのサーバーを取得できないため、UNKNOWN のゲートウェイの復帰をスキップ", "gatewayId", gatewayID, "serverId", serverID, "err", err)
		return
	}
	switch decision {
	case backendRecovered:
		c.recoverGateway(gatewayID, db.GATEWAY_ACTIVE, "")
	case backendMissing:
		c.recoverGateway(gatewayID, db.GATEWAY_PENDING, "gateway server disappeared")
	}
}

// recoverGateway は、現在も UNKNOWN の場合だけ、ゲートウェイの状態を更新する。
func (c *gwController) recoverGateway(gatewayID string, status int, message string) {
	applied, err := c.db.UpdateGatewayStatusIfCode(gatewayID, db.GATEWAY_UNKNOWN, status, message)
	if err != nil {
		slog.Error("UpdateGatewayStatusIfCode() failed; 次の周期で再試行します", "gatewayId", gatewayID, "err", err)
		return
	}
	if !applied {
		slog.Info("ゲートウェイの状態が照合中に変更されたため、UNKNOWN の復帰をスキップ", "gatewayId", gatewayID)
		return
	}
	slog.Info("UNKNOWN のゲートウェイを戻した", "gatewayId", gatewayID, "status", db.GatewayStatus[status])
}

// markGatewayUnknownForBackend は、ACTIVE のゲートウェイを、バックエンドのサーバーが UNKNOWN のために、
// UNKNOWN にする。現在も ACTIVE の場合だけ更新する。
func (c *gwController) markGatewayUnknownForBackend(gatewayID string) {
	applied, err := c.db.UpdateGatewayStatusIfCode(gatewayID, db.GATEWAY_ACTIVE, db.GATEWAY_UNKNOWN, backendUnknownMessage)
	if err != nil {
		slog.Error("UpdateGatewayStatusIfCode() failed; 次の周期で再試行します", "gatewayId", gatewayID, "err", err)
		return
	}
	if applied {
		slog.Warn("バックエンドのサーバーが UNKNOWN のため、ゲートウェイを UNKNOWN にしました", "gatewayId", gatewayID)
	}
}
