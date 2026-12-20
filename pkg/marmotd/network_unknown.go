package marmotd

import (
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
