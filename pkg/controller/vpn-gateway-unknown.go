package controller

import (
	"log/slog"
	"strings"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

// reconcileVpnGatewayUnknown は、自ノードに割り当てられた UNKNOWN の VPN ゲートウェイを、戻す。
// 自ノードが Active と判定されるまでは何もしない。ハートビートが遅れているだけのノードで、
// UNKNOWN と実状態が、短い周期で入れ替わるのを防ぐため。
// バックエンドのサーバーが UNKNOWN のままの間は、UNKNOWN を維持する。UNKNOWN でなくなったら、ACTIVE に戻し、
// その後の状態は、既存の ACTIVE の照合（構成の差異の検出など）に任せる。
func (c *vpnController) reconcileVpnGatewayUnknown(vpnGateway api.VpnGateway) {
	vpnGatewayID := api.VpnGatewayID(vpnGateway)

	active, err := c.marmot.NodeIsActive()
	if err != nil {
		slog.Warn("自ノードのホスト情報を取得できないため、UNKNOWN の VPN ゲートウェイの復帰をスキップ", "id", vpnGatewayID, "node", c.marmot.NodeName, "err", err)
		return
	}
	if !active {
		slog.Debug("自ノードが Active と判定されるまで、UNKNOWN の VPN ゲートウェイの復帰を待機", "id", vpnGatewayID, "node", c.marmot.NodeName)
		return
	}

	serverID := vpnGatewayManagedServerID(vpnGateway)
	if strings.TrimSpace(serverID) == "" {
		c.recoverVpnGateway(vpnGatewayID, db.VPN_GATEWAY_PENDING, "vpn gateway server reference is missing")
		return
	}
	server, lookupErr := c.db.GetServerById(serverID)
	decision, err := decideUnknownBackendRecovery(server, lookupErr)
	if err != nil {
		slog.Warn("バックエンドのサーバーを取得できないため、UNKNOWN の VPN ゲートウェイの復帰をスキップ", "id", vpnGatewayID, "serverId", serverID, "err", err)
		return
	}
	switch decision {
	case backendRecovered:
		c.recoverVpnGateway(vpnGatewayID, db.VPN_GATEWAY_ACTIVE, "")
	case backendMissing:
		c.recoverVpnGateway(vpnGatewayID, db.VPN_GATEWAY_PENDING, "vpn gateway server disappeared")
	}
}

// recoverVpnGateway は、現在も UNKNOWN の場合だけ、VPN ゲートウェイの状態を更新する。
func (c *vpnController) recoverVpnGateway(vpnGatewayID string, status int, message string) {
	applied, err := c.db.UpdateVpnGatewayStatusIfCode(vpnGatewayID, db.VPN_GATEWAY_UNKNOWN, status, message)
	if err != nil {
		slog.Error("UpdateVpnGatewayStatusIfCode() failed; 次の周期で再試行します", "id", vpnGatewayID, "err", err)
		return
	}
	if !applied {
		slog.Info("VPN ゲートウェイの状態が照合中に変更されたため、UNKNOWN の復帰をスキップ", "id", vpnGatewayID)
		return
	}
	slog.Info("UNKNOWN の VPN ゲートウェイを戻した", "id", vpnGatewayID, "status", db.VpnGatewayStatus[status])
}

// markVpnGatewayUnknownForBackend は、ACTIVE の VPN ゲートウェイを、バックエンドのサーバーが UNKNOWN のために、
// UNKNOWN にする。現在も ACTIVE の場合だけ更新する。
func (c *vpnController) markVpnGatewayUnknownForBackend(vpnGatewayID string) {
	applied, err := c.db.UpdateVpnGatewayStatusIfCode(vpnGatewayID, db.VPN_GATEWAY_ACTIVE, db.VPN_GATEWAY_UNKNOWN, backendUnknownMessage)
	if err != nil {
		slog.Error("UpdateVpnGatewayStatusIfCode() failed; 次の周期で再試行します", "id", vpnGatewayID, "err", err)
		return
	}
	if applied {
		slog.Warn("バックエンドのサーバーが UNKNOWN のため、VPN ゲートウェイを UNKNOWN にしました", "id", vpnGatewayID)
	}
}
