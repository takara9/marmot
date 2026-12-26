package db

import (
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/util"
	etcd "go.etcd.io/etcd/client/v3"
)

const (
	SERVER_PENDING      = 0 // 待ち状態
	SERVER_PROVISIONING = 1 // プロビジョニング中
	SERVER_RUNNING      = 2 // 実行中
	SERVER_STOPPED      = 3 // 停止中
	SERVER_ERROR        = 4 // エラー状態
	SERVER_DELETING     = 5 // 削除中
	SERVER_STOPPING     = 6 // 停止処理中
	SERVER_STARTING     = 7 // 起動処理中
	SERVER_UNKNOWN      = 8 // 割当ノードと疎通がなく、実際の状態を確認できない
)

var ServerStatus = map[int]string{
	0: "PENDING",
	1: "PROVISIONING",
	2: "RUNNING",
	3: "STOPPED",
	4: "ERROR",
	5: "DELETING",
	6: "STOPPING",
	7: "STARTING",
	8: "UNKNOWN",
}

// サーバーを登録、サーバーを一意に識別するIDを自動生成、サーバーのステータスは、PENDINGで開始
func (d *Database) MakeServerEntry(spec api.Server) (api.Server, error) {
	mutex, err := d.LockKey("/lock/server/create")
	if err != nil {
		return api.Server{}, err
	}
	defer d.UnlockKey(mutex)

	// DeepCopyでspecの内容をコピー
	server, err := util.DeepCopy(spec)
	if err != nil {
		slog.Error("CreateServer()", "err", err)
		return api.Server{}, err
	}

	//一意なIDを発行
	var key string
	for {
		server.Metadata.Uuid = util.StringPtr(uuid.New().String())
		api.SetServerID(&server, (*server.Metadata.Uuid)[:5])
		key = ServerPrefix + "/" + api.ServerID(server)
		_, err := d.GetJSON(key, &server)
		if err == ErrNotFound {
			break
		} else if err != nil {
			slog.Error("CreateServer()", "err", err)
			return api.Server{}, err
		}
	}

	// ステータスセット、タイムスタンプセット
	var s api.Status
	s.StatusCode = SERVER_PENDING
	s.Status = util.StringPtr(ServerStatus[s.StatusCode])
	s.CreationTimeStamp = util.TimePtr(time.Now())
	s.LastUpdateTimeStamp = util.TimePtr(time.Now())
	server.Status = &s
	if err := d.PutJSON(key, server); err != nil {
		slog.Error("failed to write database data", "err", err, "key", key)
		return api.Server{}, err
	}

	return server, nil

}

// サーバーをIDで削除
func (d *Database) DeleteServerById(id string) error {
	lockKey := "/lock/server/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		slog.Error("failed to lock", "err", err, "lockKey", lockKey)
		return err
	}
	defer d.UnlockKey(mutex)
	key := ServerPrefix + "/" + id
	return d.DeleteJSON(key)
}

// サーバーをIDで取得
func (d *Database) GetServerById(id string) (api.Server, error) {
	key := ServerPrefix + "/" + id
	var server api.Server
	_, err := d.GetJSON(key, &server)
	if err != nil {
		slog.Error("GetServerById()", "err", err, "key", key)
		return api.Server{}, err
	}
	api.SetServerID(&server, id)
	return server, nil
}

// サーバーのリストを取得
func (d *Database) GetServers() (api.Servers, error) {
	var servers []api.Server
	var err error
	var resp *etcd.GetResponse

	slog.Debug("GetServers()", "key-prefix", ServerPrefix)
	resp, err = d.GetByPrefix(ServerPrefix)
	if err == ErrNotFound {
		slog.Debug("no volumes found", "key-prefix", ServerPrefix)
		return servers, nil
	} else if err != nil {
		slog.Error("GetByPrefix() failed", "err", err, "key-prefix", ServerPrefix)
		return servers, err
	}

	for _, kv := range resp.Kvs {
		var server api.Server
		err := json.Unmarshal([]byte(kv.Value), &server)
		if err != nil {
			slog.Error("Unmarshal() failed", "err", err, "key", string(kv.Key))
			continue
		}
		key := string(kv.Key)
		if idx := strings.LastIndex(key, "/"); idx >= 0 && idx+1 < len(key) {
			api.SetServerID(&server, key[idx+1:])
		}
		servers = append(servers, server)
	}

	return servers, nil
}

// サーバーを更新
func (d *Database) UpdateServer(id string, spec api.Server) error {
	for {
		err := d.updateServer(id, spec)
		if err == ErrUpdateConflict {
			slog.Warn("UpdateServer() retrying due to update conflict", "serverId", id)
			continue
		} else if err != nil {
			slog.Error("UpdateServer()", "err", err)
			return err
		}
		break
	}

	slog.Debug("書き込みデータの情報確認", "server Id", id)
	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		slog.Error("json.MarshalIndent()", "err", err)
	} else {
		slog.Debug("サーバー情報(server)", "server", string(data))
	}

	return nil
}

// サーバーを更新
func (d *Database) updateServer(id string, spec api.Server) error {
	lockKey := "/lock/server/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		slog.Error("failed to lock", "err", err, "lockKey", lockKey)
		return err
	}
	defer d.UnlockKey(mutex)

	var rec api.Server
	key := ServerPrefix + "/" + id
	resp, err := d.GetJSON(key, &rec)
	if err != nil {
		slog.Error("GetJSON() failed", "err", err, "key", key)
		return err
	}
	expected := resp.Kvs[0].ModRevision

	api.SetServerID(&rec, id)
	// パッチ適用
	util.PatchStruct(&rec, spec)
	api.SetServerID(&rec, id)

	err = d.PutJSONCAS(key, expected, &rec)
	if err != nil {
		slog.Error("PutJSONCAS() failed", "err", err, "key", key, "expected", expected)
		return err
	}
	return nil
}

// サーバーオブジェクトのステータスを更新
func (d *Database) UpdateServerStatus(id string, status int, message string) error {
	for {
		err := d.updateServerStatus(id, status, message)
		if err == ErrUpdateConflict {
			slog.Warn("UpdateServerStatus() retrying due to update conflict", "serverId", id)
			continue
		} else if err != nil {
			slog.Error("UpdateServerStatus() failed", "err", err, "serverId", id)
			return err
		}
		return nil
	}
}

func (d *Database) updateServerStatus(id string, status int, message string) error {
	_, err := d.updateServerStatusUnlessCode(id, nil, status, message)
	return err
}

// UpdateServerStatusUnlessCode は、更新時に読み直したレコードの状態コードが rejectedStatus と
// 一致する場合は更新せず、false を返す。それ以外は、ステータスを更新して true を返す。
// 状態の確認と更新を、同じロックの中で行うため、確認の後に状態が変わっても、拒否すべき状態を
// 上書きしない。
func (d *Database) UpdateServerStatusUnlessCode(id string, rejectedStatus, status int, message string) (bool, error) {
	for {
		applied, err := d.updateServerStatusUnlessCode(id, &rejectedStatus, status, message)
		if err == ErrUpdateConflict {
			slog.Warn("UpdateServerStatusUnlessCode() retrying due to update conflict", "serverId", id)
			continue
		} else if err != nil {
			slog.Error("UpdateServerStatusUnlessCode() failed", "err", err, "serverId", id)
			return false, err
		}
		return applied, nil
	}
}

func (d *Database) updateServerStatusUnlessCode(id string, rejectedStatus *int, status int, message string) (bool, error) {
	lockKey := "/lock/server/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		slog.Error("failed to lock", "err", err, "lockKey", lockKey)
		return false, err
	}
	defer d.UnlockKey(mutex)

	var rec api.Server
	key := ServerPrefix + "/" + id
	resp, err := d.GetJSON(key, &rec)
	if err != nil {
		slog.Error("GetJSON() failed", "err", err, "key", key)
		return false, err
	}

	if rejectedStatus != nil && rec.Status != nil && rec.Status.StatusCode == *rejectedStatus {
		return false, nil
	}

	if rec.Status == nil {
		rec.Status = &api.Status{}
	}
	rec.Status.StatusCode = status
	rec.Status.Status = util.StringPtr(ServerStatus[status])
	if len(message) > 0 {
		rec.Status.Message = util.StringPtr(message)
	} else {
		rec.Status.Message = nil
	}
	rec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())

	api.SetServerID(&rec, id)
	expected := resp.Kvs[0].ModRevision
	err = d.PutJSONCAS(key, expected, &rec)
	if err != nil {
		slog.Error("PutJSONCAS() failed", "err", err, "key", key, "expected", expected)
		return false, err
	}

	return true, nil
}

// UpdateServerStatusIfCurrent は、更新時に読み直したレコードの状態コードとインスタンス名が
// 観測時の値と一致する場合だけステータスを更新する。一致しなければ更新せず false を返す。
func (d *Database) UpdateServerStatusIfCurrent(id string, expectedStatus int, expectedInstanceName string, status int, message string) (bool, error) {
	for {
		applied, err := d.updateServerStatusIfCurrent(id, expectedStatus, &expectedInstanceName, status, message, nil)
		if err == ErrUpdateConflict {
			slog.Warn("UpdateServerStatusIfCurrent() retrying due to update conflict", "serverId", id)
			continue
		} else if err != nil {
			slog.Error("UpdateServerStatusIfCurrent() failed", "err", err, "serverId", id)
			return false, err
		}
		return applied, nil
	}
}

func (d *Database) UpdateServerStatusIfCode(id string, expectedStatus, status int, message string) (bool, error) {
	for {
		applied, err := d.updateServerStatusIfCurrent(id, expectedStatus, nil, status, message, nil)
		if err == ErrUpdateConflict {
			continue
		}
		return applied, err
	}
}

func (d *Database) UpdateServerStatusIfCodeWithConsole(id string, expectedStatus, status int, message, console string) (bool, error) {
	for {
		applied, err := d.updateServerStatusIfCurrent(id, expectedStatus, nil, status, message, &console)
		if err == ErrUpdateConflict {
			continue
		}
		return applied, err
	}
}

func (d *Database) updateServerStatusIfCurrent(id string, expectedStatus int, expectedInstanceName *string, status int, message string, console *string) (bool, error) {
	lockKey := "/lock/server/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		slog.Error("failed to lock", "err", err, "lockKey", lockKey)
		return false, err
	}
	defer d.UnlockKey(mutex)

	var rec api.Server
	key := ServerPrefix + "/" + id
	resp, err := d.GetJSON(key, &rec)
	if err != nil {
		slog.Error("GetJSON() failed", "err", err, "key", key)
		return false, err
	}

	if rec.Status == nil || rec.Status.StatusCode != expectedStatus {
		return false, nil
	}
	if expectedInstanceName != nil && (rec.Metadata.InstanceName == nil || *rec.Metadata.InstanceName != *expectedInstanceName) {
		return false, nil
	}

	rec.Status.StatusCode = status
	rec.Status.Status = util.StringPtr(ServerStatus[status])
	if console != nil {
		rec.Status.Console = console
	}
	if len(message) > 0 {
		rec.Status.Message = util.StringPtr(message)
	} else {
		rec.Status.Message = nil
	}
	rec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())

	api.SetServerID(&rec, id)
	expected := resp.Kvs[0].ModRevision
	if err := d.PutJSONCAS(key, expected, &rec); err != nil {
		slog.Error("PutJSONCAS() failed", "err", err, "key", key, "expected", expected)
		return false, err
	}
	return true, nil
}

// AssignNodeToServer は NodeName 未設定のサーバーに対して nodeName を割り当てる。
// 既に割り当て済みの場合は何もしない。
// etcd の CAS を利用して競合を防ぐ。
func (d *Database) AssignNodeToServer(id, nodeName string) error {
	lockKey := "/lock/server/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		slog.Error("AssignNodeToServer() failed to lock", "err", err, "serverId", id)
		return err
	}
	defer d.UnlockKey(mutex)

	var server api.Server
	key := ServerPrefix + "/" + id
	resp, err := d.GetJSON(key, &server)
	if err != nil {
		slog.Error("AssignNodeToServer() GetJSON() failed", "err", err, "serverId", id)
		return err
	}

	// 既に NodeName が設定済みの場合はスキップ
	if server.Metadata.NodeName != nil && *server.Metadata.NodeName != "" {
		return nil
	}

	api.SetServerID(&server, id)
	server.Metadata.NodeName = util.StringPtr(nodeName)

	expected := resp.Kvs[0].ModRevision
	return d.PutJSONCAS(key, expected, server)
}

// SetDeleteTimestampUnless は、ロックの中で読み直したレコードを reject に渡し、true が返った場合は
// 削除日時をセットせず false を返す。それ以外は、削除日時をセットして true を返す。
// 拒否の判定と削除日時の更新を同じロックの中で行うため、判定の後に状態が変わっても、
// 拒否すべき状態のサーバーの削除を受け付けない。
func (d *Database) SetDeleteTimestampUnless(id string, reject func(api.Server) (bool, error)) (bool, error) {
	for {
		applied, err := d.setDeleteTimestampUnless(id, reject)
		if err == ErrUpdateConflict {
			slog.Warn("SetDeleteTimestampUnless() retrying due to update conflict", "serverId", id)
			continue
		} else if err != nil {
			slog.Error("SetDeleteTimestampUnless() failed", "err", err, "serverId", id)
			return false, err
		}
		return applied, nil
	}
}

func (d *Database) setDeleteTimestampUnless(id string, reject func(api.Server) (bool, error)) (bool, error) {
	lockKey := "/lock/server/" + id
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		slog.Error("failed to lock", "err", err, "lockKey", lockKey)
		return false, err
	}
	defer d.UnlockKey(mutex)

	var rec api.Server
	key := ServerPrefix + "/" + id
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

	if rec.Status == nil {
		rec.Status = &api.Status{}
	}
	rec.Status.DeletionTimeStamp = util.TimePtr(time.Now())

	api.SetServerID(&rec, id)
	expected := resp.Kvs[0].ModRevision
	if err := d.PutJSONCAS(key, expected, &rec); err != nil {
		slog.Error("PutJSONCAS() failed", "err", err, "key", key, "expected", expected)
		return false, err
	}
	return true, nil
}

// サーバーオブジェクトの削除日時をセット
func (d *Database) SetDeleteTimestamp(id string) error {
	server, err := d.GetServerById(id)
	if err != nil {
		slog.Error("SetDeleteTimestamp() GetServerById() failed", "err", err, "serverId", id)
		return err
	}
	server.Status.DeletionTimeStamp = util.TimePtr(time.Now())
	if err := d.UpdateServer(id, server); err != nil {
		slog.Error("SetDeleteTimestamp() UpdateServer() failed", "err", err, "serverId", id)
		return err
	}
	return nil
}
