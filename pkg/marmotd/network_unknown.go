package marmotd

import (
	"fmt"
	"strings"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

// IsFollowerNetwork は、ヘッドからの同期で作られたフォロワーのネットワークかを返す（ラベル syncRole が follower）。
// ヘッドのネットワークは、他のノードのフォロワーの同期元になるため、割当ノードが Down でも、状態を変えない。
func IsFollowerNetwork(vnet api.VirtualNetwork) bool {
	if vnet.Metadata.Labels == nil {
		return false
	}
	return db.GetNetworkSyncRole(*vnet.Metadata.Labels) == "follower"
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
