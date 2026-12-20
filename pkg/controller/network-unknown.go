package controller

import (
	"fmt"
	"log/slog"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/networkfabric"
)

// reconcileUnknownNetwork は、自ノードに割り当てられた UNKNOWN のフォロワーのネットワークを、実体に合わせて戻す。
// 自ノードが Active と判定されるまでは何もしない。ハートビートが遅れているだけのノードで、
// UNKNOWN と実状態が、短い周期で入れ替わるのを防ぐため。
//
// 実体の確認は、ACTIVE のフォロワーの既存の照合（libvirt の定義とオーバーレイの確認）を再利用する。
// 成功すれば ACTIVE、失敗すれば ERROR に更新する（ERROR は、既存の自動復旧に任せる）。
// 更新は、現在も UNKNOWN の場合だけ行うため、照合の途中で、ヘッドの削除によって DELETING になった場合などは、
// 上書きしない。
func (c *networkController) reconcileUnknownNetwork(vnet api.VirtualNetwork, fabric networkfabric.NetworkFabric) {
	vnetID := api.VirtualNetworkID(vnet)
	if !marmotd.IsFollowerNetwork(vnet) {
		return
	}

	active, err := c.marmot.NodeIsActive()
	if err != nil {
		slog.Warn("自ノードのホスト情報を取得できないため、UNKNOWN のネットワークの復帰をスキップ", "networkId", vnetID, "node", c.marmot.NodeName, "err", err)
		return
	}
	if !active {
		slog.Debug("自ノードが Active と判定されるまで、UNKNOWN のネットワークの復帰を待機", "networkId", vnetID, "node", c.marmot.NodeName)
		return
	}

	if err := c.reconcileFollowerActiveNetwork(vnet, fabric); err != nil {
		message := fmt.Sprintf("割当ノードの復帰後の照合に失敗: %v", err)
		slog.Warn("UNKNOWN のネットワークの照合に失敗したため ERROR に更新", "networkId", vnetID, "err", err)
		if _, dbErr := c.db.UpdateVirtualNetworkStatusIfCode(vnetID, db.NETWORK_UNKNOWN, db.NETWORK_ERROR, message); dbErr != nil {
			slog.Error("UpdateVirtualNetworkStatusIfCode() failed; 次の周期で再試行します", "networkId", vnetID, "err", dbErr)
		}
		return
	}

	applied, err := c.db.UpdateVirtualNetworkStatusIfCode(vnetID, db.NETWORK_UNKNOWN, db.NETWORK_ACTIVE, "")
	if err != nil {
		slog.Error("UpdateVirtualNetworkStatusIfCode() failed; 次の周期で再試行します", "networkId", vnetID, "err", err)
		return
	}
	if !applied {
		slog.Info("ネットワークの状態が照合中に変更されたため、UNKNOWN の復帰をスキップ", "networkId", vnetID)
		return
	}
	slog.Info("UNKNOWN のネットワークを ACTIVE に戻した", "networkId", vnetID, "networkName", vnet.Metadata.Name)
}
