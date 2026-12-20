package marmotd

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

// IsFollowerImage は、ヘッドからの同期で作られたフォロワーのイメージかを返す（ラベル syncRole が follower）。
// ヘッドのイメージは、他のノードのフォロワーの同期元になるため、割当ノードが Down でも、状態を変えない。
func IsFollowerImage(image api.Image) bool {
	if image.Metadata.Labels == nil {
		return false
	}
	return db.GetFollowerSyncRole(*image.Metadata.Labels) == "follower"
}

// imageRecovery は、UNKNOWN のイメージを戻す先の状態とメッセージ。
type imageRecovery struct {
	Status  int
	Message string
}

// judgeUnknownImageRecovery は、イメージの実体の確認結果から、UNKNOWN のイメージを戻す先を判定する。
// 実体がある場合は AVAILABLE、実体がない場合は DELETED に戻す（AVAILABLE のイメージの実体が
// 見つからない場合と同じ扱い）。実体の有無を確認できない場合は、戻す先を決められないため、エラーを返す。
func judgeUnknownImageRecovery(image api.Image, check func(api.Image) error) (*imageRecovery, error) {
	err := check(image)
	switch {
	case err == nil:
		return &imageRecovery{Status: db.IMAGE_AVAILABLE, Message: "割当ノードの復帰を確認した。イメージの実体を確認できたため AVAILABLE に更新"}, nil
	case errors.Is(err, ErrImageBackingStoreMissing):
		return &imageRecovery{Status: db.IMAGE_DELETED, Message: err.Error()}, nil
	default:
		return nil, err
	}
}

// shouldRejectUnknownImageOp は、UNKNOWN のイメージへの操作（更新、削除）を拒否するかを返す。
// allowWhenNodeRemoved が true の場合は、割当ノードがクラスタから取り除かれている（maadm cluster prune-node の実行後）と、
// ノードが復帰しないため、拒否しない（削除に使う）。割当ノードが未設定の場合も、拒否しない。
func shouldRejectUnknownImageOp(image api.Image, allowWhenNodeRemoved bool, hostExists func(nodeName string) (bool, error)) (bool, error) {
	if image.Status == nil || image.Status.StatusCode != db.IMAGE_UNKNOWN {
		return false, nil
	}
	if image.Metadata.NodeName == nil || strings.TrimSpace(*image.Metadata.NodeName) == "" {
		return false, nil
	}
	if !allowWhenNodeRemoved {
		return true, nil
	}
	return hostExists(strings.TrimSpace(*image.Metadata.NodeName))
}

// imageUnknownMessage は、UNKNOWN のイメージへの操作を拒否するときのメッセージを返す。
func imageUnknownMessage(image api.Image, operation string) string {
	node := "(不明)"
	if image.Metadata.NodeName != nil && strings.TrimSpace(*image.Metadata.NodeName) != "" {
		node = strings.TrimSpace(*image.Metadata.NodeName)
	}
	return fmt.Sprintf("イメージ %s（ID %s）は UNKNOWN 状態のため、%sを拒否しました。割当ノード %s と疎通がなく、イメージの実体を確認できません。ノードの復帰を待ってください",
		image.Metadata.Name, image.Metadata.Id, operation, node)
}

// ReconcileUnknownImageManage は、自ノードに割り当てられた UNKNOWN のイメージを、実体の有無に合わせて戻す。
// 自ノードが Active と判定されるまでは何もしない。ハートビートが遅れているだけのノードで、
// UNKNOWN と実状態が、短い周期で入れ替わるのを防ぐため。
// 実体の有無を確認できない場合は、状態を変えず、次の周期で再確認する。
func (m *Marmot) ReconcileUnknownImageManage(id string) error {
	image, err := m.Db.GetImage(id)
	if err != nil {
		return err
	}
	if image.Status == nil || image.Status.StatusCode != db.IMAGE_UNKNOWN {
		return nil
	}

	host, err := m.Db.GetHostStatus(m.NodeName)
	if err != nil {
		slog.Warn("自ノードのホスト情報を取得できないため、UNKNOWN のイメージの復帰をスキップ", "imageId", id, "node", m.NodeName, "err", err)
		return nil
	}
	if !hostHealthIsActive(host) {
		slog.Debug("自ノードが Active と判定されるまで、UNKNOWN のイメージの復帰を待機", "imageId", id, "node", m.NodeName)
		return nil
	}

	recovery, err := judgeUnknownImageRecovery(image, CheckImageBackingStore)
	if err != nil {
		slog.Warn("イメージの実体を確認できないため、UNKNOWN の復帰をスキップ", "imageId", id, "err", err)
		return nil
	}

	applied, err := m.Db.UpdateImageStatusIfCode(id, db.IMAGE_UNKNOWN, recovery.Status, recovery.Message)
	if err != nil {
		return err
	}
	if !applied {
		slog.Info("イメージの状態が照合中に変更されたため、UNKNOWN の復帰をスキップ", "imageId", id)
		return nil
	}
	slog.Info("UNKNOWN のイメージを実体の有無に合わせて戻した", "imageId", id, "status", db.ImageStatus[recovery.Status])
	return nil
}
