package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/takara9/marmot/api"
	etcd "go.etcd.io/etcd/client/v3"
)

// etcd の1トランザクションが扱える操作数（既定 128）に収まる、付け替え可能な IPAM レコード数の上限
const maxRehomeRecords = 120

// FindIPAMRehomeTarget は、from を削除した後に GetVirtualNetworkByName が返す head ネットワークを返す。
// ホストブリッジのように、同名の head が複数あるネットワークでは、名前引きの結果に IPAM が無いと、
// 既存の割り当てと重複する IP が別の IPAM から払い出されるため、IPAM の付け替え先はこの結果に揃える。
// 該当するネットワークが無ければ ErrNotFound を返す。
func (d *Database) FindIPAMRehomeTarget(from api.VirtualNetwork) (api.VirtualNetwork, error) {
	resp, err := d.GetByPrefix(NetworkPrefix + "/")
	if err != nil {
		return api.VirtualNetwork{}, err
	}
	fromID := api.VirtualNetworkID(from)
	for _, kv := range resp.Kvs {
		if strings.Contains(string(kv.Key), "/ip_network/") {
			continue
		}
		var n api.VirtualNetwork
		if json.Unmarshal(kv.Value, &n) != nil {
			continue
		}
		normalizeVirtualNetworkID(&n, string(kv.Key))
		if api.VirtualNetworkID(n) == fromID || n.Metadata.Name != from.Metadata.Name {
			continue
		}
		if n.Metadata.Labels != nil && GetNetworkSyncRole(*n.Metadata.Labels) == "follower" {
			continue
		}
		return n, nil
	}
	return api.VirtualNetwork{}, ErrNotFound
}

// RehomeIPNetwork は、fromID の仮想ネットワークが持つ IP ネットワークと割り当て記録を、toID へ付け替える。
// IP ネットワークの ID は変わらないため、VM の NIC に記録された IpNetworkId は有効なまま残る。
// 付け替え先が IP ネットワークを持つ場合は、統合できないためエラーにする。
func (d *Database) RehomeIPNetwork(fromID, toID string) error {
	for attempt := 0; attempt < 3; attempt++ {
		err := d.rehomeIPNetworkOnce(fromID, toID)
		if !errors.Is(err, ErrUpdateConflict) {
			return err
		}
	}
	return ErrUpdateConflict
}

func (d *Database) rehomeIPNetworkOnce(fromID, toID string) error {
	if fromID == toID {
		return fmt.Errorf("source and destination networks are the same: %s", fromID)
	}
	fromKey := NetworkPrefix + "/" + fromID
	toKey := NetworkPrefix + "/" + toID

	var from, to api.VirtualNetwork
	fromResp, err := d.GetJSON(fromKey, &from)
	if err != nil {
		return err
	}
	toResp, err := d.GetJSON(toKey, &to)
	if err != nil {
		return err
	}
	if to.Status != nil && to.Status.DeletionTimeStamp != nil {
		return fmt.Errorf("network %s is pending deletion; cannot rehome ip network", toID)
	}
	if from.Spec.IpNetworkId == nil || strings.TrimSpace(*from.Spec.IpNetworkId) == "" {
		return fmt.Errorf("network %s has no ip network", fromID)
	}
	if to.Spec.IpNetworkId != nil && strings.TrimSpace(*to.Spec.IpNetworkId) != "" {
		return fmt.Errorf("network %s already has ip network %s; the ip networks cannot be merged", toID, *to.Spec.IpNetworkId)
	}
	ipnetID := strings.TrimSpace(*from.Spec.IpNetworkId)

	oldPrefix := fromKey + "/ip_network/" + ipnetID
	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer cancel()
	resp, err := d.Cli.Get(ctx, oldPrefix, etcd.WithPrefix())
	if err != nil {
		return fmt.Errorf("etcd get prefix failed: %w", err)
	}

	cmps := []etcd.Cmp{
		etcd.Compare(etcd.ModRevision(fromKey), "=", fromResp.Kvs[0].ModRevision),
		etcd.Compare(etcd.ModRevision(toKey), "=", toResp.Kvs[0].ModRevision),
	}
	var ops []etcd.Op
	moved := 0
	for _, kv := range resp.Kvs {
		key := string(kv.Key)
		if key != oldPrefix && !strings.HasPrefix(key, oldPrefix+"/") {
			continue
		}
		// 排他制御用の一時キーは、付け替えない
		if strings.HasPrefix(key, oldPrefix+"/ipam_lock") {
			continue
		}
		if key == oldPrefix {
			cmps = append(cmps, etcd.Compare(etcd.ModRevision(key), "=", kv.ModRevision))
		}
		moved++
		ops = append(ops, etcd.OpPut(toKey+strings.TrimPrefix(key, fromKey), string(kv.Value)))
	}
	if moved == 0 {
		return fmt.Errorf("ip network %s of network %s is not found", ipnetID, fromID)
	}
	if moved > maxRehomeRecords {
		return fmt.Errorf("too many ip network records to rehome: %d (limit %d)", moved, maxRehomeRecords)
	}

	to.Spec.IpNetworkId = &ipnetID
	from.Spec.IpNetworkId = nil
	toJSON, err := json.Marshal(to)
	if err != nil {
		return fmt.Errorf("json marshal failed: %w", err)
	}
	fromJSON, err := json.Marshal(from)
	if err != nil {
		return fmt.Errorf("json marshal failed: %w", err)
	}
	ops = append(ops,
		etcd.OpPut(toKey, string(toJSON)),
		etcd.OpPut(fromKey, string(fromJSON)),
		etcd.OpDelete(oldPrefix),
		etcd.OpDelete(oldPrefix+"/", etcd.WithPrefix()),
	)

	txnCtx, txnCancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer txnCancel()
	txnResp, err := d.Cli.Txn(txnCtx).If(cmps...).Then(ops...).Commit()
	if err != nil {
		return fmt.Errorf("etcd txn failed: %w", err)
	}
	if !txnResp.Succeeded {
		return ErrUpdateConflict
	}
	slog.Info("ip network rehomed", "ipNetworkId", ipnetID, "from", fromID, "to", toID, "records", moved)
	return nil
}
