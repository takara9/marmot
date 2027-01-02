package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/netip"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/util"
	etcd "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/client/v3/concurrency"
)

/*
IPアドレス管理（IPAM）パッケージは、仮想ネットワーク内のIPアドレスの割り当てと管理を担当します。以下は、IPAMパッケージの基本的な構造と機能の概要です。

1. IPアドレスプールの管理:
   - IPアドレスの範囲を定義し、利用可能なIPアドレスのリストを管理します。
   - IPアドレスの割り当てと解放の機能を提供します。

2. IPアドレスの割り当て:
   - 仮想マシンやコンテナに対してIPアドレスを割り当てる機能を提供します。
   - 割り当てられたIPアドレスの追跡と管理を行います。

3. IPアドレスの解放:
   - 使用されなくなったIPアドレスを解放し、再利用可能な状態に戻す機能を提供します。

4. IPアドレスのクエリ:
   - 現在割り当てられているIPアドレスのリストを取得する機能を提供します。

5. エラーハンドリング:
   - IPアドレスの割り当てや解放に失敗した場合のエラーハンドリングを実装します。

このIPAMパッケージは、仮想ネットワークのIPアドレス管理を効率的に行うための基本的な機能を提供し、仮想マシンやコンテナのネットワーク設定をサポートします。
*/

// IPネットワークアドレス、サブネットマスク、ゲートウェイなどを作成して、etcdに永続化する
// 戻り値は、ネットワークIDなどの識別子、エラー時でもIDを返す
func (d *Database) CreateIpNetwork(vnetid string, spec *api.IPNetwork) (string, error) {
	for attempt := 0; attempt < 10; attempt++ {
		id, err := d.createIpNetwork(vnetid, spec)
		if !errors.Is(err, ErrUpdateConflict) {
			return id, err
		}
	}
	return "", fmt.Errorf("create IP network: %w", ErrUpdateConflict)
}

func (d *Database) createIpNetwork(vnetid string, spec *api.IPNetwork) (string, error) {
	slog.Debug("CreateIpNetwork()", "spec", spec)
	if spec.AddressMaskLen == nil {
		slog.Error("CreateIpNetwork()", "err", "AddressMaskLen is required", "spec", spec)
		return "", fmt.Errorf("AddressMaskLen is required")
	}
	// IPアドレスとネットマスクが指定されていることを確認
	prefix, err := netip.ParsePrefix(*spec.AddressMaskLen)
	if err != nil {
		slog.Error("CreateIpNetwork()", "err", err, "spec", spec)
		return "", fmt.Errorf("invalid AddressMaskLen: %v", err)
	}
	prefix = prefix.Masked()

	// 重複CIDRチェックと新規作成の間に競合が起きないよう、vnetId単位でロックする。
	// 未ロックだと、複数ノードからの同時呼び出しで同一CIDRのip_networkが二重作成され、
	// それぞれが独立にIPを払い出して重複割り当てを起こす(issue #696)。
	lockKey := NetworkPrefix + "/" + vnetid + "/ip_network_create_lock"
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		slog.Error("CreateIpNetwork()", "err", err, "vnetId", vnetid, "lockKey", lockKey)
		return "", err
	}
	defer d.UnlockKey(mutex)

	poolPrefix := NetworkPrefix + "/" + vnetid + "/ip_network/"
	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	snapshot, err := d.Cli.Get(ctx, poolPrefix, etcd.WithPrefix(), etcd.WithLimit(1))
	cancel()
	if err != nil {
		return "", fmt.Errorf("read IP network revision: %w", err)
	}

	networks, err := d.GetIpNetworks(vnetid)
	if err != nil {
		slog.Error("CreateIpNetwork()", "err", err)
		return "", err
	}

	// 同一ネットワークアドレスが存在しないことを確認
	for _, net := range networks {
		if net.AddressMaskLen != nil {
			existingPrefix, err := netip.ParsePrefix(*net.AddressMaskLen)
			if err != nil {
				slog.Error("CreateIpNetwork()", "err", fmt.Errorf("invalid existing AddressMaskLen: %v", err), "existingSpec", net)
				continue
			}
			existingPrefix = existingPrefix.Masked()

			if existingPrefix == prefix {
				return net.Id, fmt.Errorf(ErrAlreadyExists)
			}

			// ネットワークアドレスが重複していないことを確認
			if prefix.Overlaps(existingPrefix) {
				//slog.Error("CreateIpNetwork()", "err", "Network overlaps with an existing network", "spec", spec, "existingSpec", net)
				return net.Id, fmt.Errorf(ErrOverlapsExistingNetwork)
			}
		}
	}

	//一意なIDを発行
	var id string
	var key string
	for {
		var tempNet api.IPNetwork
		id = uuid.New().String()[:5]
		key = NetworkPrefix + "/" + vnetid + "/ip_network/" + id
		_, err := d.GetJSON(key, &tempNet)
		if err == ErrNotFound {
			break
		} else if err != nil {
			slog.Error("CreateIpNetwork()", "err", err)
			return "", err
		}
	}

	net, err := prepareIPNetwork(spec, prefix)
	if err != nil {
		return "", err
	}

	net.Id = id
	data, err := json.Marshal(net)
	if err != nil {
		return "", err
	}
	ctx, cancel = context.WithTimeout(d.Ctx, 5*time.Second)
	result, err := d.Cli.Txn(ctx).If(
		etcd.Compare(etcd.ModRevision(poolPrefix).WithPrefix(), "<", snapshot.Header.Revision+1),
		etcd.Compare(etcd.Version(key), "=", 0),
	).Then(etcd.OpPut(key, string(data))).Commit()
	cancel()
	if err != nil {
		return "", fmt.Errorf("create IP network: %w", err)
	}
	if !result.Succeeded {
		return "", fmt.Errorf("create IP network: %w", ErrUpdateConflict)
	}

	return id, nil
}

func prepareIPNetwork(spec *api.IPNetwork, prefix netip.Prefix) (*api.IPNetwork, error) {
	net, err := util.DeepCopy(spec)
	if err != nil {
		return nil, err
	}
	net.AddressMaskLen = util.StringPtr(prefix.String())

	// IPアドレスの開始と終了アドレスを設定する
	networkAddr := prefix.Addr()
	addr := networkAddr.Next().Next()
	net.Netmasklen = util.IntPtrInt(prefix.Bits())
	defaultStartAddr := addr
	hostBits := prefix.Addr().BitLen() - prefix.Bits()
	if hostBits < 2 {
		slog.Error("CreateIpNetwork()", "err", "prefix is too small for gateway and usable host", "addressMaskLen", prefix.String())
		return nil, fmt.Errorf("prefix is too small for gateway and usable host")
	}
	// 開始アドレス(.2)とブロードキャストアドレスを考慮して -4 する。
	endDelta := new(big.Int).Lsh(big.NewInt(1), uint(hostBits))
	endDelta.Sub(endDelta, big.NewInt(4))
	defaultEndAddr, err := addIPBig(addr, endDelta)
	if err != nil {
		slog.Error("CreateIpNetwork()", "err", err, "addressMaskLen", prefix.String())
		return nil, err
	}

	startAddr := defaultStartAddr
	if net.StartAddress != nil && strings.TrimSpace(*net.StartAddress) != "" {
		startAddr, err = parseAndValidateRangeAddress(*net.StartAddress, prefix, "startAddress")
		if err != nil {
			slog.Error("CreateIpNetwork()", "err", err, "addressMaskLen", prefix.String())
			return nil, err
		}
	}

	endAddr := defaultEndAddr
	if net.EndAddress != nil && strings.TrimSpace(*net.EndAddress) != "" {
		endAddr, err = parseAndValidateRangeAddress(*net.EndAddress, prefix, "endAddress")
		if err != nil {
			slog.Error("CreateIpNetwork()", "err", err, "addressMaskLen", prefix.String())
			return nil, err
		}
	}

	if !addrLessOrEqual(startAddr, endAddr) {
		err := fmt.Errorf("startAddress must be less than or equal to endAddress")
		slog.Error("CreateIpNetwork()", "err", err, "startAddress", startAddr.String(), "endAddress", endAddr.String(), "addressMaskLen", prefix.String())
		return nil, err
	}

	net.StartAddress = util.StringPtr(startAddr.String())
	net.EndAddress = util.StringPtr(endAddr.String())
	net.NetworkAddress = util.StringPtr(networkAddr.String())
	net.Gateway = util.StringPtr(networkAddr.Next().String()) // ゲートウェイはネットワークアドレスの次のアドレスとする
	netmask, err := PrefixLenToMask(prefix.Bits(), prefix.Addr().Is6())
	if err != nil {
		slog.Error("CreateIpNetwork()", "err", err)
		return nil, err
	}
	net.Netmask = util.StringPtr(netmask)

	return net, nil
}

// IPNetworkInUseError reports allocations that prevent a pool change.
type IPNetworkInUseError struct {
	Allocations []api.IPAddress
}

func (e *IPNetworkInUseError) Error() string {
	return fmt.Sprintf("host-bridge IPAM configuration changed, but %d IP address(es) are still allocated; release them before changing the pool", len(e.Allocations))
}

// InitializeHostBridgeIPNetwork atomically binds an existing or newly created pool.
func (d *Database) InitializeHostBridgeIPNetwork(vnetID string, spec *api.IPNetwork) (string, error) {
	if spec == nil || spec.AddressMaskLen == nil {
		return "", fmt.Errorf("host-bridge addressMaskLen is required")
	}
	prefix, err := netip.ParsePrefix(strings.TrimSpace(*spec.AddressMaskLen))
	if err != nil {
		return "", fmt.Errorf("invalid host-bridge addressMaskLen: %w", err)
	}
	prefix = prefix.Masked()
	desired, err := prepareIPNetwork(spec, prefix)
	if err != nil {
		return "", err
	}
	vnetKey := NetworkPrefix + "/" + vnetID
	poolPrefix := vnetKey + "/ip_network/"
	for attempt := 0; attempt < 10; attempt++ {
		var vnet api.VirtualNetwork
		resp, err := d.GetJSON(vnetKey, &vnet)
		if err != nil {
			return "", err
		}
		if id := strings.TrimSpace(util.OrDefault(vnet.Spec.IpNetworkId, "")); id != "" {
			return id, nil
		}
		ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
		snapshot, err := d.Cli.Get(ctx, poolPrefix, etcd.WithPrefix(), etcd.WithLimit(1))
		cancel()
		if err != nil {
			return "", fmt.Errorf("read IP network revision: %w", err)
		}
		networks, err := d.GetIpNetworks(vnetID)
		if err != nil {
			return "", err
		}
		var id string
		for _, other := range networks {
			if other.AddressMaskLen == nil {
				return "", fmt.Errorf("IP network %s has no addressMaskLen", other.Id)
			}
			otherPrefix, parseErr := netip.ParsePrefix(*other.AddressMaskLen)
			if parseErr != nil {
				return "", fmt.Errorf("invalid IP network %s: %w", other.Id, parseErr)
			}
			if otherPrefix.Masked() == prefix {
				id = other.Id
			} else if prefix.Overlaps(otherPrefix.Masked()) {
				return "", fmt.Errorf("host-bridge configuration %s overlaps IP network %s", prefix, other.Id)
			}
		}
		creating := id == ""
		if creating {
			id = uuid.New().String()[:5]
		}
		vnet.Spec.IpNetworkId = util.StringPtr(id)
		vnetData, err := json.Marshal(vnet)
		if err != nil {
			return "", err
		}
		comparisons := []etcd.Cmp{
			etcd.Compare(etcd.ModRevision(vnetKey), "=", resp.Kvs[0].ModRevision),
			etcd.Compare(etcd.ModRevision(poolPrefix).WithPrefix(), "<", snapshot.Header.Revision+1),
		}
		ops := []etcd.Op{etcd.OpPut(vnetKey, string(vnetData))}
		if creating {
			key := poolPrefix + id
			desired.Id = id
			data, marshalErr := json.Marshal(desired)
			if marshalErr != nil {
				return "", marshalErr
			}
			comparisons = append(comparisons, etcd.Compare(etcd.Version(key), "=", 0))
			ops = append(ops, etcd.OpPut(key, string(data)))
		}
		ctx, cancel = context.WithTimeout(d.Ctx, 5*time.Second)
		result, err := d.Cli.Txn(ctx).If(comparisons...).Then(ops...).Commit()
		cancel()
		if err != nil {
			return "", fmt.Errorf("initialize host-bridge IP network: %w", err)
		}
		if result.Succeeded {
			return id, nil
		}
	}
	return "", fmt.Errorf("initialize host-bridge IP network: %w", ErrUpdateConflict)
}

// ReconcileHostBridgeIPNetwork replaces an unused pool in place, preserving its ID.
func (d *Database) ReconcileHostBridgeIPNetwork(vnetID, ipnetID string, spec *api.IPNetwork) (*api.IPNetwork, error) {
	if spec == nil || spec.AddressMaskLen == nil {
		return nil, fmt.Errorf("host-bridge addressMaskLen is required")
	}
	prefix, err := netip.ParsePrefix(strings.TrimSpace(*spec.AddressMaskLen))
	if err != nil {
		return nil, fmt.Errorf("invalid host-bridge addressMaskLen: %w", err)
	}
	desired, err := prepareIPNetwork(spec, prefix.Masked())
	if err != nil {
		return nil, err
	}
	desired.Id = ipnetID
	netKey := NetworkPrefix + "/" + vnetID + "/ip_network/" + ipnetID
	poolPrefix := NetworkPrefix + "/" + vnetID + "/ip_network/"
	allocPrefix := netKey + "/ip_address/"

	for attempt := 0; attempt < 10; attempt++ {
		var current api.IPNetwork
		resp, err := d.GetJSON(netKey, &current)
		if err != nil {
			return nil, err
		}
		desired.VirtualNetworkId = current.VirtualNetworkId
		if reflect.DeepEqual(&current, desired) {
			return &current, nil
		}

		poolChanged := !sameIPNetworkPool(&current, desired)
		if poolChanged {
			inUse, err := d.CheckIPnetInUse(vnetID, ipnetID)
			if err != nil {
				return nil, err
			}
			if inUse {
				allocations, err := d.GetAllocatedIPs(vnetID, ipnetID)
				if err != nil {
					return nil, err
				}
				return nil, &IPNetworkInUseError{Allocations: allocations}
			}
		}

		// Record a revision before scanning for overlapping networks; the transaction
		// rejects any network or allocation written after this snapshot.
		ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
		snapshot, err := d.Cli.Get(ctx, poolPrefix, etcd.WithPrefix(), etcd.WithLimit(1))
		cancel()
		if err != nil {
			return nil, fmt.Errorf("read IP network revision: %w", err)
		}
		networks, err := d.GetIpNetworks(vnetID)
		if err != nil {
			return nil, err
		}
		for _, other := range networks {
			if other.Id == ipnetID {
				continue
			}
			if other.AddressMaskLen == nil {
				return nil, fmt.Errorf("IP network %s has no addressMaskLen", other.Id)
			}
			otherPrefix, parseErr := netip.ParsePrefix(*other.AddressMaskLen)
			if parseErr != nil {
				return nil, fmt.Errorf("invalid existing IP network %s: %w", other.Id, parseErr)
			}
			if prefix.Overlaps(otherPrefix.Masked()) {
				return nil, fmt.Errorf("host-bridge configuration %s overlaps IP network %s", prefix.Masked(), other.Id)
			}
		}

		data, err := json.Marshal(desired)
		if err != nil {
			return nil, err
		}
		comparisons := []etcd.Cmp{
			etcd.Compare(etcd.ModRevision(netKey), "=", resp.Kvs[0].ModRevision),
			etcd.Compare(etcd.ModRevision(poolPrefix).WithPrefix(), "<", snapshot.Header.Revision+1),
		}
		if poolChanged {
			comparisons = append(comparisons, etcd.Compare(etcd.Version(allocPrefix).WithPrefix(), "=", 0))
		}
		ctx, cancel = context.WithTimeout(d.Ctx, 5*time.Second)
		result, err := d.Cli.Txn(ctx).If(comparisons...).Then(etcd.OpPut(netKey, string(data))).Commit()
		cancel()
		if err != nil {
			return nil, fmt.Errorf("update host-bridge IP network: %w", err)
		}
		if result.Succeeded {
			return desired, nil
		}
	}
	return nil, fmt.Errorf("update host-bridge IP network: %w", ErrUpdateConflict)
}

func sameIPNetworkPool(a, b *api.IPNetwork) bool {
	return reflect.DeepEqual(a.AddressMaskLen, b.AddressMaskLen) &&
		reflect.DeepEqual(a.StartAddress, b.StartAddress) &&
		reflect.DeepEqual(a.EndAddress, b.EndAddress)
}

// IPネットワークアドレスを無指定で、自動生成して永続化する
// 戻り値は、ネットワークIDなどの識別子
// CreateIpNetwork()の重複チェックは同一VirtualNetwork内のみが対象のため、
// ここでは他のVirtualNetworkとのCIDR重複も避けるよう、候補を事前に除外する。
func (d *Database) CreateAnyIpNetwork(vnetid string) (string, error) {
	slog.Debug("CreateAnyIpNetwork()", "spec", "")
	usedPrefixes, err := d.usedIpNetworkPrefixesExcludingVnet(vnetid)
	if err != nil {
		slog.Error("CreateAnyIpNetwork()", "err", err)
		return "", err
	}
	for i := 100; i < 200; i++ {
		netadd := fmt.Sprintf("172.16.%d.0/24", i)
		candidate, err := netip.ParsePrefix(netadd)
		if err != nil {
			continue
		}
		candidate = candidate.Masked()
		overlaps := false
		for _, used := range usedPrefixes {
			if candidate.Overlaps(used) {
				overlaps = true
				break
			}
		}
		if overlaps {
			continue
		}
		ipNetSpec := &api.IPNetwork{
			AddressMaskLen: util.StringPtr(netadd),
		}
		id, err := d.CreateIpNetwork(vnetid, ipNetSpec)
		if err != nil {
			continue
		} else {
			return id, nil
		}
	}
	slog.Error("CreateAnyIpNetwork()", "err", "Failed to create any IP network after 100 attempts")
	return "", fmt.Errorf("failed to create any IP network after 100 attempts")
}

// usedIpNetworkPrefixesExcludingVnet は、excludeVnetid以外の全VirtualNetworkが
// 使用中のIPネットワークCIDR一覧を返す。CreateAnyIpNetwork()が他クラスタ/他ネットワークと
// 重複しないCIDRを自動採番するために使用する。
func (d *Database) usedIpNetworkPrefixesExcludingVnet(excludeVnetid string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	networks, err := d.GetVirtualNetworks()
	if err != nil {
		return nil, err
	}
	for _, n := range networks {
		id := api.VirtualNetworkID(n)
		if id == excludeVnetid {
			continue
		}
		ipNetworks, err := d.GetIpNetworks(id)
		if err != nil {
			return nil, err
		}
		for _, ipNet := range ipNetworks {
			if ipNet.AddressMaskLen == nil {
				continue
			}
			prefix, err := netip.ParsePrefix(*ipNet.AddressMaskLen)
			if err != nil {
				continue
			}
			prefixes = append(prefixes, prefix.Masked())
		}
	}
	return prefixes, nil
}

func (d *Database) GetIpNetworks(vnetid string) ([]api.IPNetwork, error) {
	var networks []api.IPNetwork
	var err error
	var resp *etcd.GetResponse

	key := NetworkPrefix + "/" + vnetid + "/ip_network/"
	slog.Debug("GetIpNetworks()", "key-prefix", key)
	//resp, err = d.GetByPrefix(IPNetworkPrefix + "/" + vnetid)
	resp, err = d.GetByPrefix(key)
	if err == ErrNotFound {
		slog.Debug("no networks found", "key-prefix", key)
		return networks, nil
	} else if err != nil {
		slog.Error("GetByPrefix() failed", "err", err, "key-prefix", key)
		return networks, err
	}

	for _, ev := range resp.Kvs {
		relKey := strings.TrimPrefix(string(ev.Key), key)
		if relKey == "" || strings.Contains(relKey, "/") {
			// /ip_network/{id} の直下のみを IPNetwork として扱う。
			// /ip_network/{id}/ip_address/... は除外する。
			continue
		}

		var net api.IPNetwork
		err := json.Unmarshal(ev.Value, &net)
		if err != nil {
			slog.Error("failed to unmarshal network data", "err", err, "key", string(ev.Key))
			continue
		}
		networks = append(networks, net)
	}

	return networks, nil
}

func (d *Database) GetIpNetworkById(vnetid, id string) (*api.IPNetwork, error) {
	//key := IPNetworkPrefix + "/" + id
	key := NetworkPrefix + "/" + vnetid + "/ip_network/" + id
	var net api.IPNetwork
	_, err := d.GetJSON(key, &net)
	if err != nil {
		slog.Error("GetIpNetworkById()", "err", err, "id", id)
		return nil, err
	}
	return &net, nil
}

// IPネットワークアドレスを削除する
// IPネットワークに割当られたIPがある場合は、削除できないようにする
func (d *Database) DeleteIpNetworkById(vnetId, ipnetId string) error {
	// 削除するネットワークに割り当てられたIPアドレスが存在するか確認する
	ips, err := d.GetAllocatedIPs(vnetId, ipnetId)
	if err != nil {
		slog.Error("GetAllocatedIPs() failed", "err", err, "vnetId", vnetId, "ipnetId", ipnetId)
		return err
	}
	if len(ips) > 0 {
		slog.Error("DeleteIpNetworkById() failed", "err", fmt.Errorf("cannot delete network with allocated IPs"), "vnetId", vnetId, "ipnetId", ipnetId, "allocatedIPsCount", len(ips))
		return fmt.Errorf("cannot delete network with allocated IPs")
	}

	key := NetworkPrefix + "/" + vnetId + "/ip_network/" + ipnetId
	return d.DeleteJSON(key)
}

// ReplaceUnusedIpNetwork は、割り当てのない IP ネットワークの置き換えと仮想ネットワークの更新を、
// 1つのトランザクションで行う。割り当てがある場合は IPNetworkInUseError を返す。
func (d *Database) ReplaceUnusedIpNetwork(vnetID, oldID string, spec *api.IPNetwork) (string, error) {
	if spec == nil || spec.AddressMaskLen == nil {
		return "", fmt.Errorf("AddressMaskLen is required")
	}
	prefix, err := netip.ParsePrefix(*spec.AddressMaskLen)
	if err != nil {
		return "", fmt.Errorf("invalid AddressMaskLen: %w", err)
	}
	prefix = prefix.Masked()
	desired, err := prepareIPNetwork(spec, prefix)
	if err != nil {
		return "", err
	}
	vnetKey := NetworkPrefix + "/" + vnetID
	poolPrefix := vnetKey + "/ip_network/"
	oldKey := poolPrefix + oldID
	allocPrefix := oldKey + "/ip_address/"

	for attempt := 0; attempt < 10; attempt++ {
		var vnet api.VirtualNetwork
		vnetResp, err := d.GetJSON(vnetKey, &vnet)
		if err != nil {
			return "", err
		}
		if vnet.Spec.IpNetworkId == nil || *vnet.Spec.IpNetworkId != oldID {
			return "", fmt.Errorf("replace IP network %s: %w", oldID, ErrUpdateConflict)
		}

		// 旧プールが存在しない場合は、新しいプールの作成と vnet の更新だけを行う
		var old api.IPNetwork
		var oldRev int64
		if oldResp, err := d.GetJSON(oldKey, &old); err == nil {
			oldRev = oldResp.Kvs[0].ModRevision
		} else if err != ErrNotFound {
			return "", err
		}
		inUse, err := d.CheckIPnetInUse(vnetID, oldID)
		if err != nil {
			return "", err
		}
		if inUse {
			allocations, err := d.GetAllocatedIPs(vnetID, oldID)
			if err != nil {
				return "", err
			}
			return "", &IPNetworkInUseError{Allocations: allocations}
		}

		ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
		snapshot, err := d.Cli.Get(ctx, poolPrefix, etcd.WithPrefix(), etcd.WithLimit(1))
		cancel()
		if err != nil {
			return "", fmt.Errorf("read IP network revision: %w", err)
		}
		networks, err := d.GetIpNetworks(vnetID)
		if err != nil {
			return "", err
		}
		id := ""
		for _, other := range networks {
			if other.Id == oldID {
				continue
			}
			if other.AddressMaskLen == nil {
				return "", fmt.Errorf("IP network %s has no addressMaskLen", other.Id)
			}
			otherPrefix, err := netip.ParsePrefix(*other.AddressMaskLen)
			if err != nil {
				return "", fmt.Errorf("invalid IP network %s: %w", other.Id, err)
			}
			if otherPrefix.Masked() == prefix {
				id = other.Id
			} else if prefix.Overlaps(otherPrefix.Masked()) {
				return "", fmt.Errorf("%s: IP network %s", ErrOverlapsExistingNetwork, other.Id)
			}
		}

		comparisons := []etcd.Cmp{
			etcd.Compare(etcd.ModRevision(vnetKey), "=", vnetResp.Kvs[0].ModRevision),
			etcd.Compare(etcd.ModRevision(oldKey), "=", oldRev),
			etcd.Compare(etcd.Version(allocPrefix).WithPrefix(), "=", 0),
			etcd.Compare(etcd.ModRevision(poolPrefix).WithPrefix(), "<", snapshot.Header.Revision+1),
		}
		ops := []etcd.Op{etcd.OpDelete(oldKey)}
		if id == "" {
			id = uuid.New().String()[:5]
			desired.Id = id
			data, err := json.Marshal(desired)
			if err != nil {
				return "", err
			}
			comparisons = append(comparisons, etcd.Compare(etcd.Version(poolPrefix+id), "=", 0))
			ops = append(ops, etcd.OpPut(poolPrefix+id, string(data)))
		}

		normalizeVirtualNetworkID(&vnet, vnetKey)
		vnet.Spec.IPNetworkAddress = util.StringPtr(*spec.AddressMaskLen)
		vnet.Spec.IpNetworkId = util.StringPtr(id)
		api.SetVirtualNetworkID(&vnet, vnetID)
		vnetData, err := json.Marshal(vnet)
		if err != nil {
			return "", err
		}
		ops = append(ops, etcd.OpPut(vnetKey, string(vnetData)))

		ctx, cancel = context.WithTimeout(d.Ctx, 5*time.Second)
		result, err := d.Cli.Txn(ctx).If(comparisons...).Then(ops...).Commit()
		cancel()
		if err != nil {
			return "", fmt.Errorf("replace IP network: %w", err)
		}
		if result.Succeeded {
			return id, nil
		}
	}
	return "", fmt.Errorf("replace IP network: %w", ErrUpdateConflict)
}

// IPネットワークのIDをセットして、そのネットワークからIPアドレスを一つ割り当てる。
// 取得したIPアドレスは、仮想マシンやコンテナのネットワーク設定に使用される。
// 渡したホストIDは、このホストによって使用中であることを示すために使用される。
func (d *Database) AllocateIP(vnetId, ipnetId, hostId string) (string, int, error) {
	return d.allocateIP(vnetId, ipnetId, hostId, nil)
}

// LockLoadBalancerVip は、Kubernetes の LoadBalancer VIP の割り当てから DNS 登録までと、
// prune による持ち主の判定から解放までを、排他するロックを取得する。
// 共有の Session では同一プロセス内の取得が再入として扱われるため、取得ごとに独立した Session を使う。
// 返却した関数は、エラー時を含め、処理の終了時に必ず呼び出してロックを解放する。
func (d *Database) LockLoadBalancerVip() (func(), error) {
	session, err := concurrency.NewSession(d.Cli, concurrency.WithContext(d.Ctx))
	if err != nil {
		return nil, fmt.Errorf("failed to create etcd session: %w", err)
	}
	lockName := NetworkPrefix + "/load_balancer_vip_lock"
	mutex := concurrency.NewMutex(session, lockName)
	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer cancel()
	if err := mutex.Lock(ctx); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("failed to acquire lock %s: %w", lockName, err)
	}
	return func() {
		_ = mutex.Unlock(d.Ctx)
		_ = session.Close()
	}, nil
}

func (d *Database) AllocateIPOnNetwork(vnetId, ipnetId, hostId string, expected *api.IPNetwork) (string, int, error) {
	return d.allocateIP(vnetId, ipnetId, hostId, expected)
}

func (d *Database) allocateIP(vnetId, ipnetId, hostId string, expected *api.IPNetwork) (string, int, error) {
	var net api.IPNetwork
	netKey := NetworkPrefix + "/" + vnetId + "/ip_network/" + ipnetId
	netResp, err := d.GetJSON(netKey, &net)
	if err != nil {
		slog.Error("AllocateIP()", "err", err, "vnetId", vnetId, "ipnetId", ipnetId)
		return "", 0, err
	}
	if expected != nil && !reflect.DeepEqual(&net, expected) {
		return "", 0, fmt.Errorf("IP network changed before allocation: %w", ErrUpdateConflict)
	}
	if net.AddressMaskLen == nil || strings.TrimSpace(*net.AddressMaskLen) == "" {
		err := fmt.Errorf("ip network AddressMaskLen is empty")
		slog.Error("AllocateIP()", "err", err, "vnetId", vnetId, "ipnetId", ipnetId)
		return "", 0, err
	}

	prefix, err := netip.ParsePrefix(*net.AddressMaskLen)
	if err != nil {
		slog.Error("AllocateIP()", "err", err, "vnetId", vnetId, "ipnetId", ipnetId)
		return "", 0, err
	}
	prefix = prefix.Masked()

	startAddr, endAddr, err := allocationRange(prefix, &net)
	if err != nil {
		slog.Error("AllocateIP()", "err", err, "vnetId", vnetId, "ipnetId", ipnetId)
		return "", 0, err
	}

	if expected == nil {
		lockKey := NetworkPrefix + "/" + vnetId + "/ip_network/" + ipnetId + "/ipam_lock"
		mutex, err := d.LockKey(lockKey)
		if err != nil {
			slog.Error("AllocateIP()", "err", err, "vnetId", vnetId, "ipnetId", ipnetId, "lockKey", lockKey)
			return "", 0, err
		}
		defer d.UnlockKey(mutex)
	}

	addr := startAddr

	// 割り当てられているIPアドレスと比較して、未割り当てのIPアドレスを見つける
	for {
		if !addr.IsValid() || !prefix.Contains(addr) || !addrLessOrEqual(addr, endAddr) {
			slog.Error("AllocateIP()", "err", "no available IP addresses in the network", "vnetId", vnetId, "ipnetId", ipnetId)
			return "", 0, fmt.Errorf("no available IP addresses in the network")
		}

		// IPv4 のネットワークアドレス/ゲートウェイ/ブロードキャストアドレスは予約領域として扱う。
		if shouldSkipReservedIPv4Address(prefix, addr) {
			nextAddr := addr.Next()
			if !nextAddr.IsValid() {
				slog.Error("AllocateIP()", "err", "no available IP addresses in the network", "vnetId", vnetId, "ipnetId", ipnetId)
				return "", 0, fmt.Errorf("no available IP addresses in the network")
			}
			addr = nextAddr
			continue
		}

		// 一致するものが無かったら、そのIPアドレスを割り当てる
		found, err := d.CheckIPaddrInUse(vnetId, ipnetId, addr.String())
		if err != nil {
			slog.Error("AllocateIP()", "err", err, "vnetId", vnetId, "ipnetId", ipnetId, "candidateIP", addr.String())
			return "", 0, err
		}
		if !found {
			slog.Debug("割り当てられたIPアドレス", "IP\t", addr.String())
			if err := d.setIPaddrInUse(vnetId, ipnetId, addr.String(), hostId, &net, netResp.Kvs[0].ModRevision, true); err != nil {
				if err == ErrUpdateConflict {
					var current api.IPNetwork
					currentResp, readErr := d.GetJSON(netKey, &current)
					if readErr != nil {
						return "", 0, readErr
					}
					if currentResp.Kvs[0].ModRevision == netResp.Kvs[0].ModRevision {
						continue
					}
				}
				slog.Error("AllocateIP()", "err", err, "vnetId", vnetId, "ipnetId", ipnetId, "candidateIP", addr.String(), "hostId", hostId)
				return "", 0, err
			}
			return addr.String(), prefix.Bits(), nil
		}

		nextAddr := addr.Next()
		if !nextAddr.IsValid() {
			slog.Error("AllocateIP()", "err", "no available IP addresses in the network", "vnetId", vnetId, "ipnetId", ipnetId)
			return "", 0, fmt.Errorf("no available IP addresses in the network")
		}
		addr = nextAddr
	}
}

func parseAndValidateRangeAddress(raw string, prefix netip.Prefix, field string) (netip.Addr, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return netip.Addr{}, fmt.Errorf("invalid %s: %w", field, err)
	}
	if addr.Is4() != prefix.Addr().Is4() {
		return netip.Addr{}, fmt.Errorf("%s address family must match addressMaskLen", field)
	}
	if !prefix.Contains(addr) {
		return netip.Addr{}, fmt.Errorf("%s must be within addressMaskLen", field)
	}
	return addr, nil
}

func allocationRange(prefix netip.Prefix, ipnet *api.IPNetwork) (netip.Addr, netip.Addr, error) {
	networkAddr := prefix.Masked().Addr()
	defaultStart := networkAddr.Next().Next()

	hostBits := prefix.Addr().BitLen() - prefix.Bits()
	if hostBits < 2 {
		return netip.Addr{}, netip.Addr{}, fmt.Errorf("prefix is too small for allocation")
	}

	defaultEndDelta := new(big.Int).Lsh(big.NewInt(1), uint(hostBits))
	defaultEndDelta.Sub(defaultEndDelta, big.NewInt(2))
	defaultEnd, err := addIPBig(networkAddr, defaultEndDelta)
	if err != nil {
		return netip.Addr{}, netip.Addr{}, err
	}

	start := defaultStart
	if ipnet.StartAddress != nil && strings.TrimSpace(*ipnet.StartAddress) != "" {
		start, err = parseAndValidateRangeAddress(*ipnet.StartAddress, prefix, "startAddress")
		if err != nil {
			return netip.Addr{}, netip.Addr{}, err
		}
	}

	end := defaultEnd
	if ipnet.EndAddress != nil && strings.TrimSpace(*ipnet.EndAddress) != "" {
		end, err = parseAndValidateRangeAddress(*ipnet.EndAddress, prefix, "endAddress")
		if err != nil {
			return netip.Addr{}, netip.Addr{}, err
		}
	}

	if !addrLessOrEqual(start, end) {
		return netip.Addr{}, netip.Addr{}, fmt.Errorf("startAddress must be less than or equal to endAddress")
	}

	return start, end, nil
}

func addrLessOrEqual(a, b netip.Addr) bool {
	a16 := a.As16()
	b16 := b.As16()
	for i := 0; i < len(a16); i++ {
		if a16[i] < b16[i] {
			return true
		}
		if a16[i] > b16[i] {
			return false
		}
	}
	return true
}

func shouldSkipReservedIPv4Address(prefix netip.Prefix, addr netip.Addr) bool {
	if !addr.Is4() {
		return false
	}
	network := prefix.Masked().Addr()
	if addr == network {
		return true
	}
	if addr == network.Next() {
		return true
	}
	next := addr.Next()
	return !next.IsValid() || !prefix.Contains(next)
}

// IPアドレスを解放する
func (d *Database) ReleaseIP(vnetId, ipnetId, ip string) error {
	net, err := d.GetIpNetworkById(vnetId, ipnetId)
	if err != nil {
		slog.Error("GetIpNetworkById()", "err", err, "vnetId", vnetId, "ipnetId", ipnetId)
		return err
	}

	key := NetworkPrefix + "/" + vnetId + "/ip_network/" + ipnetId + "/ip_address/" + *net.AddressMaskLen + "/" + ip
	return d.DeleteJSON(key)
}

// ReleaseIPIfOwned は、割り当て記録の HostId が hostId と一致する場合だけ IP アドレスを解放する。
// 解放後に他のホストへ再割り当てされた IP を、再実行で誤って解放しないために使う。
// IP ネットワークまたは割り当て記録が存在しない場合、および他のホストの割り当ての場合は何もしない。
func (d *Database) ReleaseIPIfOwned(vnetId, ipnetId, ip, hostId string) error {
	owner := strings.TrimSpace(hostId)
	if owner == "" {
		return fmt.Errorf("hostId is required to release ip %s", ip)
	}

	net, err := d.GetIpNetworkById(vnetId, ipnetId)
	if err == ErrNotFound {
		return nil
	} else if err != nil {
		return err
	}
	if net.AddressMaskLen == nil {
		return fmt.Errorf("ip network AddressMaskLen is empty: vnetId=%s ipnetId=%s", vnetId, ipnetId)
	}

	lockKey := NetworkPrefix + "/" + vnetId + "/ip_network/" + ipnetId + "/ipam_lock"
	mutex, err := d.LockKey(lockKey)
	if err != nil {
		slog.Error("ReleaseIPIfOwned() failed to lock", "err", err, "lockKey", lockKey)
		return err
	}
	defer d.UnlockKey(mutex)

	key := NetworkPrefix + "/" + vnetId + "/ip_network/" + ipnetId + "/ip_address/" + *net.AddressMaskLen + "/" + ip
	return d.releaseIPKeyIfOwned(key, owner, -1)
}

// releaseIPKeyIfOwned は、割り当て記録の HostId が owner の場合だけ、読み取り時の ModRevision が
// 一致することを条件に削除する。競合した場合は記録を読み直して所有者を再確認する。
// knownRev が 0 以上の場合は、呼び出し元が一覧取得で得た ModRevision を初回の条件に使う。
func (d *Database) releaseIPKeyIfOwned(key, owner string, knownRev int64) error {
	const maxAttempts = 10
	for attempt := 0; attempt < maxAttempts; attempt++ {
		rev := knownRev
		knownRev = -1
		if rev < 0 {
			var rec api.IPAddress
			resp, err := d.GetJSON(key, &rec)
			if err == ErrNotFound {
				return nil
			} else if err != nil {
				return err
			}
			if rec.HostId == nil || strings.TrimSpace(*rec.HostId) != owner {
				slog.Warn("releaseIPKeyIfOwned() skipped ip allocated to another host", "key", key, "hostId", owner)
				return nil
			}
			rev = resp.Kvs[0].ModRevision
		}

		ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
		txnResp, err := d.Cli.Txn(ctx).
			If(etcd.Compare(etcd.ModRevision(key), "=", rev)).
			Then(etcd.OpDelete(key)).
			Commit()
		cancel()
		if err != nil {
			return fmt.Errorf("etcd txn failed: %w", err)
		}
		if txnResp.Succeeded {
			return nil
		}
	}
	return ErrUpdateConflict
}

// IPアドレスが存在するかどうかをチェックする
func (d *Database) CheckIPaddrInUse(vnetId, ipnetId, ip string) (bool, error) {
	net, err := d.GetIpNetworkById(vnetId, ipnetId)
	if err != nil {
		slog.Error("GetIpNetworkById()", "err", err, "vnetId", vnetId, "ipnetId", ipnetId)
		return false, err
	}

	key := NetworkPrefix + "/" + vnetId + "/ip_network/" + ipnetId + "/ip_address/" + *net.AddressMaskLen + "/" + ip
	var rec api.IPAddress
	if _, err = d.GetJSON(key, &rec); err == ErrNotFound {
		return false, nil
	} else if err != nil {
		slog.Error("CheckIPaddrInUse()", "err", err, "vnetId", vnetId, "ipnetId", ipnetId, "ip", ip)
		return false, err
	}
	return true, nil
}

// この仮想ネットワークに関連づいているIPネットワークが使用中かどうかをチェックする
func (d *Database) CheckIPnetInUse(vnetId, ipnetId string) (bool, error) {
	key := NetworkPrefix + "/" + vnetId + "/ip_network/" + ipnetId + "/ip_address/"
	if _, err := d.GetByPrefix(key); err == ErrNotFound {
		return false, nil
	} else if err != nil {
		slog.Error("CheckIPnetInUse()", "err", err, "vnetId", vnetId, "ipnetId", ipnetId)
		return true, err
	}
	return true, nil
}

// ネットワークIDをセットして、そのネットワークから割り当てられたIPアドレスを使用中としてマークする
func (d *Database) SetIPaddrInUse(vnetId, ipnetId, ip, hostId string) error {
	return d.setIPaddrInUseOnNetwork(vnetId, ipnetId, ip, hostId, nil)
}

func (d *Database) SetIPaddrInUseOnNetwork(vnetId, ipnetId, ip, hostId string, expected *api.IPNetwork) error {
	return d.setIPaddrInUseOnNetwork(vnetId, ipnetId, ip, hostId, expected)
}

func (d *Database) setIPaddrInUseOnNetwork(vnetId, ipnetId, ip, hostId string, expected *api.IPNetwork) error {
	key := NetworkPrefix + "/" + vnetId + "/ip_network/" + ipnetId
	var net api.IPNetwork
	resp, err := d.GetJSON(key, &net)
	if err != nil {
		return err
	}
	if expected != nil && !reflect.DeepEqual(&net, expected) {
		return fmt.Errorf("IP network changed before allocation: %w", ErrUpdateConflict)
	}
	return d.setIPaddrInUse(vnetId, ipnetId, ip, hostId, &net, resp.Kvs[0].ModRevision, false)
}

func (d *Database) setIPaddrInUse(vnetId, ipnetId, ip, hostId string, net *api.IPNetwork, netRev int64, onlyIfFree bool) error {
	var rec api.IPAddress
	rec.HostId = util.StringPtr(hostId)
	rec.IpAddress = ip
	rec.NetworkId = util.StringPtr(ipnetId)
	if net.AddressMaskLen == nil {
		return fmt.Errorf("ip network AddressMaskLen is empty")
	}
	netKey := NetworkPrefix + "/" + vnetId + "/ip_network/" + ipnetId
	key := netKey + "/ip_address/" + *net.AddressMaskLen + "/" + ip
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	comparisons := []etcd.Cmp{etcd.Compare(etcd.ModRevision(netKey), "=", netRev)}
	if onlyIfFree {
		comparisons = append(comparisons, etcd.Compare(etcd.Version(key), "=", 0))
	}
	ctx, cancel := context.WithTimeout(d.Ctx, 5*time.Second)
	defer cancel()
	result, err := d.Cli.Txn(ctx).If(comparisons...).Then(etcd.OpPut(key, string(data))).Commit()
	if err != nil {
		return fmt.Errorf("allocate IP: %w", err)
	}
	if !result.Succeeded {
		return ErrUpdateConflict
	}
	return nil
}

func (d *Database) GetAllocatedIPs(vnetId, ipnetId string) ([]api.IPAddress, error) {
	net, err := d.GetIpNetworkById(vnetId, ipnetId)
	if err != nil {
		slog.Error("GetIpNetworkById()", "err", err, "vnetId", vnetId, "ipnetId", ipnetId)
		return nil, err
	}
	if net.AddressMaskLen == nil || strings.TrimSpace(*net.AddressMaskLen) == "" {
		return nil, fmt.Errorf("ip network AddressMaskLen is empty: vnetId=%s ipnetId=%s", vnetId, ipnetId)
	}

	keyPrefix := NetworkPrefix + "/" + vnetId + "/ip_network/" + ipnetId + "/ip_address/" + *net.AddressMaskLen + "/"
	resp, err := d.GetByPrefix(keyPrefix)
	if err == ErrNotFound {
		return []api.IPAddress{}, nil
	} else if err != nil {
		slog.Error("GetByPrefix() failed", "err", err, "key-prefix", keyPrefix)
		return nil, err
	}

	var allocatedIPs []api.IPAddress
	for _, ev := range resp.Kvs {
		var rec api.IPAddress
		err := json.Unmarshal(ev.Value, &rec)
		if err != nil {
			slog.Error("failed to unmarshal IP address data", "err", err, "key", string(ev.Key))
			return nil, fmt.Errorf("invalid IP allocation %s: %w", string(ev.Key), err)
		}
		//if rec.NetworkId != nil && *rec.NetworkId == netId {
		allocatedIPs = append(allocatedIPs, rec)
		//}
	}

	return allocatedIPs, nil
}

// ReleaseIPsByHostID は、全仮想ネットワークの IPAM テーブルから
// 指定 hostId に紐づく割り当て済み IP を解放する。
func (d *Database) ReleaseIPsByHostID(hostID string) error {
	target := strings.TrimSpace(hostID)
	if target == "" {
		return nil
	}

	resp, err := d.GetByPrefix(NetworkPrefix + "/")
	if err == ErrNotFound {
		return nil
	} else if err != nil {
		slog.Error("ReleaseIPsByHostID() GetByPrefix() failed", "err", err, "hostId", target)
		return err
	}

	for _, kv := range resp.Kvs {
		key := string(kv.Key)
		if !strings.Contains(key, "/ip_network/") || !strings.Contains(key, "/ip_address/") {
			continue
		}

		var rec api.IPAddress
		if err := json.Unmarshal(kv.Value, &rec); err != nil {
			slog.Warn("ReleaseIPsByHostID() skipped malformed ip allocation record", "err", err, "key", key)
			continue
		}
		if rec.HostId == nil || strings.TrimSpace(*rec.HostId) != target {
			continue
		}

		if err := d.releaseIPKeyIfOwned(key, target, kv.ModRevision); err != nil {
			slog.Error("ReleaseIPsByHostID() releaseIPKeyIfOwned() failed", "err", err, "hostId", target, "key", key)
			return err
		}
	}

	return nil
}

// IPアドレスに整数を加算する関数
func addIP(ip netip.Addr, delta int64) netip.Addr {
	// IPアドレスを16バイトのバイトスライスに変換
	ipBytes := ip.As16()

	// バイトスライスを big.Int に変換
	val := new(big.Int).SetBytes(ipBytes[:])

	// 加算を実行
	val.Add(val, big.NewInt(delta))

	// 計算結果をバイト配列に戻す
	resultBytes := val.Bytes()

	// 16バイトに満たない場合は左側を0埋めする（IPv6用）
	var newAddr [16]byte
	copy(newAddr[16-len(resultBytes):], resultBytes)

	// netip.Addr に戻す（IPv4の場合は自動的に調整されます）
	newIP := netip.AddrFrom16(newAddr)
	if ip.Is4() {
		return newIP.Unmap() // 元がIPv4ならIPv4形式に戻す
	}
	return newIP
}

func addIPBig(ip netip.Addr, delta *big.Int) (netip.Addr, error) {
	if ip.Is4() {
		if delta.Sign() < 0 {
			return netip.Addr{}, fmt.Errorf("ip calculation overflow")
		}
		if delta.BitLen() > 32 {
			return netip.Addr{}, fmt.Errorf("ip calculation overflow")
		}

		a4 := ip.As4()
		base := uint32(a4[0])<<24 | uint32(a4[1])<<16 | uint32(a4[2])<<8 | uint32(a4[3])
		d := uint32(delta.Uint64())
		if d > (^uint32(0) - base) {
			return netip.Addr{}, fmt.Errorf("ip calculation overflow")
		}
		out := base + d
		return netip.AddrFrom4([4]byte{byte(out >> 24), byte(out >> 16), byte(out >> 8), byte(out)}), nil
	}

	ipBytes := ip.As16()
	val := new(big.Int).SetBytes(ipBytes[:])
	result := new(big.Int).Add(val, delta)

	max := new(big.Int).Lsh(big.NewInt(1), 128)
	max.Sub(max, big.NewInt(1))
	if result.Sign() < 0 || result.Cmp(max) > 0 {
		return netip.Addr{}, fmt.Errorf("ip calculation overflow")
	}

	resultBytes := result.Bytes()
	var newAddr [16]byte
	copy(newAddr[16-len(resultBytes):], resultBytes)

	newIP := netip.AddrFrom16(newAddr)
	if ip.Is4() {
		return newIP.Unmap(), nil
	}
	return newIP, nil
}

// PrefixLenToMask はプレフィックス長からネットマスク文字列を生成する（IPv4/IPv6 対応）
// isIPv6 が false なら IPv4 (0〜32)、true なら IPv6 (0〜128)
func PrefixLenToMask(bits int, isIPv6 bool) (string, error) {
	if isIPv6 {
		return ipv6Mask(bits)
	}
	return ipv4Mask(bits)
}

func ipv4Mask(bits int) (string, error) {
	// 範囲チェックを Prefix() に委譲
	if _, err := netip.AddrFrom4([4]byte{}).Prefix(bits); err != nil {
		return "", fmt.Errorf("invalid IPv4 prefix length %d: %w", bits, err)
	}

	mask := uint32(0xFFFFFFFF) << (32 - bits)
	addr := netip.AddrFrom4([4]byte{
		byte(mask >> 24),
		byte(mask >> 16),
		byte(mask >> 8),
		byte(mask),
	})
	return addr.String(), nil
}

func ipv6Mask(bits int) (string, error) {
	// 範囲チェックを Prefix() に委譲
	if _, err := netip.AddrFrom16([16]byte{}).Prefix(bits); err != nil {
		return "", fmt.Errorf("invalid IPv6 prefix length %d: %w", bits, err)
	}

	// 128ビットを上位64bit・下位64bitに分けて計算
	var hi, lo uint64
	switch {
	case bits == 0:
		hi, lo = 0, 0
	case bits <= 64:
		hi = ^uint64(0) << (64 - bits)
		lo = 0
	default:
		hi = ^uint64(0)
		lo = ^uint64(0) << (128 - bits)
	}

	// [16]byte に展開
	var b [16]byte
	for i := range 8 {
		b[i] = byte(hi >> (56 - i*8))
		b[i+8] = byte(lo >> (56 - i*8))
	}

	return netip.AddrFrom16(b).String(), nil
}
