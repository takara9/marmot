package db

import (
	"encoding/json"
	"log/slog"
	"time"

	"github.com/takara9/marmot/api"
	etcd "go.etcd.io/etcd/client/v3"
)

const (
	HostStatusPrefix = "/marmot/hoststatus"
)

func resolveHostStatusCreationTimestamp(incoming api.HostStatus, existing *api.HostStatus, now time.Time) *time.Time {
	if incoming.CreationTimeStamp != nil {
		return incoming.CreationTimeStamp
	}
	if existing != nil {
		if existing.CreationTimeStamp != nil {
			return existing.CreationTimeStamp
		}
		if existing.LastUpdated != nil {
			return existing.LastUpdated
		}
	}
	return &now
}

const hostStatusCASRetries = 10

// HostStatusを現在のリビジョンと共に取得する。存在しない場合は existing=nil、rev=0
func (d *Database) getHostStatusWithRevision(key string) (*api.HostStatus, int64, error) {
	var stored api.HostStatus
	resp, err := d.GetJSON(key, &stored)
	if err == ErrNotFound {
		return nil, 0, nil
	} else if err != nil {
		return nil, 0, err
	}
	return &stored, resp.Kvs[0].ModRevision, nil
}

// HostStatusをetcdに保存する
func (d *Database) PutHostStatus(status api.HostStatus) error {
	if status.NodeName == nil {
		return nil
	}
	key := HostStatusPrefix + "/" + *status.NodeName
	incoming := status
	for i := 0; i < hostStatusCASRetries; i++ {
		existing, rev, err := d.getHostStatusWithRevision(key)
		if err != nil {
			return err
		}
		status = incoming
		status.CreationTimeStamp = resolveHostStatusCreationTimestamp(status, existing, time.Now())
		carryOverHostStatusControlFields(&status, existing)
		err = d.PutJSONCAS(key, rev, status)
		if err != ErrUpdateConflict {
			return err
		}
	}
	return ErrUpdateConflict
}

// コントローラーと運用者が設定する項目は、ノード自身の定期更新では設定されない。
// 定期更新が、これらを上書きして消さないよう、既存のレコードから引き継ぐ。
// 対象は、クラスタ離脱中などの配置禁止と設定者、およびクラスタコントローラーの判定結果。
func carryOverHostStatusControlFields(status *api.HostStatus, existing *api.HostStatus) {
	if existing == nil {
		return
	}
	if status.Unschedulable == nil {
		status.Unschedulable = existing.Unschedulable
		if status.UnschedulableBy == nil {
			status.UnschedulableBy = existing.UnschedulableBy
		}
	}
	if status.HealthState == nil {
		status.HealthState = existing.HealthState
	}
	if status.HealthStateSince == nil {
		status.HealthStateSince = existing.HealthStateSince
	}
	if status.LastObservedHeartbeat == nil {
		status.LastObservedHeartbeat = existing.LastObservedHeartbeat
	}
	if status.HealthJudgedAt == nil {
		status.HealthJudgedAt = existing.HealthJudgedAt
	}
	if status.HealthJudgedBy == nil {
		status.HealthJudgedBy = existing.HealthJudgedBy
	}
}

// applyHostUnschedulable は、配置禁止とその設定者を status に反映し、変更があれば true を返す。
// 配置禁止を解除するときは、設定者の記録も消す。
// クラスタコントローラーは、すでに配置禁止のノードの設定者を変えない。運用者の配置禁止を、
// 自動で解除される対象にしないため。
func applyHostUnschedulable(status *api.HostStatus, unschedulable bool, by api.HostStatusUnschedulableBy) bool {
	alreadyUnschedulable := status.Unschedulable != nil && *status.Unschedulable
	if unschedulable && alreadyUnschedulable && by == api.Controller {
		return false
	}
	if !unschedulable && by == api.Controller &&
		(status.UnschedulableBy == nil || *status.UnschedulableBy != api.Controller) {
		return false
	}
	status.Unschedulable = &unschedulable
	if unschedulable {
		status.UnschedulableBy = &by
	} else {
		status.UnschedulableBy = nil
	}
	return true
}

// ノードを新規サーバーの配置対象から外す（または戻す）
// by は、配置禁止の設定者。解除するときは使われない。
func (d *Database) SetHostUnschedulable(nodeName string, unschedulable bool, by api.HostStatusUnschedulableBy) error {
	key := HostStatusPrefix + "/" + nodeName
	for i := 0; i < hostStatusCASRetries; i++ {
		status, rev, err := d.getHostStatusWithRevision(key)
		if err != nil {
			return err
		}
		if status == nil {
			return ErrNotFound
		}
		if !applyHostUnschedulable(status, unschedulable, by) {
			return nil
		}
		err = d.PutJSONCAS(key, rev, *status)
		if err != ErrUpdateConflict {
			return err
		}
	}
	return ErrUpdateConflict
}

// HostHealthUpdate は、クラスタコントローラーが HostStatus に書き込む判定結果。
type HostHealthUpdate struct {
	State                 api.HostStatusHealthState
	LastObservedHeartbeat *time.Time
	JudgedAt              time.Time
	JudgedBy              string
}

// applyHostHealth は、判定結果を status に反映する。状態が変わった場合は、変わった時刻も記録する。
// ノード自身のハートビート（LastUpdated）は、変更しない。
func applyHostHealth(status *api.HostStatus, u HostHealthUpdate) {
	if status.HealthState == nil || *status.HealthState != u.State || status.HealthStateSince == nil {
		since := u.JudgedAt
		status.HealthStateSince = &since
	}
	state := u.State
	status.HealthState = &state
	status.LastObservedHeartbeat = u.LastObservedHeartbeat
	judgedAt := u.JudgedAt
	status.HealthJudgedAt = &judgedAt
	judgedBy := u.JudgedBy
	status.HealthJudgedBy = &judgedBy
}

// UpdateHostHealth は、ノードの判定結果を HostStatus に書き込む。判定項目以外は変更しない。
// ノード自身の定期更新（PutHostStatus）と、同じレコードを書き換えるため、比較付き更新で競合を避ける。
func (d *Database) UpdateHostHealth(nodeName string, u HostHealthUpdate) error {
	key := HostStatusPrefix + "/" + nodeName
	for i := 0; i < hostStatusCASRetries; i++ {
		status, rev, err := d.getHostStatusWithRevision(key)
		if err != nil {
			return err
		}
		if status == nil {
			return ErrNotFound
		}
		if (status.LastUpdated == nil) != (u.LastObservedHeartbeat == nil) ||
			(status.LastUpdated != nil && u.LastObservedHeartbeat != nil && !status.LastUpdated.Equal(*u.LastObservedHeartbeat)) {
			return ErrUpdateConflict
		}
		applyHostHealth(status, u)
		err = d.PutJSONCAS(key, rev, *status)
		if err != ErrUpdateConflict {
			return err
		}
	}
	return ErrUpdateConflict
}

// HostStatusをetcdから取得する
func (d *Database) GetHostStatus(nodeName string) (api.HostStatus, error) {
	key := HostStatusPrefix + "/" + nodeName
	var status api.HostStatus
	_, err := d.GetJSON(key, &status)
	if err != nil {
		return api.HostStatus{}, err
	}
	return status, nil
}

// 全HostStatusをetcdから取得する
func (d *Database) GetAllHostStatus() ([]api.HostStatus, error) {
	var statuses []api.HostStatus
	var resp *etcd.GetResponse

	resp, err := d.GetByPrefix(HostStatusPrefix)
	if err == ErrNotFound {
		slog.Debug("no host status found", "key-prefix", HostStatusPrefix)
		return statuses, nil
	} else if err != nil {
		slog.Error("GetByPrefix() failed", "err", err, "key-prefix", HostStatusPrefix)
		return statuses, err
	}

	for _, kv := range resp.Kvs {
		var status api.HostStatus
		if err := json.Unmarshal(kv.Value, &status); err != nil {
			slog.Error("Unmarshal() failed", "err", err, "key", string(kv.Key))
			continue
		}
		statuses = append(statuses, status)
	}

	return statuses, nil
}
