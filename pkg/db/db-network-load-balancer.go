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
	NETWORK_LOAD_BALANCER_PENDING      = 0
	NETWORK_LOAD_BALANCER_ACTIVE       = 1
	NETWORK_LOAD_BALANCER_DEGRADED     = 2
	NETWORK_LOAD_BALANCER_FAILED       = 3
	NETWORK_LOAD_BALANCER_DELETING     = 4
	NETWORK_LOAD_BALANCER_PROVISIONING = 5
	NETWORK_LOAD_BALANCER_CONFIGURING  = 6
	NETWORK_LOAD_BALANCER_UNKNOWN      = 7 // 所有ノード、またはバックエンドのサーバーと疎通がなく、状態を確認できない

	NetworkLoadBalancerLabelManagedServerID         = "networkLoadBalancerServerId"
	NetworkLoadBalancerLabelManagedBy               = "managedBy"
	NetworkLoadBalancerLabelManagedByValue          = "network-load-balancer-controller"
	NetworkLoadBalancerServerLabelID                = "networkLoadBalancerId"
	NetworkLoadBalancerServerLabelRole              = "role"
	NetworkLoadBalancerServerLabelRoleValue         = "network-load-balancer"
	NetworkLoadBalancerLabelAnsibleRetries          = "ansibleRetries"
	NetworkLoadBalancerLabelAppliedConfig           = "appliedConfigHash"
	NetworkLoadBalancerLabelStagedConfig            = "stagedConfigHash"
	NetworkLoadBalancerLabelStagedConfigAt          = "stagedConfigAt"
	NetworkLoadBalancerLabelAgentStateReadFailures  = "agentStateReadFailures"
	NetworkLoadBalancerLabelAgentStateReadSuccesses = "agentStateReadSuccesses"
)

var NetworkLoadBalancerStatus = map[int]string{
	0: "PENDING",
	1: "ACTIVE",
	2: "DEGRADED",
	3: "FAILED",
	4: "DELETING",
	5: "PROVISIONING",
	6: "CONFIGURING",
	7: "UNKNOWN",
}

func SetNetworkLoadBalancerManagedServerID(labels map[string]interface{}, serverID string) {
	if labels == nil {
		return
	}
	labels[NetworkLoadBalancerLabelManagedServerID] = strings.TrimSpace(serverID)
	labels[NetworkLoadBalancerLabelManagedBy] = NetworkLoadBalancerLabelManagedByValue
}

func GetNetworkLoadBalancerManagedServerID(labels map[string]interface{}) string {
	if labels == nil {
		return ""
	}
	val, ok := labels[NetworkLoadBalancerLabelManagedServerID].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(val)
}

func SetNetworkLoadBalancerAnsibleRetries(labels map[string]interface{}, retries int) {
	if labels == nil {
		return
	}
	labels[NetworkLoadBalancerLabelAnsibleRetries] = retries
}

func GetNetworkLoadBalancerAnsibleRetries(labels map[string]interface{}) int {
	if labels == nil {
		return 0
	}
	switch val := labels[NetworkLoadBalancerLabelAnsibleRetries].(type) {
	case int:
		return val
	case float64:
		return int(val)
	default:
		return 0
	}
}

func SetNetworkLoadBalancerAppliedConfigHash(labels map[string]interface{}, hash string) {
	if labels == nil {
		return
	}
	labels[NetworkLoadBalancerLabelAppliedConfig] = strings.TrimSpace(hash)
}

func GetNetworkLoadBalancerAppliedConfigHash(labels map[string]interface{}) string {
	if labels == nil {
		return ""
	}
	val, ok := labels[NetworkLoadBalancerLabelAppliedConfig].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(val)
}

func SetNetworkLoadBalancerStagedConfigHash(labels map[string]interface{}, hash string) {
	if labels == nil {
		return
	}
	labels[NetworkLoadBalancerLabelStagedConfig] = strings.TrimSpace(hash)
}

func GetNetworkLoadBalancerStagedConfigHash(labels map[string]interface{}) string {
	if labels == nil {
		return ""
	}
	val, ok := labels[NetworkLoadBalancerLabelStagedConfig].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(val)
}

func SetNetworkLoadBalancerStagedConfigAt(labels map[string]interface{}, at time.Time) {
	if labels == nil {
		return
	}
	if at.IsZero() {
		delete(labels, NetworkLoadBalancerLabelStagedConfigAt)
		return
	}
	labels[NetworkLoadBalancerLabelStagedConfigAt] = at.UTC().Format(time.RFC3339Nano)
}

func GetNetworkLoadBalancerStagedConfigAt(labels map[string]interface{}) time.Time {
	if labels == nil {
		return time.Time{}
	}
	raw, ok := labels[NetworkLoadBalancerLabelStagedConfigAt].(string)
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

func SetNetworkLoadBalancerAgentStateReadFailures(labels map[string]interface{}, failures int) {
	if labels == nil {
		return
	}
	labels[NetworkLoadBalancerLabelAgentStateReadFailures] = failures
}

func GetNetworkLoadBalancerAgentStateReadFailures(labels map[string]interface{}) int {
	if labels == nil {
		return 0
	}
	switch val := labels[NetworkLoadBalancerLabelAgentStateReadFailures].(type) {
	case int:
		return val
	case float64:
		return int(val)
	default:
		return 0
	}
}

func SetNetworkLoadBalancerAgentStateReadSuccesses(labels map[string]interface{}, successes int) {
	if labels == nil {
		return
	}
	labels[NetworkLoadBalancerLabelAgentStateReadSuccesses] = successes
}

func GetNetworkLoadBalancerAgentStateReadSuccesses(labels map[string]interface{}) int {
	if labels == nil {
		return 0
	}
	switch val := labels[NetworkLoadBalancerLabelAgentStateReadSuccesses].(type) {
	case int:
		return val
	case float64:
		return int(val)
	default:
		return 0
	}
}

func (d *Database) CreateNetworkLoadBalancer(spec api.NetworkLoadBalancer) (api.NetworkLoadBalancer, error) {
	mutex, err := d.LockKey("/lock/network-load-balancer/create")
	if err != nil {
		return api.NetworkLoadBalancer{}, err
	}
	defer d.UnlockKey(mutex)

	current, err := d.GetNetworkLoadBalancers()
	if err != nil && err != ErrNotFound {
		return api.NetworkLoadBalancer{}, err
	}

	name := strings.TrimSpace(spec.Metadata.Name)
	vnet := strings.TrimSpace(spec.Spec.InternalVirtualNetwork)
	publicIP := strings.TrimSpace(spec.Spec.BindPublicIpAddress)
	for _, nlb := range current {
		if strings.TrimSpace(nlb.Metadata.Name) == name && strings.TrimSpace(nlb.Spec.InternalVirtualNetwork) == vnet {
			return api.NetworkLoadBalancer{}, fmt.Errorf("network load balancer with name %q already exists in internalVirtualNetwork %q", name, vnet)
		}
		if publicIP != "" && strings.TrimSpace(nlb.Spec.BindPublicIpAddress) == publicIP {
			return api.NetworkLoadBalancer{}, fmt.Errorf("bindPublicIpAddress %q is already used by another network load balancer", publicIP)
		}
	}

	rec, err := util.DeepCopy(spec)
	if err != nil {
		return api.NetworkLoadBalancer{}, err
	}

	var key string
	for {
		rec.Metadata.Uuid = util.StringPtr(uuid.New().String())
		id := (*rec.Metadata.Uuid)[:5]
		api.SetNetworkLoadBalancerID(&rec, id)
		key = NetworkLoadBalancerPrefix + "/" + id

		var existing api.NetworkLoadBalancer
		_, getErr := d.GetJSON(key, &existing)
		if getErr == ErrNotFound {
			break
		}
		if getErr != nil {
			return api.NetworkLoadBalancer{}, getErr
		}
	}

	now := time.Now()
	rec.Status = &api.Status{
		StatusCode:          NETWORK_LOAD_BALANCER_PENDING,
		Status:              util.StringPtr(NetworkLoadBalancerStatus[NETWORK_LOAD_BALANCER_PENDING]),
		CreationTimeStamp:   util.TimePtr(now),
		LastUpdateTimeStamp: util.TimePtr(now),
	}
	if err := d.PutJSON(key, rec); err != nil {
		return api.NetworkLoadBalancer{}, err
	}

	return rec, nil
}

func (d *Database) GetNetworkLoadBalancers() ([]api.NetworkLoadBalancer, error) {
	result := make([]api.NetworkLoadBalancer, 0)
	resp, err := d.GetByPrefix(NetworkLoadBalancerPrefix)
	if err == ErrNotFound {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	for _, kv := range resp.Kvs {
		var rec api.NetworkLoadBalancer
		if err := json.Unmarshal(kv.Value, &rec); err != nil {
			slog.Error("GetNetworkLoadBalancers() unmarshal failed", "err", err, "key", string(kv.Key))
			continue
		}
		result = append(result, rec)
	}
	return result, nil
}

func (d *Database) GetNetworkLoadBalancerById(id string) (api.NetworkLoadBalancer, error) {
	key := NetworkLoadBalancerPrefix + "/" + id
	var rec api.NetworkLoadBalancer
	_, err := d.GetJSON(key, &rec)
	if err != nil {
		return api.NetworkLoadBalancer{}, err
	}
	return rec, nil
}

func (d *Database) UpdateNetworkLoadBalancerById(id string, spec api.NetworkLoadBalancer) error {
	for {
		err := d.updateNetworkLoadBalancer(id, spec)
		if err == ErrUpdateConflict {
			continue
		}
		return err
	}
}

func (d *Database) updateNetworkLoadBalancer(id string, spec api.NetworkLoadBalancer) error {
	lockKey := "/lock/network-load-balancer/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return err
	}
	defer d.UnlockKey(mutex)

	key := NetworkLoadBalancerPrefix + "/" + id
	var rec api.NetworkLoadBalancer
	resp, err := d.GetJSON(key, &rec)
	if err != nil {
		return err
	}
	util.PatchStruct(&rec, spec)
	api.SetNetworkLoadBalancerID(&rec, id)
	return d.PutJSONCAS(key, resp.Kvs[0].ModRevision, &rec)
}

func (d *Database) DeleteNetworkLoadBalancerById(id string) error {
	lockKey := "/lock/network-load-balancer/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return err
	}
	defer d.UnlockKey(mutex)
	return d.DeleteJSON(NetworkLoadBalancerPrefix + "/" + id)
}

func (d *Database) SetDeleteTimestampNetworkLoadBalancer(id string) error {
	for {
		rec, err := d.GetNetworkLoadBalancerById(id)
		if err != nil {
			return err
		}
		if rec.Status == nil {
			rec.Status = &api.Status{}
		}
		rec.Status.StatusCode = NETWORK_LOAD_BALANCER_DELETING
		rec.Status.Status = util.StringPtr(NetworkLoadBalancerStatus[NETWORK_LOAD_BALANCER_DELETING])
		rec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
		if rec.Status.DeletionTimeStamp == nil {
			rec.Status.DeletionTimeStamp = util.TimePtr(time.Now())
		}
		rec.Status.Message = nil

		err = d.putNetworkLoadBalancerById(rec)
		if err == ErrUpdateConflict {
			continue
		}
		return err
	}
}

// UpdateNetworkLoadBalancerUnless は、ロックの中で読み直した NLB を reject に渡し、true が返った場合は
// 更新せず false を返す。それ以外は、spec を適用して true を返す。
// 拒否の判定と更新を同じロックの中で行うため、判定の後に状態が変わっても、拒否すべき状態の
// NLB を更新しない。
func (d *Database) UpdateNetworkLoadBalancerUnless(id string, spec api.NetworkLoadBalancer, reject func(api.NetworkLoadBalancer) (bool, error)) (bool, error) {
	return d.networkLoadBalancerUnlessLoop("UpdateNetworkLoadBalancerUnless", id, reject, func(rec *api.NetworkLoadBalancer) {
		util.PatchStruct(rec, spec)
	})
}

// SetDeleteTimestampNetworkLoadBalancerUnless は、ロックの中で読み直した NLB を reject に渡し、true が返った
// 場合は削除予定日時と DELETING をセットせず false を返す。それ以外は、セットして true を返す。
func (d *Database) SetDeleteTimestampNetworkLoadBalancerUnless(id string, reject func(api.NetworkLoadBalancer) (bool, error)) (bool, error) {
	return d.networkLoadBalancerUnlessLoop("SetDeleteTimestampNetworkLoadBalancerUnless", id, reject, func(rec *api.NetworkLoadBalancer) {
		if rec.Status == nil {
			rec.Status = &api.Status{}
		}
		rec.Status.StatusCode = NETWORK_LOAD_BALANCER_DELETING
		rec.Status.Status = util.StringPtr(NetworkLoadBalancerStatus[NETWORK_LOAD_BALANCER_DELETING])
		rec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
		if rec.Status.DeletionTimeStamp == nil {
			rec.Status.DeletionTimeStamp = util.TimePtr(time.Now())
		}
		rec.Status.Message = nil
	})
}

func (d *Database) networkLoadBalancerUnlessLoop(name, id string, reject func(api.NetworkLoadBalancer) (bool, error), apply func(*api.NetworkLoadBalancer)) (bool, error) {
	for {
		applied, err := d.updateNetworkLoadBalancerUnless(id, reject, apply)
		if err == ErrUpdateConflict {
			slog.Warn(name+"() retrying due to update conflict", "networkLoadBalancerId", id)
			continue
		} else if err != nil {
			slog.Error(name+"() failed", "err", err, "networkLoadBalancerId", id)
			return false, err
		}
		return applied, nil
	}
}

func (d *Database) updateNetworkLoadBalancerUnless(id string, reject func(api.NetworkLoadBalancer) (bool, error), apply func(*api.NetworkLoadBalancer)) (bool, error) {
	lockKey := "/lock/network-load-balancer/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return false, err
	}
	defer d.UnlockKey(mutex)

	var rec api.NetworkLoadBalancer
	key := NetworkLoadBalancerPrefix + "/" + id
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
	api.SetNetworkLoadBalancerID(&rec, id)
	if err := d.PutJSONCAS(key, resp.Kvs[0].ModRevision, &rec); err != nil {
		return false, err
	}
	return true, nil
}

// UpdateNetworkLoadBalancerStatusIfCode は、更新時に読み直した NLB の状態コードが expectedStatus と一致する
// 場合だけ、状態とメッセージを更新する。一致しなければ更新せず false を返す。
// 確認と更新を同じロックの中で行うため、運用者の操作や、他の更新を上書きしない。
func (d *Database) UpdateNetworkLoadBalancerStatusIfCode(id string, expectedStatus, status int, message string) (bool, error) {
	for {
		applied, err := d.updateNetworkLoadBalancerStatusIfCode(id, expectedStatus, status, message)
		if err == ErrUpdateConflict {
			slog.Warn("UpdateNetworkLoadBalancerStatusIfCode() retrying due to update conflict", "networkLoadBalancerId", id)
			continue
		} else if err != nil {
			slog.Error("UpdateNetworkLoadBalancerStatusIfCode() failed", "err", err, "networkLoadBalancerId", id)
			return false, err
		}
		return applied, nil
	}
}

func (d *Database) updateNetworkLoadBalancerStatusIfCode(id string, expectedStatus, status int, message string) (bool, error) {
	lockKey := "/lock/network-load-balancer/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return false, err
	}
	defer d.UnlockKey(mutex)

	var rec api.NetworkLoadBalancer
	key := NetworkLoadBalancerPrefix + "/" + id
	resp, err := d.GetJSON(key, &rec)
	if err != nil {
		return false, err
	}
	if rec.Status == nil || rec.Status.StatusCode != expectedStatus {
		return false, nil
	}

	rec.Status.StatusCode = status
	rec.Status.Status = util.StringPtr(NetworkLoadBalancerStatus[status])
	rec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
	rec.Status.Message = nil
	if trimmed := strings.TrimSpace(message); trimmed != "" {
		rec.Status.Message = util.StringPtr(trimmed)
	}

	api.SetNetworkLoadBalancerID(&rec, id)
	if err := d.PutJSONCAS(key, resp.Kvs[0].ModRevision, &rec); err != nil {
		return false, err
	}
	return true, nil
}

func (d *Database) UpdateNetworkLoadBalancerStatusWithMessage(id string, status int, message string) error {
	for {
		rec, err := d.GetNetworkLoadBalancerById(id)
		if err != nil {
			return err
		}
		if rec.Status == nil {
			rec.Status = &api.Status{}
		}
		statusChanged := rec.Status.StatusCode != status
		rec.Status.StatusCode = status
		rec.Status.Status = util.StringPtr(NetworkLoadBalancerStatus[status])
		rec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
		trimmed := strings.TrimSpace(message)
		if statusChanged {
			rec.Status.Message = nil
		}
		if trimmed != "" {
			rec.Status.Message = util.StringPtr(trimmed)
		}

		err = d.putNetworkLoadBalancerById(rec)
		if err == ErrUpdateConflict {
			continue
		}
		return err
	}
}

func (d *Database) putNetworkLoadBalancerById(rec api.NetworkLoadBalancer) error {
	id := api.NetworkLoadBalancerID(rec)
	if strings.TrimSpace(id) == "" {
		return ErrNotFound
	}

	lockKey := "/lock/network-load-balancer/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return err
	}
	defer d.UnlockKey(mutex)

	key := NetworkLoadBalancerPrefix + "/" + id
	var current api.NetworkLoadBalancer
	resp, err := d.GetJSON(key, &current)
	if err != nil {
		return err
	}
	api.SetNetworkLoadBalancerID(&rec, id)
	return d.PutJSONCAS(key, resp.Kvs[0].ModRevision, &rec)
}
