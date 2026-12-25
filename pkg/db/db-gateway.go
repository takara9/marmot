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
	GATEWAY_PENDING      = 0
	GATEWAY_PROVISIONING = 1
	GATEWAY_CONFIGURING  = 2
	GATEWAY_ACTIVE       = 3
	GATEWAY_FAILED       = 4
	GATEWAY_DELETING     = 5
	GATEWAY_UNKNOWN      = 6 // 所有ノード、またはバックエンドのサーバーと疎通がなく、状態を確認できない

	GatewayLabelManagedServerID  = "gatewayServerId"
	GatewayLabelManagedBy        = "managedBy"
	GatewayLabelManagedByValue   = "gateway-controller"
	GatewayServerLabelGatewayID  = "gatewayId"
	GatewayServerLabelRole       = "role"
	GatewayServerLabelRoleValue  = "gateway"
	GatewayLabelAnsibleRetries   = "ansibleRetries"
	GatewayLabelAppliedConfig    = "appliedConfigHash"
	GatewayLabelConfiguringSince = "configuringSince"
)

var GatewayStatus = map[int]string{
	0: "PENDING",
	1: "PROVISIONING",
	2: "CONFIGURING",
	3: "ACTIVE",
	4: "FAILED",
	5: "DELETING",
	6: "UNKNOWN",
}

func SetGatewayManagedServerID(labels map[string]interface{}, serverID string) {
	if labels == nil {
		return
	}
	labels[GatewayLabelManagedServerID] = strings.TrimSpace(serverID)
	labels[GatewayLabelManagedBy] = GatewayLabelManagedByValue
}

func GetGatewayManagedServerID(labels map[string]interface{}) string {
	if labels == nil {
		return ""
	}
	val, ok := labels[GatewayLabelManagedServerID].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(val)
}

func SetGatewayAnsibleRetries(labels map[string]interface{}, retries int) {
	if labels == nil {
		return
	}
	labels[GatewayLabelAnsibleRetries] = retries
}

func GetGatewayAnsibleRetries(labels map[string]interface{}) int {
	if labels == nil {
		return 0
	}
	switch val := labels[GatewayLabelAnsibleRetries].(type) {
	case int:
		return val
	case float64:
		return int(val)
	default:
		return 0
	}
}

func SetGatewayAppliedConfigHash(labels map[string]interface{}, hash string) {
	if labels == nil {
		return
	}
	labels[GatewayLabelAppliedConfig] = strings.TrimSpace(hash)
}

func GetGatewayAppliedConfigHash(labels map[string]interface{}) string {
	if labels == nil {
		return ""
	}
	val, ok := labels[GatewayLabelAppliedConfig].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(val)
}

// SetGatewayConfiguringSince は、SSH到達性待ちの開始時刻を記録する。
// この待機はansibleRetriesを消費しないため、経過時間の判定に別途必要。
func SetGatewayConfiguringSince(labels map[string]interface{}, since time.Time) {
	if labels == nil {
		return
	}
	labels[GatewayLabelConfiguringSince] = since.UTC().Format(time.RFC3339)
}

func GetGatewayConfiguringSince(labels map[string]interface{}) (time.Time, bool) {
	if labels == nil {
		return time.Time{}, false
	}
	val, ok := labels[GatewayLabelConfiguringSince].(string)
	if !ok || strings.TrimSpace(val) == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(val))
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
}

func ClearGatewayConfiguringSince(labels map[string]interface{}) {
	if labels == nil {
		return
	}
	delete(labels, GatewayLabelConfiguringSince)
}

// CreateGateway stores a gateway object in etcd with a generated ID and PENDING status.
func (d *Database) CreateGateway(spec api.Gateway) (api.Gateway, error) {
	mutex, err := d.LockKey("/lock/gateway/create")
	if err != nil {
		return api.Gateway{}, err
	}
	defer d.UnlockKey(mutex)

	gateways, err := d.GetGateways()
	if err != nil && err != ErrNotFound {
		slog.Error("CreateGateway() GetGateways() failed", "err", err)
		return api.Gateway{}, err
	}

	name := strings.TrimSpace(spec.Metadata.Name)
	internalVNet := strings.TrimSpace(spec.Spec.InternalVirtualNetwork)
	publicIP := strings.TrimSpace(spec.Spec.BindPublicIpAddress)

	for _, g := range gateways {
		existingName := strings.TrimSpace(g.Metadata.Name)
		existingVNet := strings.TrimSpace(g.Spec.InternalVirtualNetwork)
		existingPublicIP := strings.TrimSpace(g.Spec.BindPublicIpAddress)

		if existingName == name && existingVNet == internalVNet {
			return api.Gateway{}, fmt.Errorf("gateway with name %q already exists in internalVirtualNetwork %q", name, internalVNet)
		}
		if existingPublicIP != "" && publicIP != "" && existingPublicIP == publicIP {
			return api.Gateway{}, fmt.Errorf("bindPublicIpAddress %q is already used by another gateway", publicIP)
		}
	}

	gateway, err := util.DeepCopy(spec)
	if err != nil {
		return api.Gateway{}, err
	}

	var key string
	for {
		gateway.Metadata.Uuid = util.StringPtr(uuid.New().String())
		id := (*gateway.Metadata.Uuid)[:5]
		api.SetGatewayID(&gateway, id)
		key = GatewayPrefix + "/" + id

		var existing api.Gateway
		_, getErr := d.GetJSON(key, &existing)
		if getErr == ErrNotFound {
			break
		}
		if getErr != nil {
			return api.Gateway{}, getErr
		}
	}

	now := time.Now()
	gateway.Status = &api.Status{
		StatusCode:          GATEWAY_PENDING,
		Status:              util.StringPtr(GatewayStatus[GATEWAY_PENDING]),
		CreationTimeStamp:   util.TimePtr(now),
		LastUpdateTimeStamp: util.TimePtr(now),
	}

	if err := d.PutJSON(key, gateway); err != nil {
		slog.Error("CreateGateway() PutJSON failed", "err", err, "key", key)
		return api.Gateway{}, err
	}

	return gateway, nil
}

// GetGateways returns all gateways.
func (d *Database) GetGateways() ([]api.Gateway, error) {
	var gateways []api.Gateway
	resp, err := d.GetByPrefix(GatewayPrefix)
	if err == ErrNotFound {
		return gateways, nil
	}
	if err != nil {
		return gateways, err
	}

	for _, kv := range resp.Kvs {
		var gateway api.Gateway
		if err := json.Unmarshal(kv.Value, &gateway); err != nil {
			slog.Error("GetGateways() unmarshal failed", "err", err, "key", string(kv.Key))
			continue
		}
		gateways = append(gateways, gateway)
	}

	return gateways, nil
}

// GetGatewayById returns one gateway by ID.
func (d *Database) GetGatewayById(id string) (api.Gateway, error) {
	key := GatewayPrefix + "/" + id
	var gateway api.Gateway
	_, err := d.GetJSON(key, &gateway)
	if err != nil {
		return api.Gateway{}, err
	}
	return gateway, nil
}

// UpdateGatewayById updates a gateway using optimistic locking.
func (d *Database) UpdateGatewayById(id string, spec api.Gateway) error {
	for {
		err := d.updateGateway(id, spec)
		if err == ErrUpdateConflict {
			slog.Warn("UpdateGatewayById() retrying due to update conflict", "gatewayId", id)
			continue
		}
		return err
	}
}

func (d *Database) updateGateway(id string, spec api.Gateway) error {
	lockKey := "/lock/gateway/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return err
	}
	defer d.UnlockKey(mutex)

	key := GatewayPrefix + "/" + id
	var rec api.Gateway
	resp, err := d.GetJSON(key, &rec)
	if err != nil {
		return err
	}

	expected := resp.Kvs[0].ModRevision
	util.PatchStruct(&rec, spec)
	api.SetGatewayID(&rec, id)

	return d.PutJSONCAS(key, expected, &rec)
}

// DeleteGatewayById deletes a gateway record by ID.
func (d *Database) DeleteGatewayById(id string) error {
	lockKey := "/lock/gateway/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return err
	}
	defer d.UnlockKey(mutex)

	key := GatewayPrefix + "/" + id
	return d.DeleteJSON(key)
}

// SetDeleteTimestampGateway sets deletion timestamp for async controller processing.
func (d *Database) SetDeleteTimestampGateway(id string) error {
	gateway, err := d.GetGatewayById(id)
	if err != nil {
		return err
	}

	now := time.Now()
	if gateway.Status == nil {
		gateway.Status = &api.Status{}
	}
	gateway.Status.DeletionTimeStamp = util.TimePtr(now)
	gateway.Status.LastUpdateTimeStamp = util.TimePtr(now)
	gateway.Status.StatusCode = GATEWAY_DELETING
	gateway.Status.Status = util.StringPtr(GatewayStatus[GATEWAY_DELETING])

	return d.UpdateGatewayById(id, gateway)
}

// UpdateGatewayStatusIfCode は、更新時に読み直したゲートウェイの状態コードが expectedStatus と一致する場合だけ、
// 状態とメッセージを更新する。一致しなければ更新せず false を返す。
// 確認と更新を同じロックの中で行うため、運用者の操作や、他の更新を上書きしない。
func (d *Database) UpdateGatewayStatusIfCode(id string, expectedStatus, status int, message string) (bool, error) {
	for {
		applied, err := d.updateGatewayStatusIfCode(id, expectedStatus, status, message)
		if err == ErrUpdateConflict {
			slog.Warn("UpdateGatewayStatusIfCode() retrying due to update conflict", "gatewayId", id)
			continue
		} else if err != nil {
			slog.Error("UpdateGatewayStatusIfCode() failed", "err", err, "gatewayId", id)
			return false, err
		}
		return applied, nil
	}
}

func (d *Database) updateGatewayStatusIfCode(id string, expectedStatus, status int, message string) (bool, error) {
	lockKey := "/lock/gateway/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return false, err
	}
	defer d.UnlockKey(mutex)

	var rec api.Gateway
	key := GatewayPrefix + "/" + id
	resp, err := d.GetJSON(key, &rec)
	if err != nil {
		return false, err
	}
	if rec.Status == nil || rec.Status.StatusCode != expectedStatus {
		return false, nil
	}

	rec.Status.StatusCode = status
	rec.Status.Status = util.StringPtr(GatewayStatus[status])
	rec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
	rec.Status.Message = nil
	if trimmed := strings.TrimSpace(message); trimmed != "" {
		rec.Status.Message = util.StringPtr(trimmed)
	}

	api.SetGatewayID(&rec, id)
	if err := d.PutJSONCAS(key, resp.Kvs[0].ModRevision, &rec); err != nil {
		return false, err
	}
	return true, nil
}

// UpdateGatewayUnless は、ロックの中で読み直したゲートウェイを reject に渡し、true が返った場合は更新せず
// false を返す。それ以外は、spec を適用して true を返す。
// 拒否の判定と更新を同じロックの中で行うため、判定の後に状態が変わっても、拒否すべき状態の
// ゲートウェイを更新しない。
func (d *Database) UpdateGatewayUnless(id string, spec api.Gateway, reject func(api.Gateway) (bool, error)) (bool, error) {
	return d.gatewayUnlessLoop("UpdateGatewayUnless", id, reject, func(rec *api.Gateway) {
		util.PatchStruct(rec, spec)
	})
}

// SetDeleteTimestampGatewayUnless は、ロックの中で読み直したゲートウェイを reject に渡し、true が返った場合は
// 削除予定日時と DELETING をセットせず false を返す。それ以外は、セットして true を返す。
func (d *Database) SetDeleteTimestampGatewayUnless(id string, reject func(api.Gateway) (bool, error)) (bool, error) {
	return d.gatewayUnlessLoop("SetDeleteTimestampGatewayUnless", id, reject, func(rec *api.Gateway) {
		now := time.Now()
		if rec.Status == nil {
			rec.Status = &api.Status{}
		}
		rec.Status.DeletionTimeStamp = util.TimePtr(now)
		rec.Status.LastUpdateTimeStamp = util.TimePtr(now)
		rec.Status.StatusCode = GATEWAY_DELETING
		rec.Status.Status = util.StringPtr(GatewayStatus[GATEWAY_DELETING])
	})
}

func (d *Database) gatewayUnlessLoop(name, id string, reject func(api.Gateway) (bool, error), apply func(*api.Gateway)) (bool, error) {
	for {
		applied, err := d.updateGatewayUnless(id, reject, apply)
		if err == ErrUpdateConflict {
			slog.Warn(name+"() retrying due to update conflict", "gatewayId", id)
			continue
		} else if err != nil {
			slog.Error(name+"() failed", "err", err, "gatewayId", id)
			return false, err
		}
		return applied, nil
	}
}

func (d *Database) updateGatewayUnless(id string, reject func(api.Gateway) (bool, error), apply func(*api.Gateway)) (bool, error) {
	lockKey := "/lock/gateway/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return false, err
	}
	defer d.UnlockKey(mutex)

	var rec api.Gateway
	key := GatewayPrefix + "/" + id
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
	api.SetGatewayID(&rec, id)
	if err := d.PutJSONCAS(key, resp.Kvs[0].ModRevision, &rec); err != nil {
		return false, err
	}
	return true, nil
}

// UpdateGatewayStatusWithMessage updates status and optional message for gateway objects.
func (d *Database) UpdateGatewayStatusWithMessage(id string, status int, message string) error {
	gateway, err := d.GetGatewayById(id)
	if err != nil {
		return err
	}
	if gateway.Status == nil {
		gateway.Status = &api.Status{}
	}
	statusChanged := gateway.Status.StatusCode != status
	gateway.Status.StatusCode = status
	gateway.Status.Status = util.StringPtr(GatewayStatus[status])
	gateway.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
	trimmedMessage := strings.TrimSpace(message)
	if statusChanged {
		// PatchStruct skips nil pointers, so use empty string to reliably clear stale messages.
		gateway.Status.Message = util.StringPtr("")
	}
	if trimmedMessage == "" {
		if gateway.Status.Message == nil {
			gateway.Status.Message = util.StringPtr("")
		}
	} else {
		gateway.Status.Message = util.StringPtr(trimmedMessage)
	}

	return d.UpdateGatewayById(id, gateway)
}

// GetGatewayByName returns gateways matching the given name.
func (d *Database) GetGatewayByName(name string) ([]api.Gateway, error) {
	all, err := d.GetGateways()
	if err != nil {
		return nil, err
	}
	result := make([]api.Gateway, 0)
	for _, g := range all {
		if strings.TrimSpace(g.Metadata.Name) == strings.TrimSpace(name) {
			result = append(result, g)
		}
	}
	return result, nil
}

// CountGatewayByPublicIP counts gateways that use the specified bind public IP.
func (d *Database) CountGatewayByPublicIP(publicIP string) (int, error) {
	all, err := d.GetGateways()
	if err != nil {
		return 0, err
	}
	count := 0
	target := strings.TrimSpace(publicIP)
	for _, g := range all {
		if strings.TrimSpace(g.Spec.BindPublicIpAddress) == target {
			count++
		}
	}
	return count, nil
}
