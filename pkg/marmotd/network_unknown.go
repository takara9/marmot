package marmotd

import (
	"fmt"
	"strings"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

// IsFollowerNetwork は、ヘッドからの同期で作られたフォロワーのネットワークかを返す（ラベル syncRole が follower）。
func IsFollowerNetwork(vnet api.VirtualNetwork) bool {
	if vnet.Metadata.Labels == nil {
		return false
	}
	return db.GetNetworkSyncRole(*vnet.Metadata.Labels) == "follower"
}

// HeadNetworkIDsWithFollowers は、フォロワーを持つヘッドのネットワークの ID の集合を返す
// （フォロワーのラベル headNetworkId が指す ID）。
func HeadNetworkIDsWithFollowers(networks []api.VirtualNetwork) map[string]struct{} {
	ids := make(map[string]struct{})
	for _, n := range networks {
		if !IsFollowerNetwork(n) {
			continue
		}
		if headID := db.GetHeadNetworkID(*n.Metadata.Labels); headID != "" {
			ids[headID] = struct{}{}
		}
	}
	return ids
}

// IsNetworkUnknownTarget は、割当ノードが Down のとき、UNKNOWN にする対象のネットワークかを返す。
// フォロワーは対象にする。ヘッド（ラベルなしを含む）は、他のノードにフォロワーを持たない場合だけ、
// 対象にする（ノード専用の host-bridge など）。フォロワーを持つヘッドは、他のノードのフォロワーの
// 同期元になり、オーバーレイ全体の整合の処理への影響を確認するまで、対象外とする。
// headsWithFollowers は、HeadNetworkIDsWithFollowers の結果。
func IsNetworkUnknownTarget(vnet api.VirtualNetwork, headsWithFollowers map[string]struct{}) bool {
	if IsFollowerNetwork(vnet) {
		return true
	}
	_, hasFollowers := headsWithFollowers[api.VirtualNetworkID(vnet)]
	return !hasFollowers
}

// NodeIsActive は、クラスタコントローラーが、自ノードを Active と判定しているかを返す。
// UNKNOWN のオブジェクトを戻すときの条件に使う。ハートビートが遅れているだけのノードで、
// UNKNOWN と実状態が、短い周期で入れ替わるのを防ぐため。
func (m *Marmot) NodeIsActive() (bool, error) {
	host, err := m.Db.GetHostStatus(m.NodeName)
	if err != nil {
		return false, err
	}
	return hostHealthIsActive(host), nil
}

// shouldRejectUnknownNetworkOp は、UNKNOWN のネットワークへの操作（更新、削除）を拒否するかを返す。
// allowWhenNodeRemoved が true の場合は、割当ノードがクラスタから取り除かれている（maadm cluster prune-node の実行後）と、
// ノードが復帰しないため、拒否しない（削除に使う）。割当ノードが未設定の場合も、拒否しない。
func shouldRejectUnknownNetworkOp(vnet api.VirtualNetwork, allowWhenNodeRemoved bool, hostExists func(nodeName string) (bool, error)) (bool, error) {
	if vnet.Status == nil || vnet.Status.StatusCode != db.NETWORK_UNKNOWN {
		return false, nil
	}
	if vnet.Metadata.NodeName == nil || strings.TrimSpace(*vnet.Metadata.NodeName) == "" {
		return false, nil
	}
	if !allowWhenNodeRemoved {
		return true, nil
	}
	return hostExists(strings.TrimSpace(*vnet.Metadata.NodeName))
}

// networkUnknownMessage は、UNKNOWN のネットワークへの操作を拒否するときのメッセージを返す。
func networkUnknownMessage(vnet api.VirtualNetwork, operation string) string {
	node := "(不明)"
	if vnet.Metadata.NodeName != nil && strings.TrimSpace(*vnet.Metadata.NodeName) != "" {
		node = strings.TrimSpace(*vnet.Metadata.NodeName)
	}
	return fmt.Sprintf("ネットワーク %s は UNKNOWN 状態のため、%sを拒否しました。割当ノード %s と疎通がなく、ネットワークの実体を確認できません。ノードの復帰を待ってください",
		vnet.Metadata.Name, operation, node)
}
