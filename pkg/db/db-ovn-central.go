package db

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	etcd "go.etcd.io/etcd/client/v3"
)

// OVN central（ovn-remote の接続先）を担当するノードの保存先。
// リーダー選挙や HOSTID とは無関係に、明示的に変更されない限り同じノードを指し続ける
const OvnCentralKey = "/marmot/ovn/central"

type OvnCentral struct {
	NodeName  string `json:"nodeName"`
	IpAddress string `json:"ipAddress"`
}

// GetOvnCentral は登録済みの OVN central を取得する。未登録なら ErrNotFound を返す
func (d *Database) GetOvnCentral() (*OvnCentral, error) {
	var central OvnCentral
	if _, err := d.GetJSON(OvnCentralKey, &central); err != nil {
		return nil, err
	}
	return &central, nil
}

// RegisterOvnCentralIfAbsent は、未登録の場合に限り central を登録する。
// 戻り値は、登録後に有効な OVN central と、今回の呼び出しで登録したかどうか。
func (d *Database) RegisterOvnCentralIfAbsent(central OvnCentral) (*OvnCentral, bool, error) {
	value, err := json.Marshal(central)
	if err != nil {
		return nil, false, fmt.Errorf("json marshal failed: %w", err)
	}
	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer cancel()
	resp, err := d.Cli.Txn(ctx).
		If(etcd.Compare(etcd.CreateRevision(OvnCentralKey), "=", 0)).
		Then(etcd.OpPut(OvnCentralKey, string(value))).
		Else(etcd.OpGet(OvnCentralKey)).
		Commit()
	if err != nil {
		return nil, false, fmt.Errorf("etcd txn failed: %w", err)
	}
	if resp.Succeeded {
		return &central, true, nil
	}
	kvs := resp.Responses[0].GetResponseRange().Kvs
	if len(kvs) == 0 {
		return nil, false, ErrNotFound
	}
	var current OvnCentral
	if err := json.Unmarshal(kvs[0].Value, &current); err != nil {
		return nil, false, fmt.Errorf("json unmarshal failed: %w", err)
	}
	return &current, false, nil
}
