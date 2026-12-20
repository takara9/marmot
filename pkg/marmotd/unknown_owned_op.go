package marmotd

import (
	"errors"
	"fmt"
	"strings"

	"github.com/takara9/marmot/pkg/db"
)

// shouldRejectUnknownOwnedOp は、UNKNOWN のゲートウェイ、VPN ゲートウェイ、ロードバランサーへの操作（更新、削除）を
// 拒否するかを返す。isUnknown は、対象の状態が UNKNOWN かどうか。ownerNode は、所有ノード（metadata.nodeName）。
// allowWhenNodeRemoved が true の場合は、所有ノードがクラスタから取り除かれている（maadm cluster prune-node の実行後）と、
// ノードが復帰しないため、拒否しない（削除に使う）。所有ノードが未設定の場合も、拒否しない。
func shouldRejectUnknownOwnedOp(isUnknown bool, ownerNode *string, allowWhenNodeRemoved bool, hostExists func(nodeName string) (bool, error)) (bool, error) {
	if !isUnknown {
		return false, nil
	}
	if ownerNode == nil || strings.TrimSpace(*ownerNode) == "" {
		return false, nil
	}
	if !allowWhenNodeRemoved {
		return true, nil
	}
	return hostExists(strings.TrimSpace(*ownerNode))
}

// unknownOwnedMessage は、UNKNOWN のオブジェクトへの操作を拒否するときのメッセージを返す。
func unknownOwnedMessage(kind, name string, ownerNode *string, operation string) string {
	node := "(不明)"
	if ownerNode != nil && strings.TrimSpace(*ownerNode) != "" {
		node = strings.TrimSpace(*ownerNode)
	}
	return fmt.Sprintf("%s %s は UNKNOWN 状態のため、%sを拒否しました。所有ノード %s、またはバックエンドのサーバーと疎通がなく、状態を確認できません。復帰を待ってください",
		kind, name, operation, node)
}

// hostExistsInCluster は、ノードがクラスタの HostStatus に存在するかを返す。
func (s *Server) hostExistsInCluster(nodeName string) (bool, error) {
	if _, err := s.Ma.Db.GetHostStatus(nodeName); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
