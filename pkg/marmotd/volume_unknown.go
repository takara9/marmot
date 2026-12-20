package marmotd

import (
	"errors"
	"log/slog"
	"strings"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

// IsNodeLocalVolume は、ボリュームの実体が、割当ノードのローカルにあるかを返す（qcow2、lvm）。
// ceph は、実体がノードにないため、ノードとの疎通がなくなっても、実体の状態は変わらない。
func IsNodeLocalVolume(vol api.Volume) bool {
	if vol.Spec.Type == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(*vol.Spec.Type)) {
	case "qcow2", "lvm":
		return true
	default:
		return false
	}
}

// volumeRecovery は、UNKNOWN のボリュームを戻す先の状態とメッセージ。
type volumeRecovery struct {
	Status  int
	Message string
}

// judgeUnknownVolumeRecovery は、ボリュームの実体の確認結果から、UNKNOWN のボリュームを戻す先を判定する。
// 実体がある場合は AVAILABLE、実体がない場合は UNAVAILABLE（実体欠損）に戻す。
// 実体の有無を確認できない場合は、戻す先を決められないため、エラーを返す。
func judgeUnknownVolumeRecovery(vol api.Volume, check func(api.Volume) error) (*volumeRecovery, error) {
	err := check(vol)
	switch {
	case err == nil:
		return &volumeRecovery{Status: db.VOLUME_AVAILABLE, Message: "割当ノードの復帰を確認した。ボリュームの実体を確認できたため AVAILABLE に更新"}, nil
	case errors.Is(err, ErrVolumeBackingStoreMissing):
		return &volumeRecovery{Status: db.VOLUME_UNAVAILABLE, Message: err.Error()}, nil
	default:
		return nil, err
	}
}

// ReconcileUnknownVolumeManage は、自ノードに割り当てられた UNKNOWN のボリュームを、実体の有無に合わせて戻す。
// 自ノードが Active と判定されるまでは何もしない。ハートビートが遅れているだけのノードで、
// UNKNOWN と実状態が、短い周期で入れ替わるのを防ぐため。
// 実体の有無を確認できない場合は、状態を変えず、次の周期で再確認する。
func (m *Marmot) ReconcileUnknownVolumeManage(id string) error {
	vol, err := m.Db.GetVolumeById(id)
	if err != nil {
		return err
	}
	if vol.Status == nil || vol.Status.StatusCode != db.VOLUME_UNKNOWN {
		return nil
	}

	host, err := m.Db.GetHostStatus(m.NodeName)
	if err != nil {
		slog.Warn("自ノードのホスト情報を取得できないため、UNKNOWN のボリュームの復帰をスキップ", "volId", id, "node", m.NodeName, "err", err)
		return nil
	}
	if !hostHealthIsActive(host) {
		slog.Debug("自ノードが Active と判定されるまで、UNKNOWN のボリュームの復帰を待機", "volId", id, "node", m.NodeName)
		return nil
	}

	recovery, err := judgeUnknownVolumeRecovery(vol, CheckVolumeBackingStore)
	if err != nil {
		slog.Warn("ボリュームの実体を確認できないため、UNKNOWN の復帰をスキップ", "volId", id, "err", err)
		return nil
	}

	applied, err := m.Db.UpdateVolumeStatusIfCode(id, db.VOLUME_UNKNOWN, recovery.Status, recovery.Message)
	if err != nil {
		return err
	}
	if !applied {
		slog.Info("ボリュームの状態が照合中に変更されたため、UNKNOWN の復帰をスキップ", "volId", id)
		return nil
	}
	slog.Info("UNKNOWN のボリュームを実体の有無に合わせて戻した", "volId", id, "status", db.VolStatus[recovery.Status])
	return nil
}
