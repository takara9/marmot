package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/util"
	etcd "go.etcd.io/etcd/client/v3"
)

const (
	NETWORK_PENDING      = 0 // 待ち状態
	NETWORK_PROVISIONING = 1 // プロビジョニング中
	NETWORK_ACTIVE       = 2 // 活性中
	NETWORK_INACTIVE     = 3 // 不活性中
	NETWORK_ERROR        = 4 // エラー状態
	NETWORK_DELETING     = 5 // 削除中
	NETWORK_WAITING      = 6 // ヘッドノードの作成完了待ち
	NETWORK_DEL_PENDING  = 7 // 依存リソース削除待ち
	NETWORK_UNKNOWN      = 8 // 割当ノードと疎通がなく、実体を確認できない

	// Network label keys for distributed sync
	NetworkLabelSyncRole      = "syncRole"
	NetworkLabelHeadNetworkID = "headNetworkId"
	NetworkLabelHeadNodeName  = "headNodeName"

	// ManagementNetworkName はマネジメント専用ネットワークの予約名(issue #696)。
	ManagementNetworkName = "mgmt"
)

// ErrNoHeadCandidate は、head の所有を引き継げる follower ネットワークが無いことを示す。
var ErrNoHeadCandidate = errors.New("no follower network can take over the head role")

// ErrHeadCandidateNotReady は、候補ノードに follower はあるが、構築済み(ACTIVE)で削除中でないものが無いことを示す。
var ErrHeadCandidateNotReady = errors.New("follower networks exist but none is active")

// ErrHeadDeletionRequested は、head ネットワークに削除要求が設定済みで、引き継げないことを示す。
var ErrHeadDeletionRequested = errors.New("head network has a pending deletion request")

var NetworkStatus = map[int]string{
	0: "PENDING",
	1: "PROVISIONING",
	2: "ACTIVE",
	3: "INACTIVE",
	4: "ERROR",
	5: "DELETING",
	6: "WAITING",
	7: "DEL-PENDING",
	8: "UNKNOWN",
}

// SetNetworkSyncLabels sets distributed sync metadata labels for networks.
func SetNetworkSyncLabels(labels map[string]interface{}, syncRole, headNetworkID, headNodeName string) {
	if labels == nil {
		return
	}
	labels[NetworkLabelSyncRole] = strings.TrimSpace(syncRole)
	labels[NetworkLabelHeadNetworkID] = strings.TrimSpace(headNetworkID)
	if node := strings.TrimSpace(headNodeName); node != "" {
		labels[NetworkLabelHeadNodeName] = node
	}
}

func GetNetworkSyncRole(labels map[string]interface{}) string {
	if labels == nil {
		return ""
	}
	val, ok := labels[NetworkLabelSyncRole].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(val)
}

func GetHeadNetworkID(labels map[string]interface{}) string {
	if labels == nil {
		return ""
	}
	val, ok := labels[NetworkLabelHeadNetworkID].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(val)
}

func GetHeadNetworkNodeName(labels map[string]interface{}) string {
	if labels == nil {
		return ""
	}
	val, ok := labels[NetworkLabelHeadNodeName].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(val)
}

func (d *Database) getUniqueVirtualNetworkID() (string, error) {
	for {
		id := uuid.New().String()[:5]
		key := NetworkPrefix + "/" + id
		var network api.VirtualNetwork
		_, err := d.GetJSON(key, &network)
		if err == ErrNotFound {
			return id, nil
		}
		if err != nil {
			slog.Error("getUniqueVirtualNetworkID()", "err", err)
			return "", err
		}
	}
}

// 仮想ネットワークを登録、仮想ネットワークを一意に識別するIDを自動生成
func (d *Database) CreateVirtualNetwork(spec api.VirtualNetwork) (api.VirtualNetwork, error) {
	mutex, err := d.LockKey("/lock/virtualnetwork/create")
	if err != nil {
		return api.VirtualNetwork{}, err
	}
	defer d.UnlockKey(mutex)

	// 同一ネットワーク名・同一VNIのネットワークが存在しないか確認（ロック保持中に再検証する）
	networks, err := d.GetVirtualNetworks()
	if err != nil {
		slog.Error("CreateVirtualNetwork() GetVirtualNetworks() failed", "err", err)
		return api.VirtualNetwork{}, err
	}
	for _, n := range networks {
		if n.Metadata.Name == spec.Metadata.Name {
			err := fmt.Errorf("network with the same name already exists: %s", spec.Metadata.Name)
			slog.Error("CreateVirtualNetwork()", "err", err)
			return api.VirtualNetwork{}, err
		}
		// VNIの重複チェック: ロック取得後に再検証することで、複数のmarmotdインスタンスが
		// 同一VNIを割り当てるレースコンディションを防止する。
		if spec.Spec.Vni != nil && n.Spec.Vni != nil && *spec.Spec.Vni == *n.Spec.Vni {
			err := fmt.Errorf("vni %d is already in use by network %s", *spec.Spec.Vni, n.Metadata.Name)
			slog.Error("CreateVirtualNetwork()", "err", err)
			return api.VirtualNetwork{}, err
		}
	}

	// DeepCopyでspecの内容をコピー
	network, err := util.DeepCopy(spec)
	if err != nil {
		slog.Error("CreateVirtualNetwork()", "err", err)
		return api.VirtualNetwork{}, err
	}

	//一意なIDを発行
	var key string
	for {
		network.Metadata.Uuid = util.StringPtr(uuid.New().String())
		id := (*network.Metadata.Uuid)[:5]
		api.SetVirtualNetworkID(&network, id)
		key = NetworkPrefix + "/" + id
		_, err := d.GetJSON(key, &network)
		if err == ErrNotFound {
			break
		} else if err != nil {
			slog.Error("CreateVirtualNetwork()", "err", err)
			return api.VirtualNetwork{}, err
		}
	}

	// ブリッジ名の自動生成
	if network.Spec.BridgeName == nil {
		bridgeName := "br-" + api.VirtualNetworkID(network)
		network.Spec.BridgeName = util.StringPtr(bridgeName)
	}

	// ステータスセット、タイムスタンプセット
	var s api.Status
	s.StatusCode = NETWORK_PENDING
	s.Status = util.StringPtr(NetworkStatus[s.StatusCode])
	s.CreationTimeStamp = util.TimePtr(time.Now())
	s.LastUpdateTimeStamp = util.TimePtr(time.Now())
	network.Status = &s
	if err := d.PutJSON(key, network); err != nil {
		slog.Error("failed to write database data", "err", err, "key", key)
		return api.VirtualNetwork{}, err
	}

	return network, nil

}

// 仮想ネットワークのリストを取得
func (d *Database) GetVirtualNetworks() ([]api.VirtualNetwork, error) {
	var networks []api.VirtualNetwork
	var err error
	var resp *etcd.GetResponse
	networkObjectPrefix := NetworkPrefix + "/"

	slog.Debug("GetVirtualNetworks()", "key-prefix", networkObjectPrefix)
	resp, err = d.GetByPrefix(networkObjectPrefix)
	if err == ErrNotFound {
		slog.Debug("no networks found", "key-prefix", networkObjectPrefix)
		return networks, nil
	} else if err != nil {
		slog.Error("GetByPrefix() failed", "err", err, "key-prefix", networkObjectPrefix)
		return networks, err
	}

	for _, kv := range resp.Kvs {
		if strings.Contains(string(kv.Key), "/ip_network/") {
			continue
		}
		var network api.VirtualNetwork

		err := json.Unmarshal([]byte(kv.Value), &network)
		if err != nil {
			slog.Error("Unmarshal() failed", "err", err, "key", string(kv.Key))
			continue
		}
		normalizeVirtualNetworkID(&network, string(kv.Key))
		networks = append(networks, network)
	}

	return networks, nil
}

// 仮想ネットワークをIDで取得
func (d *Database) GetVirtualNetworkById(id string) (api.VirtualNetwork, error) {
	key := NetworkPrefix + "/" + id
	var network api.VirtualNetwork
	_, err := d.GetJSON(key, &network)
	if err != nil {
		slog.Error("GetVirtualNetworkById()", "err", err, "id", id, "key", key) // ここでエラーが発生する。なぜ？？ not found
		return api.VirtualNetwork{}, err
	}
	normalizeVirtualNetworkID(&network, key)
	return network, nil
}

// 仮想ネットワークのリストを取得
func (d *Database) GetVirtualNetworkByName(name string) (api.VirtualNetwork, error) {
	var err error
	var resp *etcd.GetResponse
	networkObjectPrefix := NetworkPrefix + "/"

	slog.Debug("仮想ネットワークを名前で検索 GetVirtualNetworkByName()", "key-prefix", networkObjectPrefix, "name", name)
	resp, err = d.GetByPrefix(networkObjectPrefix)
	if err == ErrNotFound {
		slog.Debug("no networks found", "key-prefix", networkObjectPrefix)
		return api.VirtualNetwork{}, ErrNotFound
	} else if err != nil {
		slog.Error("GetByPrefix() failed", "err", err, "key-prefix", networkObjectPrefix)
		return api.VirtualNetwork{}, err
	}

	var followerCandidate *api.VirtualNetwork
	for _, kv := range resp.Kvs {
		//fmt.Println("仮想ネットワークの検索結果", "key", string(kv.Key), "value", string(kv.Value))
		if strings.Contains(string(kv.Key), "/ip_network/") {
			continue
		}
		var network api.VirtualNetwork
		err := json.Unmarshal([]byte(kv.Value), &network)
		if err != nil {
			slog.Error("Unmarshal() failed", "err", err, "key", string(kv.Key))
			continue
		}
		normalizeVirtualNetworkID(&network, string(kv.Key))
		if network.Metadata.Name != name {
			continue
		}
		// フォロワーエントリ（IpNetworkId=nil）は後回しにし、ヘッドエントリを優先して返す。
		isFollower := network.Metadata.Labels != nil && GetNetworkSyncRole(*network.Metadata.Labels) == "follower"
		if isFollower {
			if followerCandidate == nil {
				cp := network
				followerCandidate = &cp
			}
			continue
		}
		slog.Debug("仮想ネットワークを名前で検索結果(head)", "key", string(kv.Key), "name", name)
		return network, nil
	}

	if followerCandidate != nil {
		slog.Debug("仮想ネットワークを名前で検索結果(follower fallback)", "name", name)
		return *followerCandidate, nil
	}

	slog.Debug("仮想ネットワークを名前で検索結果なし", "name", name)
	return api.VirtualNetwork{}, ErrNotFound
}

// 仮想ネットワークをIDで削除
func (d *Database) DeleteVirtualNetworkById(vnetId string) error {
	// ネットワークの存在確認
	network, err := d.GetVirtualNetworkById(vnetId)
	if err != nil {
		slog.Error("DeleteVirtualNetworkById() GetVirtualNetworkById() failed", "err", err, "networkId", vnetId) // ここでエラーが発生する。なぜ？？ not found
		return err
	}

	// IPネットワークの削除
	if network.Spec.IpNetworkId != nil {
		err := d.DeleteIpNetworkById(vnetId, *network.Spec.IpNetworkId)
		if err == ErrNotFound {
			slog.Error("Not Found ", "err", err, "ipNetworkId", *network.Spec.IpNetworkId)
		} else if err != nil {
			slog.Error("DeleteVirtualNetworkById() DeleteIpNetworkById() failed", "err", err, "ipNetworkId", *network.Spec.IpNetworkId)
			return err
		}
	}

	// ネットワークの削除
	lockKey := "/lock/virtualnetwork/" + vnetId
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		slog.Error("failed to lock", "err", err, "lockKey", lockKey)
		return err
	}
	defer d.UnlockKey(mutex)
	key := NetworkPrefix + "/" + vnetId
	return d.DeleteJSON(key)
}

// 仮想ネットワークを更新
func (d *Database) UpdateVirtualNetworkById(vnetId string, spec api.VirtualNetwork) error {
	for {
		err := d.updateVirtualNetwork(vnetId, spec)
		if err == ErrUpdateConflict {
			slog.Warn("UpdateVirtualNetwork() retrying due to update conflict", "networkId", vnetId)
			continue
		} else if err != nil {
			slog.Error("UpdateVirtualNetwork()", "err", err)
			return err
		}
		break
	}

	slog.Debug("書き込みデータの情報確認", "network Id", vnetId)
	data3, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		slog.Error("json.MarshalIndent()", "err", err)
	} else {
		slog.Debug("仮想ネットワーク情報(network)", "network", string(data3))
	}

	return nil
}

// 内部関数 仮想ネットワークを更新
func (d *Database) updateVirtualNetwork(id string, spec api.VirtualNetwork) error {
	lockKey := "/lock/virtualnetwork/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		slog.Error("failed to lock", "err", err, "lockKey", lockKey)
		return err
	}
	defer d.UnlockKey(mutex)

	var rec api.VirtualNetwork
	key := NetworkPrefix + "/" + id
	resp, err := d.GetJSON(key, &rec)
	if err != nil {
		slog.Error("GetJSON() failed", "err", err, "key", key)
		return err
	}
	expected := resp.Kvs[0].ModRevision

	normalizeVirtualNetworkID(&rec, key)
	// パッチ適用
	util.PatchStruct(&rec, spec)
	api.SetVirtualNetworkID(&rec, id)

	err = d.PutJSONCAS(key, expected, &rec)
	if err != nil {
		slog.Error("PutJSONCAS() failed", "err", err, "key", key, "expected", expected)
		return err
	}
	return nil
}

// 仮想ネットワークオブジェクトのステータスを更新
func (d *Database) UpdateVirtualNetworkStatus(id string, status int) {
	d.UpdateVirtualNetworkStatusWithMessage(id, status, "")
}

// UpdateVirtualNetworkStatusWithMessage はステータスとメッセージを同時に更新する。
// message が空の場合は、ステータスに応じたデフォルト値を設定。
func (d *Database) UpdateVirtualNetworkStatusWithMessage(id string, status int, message string) {
	for {
		network, err := d.GetVirtualNetworkById(id)
		if err != nil {
			if err == ErrNotFound {
				slog.Warn("UpdateVirtualNetworkStatusWithMessage() skip missing network", "networkId", id, "status", status)
				return
			}
			slog.Error("UpdateVirtualNetworkStatusWithMessage() GetVirtualNetworkById() failed", "err", err, "networkId", id)
			return
		}
		if network.Status == nil {
			network.Status = &api.Status{}
		}

		network.Status.StatusCode = status
		network.Status.Status = util.StringPtr(NetworkStatus[network.Status.StatusCode])
		network.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())

		trimmedMessage := strings.TrimSpace(message)
		if status == NETWORK_ACTIVE {
			network.Status.Message = nil
		} else if trimmedMessage != "" {
			network.Status.Message = util.StringPtr(trimmedMessage)
		} else {
			network.Status.Message = util.StringPtr(defaultMessageForStatus(status))
		}

		err = d.putVirtualNetworkByID(network)
		if err == ErrUpdateConflict {
			continue
		}
		if err == ErrNotFound {
			slog.Warn("UpdateVirtualNetworkStatusWithMessage() update skipped; network disappeared", "networkId", id, "status", status)
			return
		}
		if err != nil {
			slog.Error("UpdateVirtualNetworkStatusWithMessage() putVirtualNetworkByID() failed", "err", err, "networkId", id)
		}
		return
	}
}

// UpdateVirtualNetworkStatusIfCode は、更新時に読み直したネットワークの状態コードが expectedStatus と
// 一致する場合だけ、状態とメッセージを更新する。一致しなければ更新せず false を返す。
// 確認と更新を同じロックの中で行うため、運用者の操作や、他の更新を上書きしない。
func (d *Database) UpdateVirtualNetworkStatusIfCode(id string, expectedStatus, status int, message string) (bool, error) {
	for {
		applied, err := d.updateVirtualNetworkStatusIfCode(id, expectedStatus, status, message)
		if err == ErrUpdateConflict {
			slog.Warn("UpdateVirtualNetworkStatusIfCode() retrying due to update conflict", "networkId", id)
			continue
		} else if err != nil {
			slog.Error("UpdateVirtualNetworkStatusIfCode() failed", "err", err, "networkId", id)
			return false, err
		}
		return applied, nil
	}
}

func (d *Database) updateVirtualNetworkStatusIfCode(id string, expectedStatus, status int, message string) (bool, error) {
	lockKey := "/lock/virtualnetwork/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return false, err
	}
	defer d.UnlockKey(mutex)

	var rec api.VirtualNetwork
	key := NetworkPrefix + "/" + id
	resp, err := d.GetJSON(key, &rec)
	if err != nil {
		return false, err
	}
	if rec.Status == nil || rec.Status.StatusCode != expectedStatus {
		return false, nil
	}

	rec.Status.StatusCode = status
	rec.Status.Status = util.StringPtr(NetworkStatus[status])
	rec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
	trimmed := strings.TrimSpace(message)
	switch {
	case status == NETWORK_ACTIVE:
		rec.Status.Message = nil
	case trimmed != "":
		rec.Status.Message = util.StringPtr(trimmed)
	default:
		rec.Status.Message = util.StringPtr(defaultMessageForStatus(status))
	}

	api.SetVirtualNetworkID(&rec, id)
	if err := d.PutJSONCAS(key, resp.Kvs[0].ModRevision, &rec); err != nil {
		return false, err
	}
	return true, nil
}

// UpdateVirtualNetworkUnless は、ロックの中で読み直したネットワークを reject に渡し、true が返った場合は
// 更新せず false を返す。それ以外は、spec を適用して true を返す。
// 拒否の判定と更新を同じロックの中で行うため、判定の後に状態が変わっても、拒否すべき状態の
// ネットワークを更新しない。
func (d *Database) UpdateVirtualNetworkUnless(id string, spec api.VirtualNetwork, reject func(api.VirtualNetwork) (bool, error)) (bool, error) {
	return d.virtualNetworkUnlessLoop("UpdateVirtualNetworkUnless", id, reject, func(rec *api.VirtualNetwork) {
		util.PatchStruct(rec, spec)
	})
}

// SetDeleteTimestampVirtualNetworkUnless は、ロックの中で読み直したネットワークを reject に渡し、true が
// 返った場合は削除タイムスタンプをセットせず false を返す。それ以外は、セットして true を返す。
func (d *Database) SetDeleteTimestampVirtualNetworkUnless(id string, reject func(api.VirtualNetwork) (bool, error)) (bool, error) {
	return d.virtualNetworkUnlessLoop("SetDeleteTimestampVirtualNetworkUnless", id, reject, func(rec *api.VirtualNetwork) {
		if rec.Status == nil {
			rec.Status = &api.Status{}
		}
		rec.Status.DeletionTimeStamp = util.TimePtr(time.Now())
	})
}

func (d *Database) virtualNetworkUnlessLoop(name, id string, reject func(api.VirtualNetwork) (bool, error), apply func(*api.VirtualNetwork)) (bool, error) {
	for {
		applied, err := d.updateVirtualNetworkUnless(id, reject, apply)
		if err == ErrUpdateConflict {
			slog.Warn(name+"() retrying due to update conflict", "networkId", id)
			continue
		} else if err != nil {
			slog.Error(name+"() failed", "err", err, "networkId", id)
			return false, err
		}
		return applied, nil
	}
}

func (d *Database) updateVirtualNetworkUnless(id string, reject func(api.VirtualNetwork) (bool, error), apply func(*api.VirtualNetwork)) (bool, error) {
	lockKey := "/lock/virtualnetwork/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		slog.Error("failed to lock", "err", err, "lockKey", lockKey)
		return false, err
	}
	defer d.UnlockKey(mutex)

	var rec api.VirtualNetwork
	key := NetworkPrefix + "/" + id
	resp, err := d.GetJSON(key, &rec)
	if err != nil {
		slog.Error("GetJSON() failed", "err", err, "key", key)
		return false, err
	}

	rejected, err := reject(rec)
	if err != nil {
		return false, err
	}
	if rejected {
		return false, nil
	}

	normalizeVirtualNetworkID(&rec, key)
	apply(&rec)
	api.SetVirtualNetworkID(&rec, id)
	if err := d.PutJSONCAS(key, resp.Kvs[0].ModRevision, &rec); err != nil {
		slog.Error("PutJSONCAS() failed", "err", err, "key", key, "expected", resp.Kvs[0].ModRevision)
		return false, err
	}
	return true, nil
}

// putVirtualNetworkByID は、最新オブジェクトのステータスだけを書き換える。
func (d *Database) putVirtualNetworkByID(rec api.VirtualNetwork) error {
	id := api.VirtualNetworkID(rec)
	if strings.TrimSpace(id) == "" {
		return ErrNotFound
	}

	lockKey := "/lock/virtualnetwork/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		return err
	}
	defer d.UnlockKey(mutex)

	key := NetworkPrefix + "/" + id
	var current api.VirtualNetwork
	resp, err := d.GetJSON(key, &current)
	if err != nil {
		return err
	}

	// 最新オブジェクトのステータスだけを書き換え、head 移譲などの並行更新を巻き戻さない
	current.Status = rec.Status
	api.SetVirtualNetworkID(&current, id)
	return d.PutJSONCAS(key, resp.Kvs[0].ModRevision, &current)
}

// defaultMessageForStatus はステータスコードに対するデフォルトメッセージを返す。
func defaultMessageForStatus(status int) string {
	switch status {
	case NETWORK_PENDING:
		return "provisioning:pending"
	case NETWORK_PROVISIONING:
		return "provisioning:in-progress"
	case NETWORK_WAITING:
		return "sync:waiting-head"
	case NETWORK_ERROR:
		return "error:unknown"
	case NETWORK_DELETING:
		return "deletion:in-progress"
	case NETWORK_DEL_PENDING:
		return "deletion:blocked-by-dependents"
	case NETWORK_INACTIVE:
		return "inactive"
	default:
		return "unknown"
	}
}

// 仮想ネットワークオブジェクトの削除タイムスタンプをセット
func (d *Database) SetDeleteTimestampVirtualNetwork(id string) error {
	network, err := d.GetVirtualNetworkById(id)
	if err != nil {
		slog.Error("SetDeleteTimestamp() GetVirtualNetworkById() failed", "err", err, "networkId", id)
		return err
	}
	network.Status.DeletionTimeStamp = util.TimePtr(time.Now())
	if err := d.UpdateVirtualNetworkById(id, network); err != nil {
		slog.Error("SetDeleteTimestamp() UpdateVirtualNetworkById() failed", "err", err, "networkId", id)
		return err
	}
	return nil
}

// 既存ネットワークの取得とデータベースへの登録
func (d *Database) PutVirtualNetworksETCD(vnet api.VirtualNetwork) error {
	slog.Debug("PutVirtualNetworksETCD called")

	// 作成したオブジェクトをデータベースに保存
	mutex, err := d.LockKey("/lock/virtualnetwork/create")
	if err != nil {
		return err
	}
	defer d.UnlockKey(mutex)

	// DeepCopyでvnetの内容をコピー
	network, err := util.DeepCopy(vnet)
	if err != nil {
		slog.Error("CreateVirtualNetwork()", "err", err)
		return err
	}

	// IDは一意であると信じて処理
	key := NetworkPrefix + "/" + api.VirtualNetworkID(vnet)
	api.SetVirtualNetworkID(&network, api.VirtualNetworkID(vnet))

	// ステータスセット、タイムスタンプセット
	var s api.Status
	s.StatusCode = NETWORK_PENDING
	s.Status = util.StringPtr(NetworkStatus[s.StatusCode])
	s.CreationTimeStamp = util.TimePtr(time.Now())
	s.LastUpdateTimeStamp = util.TimePtr(time.Now())
	network.Status = &s
	if err := d.PutJSON(key, network); err != nil {
		slog.Error("failed to write database data", "err", err, "key", key)
		return err
	}

	return nil
}

func normalizeVirtualNetworkID(network *api.VirtualNetwork, key string) {
	if network == nil {
		return
	}
	if id := api.VirtualNetworkID(*network); id != "" {
		return
	}
	parts := strings.Split(strings.TrimSpace(key), "/")
	if len(parts) == 0 {
		return
	}
	api.SetVirtualNetworkID(network, parts[len(parts)-1])
}

// MakeFollowerVirtualNetworkEntry creates a follower-side network object
// that waits for the head network to become ACTIVE.
func (d *Database) MakeFollowerVirtualNetworkEntry(headNetwork api.VirtualNetwork, followerNodeName string, headNetworkID string) (string, error) {
	followerNodeName = strings.TrimSpace(followerNodeName)
	headNetworkID = strings.TrimSpace(headNetworkID)
	if followerNodeName == "" {
		return "", fmt.Errorf("follower nodeName is required")
	}
	if headNetworkID == "" {
		return "", fmt.Errorf("head network id is required")
	}
	if strings.TrimSpace(headNetwork.Metadata.Name) == "" {
		return "", fmt.Errorf("head network metadata.name is required")
	}

	headNodeName := ""
	if headNetwork.Metadata.NodeName != nil {
		headNodeName = strings.TrimSpace(*headNetwork.Metadata.NodeName)
	}
	if headNodeName == "" {
		return "", fmt.Errorf("head network nodeName is required")
	}

	networks, err := d.GetVirtualNetworks()
	if err != nil {
		return "", err
	}
	for _, n := range networks {
		if n.Metadata.NodeName == nil || n.Metadata.Labels == nil {
			continue
		}
		if strings.TrimSpace(*n.Metadata.NodeName) != followerNodeName {
			continue
		}
		labels := *n.Metadata.Labels
		if GetNetworkSyncRole(labels) == "follower" && GetHeadNetworkID(labels) == headNetworkID {
			return api.VirtualNetworkID(n), nil
		}
	}

	id, err := d.getUniqueVirtualNetworkID()
	if err != nil {
		return "", err
	}

	// ヘッドネットワークが持つ所有者ラベル等(例: kubernetesEngineId, managedBy)を
	// フォロワーにも引き継ぐ。これにより、ヘッド削除後もフォロワーエントリから
	// 所有関係を判定できるようになる。同期用ラベルはこの後で上書きする。
	labels := map[string]interface{}{}
	if headNetwork.Metadata.Labels != nil {
		for k, v := range *headNetwork.Metadata.Labels {
			labels[k] = v
		}
	}
	SetNetworkSyncLabels(labels, "follower", headNetworkID, headNodeName)

	spec, copyErr := util.DeepCopy(headNetwork.Spec)
	if copyErr != nil {
		return "", copyErr
	}

	follower := api.VirtualNetwork{
		Metadata: api.Metadata{
			Name:     headNetwork.Metadata.Name,
			NodeName: util.StringPtr(followerNodeName),
			Labels:   &labels,
		},
		Spec: spec,
		Status: &api.Status{
			StatusCode:          NETWORK_WAITING,
			Status:              util.StringPtr(NetworkStatus[NETWORK_WAITING]),
			CreationTimeStamp:   util.TimePtr(time.Now()),
			LastUpdateTimeStamp: util.TimePtr(time.Now()),
			Message:             util.StringPtr("ヘッドノードのネットワーク作成完了を待機中"),
		},
	}
	api.SetVirtualNetworkID(&follower, id)

	follower.Spec.IpNetworkId = nil

	key := NetworkPrefix + "/" + id
	if err := d.PutJSON(key, follower); err != nil {
		slog.Error("MakeFollowerVirtualNetworkEntry() PutJSON failed", "err", err)
		return "", err
	}

	return id, nil
}

type networkRecord struct {
	key string
	rev int64
	net api.VirtualNetwork
}

// HandOverNetworkHead は headID の head ネットワークの所有ノードを、candidateNodes のうち
// 構築済み(ACTIVE)の follower ネットワークを持つノード(優先順)へ移し、そのノードを返す。
// head オブジェクトとその IPAM は保持したまま nodeName だけを付け替え、引き継ぐノードの follower は削除する。
// これらは1つの etcd トランザクションで反映するため、head が重複したり不在になったりする中間状態は生じない。
// 候補ノードに follower が無ければ ErrNoHeadCandidate、follower はあるが ACTIVE でなければ ErrHeadCandidateNotReady、head に削除要求が設定済みなら ErrHeadDeletionRequested を返す。
func (d *Database) HandOverNetworkHead(headID string, candidateNodes []string) (string, error) {
	for attempt := 0; attempt < 3; attempt++ {
		node, err := d.handOverNetworkHeadOnce(headID, candidateNodes)
		if !errors.Is(err, ErrUpdateConflict) {
			return node, err
		}
	}
	return "", ErrUpdateConflict
}

func (d *Database) handOverNetworkHeadOnce(headID string, candidateNodes []string) (string, error) {
	headKey := NetworkPrefix + "/" + headID
	var head api.VirtualNetwork
	headResp, err := d.GetJSON(headKey, &head)
	if err != nil {
		return "", err
	}
	normalizeVirtualNetworkID(&head, headKey)
	if head.Metadata.Labels != nil && GetNetworkSyncRole(*head.Metadata.Labels) == "follower" {
		return "", fmt.Errorf("network %s is not a head network", headID)
	}
	if head.Status != nil && head.Status.DeletionTimeStamp != nil {
		return "", fmt.Errorf("network %s: %w", headID, ErrHeadDeletionRequested)
	}

	resp, err := d.GetByPrefix(NetworkPrefix + "/")
	if err != nil {
		return "", err
	}
	followers := map[string]networkRecord{}
	for _, kv := range resp.Kvs {
		key := string(kv.Key)
		if key == headKey || strings.Contains(key, "/ip_network/") {
			continue
		}
		var n api.VirtualNetwork
		if json.Unmarshal(kv.Value, &n) != nil {
			continue
		}
		normalizeVirtualNetworkID(&n, key)
		if n.Metadata.Labels == nil || n.Metadata.NodeName == nil {
			continue
		}
		if GetNetworkSyncRole(*n.Metadata.Labels) != "follower" || GetHeadNetworkID(*n.Metadata.Labels) != headID {
			continue
		}
		followers[strings.TrimSpace(*n.Metadata.NodeName)] = networkRecord{key: key, rev: kv.ModRevision, net: n}
	}

	// libvirt ネットワークが構築済み(ACTIVE)で、削除中でない follower にのみ引き継ぐ。
	var chosen *networkRecord
	hasFollower := false
	for _, node := range candidateNodes {
		rec, ok := followers[strings.TrimSpace(node)]
		if !ok {
			continue
		}
		hasFollower = true
		if rec.net.Status == nil || rec.net.Status.DeletionTimeStamp != nil || rec.net.Status.StatusCode != NETWORK_ACTIVE {
			continue
		}
		chosen = &rec
		break
	}
	if chosen == nil {
		if hasFollower {
			return "", ErrHeadCandidateNotReady
		}
		return "", ErrNoHeadCandidate
	}
	newHeadNode := strings.TrimSpace(*chosen.net.Metadata.NodeName)

	newHead, err := util.DeepCopy(head)
	if err != nil {
		return "", err
	}
	newHead.Metadata.NodeName = util.StringPtr(newHeadNode)
	if newHead.Metadata.Labels == nil {
		newHead.Metadata.Labels = &map[string]interface{}{}
	}
	(*newHead.Metadata.Labels)[NetworkLabelHeadNodeName] = newHeadNode
	if newHead.Status != nil {
		newHead.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
	}
	headJSON, err := json.Marshal(newHead)
	if err != nil {
		return "", fmt.Errorf("json marshal failed: %w", err)
	}

	cmps := []etcd.Cmp{etcd.Compare(etcd.ModRevision(headKey), "=", headResp.Kvs[0].ModRevision)}
	ops := []etcd.Op{etcd.OpPut(headKey, string(headJSON)), etcd.OpDelete(chosen.key)}
	cmps = append(cmps, etcd.Compare(etcd.ModRevision(chosen.key), "=", chosen.rev))
	for _, rec := range followers {
		if rec.key == chosen.key {
			continue
		}
		updated, err := util.DeepCopy(rec.net)
		if err != nil {
			return "", err
		}
		(*updated.Metadata.Labels)[NetworkLabelHeadNodeName] = newHeadNode
		b, err := json.Marshal(updated)
		if err != nil {
			return "", fmt.Errorf("json marshal failed: %w", err)
		}
		cmps = append(cmps, etcd.Compare(etcd.ModRevision(rec.key), "=", rec.rev))
		ops = append(ops, etcd.OpPut(rec.key, string(b)))
	}

	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer cancel()
	txnResp, err := d.Cli.Txn(ctx).If(cmps...).Then(ops...).Commit()
	if err != nil {
		return "", fmt.Errorf("etcd txn failed: %w", err)
	}
	if !txnResp.Succeeded {
		return "", ErrUpdateConflict
	}
	slog.Info("network head handed over", "networkId", headID, "name", head.Metadata.Name, "newHeadNode", newHeadNode)
	return newHeadNode, nil
}
