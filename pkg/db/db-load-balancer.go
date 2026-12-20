package db

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/util"
)

const (
	LOAD_BALANCER_PENDING      = 0
	LOAD_BALANCER_ACTIVE       = 1
	LOAD_BALANCER_DEGRADED     = 2
	LOAD_BALANCER_FAILED       = 3
	LOAD_BALANCER_DELETING     = 4
	LOAD_BALANCER_PROVISIONING = 5
	LOAD_BALANCER_CONFIGURING  = 6
	LOAD_BALANCER_UNKNOWN      = 7 // 所有ノード、またはバックエンドのサーバーと疎通がなく、状態を確認できない

	LoadBalancerLabelManagedServerID         = "loadBalancerServerId"
	LoadBalancerLabelManagedBy               = "managedBy"
	LoadBalancerLabelManagedByValue          = "load-balancer-controller"
	LoadBalancerServerLabelID                = "loadBalancerId"
	LoadBalancerServerLabelRole              = "role"
	LoadBalancerServerLabelRoleValue         = "load-balancer"
	LoadBalancerLabelAnsibleRetries          = "ansibleRetries"
	LoadBalancerLabelAppliedConfig           = "appliedConfigHash"
	LoadBalancerLabelStagedConfig            = "stagedConfigHash"
	LoadBalancerLabelStagedConfigAt          = "stagedConfigAt"
	LoadBalancerLabelAgentStateReadFailures  = "agentStateReadFailures"
	LoadBalancerLabelAgentStateReadSuccesses = "agentStateReadSuccesses"
)

var LoadBalancerStatus = map[int]string{
	0: "PENDING",
	1: "ACTIVE",
	2: "DEGRADED",
	3: "FAILED",
	4: "DELETING",
	5: "PROVISIONING",
	6: "CONFIGURING",
	7: "UNKNOWN",
}

func SetLoadBalancerManagedServerID(labels map[string]interface{}, serverID string) {
	if labels == nil {
		return
	}
	labels[LoadBalancerLabelManagedServerID] = strings.TrimSpace(serverID)
	labels[LoadBalancerLabelManagedBy] = LoadBalancerLabelManagedByValue
}

func GetLoadBalancerManagedServerID(labels map[string]interface{}) string {
	if labels == nil {
		return ""
	}
	val, ok := labels[LoadBalancerLabelManagedServerID].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(val)
}

func SetLoadBalancerAnsibleRetries(labels map[string]interface{}, retries int) {
	if labels == nil {
		return
	}
	labels[LoadBalancerLabelAnsibleRetries] = retries
}

func GetLoadBalancerAnsibleRetries(labels map[string]interface{}) int {
	if labels == nil {
		return 0
	}
	switch val := labels[LoadBalancerLabelAnsibleRetries].(type) {
	case int:
		return val
	case float64:
		return int(val)
	default:
		return 0
	}
}

func SetLoadBalancerAppliedConfigHash(labels map[string]interface{}, hash string) {
	if labels == nil {
		return
	}
	labels[LoadBalancerLabelAppliedConfig] = strings.TrimSpace(hash)
}

func GetLoadBalancerAppliedConfigHash(labels map[string]interface{}) string {
	if labels == nil {
		return ""
	}
	val, ok := labels[LoadBalancerLabelAppliedConfig].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(val)
}

func SetLoadBalancerStagedConfigHash(labels map[string]interface{}, hash string) {
	if labels == nil {
		return
	}
	labels[LoadBalancerLabelStagedConfig] = strings.TrimSpace(hash)
}

func GetLoadBalancerStagedConfigHash(labels map[string]interface{}) string {
	if labels == nil {
		return ""
	}
	val, ok := labels[LoadBalancerLabelStagedConfig].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(val)
}

func SetLoadBalancerStagedConfigAt(labels map[string]interface{}, at time.Time) {
	if labels == nil {
		return
	}
	if at.IsZero() {
		delete(labels, LoadBalancerLabelStagedConfigAt)
		return
	}
	labels[LoadBalancerLabelStagedConfigAt] = at.UTC().Format(time.RFC3339Nano)
}

func GetLoadBalancerStagedConfigAt(labels map[string]interface{}) time.Time {
	if labels == nil {
		return time.Time{}
	}
	raw, ok := labels[LoadBalancerLabelStagedConfigAt].(string)
	if !ok {
		return time.Time{}
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return at
}

func SetLoadBalancerAgentStateReadFailures(labels map[string]interface{}, failures int) {
	if labels == nil {
		return
	}
	labels[LoadBalancerLabelAgentStateReadFailures] = failures
}

func GetLoadBalancerAgentStateReadFailures(labels map[string]interface{}) int {
	if labels == nil {
		return 0
	}
	switch val := labels[LoadBalancerLabelAgentStateReadFailures].(type) {
	case int:
		return val
	case float64:
		return int(val)
	default:
		return 0
	}
}

func SetLoadBalancerAgentStateReadSuccesses(labels map[string]interface{}, successes int) {
	if labels == nil {
		return
	}
	labels[LoadBalancerLabelAgentStateReadSuccesses] = successes
}

func GetLoadBalancerAgentStateReadSuccesses(labels map[string]interface{}) int {
	if labels == nil {
		return 0
	}
	switch val := labels[LoadBalancerLabelAgentStateReadSuccesses].(type) {
	case int:
		return val
	case float64:
		return int(val)
	default:
		return 0
	}
}

func (d *Database) CreateLoadBalancer(spec api.ApplicationLoadBalancer) (api.ApplicationLoadBalancer, error) {
	mutex, err := d.LockKey("/lock/load-balancer/create")
	if err != nil {
		return api.ApplicationLoadBalancer{}, err
	}
	defer d.UnlockKey(mutex)

	current, err := d.GetLoadBalancers()
	if err != nil && err != ErrNotFound {
		return api.ApplicationLoadBalancer{}, err
	}

	name := strings.TrimSpace(spec.Metadata.Name)
	vnet := strings.TrimSpace(spec.Spec.InternalVirtualNetwork)
	publicIP := strings.TrimSpace(spec.Spec.BindPublicIpAddress)
	for _, lb := range current {
		if strings.TrimSpace(lb.Metadata.Name) == name && strings.TrimSpace(lb.Spec.InternalVirtualNetwork) == vnet {
			return api.ApplicationLoadBalancer{}, fmt.Errorf("load balancer with name %q already exists in internalVirtualNetwork %q", name, vnet)
		}
		if publicIP != "" && strings.TrimSpace(lb.Spec.BindPublicIpAddress) == publicIP {
			return api.ApplicationLoadBalancer{}, fmt.Errorf("bindPublicIpAddress %q is already used by another load balancer", publicIP)
		}
	}

	rec, err := util.DeepCopy(spec)
	if err != nil {
		return api.ApplicationLoadBalancer{}, err
	}

	var key string
	for {
		rec.Metadata.Uuid = util.StringPtr(uuid.New().String())
		id := (*rec.Metadata.Uuid)[:5]
		api.SetLoadBalancerID(&rec, id)
		key = LoadBalancerPrefix + "/" + id

		var existing api.ApplicationLoadBalancer
		_, getErr := d.GetJSON(key, &existing)
		if getErr == ErrNotFound {
			break
		}
		if getErr != nil {
			return api.ApplicationLoadBalancer{}, getErr
		}
	}

	now := time.Now()
	rec.Status = &api.Status{
		StatusCode:          LOAD_BALANCER_PENDING,
		Status:              util.StringPtr(LoadBalancerStatus[LOAD_BALANCER_PENDING]),
		CreationTimeStamp:   util.TimePtr(now),
		LastUpdateTimeStamp: util.TimePtr(now),
	}
	if err := d.PutJSON(key, rec); err != nil {
		return api.ApplicationLoadBalancer{}, err
	}

	return rec, nil
}

func (d *Database) GetLoadBalancers() ([]api.ApplicationLoadBalancer, error) {
	result := make([]api.ApplicationLoadBalancer, 0)
	resp, err := d.GetByPrefix(LoadBalancerPrefix)
	if err == ErrNotFound {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	for _, kv := range resp.Kvs {
		var rec api.ApplicationLoadBalancer
		if err := json.Unmarshal(kv.Value, &rec); err != nil {
			slog.Error("GetLoadBalancers() unmarshal failed", "err", err, "key", string(kv.Key))
			continue
		}
		result = append(result, rec)
	}
	return result, nil
}

func (d *Database) GetLoadBalancerById(id string) (api.ApplicationLoadBalancer, error) {
	key := LoadBalancerPrefix + "/" + id
	var rec api.ApplicationLoadBalancer
	_, err := d.GetJSON(key, &rec)
	if err != nil {
		return api.ApplicationLoadBalancer{}, err
	}
	return rec, nil
}

func (d *Database) UpdateLoadBalancerById(id string, spec api.ApplicationLoadBalancer) error {
	for {
		err := d.updateLoadBalancer(id, spec)
		if err == ErrUpdateConflict {
			continue
		}
		return err
	}
}

func (d *Database) updateLoadBalancer(id string, spec api.ApplicationLoadBalancer) error {
	lockKey := "/lock/load-balancer/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return err
	}
	defer d.UnlockKey(mutex)

	key := LoadBalancerPrefix + "/" + id
	var rec api.ApplicationLoadBalancer
	resp, err := d.GetJSON(key, &rec)
	if err != nil {
		return err
	}
	util.PatchStruct(&rec, spec)
	api.SetLoadBalancerID(&rec, id)
	return d.PutJSONCAS(key, resp.Kvs[0].ModRevision, &rec)
}

func (d *Database) DeleteLoadBalancerById(id string) error {
	lockKey := "/lock/load-balancer/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return err
	}
	defer d.UnlockKey(mutex)
	return d.DeleteJSON(LoadBalancerPrefix + "/" + id)
}

func (d *Database) SetDeleteTimestampLoadBalancer(id string) error {
	for {
		rec, err := d.GetLoadBalancerById(id)
		if err != nil {
			return err
		}
		if rec.Status == nil {
			rec.Status = &api.Status{}
		}
		rec.Status.StatusCode = LOAD_BALANCER_DELETING
		rec.Status.Status = util.StringPtr(LoadBalancerStatus[LOAD_BALANCER_DELETING])
		rec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
		if rec.Status.DeletionTimeStamp == nil {
			rec.Status.DeletionTimeStamp = util.TimePtr(time.Now())
		}
		rec.Status.Message = nil

		err = d.putLoadBalancerById(rec)
		if err == ErrUpdateConflict {
			continue
		}
		return err
	}
}

// UpdateLoadBalancerStatusIfCode は、更新時に読み直したロードバランサーの状態コードが expectedStatus と一致する
// 場合だけ、状態とメッセージを更新する。一致しなければ更新せず false を返す。
// 確認と更新を同じロックの中で行うため、運用者の操作や、他の更新を上書きしない。
func (d *Database) UpdateLoadBalancerStatusIfCode(id string, expectedStatus, status int, message string) (bool, error) {
	for {
		applied, err := d.updateLoadBalancerStatusIfCode(id, expectedStatus, status, message)
		if err == ErrUpdateConflict {
			slog.Warn("UpdateLoadBalancerStatusIfCode() retrying due to update conflict", "loadBalancerId", id)
			continue
		} else if err != nil {
			slog.Error("UpdateLoadBalancerStatusIfCode() failed", "err", err, "loadBalancerId", id)
			return false, err
		}
		return applied, nil
	}
}

func (d *Database) updateLoadBalancerStatusIfCode(id string, expectedStatus, status int, message string) (bool, error) {
	lockKey := "/lock/load-balancer/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return false, err
	}
	defer d.UnlockKey(mutex)

	var rec api.ApplicationLoadBalancer
	key := LoadBalancerPrefix + "/" + id
	resp, err := d.GetJSON(key, &rec)
	if err != nil {
		return false, err
	}
	if rec.Status == nil || rec.Status.StatusCode != expectedStatus {
		return false, nil
	}

	rec.Status.StatusCode = status
	rec.Status.Status = util.StringPtr(LoadBalancerStatus[status])
	rec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
	rec.Status.Message = nil
	if trimmed := strings.TrimSpace(message); trimmed != "" {
		rec.Status.Message = util.StringPtr(trimmed)
	}

	api.SetLoadBalancerID(&rec, id)
	if err := d.PutJSONCAS(key, resp.Kvs[0].ModRevision, &rec); err != nil {
		return false, err
	}
	return true, nil
}

// UpdateLoadBalancerUnless は、ロックの中で読み直したロードバランサーを reject に渡し、true が返った場合は
// 更新せず false を返す。それ以外は、spec を適用して true を返す。
// 拒否の判定と更新を同じロックの中で行うため、判定の後に状態が変わっても、拒否すべき状態の
// ロードバランサーを更新しない。
func (d *Database) UpdateLoadBalancerUnless(id string, spec api.ApplicationLoadBalancer, reject func(api.ApplicationLoadBalancer) (bool, error)) (bool, error) {
	return d.loadBalancerUnlessLoop("UpdateLoadBalancerUnless", id, reject, func(rec *api.ApplicationLoadBalancer) {
		util.PatchStruct(rec, spec)
	})
}

// SetDeleteTimestampLoadBalancerUnless は、ロックの中で読み直したロードバランサーを reject に渡し、true が返った
// 場合は削除予定日時と DELETING をセットせず false を返す。それ以外は、セットして true を返す。
func (d *Database) SetDeleteTimestampLoadBalancerUnless(id string, reject func(api.ApplicationLoadBalancer) (bool, error)) (bool, error) {
	return d.loadBalancerUnlessLoop("SetDeleteTimestampLoadBalancerUnless", id, reject, func(rec *api.ApplicationLoadBalancer) {
		if rec.Status == nil {
			rec.Status = &api.Status{}
		}
		rec.Status.StatusCode = LOAD_BALANCER_DELETING
		rec.Status.Status = util.StringPtr(LoadBalancerStatus[LOAD_BALANCER_DELETING])
		rec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
		if rec.Status.DeletionTimeStamp == nil {
			rec.Status.DeletionTimeStamp = util.TimePtr(time.Now())
		}
		rec.Status.Message = nil
	})
}

func (d *Database) loadBalancerUnlessLoop(name, id string, reject func(api.ApplicationLoadBalancer) (bool, error), apply func(*api.ApplicationLoadBalancer)) (bool, error) {
	for {
		applied, err := d.updateLoadBalancerUnless(id, reject, apply)
		if err == ErrUpdateConflict {
			slog.Warn(name+"() retrying due to update conflict", "loadBalancerId", id)
			continue
		} else if err != nil {
			slog.Error(name+"() failed", "err", err, "loadBalancerId", id)
			return false, err
		}
		return applied, nil
	}
}

func (d *Database) updateLoadBalancerUnless(id string, reject func(api.ApplicationLoadBalancer) (bool, error), apply func(*api.ApplicationLoadBalancer)) (bool, error) {
	lockKey := "/lock/load-balancer/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return false, err
	}
	defer d.UnlockKey(mutex)

	var rec api.ApplicationLoadBalancer
	key := LoadBalancerPrefix + "/" + id
	resp, err := d.GetJSON(key, &rec)
	if err != nil {
		return false, err
	}

	rejected, err := reject(rec)
	if err != nil {
		return false, err
	}
	if rejected {
		return false, nil
	}

	apply(&rec)
	api.SetLoadBalancerID(&rec, id)
	if err := d.PutJSONCAS(key, resp.Kvs[0].ModRevision, &rec); err != nil {
		return false, err
	}
	return true, nil
}

func (d *Database) UpdateLoadBalancerStatusWithMessage(id string, status int, message string) error {
	for {
		rec, err := d.GetLoadBalancerById(id)
		if err != nil {
			return err
		}
		if rec.Status == nil {
			rec.Status = &api.Status{}
		}
		statusChanged := rec.Status.StatusCode != status
		rec.Status.StatusCode = status
		rec.Status.Status = util.StringPtr(LoadBalancerStatus[status])
		rec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
		trimmed := strings.TrimSpace(message)
		if statusChanged {
			rec.Status.Message = nil
		}
		if trimmed != "" {
			rec.Status.Message = util.StringPtr(trimmed)
		}

		err = d.putLoadBalancerById(rec)
		if err == ErrUpdateConflict {
			continue
		}
		return err
	}
}

func (d *Database) putLoadBalancerById(rec api.ApplicationLoadBalancer) error {
	id := api.LoadBalancerID(rec)
	if strings.TrimSpace(id) == "" {
		return ErrNotFound
	}

	lockKey := "/lock/load-balancer/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return err
	}
	defer d.UnlockKey(mutex)

	key := LoadBalancerPrefix + "/" + id
	var current api.ApplicationLoadBalancer
	resp, err := d.GetJSON(key, &current)
	if err != nil {
		return err
	}
	api.SetLoadBalancerID(&rec, id)
	return d.PutJSONCAS(key, resp.Kvs[0].ModRevision, &rec)
}
