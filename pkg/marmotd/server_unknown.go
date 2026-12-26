package marmotd

import (
	"log/slog"
	"strings"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/virt"
)

// unknownRecovery は、UNKNOWN のサーバーを戻す先の状態とメッセージ。
type unknownRecovery struct {
	Status  int
	Message string
}

// judgeUnknownRecovery は、libvirt の実状態から、UNKNOWN のサーバーを戻す先を判定する。
// 一時停止・クラッシュなど、停止と断定できない状態は、戻す先を決められないため nil を返す。
func judgeUnknownRecovery(getState func(name string) (virt.DomainState, error), instanceName string) (*unknownRecovery, error) {
	state, err := getState(instanceName)
	if err != nil {
		return nil, err
	}
	switch state {
	case virt.DomainStateRunning:
		return &unknownRecovery{Status: db.SERVER_RUNNING, Message: "割当ノードの復帰を確認した。VM が実行中のため RUNNING に更新"}, nil
	case virt.DomainStateStopped:
		return &unknownRecovery{Status: db.SERVER_STOPPED, Message: "割当ノードの復帰を確認した。VM が停止しているため STOPPED に更新"}, nil
	case virt.DomainStateNotFound:
		return &unknownRecovery{Status: db.SERVER_ERROR, Message: "割当ノードの復帰を確認した。libvirt 上に VM の定義が見つかりません"}, nil
	default:
		return nil, nil
	}
}

// hostHealthIsActive は、クラスタコントローラーが、ノードを Active と判定しているかを返す。
func hostHealthIsActive(status api.HostStatus) bool {
	return status.HealthState != nil && *status.HealthState == api.Active
}

// ReconcileUnknownServerManage は、自ノードに割り当てられた UNKNOWN のサーバーを、libvirt の実状態に
// 合わせて戻す。
// 自ノードが Active と判定されるまでは何もしない。ハートビートが遅れているだけのノードで、
// UNKNOWN と実状態が、短い周期で入れ替わるのを防ぐため。
// 実状態を取得できない場合や、停止と断定できない場合は、状態を変えず、次の周期で再確認する。
func (m *Marmot) ReconcileUnknownServerManage(id string) error {
	sv, err := m.Db.GetServerById(id)
	if err != nil {
		slog.Error("GetServerById()", "err", err)
		return err
	}
	if sv.Status == nil || sv.Status.StatusCode != db.SERVER_UNKNOWN {
		return nil
	}
	if sv.Metadata.InstanceName == nil || strings.TrimSpace(*sv.Metadata.InstanceName) == "" {
		slog.Warn("インスタンス名が無いため、UNKNOWN の復帰をスキップ", "serverId", id)
		return nil
	}
	instanceName := *sv.Metadata.InstanceName

	host, err := m.Db.GetHostStatus(m.NodeName)
	if err != nil {
		slog.Warn("自ノードのホスト情報を取得できないため、UNKNOWN の復帰をスキップ", "serverId", id, "node", m.NodeName, "err", err)
		return nil
	}
	if !hostHealthIsActive(host) {
		slog.Debug("自ノードが Active と判定されるまで、UNKNOWN の復帰を待機", "serverId", id, "node", m.NodeName)
		return nil
	}

	recovery, err := judgeUnknownRecovery(queryLibvirtDomainState, instanceName)
	if err != nil {
		slog.Warn("libvirt ドメインの実状態を取得できないため、UNKNOWN の復帰をスキップ", "serverId", id, "instanceName", instanceName, "err", err)
		return nil
	}
	if recovery == nil {
		slog.Warn("libvirt ドメインが停止と断定できない状態のため、UNKNOWN のまま維持", "serverId", id, "instanceName", instanceName)
		return nil
	}

	applied, err := m.Db.UpdateServerStatusIfCurrent(id, db.SERVER_UNKNOWN, instanceName, recovery.Status, recovery.Message)
	if err != nil {
		slog.Error("UpdateServerStatusIfCurrent() failed", "serverId", id, "err", err)
		return err
	}
	if !applied {
		slog.Info("サーバーの状態が照合中に変更されたため、UNKNOWN の復帰をスキップ", "serverId", id)
		return nil
	}
	slog.Info("UNKNOWN のサーバーを実状態に戻した", "serverId", id, "instanceName", instanceName, "status", db.ServerStatus[recovery.Status])
	return nil
}
