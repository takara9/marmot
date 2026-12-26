package controller

import (
	"fmt"
	"log/slog"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/networkfabric"
)

// networkRecovery は、UNKNOWN のネットワークを戻す先の状態とメッセージ。
type networkRecovery struct {
	Status  int
	Message string
}

// judgeUnknownHeadNetworkRecovery は、UNKNOWN のヘッドのネットワークを戻す先を判定する。
// libvirt のネットワークの定義がなければ ERROR。あれば、ACTIVE のヘッドの既存の照合（オーバーレイ）を行い、
// 成功すれば ACTIVE、失敗すれば ERROR。host-bridge のように、オーバーレイでないネットワークは、
// 照合が何もしないため、定義の有無の確認だけになる。
// libvirt に問い合わせられない場合は、戻す先を決められないため、エラーを返す。
func judgeUnknownHeadNetworkRecovery(name string, exists func(name string) (bool, error), ensureOverlay func() error) (*networkRecovery, error) {
	found, err := exists(name)
	if err != nil {
		return nil, err
	}
	if !found {
		return &networkRecovery{Status: db.NETWORK_ERROR, Message: fmt.Sprintf("割当ノードの復帰後の照合に失敗: libvirt にネットワーク %s の定義がありません", name)}, nil
	}
	if err := ensureOverlay(); err != nil {
		return &networkRecovery{Status: db.NETWORK_ERROR, Message: fmt.Sprintf("割当ノードの復帰後の照合に失敗: %v", err)}, nil
	}
	return &networkRecovery{Status: db.NETWORK_ACTIVE}, nil
}

// reconcileUnknownNetwork は、自ノードに割り当てられた UNKNOWN のネットワークを、実体に合わせて戻す。
// 自ノードが Active と判定されるまでは何もしない。ハートビートが遅れているだけのノードで、
// UNKNOWN と実状態が、短い周期で入れ替わるのを防ぐため。
//
// 実体の確認は、ACTIVE のネットワークの既存の照合を再利用する。
//   - フォロワー：libvirt の定義とオーバーレイの確認（reconcileFollowerActiveNetwork）。
//   - ヘッド（フォロワーを持たない、ホストのブリッジなど）：libvirt の定義の有無とオーバーレイの確認。
//
// 成功すれば ACTIVE、失敗すれば ERROR に更新する（ERROR は、既存の自動復旧に任せる）。
// 更新は、現在も UNKNOWN の場合だけ行うため、照合の途中で、ヘッドの削除によって DELETING になった場合などは、
// 上書きしない。
func (c *networkController) reconcileUnknownNetwork(vnet api.VirtualNetwork, fabric networkfabric.NetworkFabric) {
	vnetID := api.VirtualNetworkID(vnet)

	active, err := c.marmot.NodeIsActive()
	if err != nil {
		slog.Warn("自ノードのホスト情報を取得できないため、UNKNOWN のネットワークの復帰をスキップ", "networkId", vnetID, "node", c.marmot.NodeName, "err", err)
		return
	}
	if !active {
		slog.Debug("自ノードが Active と判定されるまで、UNKNOWN のネットワークの復帰を待機", "networkId", vnetID, "node", c.marmot.NodeName)
		return
	}

	var recovery *networkRecovery
	if marmotd.IsFollowerNetwork(vnet) {
		recovery = &networkRecovery{Status: db.NETWORK_ACTIVE}
		if err := c.reconcileFollowerActiveNetwork(vnet, fabric); err != nil {
			recovery = &networkRecovery{Status: db.NETWORK_ERROR, Message: fmt.Sprintf("割当ノードの復帰後の照合に失敗: %v", err)}
		}
	} else {
		recovery, err = judgeUnknownHeadNetworkRecovery(vnet.Metadata.Name,
			func(name string) (bool, error) {
				_, found, err := c.marmot.Virt.GetVirtualNetworkByName(name)
				return found, err
			},
			func() error { return c.ensureOverlayMeshForNetwork(fabric, vnet) })
		if err != nil {
			slog.Warn("libvirt のネットワークを確認できないため、UNKNOWN の復帰をスキップ", "networkId", vnetID, "err", err)
			return
		}
	}

	if recovery.Status == db.NETWORK_ERROR {
		slog.Warn("UNKNOWN のネットワークの照合に失敗したため ERROR に更新", "networkId", vnetID, "message", recovery.Message)
	}
	applied, err := c.db.UpdateVirtualNetworkStatusIfCode(vnetID, db.NETWORK_UNKNOWN, recovery.Status, recovery.Message)
	if err != nil {
		slog.Error("UpdateVirtualNetworkStatusIfCode() failed; 次の周期で再試行します", "networkId", vnetID, "err", err)
		return
	}
	if !applied {
		slog.Info("ネットワークの状態が照合中に変更されたため、UNKNOWN の復帰をスキップ", "networkId", vnetID)
		return
	}
	slog.Info("UNKNOWN のネットワークを実体に合わせて戻した", "networkId", vnetID, "networkName", vnet.Metadata.Name, "status", db.NetworkStatus[recovery.Status])
}
