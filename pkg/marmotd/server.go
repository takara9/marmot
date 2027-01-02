package marmotd

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/lvm"
	"github.com/takara9/marmot/pkg/networkfabric"
	"github.com/takara9/marmot/pkg/qcow"
	"github.com/takara9/marmot/pkg/util"
	"github.com/takara9/marmot/pkg/virt"
)

// ErrDomainDeletionUnconfirmed は、ドメインの削除成功または不存在を確認できなかったことを示す。
var ErrDomainDeletionUnconfirmed = errors.New("domain deletion not confirmed")

func findHostStatusByNodeName(statuses []api.HostStatus, nodeName string) *api.HostStatus {
	node := strings.TrimSpace(nodeName)
	if node == "" {
		return nil
	}
	for i := range statuses {
		if statuses[i].NodeName == nil {
			continue
		}
		if strings.TrimSpace(*statuses[i].NodeName) == node {
			return &statuses[i]
		}
	}
	return nil
}

func normalizeISCSITargetName(targetIQN string) string {
	t := strings.TrimSpace(targetIQN)
	if t == "" {
		return ""
	}
	if strings.Contains(t, "/") {
		return t
	}
	return t + "/0"
}

func volumeKindOrDefault(spec api.VolSpec) string {
	if spec.Kind != nil {
		if kind := strings.TrimSpace(*spec.Kind); kind != "" {
			return kind
		}
	}
	return "data"
}

func shouldSkipVolumeDeletion(vol api.Volume) bool {
	return vol.Spec.Persistent != nil && *vol.Spec.Persistent
}

func shouldResolvePreCreatedStorageVolume(disk api.Volume) bool {
	if strings.TrimSpace(api.VolumeID(disk)) != "" {
		return true
	}
	if strings.TrimSpace(disk.Metadata.Name) != "" {
		return true
	}
	if disk.Spec.Persistent != nil && *disk.Spec.Persistent {
		return true
	}
	return false
}

func normalizeNewStorageVolumeRequest(disk api.Volume, index int) (api.Volume, error) {
	volType := strings.TrimSpace(util.OrDefault(disk.Spec.Type, ""))
	if volType == "" {
		// storageClass が指定された場合の type は、LVM に確定する
		if strings.TrimSpace(util.OrDefault(disk.Spec.StorageClass, "")) != "" {
			disk.Spec.Type = util.StringPtr("lvm")
			volType = "lvm"
		} else {
			disk.Spec.Type = util.StringPtr("qcow2")
			volType = "qcow2"
		}
	}

	if volType != "qcow2" && volType != "lvm" && volType != "ceph" {
		return api.Volume{}, fmt.Errorf("storage[%d].spec.type must be qcow2, lvm, or ceph", index)
	}
	if volType == "ceph" {
		if disk.Spec.Kind == nil || strings.TrimSpace(*disk.Spec.Kind) == "" {
			disk.Spec.Kind = util.StringPtr("data")
		}
		if disk.Spec.Size == nil {
			disk.Spec.Size = util.IntPtrInt(1)
		}
		if disk.Spec.StorageClass == nil || strings.TrimSpace(*disk.Spec.StorageClass) == "" {
			disk.Spec.StorageClass = util.StringPtr("ssd")
		}
	}

	if volumeKindOrDefault(disk.Spec) == "data" && (disk.Spec.Size == nil || *disk.Spec.Size <= 0) {
		return api.Volume{}, fmt.Errorf("storage[%d].spec.size must be greater than 0 when creating a new %s volume", index, volType)
	}

	return disk, nil
}

func serverScopedStorageName(name, serverID string) string {
	trimmedName := strings.TrimSpace(name)
	if trimmedName == "" {
		return ""
	}

	trimmedServerID := strings.TrimSpace(serverID)
	if trimmedServerID == "" {
		return trimmedName
	}

	suffix := "-" + trimmedServerID
	if strings.HasSuffix(trimmedName, suffix) {
		return trimmedName
	}

	return trimmedName + suffix
}

func chooseAssignedNodeName(defaultNode string, requestedNode *string, storageNode string) (string, error) {
	defaultAssigned := strings.TrimSpace(defaultNode)
	assigned := defaultAssigned
	requested := ""
	if requestedNode != nil {
		requested = strings.TrimSpace(*requestedNode)
		if requested != "" {
			assigned = requested
		}
	}

	storage := strings.TrimSpace(storageNode)
	if storage == "" {
		return assigned, nil
	}
	if requested != "" && requested != storage && requested != defaultAssigned {
		return "", fmt.Errorf("metadata.nodeName %q conflicts with pre-created storage volume node %q", requested, storage)
	}
	return storage, nil
}

func (m *Marmot) findPreCreatedStorageVolume(disk api.Volume) (*api.Volume, error) {
	if diskID := strings.TrimSpace(api.VolumeID(disk)); diskID != "" {
		vol, err := m.GetVolumeById(diskID)
		if err != nil {
			return nil, err
		}
		return vol, nil
	}
	name := strings.TrimSpace(disk.Metadata.Name)
	if name == "" {
		return nil, nil
	}

	kind := volumeKindOrDefault(disk.Spec)
	volumes, err := m.Db.FindVolumeByName(name, kind)
	if err != nil {
		return nil, err
	}
	return selectReusableVolume(volumes)
}

// ErrStorageVolumeNotReady は、事前に作成された Volume がまだ AVAILABLE ではないことを表す。
// Volume コントローラーが実体を作成すれば解消するため、呼び出し元は再試行できる。
var ErrStorageVolumeNotReady = errors.New("storage volume is not ready")

// checkPreCreatedStorageVolumeReady は、事前に作成された Volume を Server に接続できる状態か判定する。
// 実体の作成前に接続すると、ハイパーバイザーが存在しないデバイスを開けず失敗する。
func checkPreCreatedStorageVolumeReady(index int, vol *api.Volume) error {
	if vol == nil || vol.Status == nil {
		return nil
	}
	switch vol.Status.StatusCode {
	case db.VOLUME_AVAILABLE:
		return nil
	case db.VOLUME_PENDING, db.VOLUME_PROVISIONING:
		return fmt.Errorf("%w: storage[%d] volume %q (id=%s) status=%s", ErrStorageVolumeNotReady, index, vol.Metadata.Name, api.VolumeID(*vol), db.VolStatus[vol.Status.StatusCode])
	default:
		return fmt.Errorf("storage[%d] volume %q (id=%s) cannot be attached: status=%s", index, vol.Metadata.Name, api.VolumeID(*vol), db.VolStatus[vol.Status.StatusCode])
	}
}

// ensurePreCreatedStorageVolumesReady は、事前に作成された Volume がすべて接続可能か確認する。
// ブートボリュームの作成などの副作用の前に呼び、未準備の場合は再試行で重複作成を避ける。
func (m *Marmot) ensurePreCreatedStorageVolumesReady(storage *[]api.Volume) error {
	if storage == nil {
		return nil
	}
	for i, disk := range *storage {
		if !shouldResolvePreCreatedStorageVolume(disk) {
			continue
		}
		vol, err := m.findPreCreatedStorageVolume(disk)
		if err != nil {
			return fmt.Errorf("storage[%d] volume lookup failed: %w", i, err)
		}
		if err := checkPreCreatedStorageVolumeReady(i, vol); err != nil {
			return err
		}
	}
	return nil
}

// nodeNameFromResolvedVolumes は解決済みのボリューム一覧からサーバーのノード制約を導出する。
// spec.iscsiTargetIqn がセットされているボリュームはネットワーク越しにどのノードからも
// アクセス可能なため、ノード配置制約の対象外とする。
func nodeNameFromResolvedVolumes(vols []*api.Volume) (string, error) {
	boundNode := ""
	for _, vol := range vols {
		if vol == nil || vol.Metadata.NodeName == nil {
			continue
		}

		// iSCSI ターゲット IQN がセットされているボリュームは配置制約の対象外。
		if isCephVolume(*vol) {
			continue
		}
		if vol.Spec.IscsiTargetIqn != nil && strings.TrimSpace(*vol.Spec.IscsiTargetIqn) != "" {
			continue
		}

		node := strings.TrimSpace(*vol.Metadata.NodeName)
		if node == "" {
			continue
		}
		if boundNode == "" {
			boundNode = node
			continue
		}
		if boundNode != node {
			return "", fmt.Errorf("storage volumes are distributed across nodes: %q and %q", boundNode, node)
		}
	}
	return boundNode, nil
}

func (m *Marmot) resolveStorageBoundNodeName(storage *[]api.Volume) (string, error) {
	if storage == nil {
		return "", nil
	}

	vols := make([]*api.Volume, 0, len(*storage))
	for i, disk := range *storage {
		if !shouldResolvePreCreatedStorageVolume(disk) {
			vols = append(vols, nil)
			continue
		}

		vol, err := m.findPreCreatedStorageVolume(disk)
		if err != nil {
			return "", fmt.Errorf("storage[%d] volume lookup failed: %w", i, err)
		}
		vols = append(vols, vol)
	}

	return nodeNameFromResolvedVolumes(vols)
}

// ResolveAndAssignServerNodeByStorage inspects pre-created storage volumes and
// updates server metadata.nodeName when storage constrains placement.
func (m *Marmot) ResolveAndAssignServerNodeByStorage(serverID string) (string, error) {
	serverID = strings.TrimSpace(serverID)
	if serverID == "" {
		return "", errors.New("server id is required")
	}

	serverConfig, err := m.Db.GetServerById(serverID)
	if err != nil {
		return "", err
	}

	storageNodeName, err := m.resolveStorageBoundNodeName(serverConfig.Spec.Storage)
	if err != nil {
		return "", err
	}

	currentNode := ""
	if serverConfig.Metadata.NodeName != nil {
		currentNode = strings.TrimSpace(*serverConfig.Metadata.NodeName)
	}
	// ストレージ制約も nodeName 指定もない場合、配置はスケジューラーに任せる。
	// 自ノードを既定値として割り当てると、スケジューラーによる均等配置を妨げる。
	if currentNode == "" && strings.TrimSpace(storageNodeName) == "" {
		return "", nil
	}

	assignedNodeName, err := chooseAssignedNodeName(m.NodeName, serverConfig.Metadata.NodeName, storageNodeName)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(assignedNodeName) == "" {
		return "", nil
	}

	if currentNode == assignedNodeName {
		return assignedNodeName, nil
	}

	patch := api.Server{Metadata: api.Metadata{NodeName: util.StringPtr(assignedNodeName)}}
	if err := m.Db.UpdateServer(serverID, patch); err != nil {
		return "", err
	}

	return assignedNodeName, nil
}
func resolveISCSIServerNode(statuses []api.HostStatus) string {
	active := filterActiveHosts(statuses)
	if len(active) == 0 {
		return ""
	}

	// 明示設定がある場合は、NodeName 昇順で決定的に1つ選ぶ
	var explicits []string
	for _, s := range active {
		if s.IscsiServer == nil || !*s.IscsiServer || s.NodeName == nil {
			continue
		}
		if node := strings.TrimSpace(*s.NodeName); node != "" {
			explicits = append(explicits, node)
		}
	}
	if len(explicits) > 0 {
		sort.Strings(explicits)
		return explicits[0]
	}

	for _, s := range active {
		if s.NodeName == nil {
			continue
		}
		node := strings.TrimSpace(*s.NodeName)
		if node == "" {
			continue
		}
		if IsSchedulerLeader(node, statuses) {
			return node
		}
	}

	return ""
}

func (m *Marmot) resolveISCSIDiskAttachment(nodeName string, disk api.Volume) (targetName, host, port, initiator string, err error) {
	if m == nil || m.Db == nil {
		return "", "", "", "", errors.New("marmot db is nil")
	}
	if disk.Spec.IscsiTargetIqn == nil {
		return "", "", "", "", errors.New("iscsi target iqn is missing")
	}

	statuses, err := m.Db.GetAllHostStatus()
	if err != nil {
		return "", "", "", "", err
	}

	// 既存ボリュームのターゲットは所有ノードに残るため、metadata.nodeName を優先する。
	// 選挙結果などによる既定の解決は、所有ノードが不明な場合にのみ使う。
	iscsiServerNode := ""
	if disk.Metadata.NodeName != nil {
		iscsiServerNode = strings.TrimSpace(*disk.Metadata.NodeName)
	}
	if iscsiServerNode == "" {
		iscsiServerNode = resolveISCSIServerNode(statuses)
	}
	if iscsiServerNode == "" {
		return "", "", "", "", errors.New("failed to resolve iscsi server node")
	}
	iscsiServerStatus := findHostStatusByNodeName(statuses, iscsiServerNode)
	if iscsiServerStatus == nil || iscsiServerStatus.IpAddress == nil || strings.TrimSpace(*iscsiServerStatus.IpAddress) == "" {
		return "", "", "", "", fmt.Errorf("iscsi server hoststatus ip is missing: %s", iscsiServerNode)
	}

	initiator = strings.TrimSpace(getISCSIInitiatorID())
	if initiator == "" {
		vmHostStatus := findHostStatusByNodeName(statuses, nodeName)
		if vmHostStatus != nil && vmHostStatus.InitiatorId != nil {
			initiator = strings.TrimSpace(*vmHostStatus.InitiatorId)
		}
	}
	if initiator == "" {
		return "", "", "", "", fmt.Errorf("iscsi initiator id is missing on vm host: %s", strings.TrimSpace(nodeName))
	}

	return normalizeISCSITargetName(*disk.Spec.IscsiTargetIqn), strings.TrimSpace(*iscsiServerStatus.IpAddress), "3260", initiator, nil
}

// サーバーの生成 コントローラーから呼び出される
func (m *Marmot) CreateServerManage(id string) (string, error) {
	slog.Debug("=====CreateServer2()=====", "", "")

	var bootVol api.Volume
	var bootVolSpec api.VolSpec
	var bootVolMeta api.Metadata
	bootVol.Spec = bootVolSpec
	bootVol.Metadata = bootVolMeta
	var virtSpec virt.ServerSpec

	bootVol.ApiVersion = "v1"
	bootVol.Kind = "Volume"

	serverConfig, err := m.Db.GetServerById(id)
	if err != nil {
		slog.Error("GetServerById()", "err", err)
		return "", err
	}
	if serverConfig.Status == nil {
		return "", fmt.Errorf("server %s has no status", id)
	}
	provisioningStatus := serverConfig.Status.StatusCode
	if provisioningStatus != db.SERVER_PENDING && provisioningStatus != db.SERVER_PROVISIONING {
		return "", fmt.Errorf("server %s is no longer pending or provisioning", id)
	}
	normalizeServerImageDefault(&serverConfig)
	if err := validateServerAuthSpec(serverConfig.Spec.Auth); err != nil {
		return "", err
	}

	storageNodeName, err := m.resolveStorageBoundNodeName(serverConfig.Spec.Storage)
	if err != nil {
		slog.Error("resolveStorageBoundNodeName()", "err", err)
		return "", err
	}

	// 事前に作成された Volume は、実体の作成後に接続する。ブートボリュームの作成より前に確認する。
	if err := m.ensurePreCreatedStorageVolumesReady(serverConfig.Spec.Storage); err != nil {
		slog.Warn("ensurePreCreatedStorageVolumesReady()", "serverId", id, "err", err)
		return "", err
	}

	assignedNodeName, err := chooseAssignedNodeName(m.NodeName, serverConfig.Metadata.NodeName, storageNodeName)
	if err != nil {
		slog.Error("chooseAssignedNodeName()", "err", err)
		return "", err
	}
	assignNodeNameIfUnset(&serverConfig.Metadata, assignedNodeName)

	slog.Debug("ブートボリュームの生成と設定")
	bootVol.Metadata.Name = "boot-" + api.ServerID(serverConfig)
	// サーバー割当ノードをブートボリュームのメタデータに付与する。
	assignNodeNameIfUnset(&bootVol.Metadata, assignedNodeName)
	bootVol.Spec.Kind = util.StringPtr("os")
	bootVol.Spec.Path = util.StringPtr("")
	bootVol.Spec.Size = util.IntPtrInt(0)

	slog.Debug("ボリュームタイプの指定がなければ、デフォルトqcow2を設定", "boot volume type", serverConfig.Spec.BootVolume)
	if serverConfig.Spec.BootVolume == nil || serverConfig.Spec.BootVolume.Spec.Type == nil {
		bootVol.Spec.Type = util.StringPtr("qcow2")
	} else {
		bootVol.Spec.Type = serverConfig.Spec.BootVolume.Spec.Type
		bootVol.Spec.OsVariant = serverConfig.Spec.OsVariant
	}

	if bootVol.Spec.Type != nil && *bootVol.Spec.Type != "qcow2" &&
		serverConfig.Spec.BootVolume != nil &&
		serverConfig.Spec.BootVolume.Spec.Size != nil {
		return "", errors.New("boot_volume.size は boot_volume.type=qcow2 のときのみ指定できます")
	}

	if bootVol.Spec.Type != nil && *bootVol.Spec.Type == "qcow2" &&
		serverConfig.Spec.BootVolume != nil &&
		serverConfig.Spec.BootVolume.Spec.Size != nil && *serverConfig.Spec.BootVolume.Spec.Size > 0 {
		bootVol.Spec.Size = util.IntPtrInt(*serverConfig.Spec.BootVolume.Spec.Size)
	}

	slog.Debug("ブートディスクにOSの指定がなければ、デフォルトのOSを設定")
	if serverConfig.Spec.OsVariant == nil {
		bootVol.Spec.OsVariant = util.StringPtr("ubuntu24.04") // デフォルトをコンフィグに持たせるべき？
	} else {
		bootVol.Spec.OsVariant = serverConfig.Spec.OsVariant
	}

	// サイズ未指定のqcow2ブートボリュームは、DBの既定値(16GB)で補完される前にイメージサイズを下限として設定する
	if bootVol.Spec.Type != nil && *bootVol.Spec.Type == "qcow2" && bootVol.Spec.Size != nil && *bootVol.Spec.Size <= 0 {
		if img, imgErr := resolveImageTemplateByVolumeNode(m, bootVol); imgErr == nil {
			bootVol.Spec.Size = util.IntPtrInt(defaultOSVolumeSizeGB(img))
		}
	}

	slog.Debug("サーバーのネットワークインターフェースの設定")

	// ネットワークの設定
	// マニフェストでネットワーク未指定の場合はmgmtネットワークのみ強制接続される(issue #696)。
	// defaultネットワークへの自動フォールバック接続は廃止した。
	if serverConfig.Spec.NetworkInterface != nil {
		slog.Debug("ネットワーク指定あり、指定されたネットワークを使用")
		for i, reqNic := range *serverConfig.Spec.NetworkInterface {
			slog.Debug("ネットワーク", "index", i, "network id", reqNic.Networkname)
			mac, err := util.GenerateRandomMAC()
			if err != nil {
				slog.Error("GenerateRandomMAC()", "err", err)
				return "", err
			}
			vnet, err := m.Db.GetVirtualNetworkByName(reqNic.Networkname)
			if err != nil {
				slog.Error("GetVirtualNetworkByName()", "err", err, "network name", reqNic.Networkname)
				if err.Error() == "not found" {
					err = fmt.Errorf("network '%s' is not found", reqNic.Networkname)
				}
				return "", err
			}

			var ipaddr string
			var bitmask int
			var ipnet *api.IPNetwork

			// DEBUG
			jsonBytes0, err := json.MarshalIndent(reqNic, "", "  ")
			if err != nil {
				slog.Error("failed to marshal network interface", "err", err)
			} else {
				slog.Debug("ネットワークインターフェースの情報", "ni", string(jsonBytes0))
			}

			reqNic.Networkid = api.VirtualNetworkID(vnet) // ネットワークIDをセット
			if isHostBridgeNetwork(reqNic.Networkname) {
				ensuredIPNet, ensureErr := m.ensureHostBridgeIPNetwork(&vnet)
				if ensureErr != nil {
					return "", ensureErr
				}
				ipnet = ensuredIPNet
				if vnet.Spec.IpNetworkId != nil && strings.TrimSpace(*vnet.Spec.IpNetworkId) != "" {
					reqNic.IpNetworkId = util.StringPtr(strings.TrimSpace(*vnet.Spec.IpNetworkId))
				}
			}
			if reqNic.Address != nil {
				// リクエストにIPアドレスが指定されている場合は、そのIPアドレスを使用する
				ipaddr = *reqNic.Address

				if reqNic.Netmasklen != nil {
					bitmask = *reqNic.Netmasklen
				} else if reqNic.Netmask != nil {
					// netmask が数値文字列（CIDRプレフィックス長）の場合、Netmasklen として使用する
					// 有効範囲: IPv4は0-32、IPv6は0-128
					if maskLen, err := strconv.Atoi(*reqNic.Netmask); err == nil && maskLen >= 0 && maskLen <= 128 {
						bitmask = maskLen
					} else {
						slog.Debug("Invalid or missing netmask format, using default 24", "netmask", *reqNic.Netmask)
						bitmask = 24 // デフォルトのビットマスク長
					}
				} else if isHostBridgeNetwork(reqNic.Networkname) && ipnet != nil && ipnet.Netmasklen != nil {
					bitmask = *ipnet.Netmasklen
				} else {
					slog.Debug("Netmask length is not specified, using default 24")
					bitmask = 24 // デフォルトのビットマスク長
				}
				//slog.Debug("IP address is specified in the request, skipping IP allocation", "ip address", ipaddr, "netmask length", *reqNic.Netmasklen)

				ipNetId := strings.TrimSpace(util.OrDefault(reqNic.IpNetworkId, ""))
				if ipNetId == "" && vnet.Spec.IpNetworkId != nil {
					ipNetId = strings.TrimSpace(*vnet.Spec.IpNetworkId)
				}

				if ipNetId == "" {
					// IPネットワークが存在していれば、IPネットワークを作成する必要はない。
					// IPネットワークと IPアドレスを設定
					ipNetAddr := &api.IPNetwork{
						AddressMaskLen: util.StringPtr(fmt.Sprintf("%s/%d", ipaddr, bitmask)),
					}
					ipNetId, err = m.Db.CreateIpNetwork(api.VirtualNetworkID(vnet), ipNetAddr)
					if err != nil {
						if err.Error() == db.ErrAlreadyExists || err.Error() == db.ErrOverlapsExistingNetwork {
							// NOP
						} else {
							slog.Error("CreateIpNetwork()", "err", err)
							return "", err
						}
					}
				}

				slog.Debug("IPネットワークの作成成功", "network id", api.VirtualNetworkID(vnet), "ip network id", ipNetId, "ip address with mask", ipaddr)
				// ネットワークインターフェースのIPネットワークIDを設定
				reqNic.IpNetworkId = util.StringPtr(ipNetId)
				slog.Debug("ネットワークインターフェースのIPネットワークIDを設定成功", "network id", api.VirtualNetworkID(vnet), "ip network id", ipNetId)

				if ipnet == nil {
					ipnet, err = m.Db.GetIpNetworkById(api.VirtualNetworkID(vnet), ipNetId)
					if err != nil {
						slog.Error("GetIpNetworkById()", "err", err)
						return "", err
					}
				}
				// IPアドレスの使用済設定

				// 一致するものが無かったら、そのIPアドレスを割り当てる
				found, err := m.Db.CheckIPaddrInUse(api.VirtualNetworkID(vnet), ipNetId, ipaddr)
				if err != nil {
					slog.Error("AllocateIP()", "err", err, "vnetId", api.VirtualNetworkID(vnet), "ipnetId", ipNetId, "candidateIP", ipaddr)
					return "", err
				}
				if found {
					ownerName, ownerErr := m.lookupIPAllocationOwner(api.VirtualNetworkID(vnet), ipNetId, ipaddr)
					if ownerErr != nil {
						return "", ownerErr
					}

					// 静的IP再チェック時に自己所有IPの再利用を許可する(ネットワーク種別を問わない)。
					// ただし残骸レコード(所有サーバーが存在しない)は再取得可能とする。
					if ownerName == "" || ownerName == serverConfig.Metadata.Name {
						found = false
					} else {
						exists, existsErr := m.serverExistsByName(ownerName)
						if existsErr != nil {
							return "", existsErr
						}
						if !exists {
							slog.Warn("Reclaiming stale IP allocation record", "network", reqNic.Networkname, "ip", ipaddr, "staleOwner", ownerName)
							found = false
						}
					}

					if found {
						if ownerName != "" {
							return "", fmt.Errorf("ip address '%s' is already in use on network '%s' by server '%s'", ipaddr, reqNic.Networkname, ownerName)
						}
						return "", fmt.Errorf("ip address '%s' is already in use on network '%s'", ipaddr, reqNic.Networkname)
					}
				}
				if !found {
					slog.Debug("セットさられたIPアドレス", "IP	", ipaddr)
					var err error
					if isHostBridgeNetwork(reqNic.Networkname) {
						err = m.Db.SetIPaddrInUseOnNetwork(api.VirtualNetworkID(vnet), ipNetId, ipaddr, serverConfig.Metadata.Name, ipnet)
					} else {
						err = m.Db.SetIPaddrInUse(api.VirtualNetworkID(vnet), ipNetId, ipaddr, serverConfig.Metadata.Name)
					}
					if err != nil {
						slog.Error("SetIPaddrInUse()", "err", err)
						return "", err
					}
					//return ipaddr, nil
				}
				// 内部DNSへ登録
				slog.Debug("内部DNSへ登録", "hostname", serverConfig.Metadata.Name, "subdomain", reqNic.Networkname, "ip address", ipaddr)
				if err := m.Db.PutDnsEntry(serverConfig.Metadata.Name, reqNic.Networkname, ipaddr); err != nil {
					slog.Error("PutDnsEntry()", "err", err)
					return "", err
				}
			} else if util.OrDefault(reqNic.Dhcp4, false) || util.OrDefault(reqNic.Dhcp6, false) {
				// dhcp4/dhcp6 が明示的に指定されている場合は、Marmot の IPAM 割当を行わず外部DHCPに委ねる(issue #697)。
				slog.Debug("Skipping Marmot IP allocation for dhcp-requested interface", "network id", api.VirtualNetworkID(vnet), "network name", vnet.Metadata.Name)
			} else {
				// IPアドレスの指定が無いので、IPアドレスを割り当て
				slog.Debug("IPアドレスの割り当て", "network id", api.VirtualNetworkID(vnet), "network name", vnet.Metadata.Name)
				if vnet.Spec.IpNetworkId != nil {
					if isHostBridgeNetwork(reqNic.Networkname) {
						ipaddr, bitmask, err = m.Db.AllocateIPOnNetwork(api.VirtualNetworkID(vnet), *vnet.Spec.IpNetworkId, serverConfig.Metadata.Name, ipnet)
					} else {
						ipaddr, bitmask, err = m.Db.AllocateIP(api.VirtualNetworkID(vnet), *vnet.Spec.IpNetworkId, serverConfig.Metadata.Name)
					}
					if err != nil {
						slog.Error("AllocateIP()", "err", err)
						return "", err
					}

					ipnet, err = m.Db.GetIpNetworkById(api.VirtualNetworkID(vnet), *vnet.Spec.IpNetworkId)
					if err != nil {
						slog.Error("GetIpNetworkById()", "err", err)
						return "", err
					}
					// 内部DNSへ登録
					slog.Debug("内部DNSへ登録", "hostname", serverConfig.Metadata.Name, "subdomain", reqNic.Networkname, "ip address", ipaddr)
					if err := m.Db.PutDnsEntry(serverConfig.Metadata.Name, reqNic.Networkname, ipaddr); err != nil {
						slog.Error("PutDnsEntry()", "err", err)
						return "", err
					}
				} else if isIPAMUnmanagedNetwork(vnet.Metadata.Name) {
					// default は libvirt 側 DHCP を利用し、Marmot の IPAM 対象外とする。
					slog.Debug("Skipping Marmot IP allocation for unmanaged network", "network id", api.VirtualNetworkID(vnet), "network name", vnet.Metadata.Name)
				} else {
					// 仮想ネットワーク作成直後は IPAM 初期化前の可能性があるため、
					// このサーバー作成は失敗させてコントローラーの再試行に委ねる。
					return "", fmt.Errorf("network '%s' is not ready for IP allocation", reqNic.Networkname)
				}
			}

			// ネットワークのバス番号は、ディスクのバス番号と被らないように、ディスクの数に応じて調整する
			busno := uint(i + 1)
			if busno >= 3 {
				busno += 4 // diskとバス番号が被らないようにする
			}
			ns := virt.NetSpec{
				MAC:     mac.String(),
				Network: vnet.Metadata.Name,
				PortID:  uuid.New().String(),
				Bus:     busno,
				MTU:     overlayGuestMTU(vnet),
			}
			if vnet.Spec.BridgeName != nil && shouldAttachOVSInterfaceID(vnet, strings.TrimSpace(*vnet.Spec.BridgeName)) {
				ns.InterfaceID = ns.PortID
			}
			// OVN ACLを実トラフィックへ適用するため、マニフェストで明示指定されたNICについても
			// ゲストNICをOVN論理ポートとして正式に束縛する(issue #696)。
			if networkfabric.IsACLEnforcedNetwork(&vnet) {
				if err := networkfabric.NewOVNFabric().EnsureGuestLogicalPort(&vnet, ns.PortID, ns.MAC, ipaddr); err != nil {
					slog.Error("EnsureGuestLogicalPort()", "err", err)
					return "", err
				}
			}

			// VLAN対応
			if reqNic.Portgroup != nil {
				ns.PortGroup = *reqNic.Portgroup
			}
			if reqNic.Vlans != nil && len(*reqNic.Vlans) > 0 {
				for _, v := range *reqNic.Vlans {
					ns.Vlans = append(ns.Vlans, v)
				}
			}
			virtSpec.NetSpecs = append(virtSpec.NetSpecs, ns)

			var ni api.NetworkInterface
			ni.Networkname = reqNic.Networkname
			ni.Networkid = api.VirtualNetworkID(vnet)
			if networkfabric.IsACLEnforcedNetwork(&vnet) {
				ni.InterfaceId = util.StringPtr(ns.PortID)
			}

			// ここでIP Network Idがセットされた場合、データベースにも保存する必要がある
			if reqNic.IpNetworkId != nil {
				ni.IpNetworkId = reqNic.IpNetworkId
			}

			ni.Mac = &ns.MAC
			// IPアドレスとネットマスク長があれば、ネットワークインターフェースの情報にセットする
			if len(ipaddr) > 0 {
				ni.Address = util.StringPtr(ipaddr)
			}
			if bitmask > 0 {
				ni.Netmasklen = util.IntPtrInt(bitmask)
			}
			ni.Dhcp4 = reqNic.Dhcp4
			ni.Dhcp6 = reqNic.Dhcp6

			ni.Routes = reqNic.Routes
			ni.Nameservers = reqNic.Nameservers
			if ni.Routes == nil && ipnet != nil && ipnet.Routes != nil {
				ni.Routes = ipnet.Routes
			}
			if ni.Nameservers == nil && ipnet != nil && ipnet.Nameservers != nil {
				ni.Nameservers = ipnet.Nameservers
			}
			if isHostBridgeNetwork(reqNic.Networkname) {
				applyHostBridgeDefaultsFromConfig(&ni)
			}
			if ni.Nameservers == nil {
				ni.Nameservers = defaultNameserversForNetwork(reqNic.Networkname)
			}

			slog.Debug("ネットワークインターフェースの情報確認", "ipaddr", ipaddr, "bitmask", bitmask)

			// DEBUG
			jsonBytes, err := json.MarshalIndent(ni, "", "  ")
			if err != nil {
				slog.Error("failed to marshal network interface", "err", err)
			} else {
				slog.Debug("ネットワークインターフェースの情報", "ni", string(jsonBytes))
			}

			// DEBUG
			jsonBytes2, err := json.MarshalIndent(reqNic, "", "  ")
			if err != nil {
				slog.Error("failed to marshal requested network interface", "err", err)
			} else {
				slog.Debug("要求されたネットワークインターフェースの情報", "reqNic", string(jsonBytes2))
			}

			// netplanで静的IPアドレスを設定する場合のために、IPアドレス情報もサーバーに保存しておく
			if ipnet != nil && vnet.Spec.IpNetworkId != nil {
				// DEBUG
				jsonBytes3, err := json.MarshalIndent(*ipnet, "", "  ")
				if err != nil {
					slog.Error("failed to marshal IP network", "err", err)
				} else {
					slog.Debug("IPネットワークの情報", "ipnet", string(jsonBytes3))
				}

				if ipnet.Netmasklen != nil {
					ni.Netmasklen = util.IntPtrInt(*ipnet.Netmasklen)
				}
				if ipnet.Netmask != nil {
					ni.Netmask = util.StringPtr(*ipnet.Netmask)
				}
				// ルートとネームサーバーの情報も保存しておく
				if ipnet.Gateway != nil {
					ni.IpGateway = util.StringPtr(*ipnet.Gateway)
				}
				if vnet.Spec.IpNetworkId != nil {
					ni.IpNetworkId = util.StringPtr(*vnet.Spec.IpNetworkId)
				} else {
					ni.IpNetworkId = util.StringPtr(ni.Networkid)
				}
			}

			appendVPNRouteIfEnabled(&ni, &vnet)
			(*serverConfig.Spec.NetworkInterface)[i] = ni
		}
		// ループの終わり
	}

	// マニフェスト指定の有無に関わらず、マネジメント専用ネットワーク(mgmt)用NICを強制的に追加する(issue #696)
	if err := m.attachManagementNetworkInterface(&serverConfig, &virtSpec); err != nil {
		slog.Error("attachManagementNetworkInterface()", "err", err)
		return "", err
	}

	// サーバーのネットワーク情報を更新
	serverPatch := serverConfig
	serverPatch.Status = nil
	err = m.Db.UpdateServer(api.ServerID(serverConfig), serverPatch)
	if err != nil {
		slog.Error("UpdateServer()", "err", err)
		return "", err
	}

	slog.Debug("ブートディスクの作成")
	bootVolDefined, err := m.CreateNewVolumeWithWait(bootVol)
	if err != nil {
		slog.Error("CreateNewVolumeWithWait()", "err", err)
		return "", err
	}

	slog.Debug("ブートボリュームのIDをサーバーの構成データに設定", "temp var volume id", api.VolumeID(bootVolDefined))
	serverConfig.Spec.BootVolume = &bootVolDefined
	serverPatch = serverConfig
	serverPatch.Status = nil
	err = m.Db.UpdateServer(api.ServerID(serverConfig), serverPatch)
	if err != nil {
		slog.Error("UpdateServer()", "err", err)
		return "", err
	}
	slog.Debug("ブートボリュームのIDをサーバーの構成データに設定完了", "server boot volume", serverConfig.Spec.BootVolume)

	// ブートボリュームをマウントして、ホスト名、netplanを設定する
	slog.Debug("ブートボリュームをマウントして、ホスト名、netplanを設定する")
	imageModule, err := resolveServerImageModule(m, bootVol)
	if err != nil {
		slog.Error("resolveServerImageModule()", "err", err)
		return "", err
	}
	if err := imageModule.SetupBootVolume(serverConfig); err != nil {
		slog.Error("SetupBootVolume()", "module", imageModule.Key(), "err", err)
		return "", err
	}

	// データボリュームの作成
	slog.Debug("データボリュームの生成")
	if serverConfig.Spec.Storage != nil {
		serverID := api.ServerID(serverConfig)
		for i, disk := range *serverConfig.Spec.Storage {
			disk.ApiVersion = "v1"
			disk.Kind = "Volume"
			requestedName := strings.TrimSpace(disk.Metadata.Name)

			if shouldResolvePreCreatedStorageVolume(disk) {
				diskVol, err := m.findPreCreatedStorageVolume(disk)
				if err != nil {
					slog.Error("findPreCreatedStorageVolume()", "err", err, "disk index", i)
					return "", err
				}
				if diskVol != nil {
					slog.Debug("既存ボリュームを使用", "disk index", i, "volume id", api.VolumeID(*diskVol))

					slog.Debug("既存ボリュームの情報取得成功", "disk index", i, "volume id", api.VolumeID(*diskVol), "path", diskVol.Spec.Path, "status", diskVol.Status.Status)
					(*serverConfig.Spec.Storage)[i] = *diskVol
					slog.Debug("既存ボリュームの情報設定成功", "disk index", i, "volume id", api.VolumeID(*diskVol), "disk", disk)
					continue
				}
			}

			disk, err = normalizeNewStorageVolumeRequest(disk, i)
			if err != nil {
				return "", err
			}

			if requestedName != "" {
				disk.Metadata.Name = serverScopedStorageName(disk.Metadata.Name, serverID)
			}

			slog.Debug("データボリュームを作成", "disk index", i, "type", util.OrDefault(disk.Spec.Type, ""))
			assignNodeNameIfUnset(&disk.Metadata, assignedNodeName)
			diskVol, err := m.CreateNewVolumeWithWait(disk)
			if err != nil {
				slog.Error("CreateNewVolumeWithWait()", "err", err)
				return "", err
			}
			(*serverConfig.Spec.Storage)[i] = diskVol
			slog.Debug("データボリューム 作成成功", "disk index", i, "volume id", api.VolumeID(diskVol))
		}
	}

	slog.Debug("データボリュームの情報確認2", "server Id", api.ServerID(serverConfig))
	logServerConfig := serverConfig
	if serverConfig.Spec.Auth != nil {
		logAuth := *serverConfig.Spec.Auth
		logAuth.RootPassword = nil
		logServerConfig.Spec.Auth = &logAuth
	}
	data3, err := json.MarshalIndent(logServerConfig, "", "  ")
	if err != nil {
		slog.Error("json.MarshalIndent()", "err", err)
	} else {
		slog.Debug("サーバー情報(serverConfig)", "serverConfig", string(data3))
	}

	// データボリュームのIDをサーバーに設定
	serverPatch = serverConfig
	serverPatch.Status = nil
	err = m.Db.UpdateServer(api.ServerID(serverConfig), serverPatch)
	if err != nil {
		slog.Error("UpdateServer()", "err", err)
		return "", err
	}

	slog.Debug("ハイパーバイザーのリソース確保")
	//var virtSpec virt.ServerSpec
	virtSpec.UUID = *serverConfig.Metadata.Uuid
	if strings.TrimSpace(serverConfig.Metadata.Name) != "" {
		virtSpec.Name = strings.TrimSpace(serverConfig.Metadata.Name) + "-" + api.ServerID(serverConfig) // VMを一意に識別する
	} else {
		virtSpec.Name = "vm-" + api.ServerID(serverConfig)
	}
	// サーバーのVM名前をセットし、今後の操作のためにDBを更新する必要がある
	serverConfig.Metadata.InstanceName = util.StringPtr(virtSpec.Name)

	// CPUとメモリの設定
	slog.Debug("割り当てるCPU数とメモリ量を設定")
	if serverConfig.Spec.Cpu != nil {
		virtSpec.CountVCPU = uint(*serverConfig.Spec.Cpu)
	} else {
		virtSpec.CountVCPU = 2 // デフォルト2
	}

	if serverConfig.Spec.Memory != nil {
		mem := uint(*serverConfig.Spec.Memory) * 1024 //MiB
		virtSpec.RAM = mem
	} else {
		mem := uint(2048 * 1024) // MiB デフォルト2048MB
		virtSpec.RAM = mem
	}
	virtSpec.Machine = "pc-q35-4.2"

	slog.Debug("ボリュームの設定が無いときはqcow2をデフォルトとする1")
	if bootVolDefined.Spec.Type == nil {
		bootVolDefined.Spec.Type = util.StringPtr("qcow2")
	}
	slog.Debug("ボリュームの設定が無いときはqcow2をデフォルトとする2", "boot volume ptr", bootVolDefined)

	path := "/var/lib/marmot/isos/" + api.ServerID(serverConfig)

	// VM 起動に成功するまでの失敗では、生成済みの cloud-init ISO を残さない。
	keepCloudInitISO := false
	defer func() {
		if keepCloudInitISO {
			return
		}
		if cleanupErr := RemoveServerCloudInitISO(api.ServerID(serverConfig)); cleanupErr != nil {
			slog.Warn("RemoveServerCloudInitISO() after failed server creation", "serverId", api.ServerID(serverConfig), "err", cleanupErr)
		}
	}()

	password, sshKey, usernames, err := cloudInitAuthInputs(serverConfig.Spec.Auth)
	if err != nil {
		slog.Error("公開鍵の取得に失敗", "err", err)
		return "", err
	}

	isoPath, err := imageModule.GenerateCloudInitISO(path, password, sshKey, usernames, serverConfig.Spec.Ansible, api.ServerID(serverConfig), serverConfig.Metadata.Name, serverNetworkInterfaces(serverConfig))
	if err != nil {
		slog.Error("GenerateCloudInitISO()", "module", imageModule.Key(), "err", err)
		return "", err
	}

	switch {
	case *bootVolDefined.Spec.Type == "qcow2":
		if bootVolDefined.Spec.Path == nil || strings.TrimSpace(*bootVolDefined.Spec.Path) == "" {
			return "", fmt.Errorf("boot volume path is required for qcow2")
		}
		virtSpec.DiskSpecs = []virt.DiskSpec{
			{
				Dev:  "vda",
				Src:  *bootVolDefined.Spec.Path,
				Bus:  3,
				Type: *bootVolDefined.Spec.Type,
			},
			{
				Dev:  "sr0",   // CDドライブ
				Src:  isoPath, // ISO ファイルパス
				Bus:  5,       // PCI バス 5
				Type: "iso",   // タイプは iso
			},
		}
	case *bootVolDefined.Spec.Type == "lvm":
		// ＊＊＊　パスは createNewVolume で設定されるべき　＊＊＊
		if bootVolDefined.Spec.VolumeGroup == nil || strings.TrimSpace(*bootVolDefined.Spec.VolumeGroup) == "" {
			return "", fmt.Errorf("boot volume volumeGroup is required for lvm")
		}
		if bootVolDefined.Spec.LogicalVolume == nil || strings.TrimSpace(*bootVolDefined.Spec.LogicalVolume) == "" {
			return "", fmt.Errorf("boot volume logicalVolume is required for lvm")
		}
		lvPath := fmt.Sprintf("/dev/%s/%s", *bootVolDefined.Spec.VolumeGroup, *bootVolDefined.Spec.LogicalVolume)
		virtSpec.DiskSpecs = []virt.DiskSpec{
			{
				Dev:  "vda",
				Src:  lvPath,
				Bus:  3,
				Type: "raw",
			},
			{
				Dev:  "sr0",   // CDドライブ
				Src:  isoPath, // ISO ファイルパス
				Bus:  5,       // PCI バス 5
				Type: "iso",   // タイプは iso
			},
		}
	default:
		slog.Error("CreateServer()", "unsupported volume type", *bootVolDefined.Spec.Type)
		return "", fmt.Errorf("unsupported volume type: %s", *bootVolDefined.Spec.Type)
	}

	// データディスクの設定
	if serverConfig.Spec.Storage != nil {
		for i, disk := range *serverConfig.Spec.Storage {
			if disk.Spec.Kind == nil {
				disk.Spec.Kind = util.StringPtr("data")
			}
			if disk.Spec.Type == nil {
				disk.Spec.Type = util.StringPtr("qcow2")
			}
			switch {
			case *disk.Spec.Type == "qcow2":
				if disk.Spec.Path == nil || strings.TrimSpace(*disk.Spec.Path) == "" {
					return "", fmt.Errorf("storage[%d] path is required for qcow2", i)
				}
				ds := virt.DiskSpec{
					Dev:  fmt.Sprintf("vd%c", 'b'+i),
					Src:  *disk.Spec.Path,
					Bus:  uint(11 + i),
					Type: "qcow2",
				}
				virtSpec.DiskSpecs = append(virtSpec.DiskSpecs, ds)
			case *disk.Spec.Type == "lvm":
				ds := virt.DiskSpec{Dev: fmt.Sprintf("vd%c", 'b'+i), Bus: uint(11 + i)}
				isISCSIDataDisk := disk.Spec.Iscsi != nil && *disk.Spec.Iscsi
				if isISCSIDataDisk {
					targetName, host, port, initiator, err := m.resolveISCSIDiskAttachment(assignedNodeName, disk)
					if err != nil {
						return "", err
					}
					ds.Type = "iscsi"
					ds.ISCSITarget = targetName
					ds.ISCSIHost = host
					ds.ISCSIPort = port
					ds.ISCSIInitiator = initiator
				} else {
					if disk.Spec.Path == nil || strings.TrimSpace(*disk.Spec.Path) == "" {
						return "", fmt.Errorf("storage[%d] path is required for lvm", i)
					}
					ds.Src = *disk.Spec.Path
					ds.Type = "raw"
				}
				virtSpec.DiskSpecs = append(virtSpec.DiskSpecs, ds)
			case *disk.Spec.Type == "ceph":
				ds, err := buildCephDiskSpec(disk, api.ServerID(serverConfig), fmt.Sprintf("vd%c", 'b'+i), uint(11+i))
				if err != nil {
					return "", err
				}
				virtSpec.DiskSpecs = append(virtSpec.DiskSpecs, ds)
			}
		}
	}

	//channelFile := "org.qemu.guest_agent.0"
	//channelPath, err := util.CreateChannelDir(virtSpec.UUID)

	virtSpec.ChannelSpecs = []virt.ChannelSpec{
		//{"unix", channelPath + "/" + channelFile, channelFile, "channel0", 1},
		{Type: "spicevmc", Path: "", Name: "com.redhat.spice.0", Alias: "channel1", Port: 2},
	}
	virtSpec.Clocks = []virt.ClockSpec{
		{Name: "rtc", TickPolicy: "catchup", Present: ""},
		{Name: "pit", TickPolicy: "delay", Present: ""},
		{Name: "hpet", TickPolicy: "", Present: "no"},
	}

	// イメージのOSメタデータを取得してvirtSpecに設定
	if bootVol.Spec.OsVariant != nil {
		img, imgErr := resolveImageTemplateByVolumeNode(m, bootVol)
		if imgErr == nil {
			if img.Spec.OsName != nil {
				virtSpec.OsName = *img.Spec.OsName
			}
			if img.Spec.OsVersion != nil {
				virtSpec.OsVersion = *img.Spec.OsVersion
			}
		}
	}

	// Windows系VMの場合、SPICEのListenアドレスをノードの実アドレスに変更し、
	// 接続用パスワードをVM生成の都度ランダム生成して設定する(docs/MEMO-windows-vm-support.md Phase1決定事項)。
	if virtSpec.OsName == "windows" {
		spiceAddr, addrErr := resolveSpiceListenAddress(CurrentConfig())
		if addrErr != nil {
			slog.Error("resolveSpiceListenAddress()", "err", addrErr)
			return "", addrErr
		}
		virtSpec.SpiceListenAddress = spiceAddr
		spicePasswd, passwdErr := generateSpicePasswd()
		if passwdErr != nil {
			slog.Error("generateSpicePasswd()", "err", passwdErr)
			return "", passwdErr
		}
		virtSpec.SpicePasswd = spicePasswd
	}

	// VM 起動直前に、依存ネットワーク実体とオーバーレイブリッジを再確認する。
	// ネットワークコントローラーとのタイミング競合や host 再起動後の実体欠落に備える。
	if err := m.ensureServerNetworkDependencies(serverConfig); err != nil {
		slog.Error("ensureServerNetworkDependencies()", "err", err)
		return "", err
	}

	dom := virt.CreateDomainXML(virtSpec)
	xml, err := dom.Marshal()
	slog.Debug("Generated libvirt XML", "xmlBytes", len(xml))

	l, err := virt.NewLibVirtEp("qemu:///system")
	if err != nil {
		slog.Error("NewLibVirtEp()", "err", err)
		return "", err
	}
	defer l.Close()

	cephSecretPrepared := false
	if hasCephStorage(serverConfig.Spec.Storage) {
		if err := prepareCephSecretForServer(l, api.ServerID(serverConfig)); err != nil {
			slog.Error("prepareCephSecretForServer()", "err", err)
			return "", err
		}
		cephSecretPrepared = true
	}

	slog.Debug("仮想マシンの定義と起動")

	consolePath, err := l.DefineAndStartVM(*dom)
	if err != nil && isLibvirtNetworkNotFoundError(err) {
		slog.Warn("network source failed; retrying with bridge fallback", "err", err)
		fallbackApplied := false
		for i := range virtSpec.NetSpecs {
			ns := &virtSpec.NetSpecs[i]
			if strings.TrimSpace(ns.Network) == "" {
				continue
			}
			vnet, lookupErr := m.Db.GetVirtualNetworkByName(ns.Network)
			if lookupErr != nil {
				slog.Warn("bridge fallback skipped: virtual network lookup failed", "network", ns.Network, "err", lookupErr)
				continue
			}
			if vnet.Spec.BridgeName == nil || strings.TrimSpace(*vnet.Spec.BridgeName) == "" {
				continue
			}
			ns.Bridge = strings.TrimSpace(*vnet.Spec.BridgeName)
			ns.Network = ""
			if ns.InterfaceID == "" && shouldAttachOVSInterfaceID(vnet, ns.Bridge) {
				ns.InterfaceID = ns.PortID
			}
			fallbackApplied = true
		}
		if fallbackApplied {
			dom = virt.CreateDomainXML(virtSpec)
			if xml2, marshalErr := dom.Marshal(); marshalErr == nil {
				slog.Debug("Generated libvirt XML (fallback)", "xml", string(xml2))
			}
			consolePath, err = l.DefineAndStartVM(*dom)
		}
	}
	if err != nil && isLibvirtBridgeDeviceMissingError(err) {
		slog.Warn("bridge device not ready; retrying after ensuring server network dependencies", "err", err)
		if ensureErr := m.ensureServerNetworkDependencies(serverConfig); ensureErr != nil {
			slog.Error("ensureServerNetworkDependencies() on retry", "err", ensureErr)
		} else {
			consolePath, err = l.DefineAndStartVM(*dom)
		}
	}
	if err != nil {
		if errors.Is(err, virt.ErrVMStarted) {
			// VM は稼働中のため、接続済みの cloud-init ISO は削除しない。
			keepCloudInitISO = true
			slog.Error("DefineAndStartVM() post-start processing", "err", err)
			return "", err
		}
		if cephSecretPrepared {
			if cleanupErr := removeCephSecretForServer(l, api.ServerID(serverConfig)); cleanupErr != nil {
				slog.Warn("removeCephSecretForServer() after failed DefineAndStartVM", "err", cleanupErr)
			}
		}
		slog.Error("DefineAndStartVM()", "err", err) // ここで No such file or directory エラーになる
		return "", err
	}

	keepCloudInitISO = true

	serverPatch = serverConfig
	serverPatch.Status = &api.Status{Console: util.StringPtr(consolePath)}
	err = m.Db.UpdateServer(api.ServerID(serverConfig), serverPatch)
	if err != nil {
		slog.Error("UpdateServer()", "err", err)
		return "", err
	}
	applied, err := m.Db.UpdateServerStatusIfCodeWithConsole(id, provisioningStatus, db.SERVER_RUNNING, "", consolePath)
	if err != nil {
		return "", fmt.Errorf("complete server provisioning status: %w", err)
	}
	if !applied {
		return "", fmt.Errorf("server %s status changed during provisioning", id)
	}

	return id, nil
}

func validateServerAuthSpec(auth *api.Auth) error {
	if auth == nil {
		return nil
	}
	if auth.User != nil && auth.Users != nil && len(*auth.Users) > 0 {
		return fmt.Errorf("spec.auth.user and spec.auth.users cannot be used together")
	}
	if auth.User != nil && strings.TrimSpace(*auth.User) == "" {
		return fmt.Errorf("spec.auth.user must not be empty")
	}
	if auth.Users != nil {
		for _, username := range *auth.Users {
			if strings.TrimSpace(username) == "" {
				return fmt.Errorf("spec.auth.users must not contain empty values")
			}
		}
	}
	return nil
}

func serverNetworkInterfaces(server api.Server) []api.NetworkInterface {
	if server.Spec.NetworkInterface == nil {
		return nil
	}
	return *server.Spec.NetworkInterface
}

func cloudInitAuthInputs(auth *api.Auth) (string, string, []string, error) {
	if auth == nil {
		return "", "", nil, nil
	}

	var password string
	var sshKey string
	var usernames []string

	if auth.RootPassword != nil {
		password = *auth.RootPassword
	}
	if auth.User != nil {
		usernames = append(usernames, *auth.User)
	}
	if auth.Users != nil {
		usernames = append(usernames, (*auth.Users)...)
	}
	if auth.Url != nil {
		keys, err := FetchPublicKeys(*auth.Url)
		if err != nil {
			return "", "", nil, err
		}
		sshKey = strings.Join(keys, "\n")
	} else if auth.PublicKey != nil {
		sshKey = *auth.PublicKey
	}

	if auth.RootPassword != nil && !containsUsername(usernames, "root") {
		usernames = append(usernames, "root")
	}

	return password, sshKey, usernames, nil
}

func containsUsername(usernames []string, expected string) bool {
	for _, username := range usernames {
		if strings.TrimSpace(username) == expected {
			return true
		}
	}
	return false
}

func appendVPNRouteIfEnabled(nic *api.NetworkInterface, vnet *api.VirtualNetwork) {
	if nic == nil || vnet == nil || vnet.Spec.VpnAccess == nil || !*vnet.Spec.VpnAccess {
		return
	}
	if vnet.Spec.IPNetworkAddress == nil || strings.TrimSpace(*vnet.Spec.IPNetworkAddress) == "" {
		slog.Warn("vpnAccess is enabled but iPNetworkAddress is empty", "network", vnet.Metadata.Name)
		return
	}

	vpnGW, err := firstHostAddressFromCIDR(*vnet.Spec.IPNetworkAddress)
	if err != nil {
		slog.Warn("failed to derive VPN gateway address from iPNetworkAddress", "network", vnet.Metadata.Name, "cidr", *vnet.Spec.IPNetworkAddress, "err", err)
		return
	}

	to := "10.8.0.0/24"
	if hasRoute(nic.Routes, to, vpnGW) {
		return
	}
	entry := api.Route{To: util.StringPtr(to), Via: util.StringPtr(vpnGW)}
	if nic.Routes == nil {
		nic.Routes = &[]api.Route{entry}
		return
	}
	routes := append(*nic.Routes, entry)
	nic.Routes = &routes
}

func hasRoute(routes *[]api.Route, to string, via string) bool {
	if routes == nil {
		return false
	}
	for _, r := range *routes {
		if r.To == nil || r.Via == nil {
			continue
		}
		if strings.TrimSpace(*r.To) == strings.TrimSpace(to) && strings.TrimSpace(*r.Via) == strings.TrimSpace(via) {
			return true
		}
	}
	return false
}

func firstHostAddressFromCIDR(cidr string) (string, error) {
	trimmed := strings.TrimSpace(cidr)
	if trimmed == "" {
		return "", fmt.Errorf("cidr is empty")
	}
	ip, ipNet, err := net.ParseCIDR(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid cidr %q: %w", trimmed, err)
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return "", fmt.Errorf("cidr %q is not an IPv4 network", trimmed)
	}
	networkIP := ipNet.IP.To4()
	if networkIP == nil {
		return "", fmt.Errorf("cidr %q is not an IPv4 network", trimmed)
	}
	n := binary.BigEndian.Uint32(networkIP)
	host := make(net.IP, net.IPv4len)
	binary.BigEndian.PutUint32(host, n+1)
	if !ipNet.Contains(host) {
		return "", fmt.Errorf("cidr %q has no usable first host", trimmed)
	}
	return host.String(), nil
}

// defaultNameserversFromConfig は marmotd 設定から DNS アドレスを構築する。
// 第一 nameserver に dns_listen_addr の IP、第二 nameserver に dns_upstream の IP を使用する。
// どちらも未設定・到達不能のときは nil を返す（netplan への書き出しをスキップさせる）。
func defaultNameserversFromConfig() *api.Nameservers {
	cfg := CurrentConfig()
	var addrs []string

	if shouldUsePublicFallbackNameserver(cfg.DNSListenAddr) {
		addrs = appendUniqueAddress(addrs, "8.8.8.8")
	} else if primary := util.NameserverForDNSListenAddr(cfg.DNSListenAddr); primary != "" {
		addrs = appendUniqueAddress(addrs, primary)
	}

	if upstream := util.NameserverForDNSListenAddr(cfg.DNSUpstream); upstream != "" {
		addrs = appendUniqueAddress(addrs, upstream)
	}
	if len(addrs) == 0 {
		return nil
	}
	return &api.Nameservers{Addresses: &addrs}
}

func defaultNameserversForNetwork(networkName string) *api.Nameservers {
	if strings.TrimSpace(networkName) == ManagementNetworkName {
		return managementNetworkNameserversFromConfig()
	}
	return defaultNameserversFromConfig()
}

func shouldUsePublicFallbackNameserver(dnsListenAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(dnsListenAddr))
	if err != nil {
		return false
	}
	host = strings.TrimSpace(strings.Trim(host, "[]"))
	return host == "0.0.0.0" || host == "127.0.0.1"
}

func appendUniqueAddress(addrs []string, addr string) []string {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return addrs
	}
	for _, existing := range addrs {
		if existing == trimmed {
			return addrs
		}
	}
	return append(addrs, trimmed)
}

func isIPAMUnmanagedNetwork(name string) bool {
	switch strings.TrimSpace(name) {
	case "default":
		return true
	default:
		return false
	}
}

func isHostBridgeNetwork(name string) bool {
	return strings.TrimSpace(name) == "host-bridge"
}

func hostBridgeNameserversFromConfig() *api.Nameservers {
	cfg := CurrentConfig()
	if cfg.HostBridgeDefault == nil {
		return nil
	}

	addrs := trimNonEmptyStrings(cfg.HostBridgeDefault.Nameservers.Addresses)
	search := trimNonEmptyStrings(cfg.HostBridgeDefault.Nameservers.Search)
	if len(addrs) == 0 && len(search) == 0 {
		return nil
	}

	ns := &api.Nameservers{}
	if len(addrs) > 0 {
		ns.Addresses = &addrs
	}
	if len(search) > 0 {
		ns.Search = &search
	}
	return ns
}

func hostBridgeRoutesFromConfig() *[]api.Route {
	cfg := CurrentConfig()
	if cfg.HostBridgeDefault == nil || len(cfg.HostBridgeDefault.Routes) == 0 {
		return nil
	}

	routes := make([]api.Route, 0, len(cfg.HostBridgeDefault.Routes))
	for _, route := range cfg.HostBridgeDefault.Routes {
		to := strings.TrimSpace(route.To)
		via := strings.TrimSpace(route.Via)
		if to == "" || via == "" {
			continue
		}
		routes = append(routes, api.Route{To: util.StringPtr(to), Via: util.StringPtr(via)})
	}
	if len(routes) == 0 {
		return nil
	}
	return &routes
}

func applyHostBridgeDefaultsFromConfig(ni *api.NetworkInterface) {
	if ni == nil {
		return
	}

	cfg := CurrentConfig()
	if ni.Netmasklen == nil && cfg.HostBridgeDefault != nil && cfg.HostBridgeDefault.Netmasklen > 0 {
		ni.Netmasklen = util.IntPtrInt(cfg.HostBridgeDefault.Netmasklen)
	}
	if ni.Routes == nil {
		ni.Routes = hostBridgeRoutesFromConfig()
	}
	if ni.Nameservers == nil {
		ni.Nameservers = hostBridgeNameserversFromConfig()
	}
}

func (m *Marmot) ensureHostBridgeIPNetwork(vnet *api.VirtualNetwork) (*api.IPNetwork, error) {
	if vnet == nil {
		return nil, fmt.Errorf("host-bridge virtual network is nil")
	}

	vnetID := api.VirtualNetworkID(*vnet)
	cfg := CurrentConfig()
	configComplete := strings.TrimSpace(cfg.HostBridgeIPNetAddr) != "" && strings.TrimSpace(cfg.HostBridgeIPAddrStart) != "" && strings.TrimSpace(cfg.HostBridgeIPAddrEnd) != ""
	ipNetSpec := &api.IPNetwork{
		AddressMaskLen: util.StringPtr(cfg.HostBridgeIPNetAddr),
		StartAddress:   util.StringPtr(cfg.HostBridgeIPAddrStart),
		EndAddress:     util.StringPtr(cfg.HostBridgeIPAddrEnd),
		Nameservers:    hostBridgeNameserversFromConfig(),
		Routes:         hostBridgeRoutesFromConfig(),
	}
	if vnet.Spec.IpNetworkId != nil && strings.TrimSpace(*vnet.Spec.IpNetworkId) != "" {
		ipnetID := strings.TrimSpace(*vnet.Spec.IpNetworkId)
		if !configComplete {
			return m.Db.GetIpNetworkById(vnetID, ipnetID)
		}
		ipnet, err := m.Db.ReconcileHostBridgeIPNetwork(vnetID, ipnetID, ipNetSpec)
		if err != nil {
			var inUse *db.IPNetworkInUseError
			if errors.As(err, &inUse) {
				if statusErr := m.markHostBridgeAllocationErrors(vnetID, ipnetID, inUse); statusErr != nil {
					slog.Error("failed to report host-bridge allocation owners", "networkId", vnetID, "ipNetworkId", ipnetID, "err", statusErr)
					return nil, errors.Join(err, statusErr)
				}
			}
			slog.Error("host-bridge IPAM reconciliation failed", "networkId", vnetID, "ipNetworkId", ipnetID, "err", err)
			return nil, fmt.Errorf("failed to reconcile host-bridge ip network: %w", err)
		}
		return ipnet, nil
	}

	if !configComplete {
		return nil, fmt.Errorf("host-bridge IPAM config is incomplete in marmotd.json")
	}

	ipNetID, err := m.Db.InitializeHostBridgeIPNetwork(vnetID, ipNetSpec)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize host-bridge ip network: %w", err)
	}
	vnet.Spec.IpNetworkId = util.StringPtr(ipNetID)
	return m.ensureHostBridgeIPNetwork(vnet)
}

func (m *Marmot) markHostBridgeAllocationErrors(vnetID, ipnetID string, inUse *db.IPNetworkInUseError) error {
	servers, err := m.Db.GetServers()
	if err != nil {
		return fmt.Errorf("list servers for host-bridge allocation errors: %w", err)
	}
	var updateErrors []error
	reported := make(map[string]bool)
	for _, allocation := range inUse.Allocations {
		owner := strings.TrimSpace(util.OrDefault(allocation.HostId, ""))
		matched := false
		for _, server := range servers {
			if owner == "" || server.Metadata.Name != owner || server.Spec.NetworkInterface == nil {
				continue
			}
			for _, nic := range *server.Spec.NetworkInterface {
				address := strings.TrimSpace(util.OrDefault(nic.Address, ""))
				if !isHostBridgeNetwork(nic.Networkname) ||
					(nic.Networkid != "" && nic.Networkid != vnetID) ||
					(nic.IpNetworkId != nil && *nic.IpNetworkId != ipnetID) ||
					(address != "" && address != strings.TrimSpace(allocation.IpAddress)) {
					continue
				}
				matched = true
				id := api.ServerID(server)
				if reported[id] {
					break
				}
				reported[id] = true
				message := fmt.Sprintf("host-bridge IPAM configuration changed; IP %s remains allocated to this server; release existing allocations before changing the pool", allocation.IpAddress)
				for attempt := 0; attempt < 5; attempt++ {
					if server.Status == nil || server.Status.StatusCode == db.SERVER_DELETING {
						updateErrors = append(updateErrors, fmt.Errorf("cannot mark server %s as error in its current state", id))
						break
					}
					applied, updateErr := m.Db.UpdateServerStatusIfCode(id, server.Status.StatusCode, db.SERVER_ERROR, message)
					if updateErr != nil {
						updateErrors = append(updateErrors, fmt.Errorf("mark server %s as error: %w", id, updateErr))
						break
					}
					if applied {
						slog.Error("host-bridge IPAM configuration conflicts with allocated server IP", "serverId", id, "server", owner, "ip", allocation.IpAddress, "networkId", vnetID, "ipNetworkId", ipnetID)
						break
					}
					server, updateErr = m.Db.GetServerById(id)
					if updateErr != nil {
						updateErrors = append(updateErrors, fmt.Errorf("reload server %s: %w", id, updateErr))
						break
					}
					if server.Metadata.Name != owner {
						updateErrors = append(updateErrors, fmt.Errorf("server %s changed ownership while marking allocation error", id))
						break
					}
					if attempt == 4 {
						updateErrors = append(updateErrors, fmt.Errorf("server %s changed while marking host-bridge allocation error", id))
					}
				}
				break
			}
		}
		if !matched {
			slog.Error("host-bridge IPAM configuration conflicts with non-server or unidentified allocation", "owner", owner, "ip", allocation.IpAddress, "networkId", vnetID, "ipNetworkId", ipnetID)
		}
	}
	return errors.Join(updateErrors...)
}

func (m *Marmot) lookupIPAllocationOwner(vnetID, ipNetID, ip string) (string, error) {
	allocatedIPs, err := m.Db.GetAllocatedIPs(vnetID, ipNetID)
	if err != nil {
		return "", err
	}
	for _, rec := range allocatedIPs {
		if strings.TrimSpace(rec.IpAddress) != strings.TrimSpace(ip) {
			continue
		}
		if rec.HostId == nil {
			return "", nil
		}
		return strings.TrimSpace(*rec.HostId), nil
	}
	return "", nil
}

func (m *Marmot) serverExistsByName(name string) (bool, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return false, nil
	}
	servers, err := m.Db.GetServers()
	if err != nil {
		return false, err
	}
	for _, srv := range servers {
		if strings.TrimSpace(srv.Metadata.Name) == trimmed {
			return true, nil
		}
	}
	return false, nil
}

func isLibvirtNetworkNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "network not found") || strings.Contains(msg, "no network with matching name")
}

func isLibvirtBridgeDeviceMissingError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "cannot get interface mtu") || strings.Contains(msg, "no such device")
}

func isOVSBridge(bridgeName string) bool {
	return util.IsOVSBridge(bridgeName)
}

func shouldAttachOVSInterfaceID(vnet api.VirtualNetwork, bridgeName string) bool {
	if isManagedOverlayNetwork(vnet) {
		return true
	}
	return isOVSBridge(bridgeName)
}

func isManagedOverlayNetwork(vnet api.VirtualNetwork) bool {
	if vnet.Spec.OverlayMode == nil {
		return false
	}
	mode := strings.TrimSpace(string(*vnet.Spec.OverlayMode))
	return strings.EqualFold(mode, string(api.Geneve))
}

// overlayGuestMTU は、Geneve オーバーレイのネットワークへ接続する NIC に設定する MTU を返す。
// overlay_mtu が未設定、またはオーバーレイでないネットワークの場合は 0（<mtu> を出力しない）。
func overlayGuestMTU(vnet api.VirtualNetwork) uint {
	if !isManagedOverlayNetwork(vnet) {
		return 0
	}
	mtu := CurrentConfig().OverlayMTU
	if mtu <= 0 {
		return 0
	}
	return uint(mtu)
}

func (m *Marmot) ensureServerNetworkDependencies(serverConfig api.Server) error {
	if err := m.ensureServerLibvirtNetworks(serverConfig); err != nil {
		return err
	}
	if err := m.ensureOverlayBridgesForServer(serverConfig); err != nil {
		return err
	}
	return nil
}

func (m *Marmot) ensureServerLibvirtNetworks(serverConfig api.Server) error {
	if serverConfig.Spec.NetworkInterface == nil {
		return nil
	}

	for _, nic := range *serverConfig.Spec.NetworkInterface {
		networkName := strings.TrimSpace(nic.Networkname)
		if networkName == "" {
			continue
		}

		vnet, err := m.Db.GetVirtualNetworkByName(networkName)
		if err != nil {
			return fmt.Errorf("failed to lookup virtual network %s: %w", networkName, err)
		}

		libvirtNet, found, err := m.Virt.GetVirtualNetworkByName(vnet.Metadata.Name)
		if err != nil {
			return fmt.Errorf("failed to lookup libvirt network %s: %w", vnet.Metadata.Name, err)
		}

		if !found {
			xml, xmlErr := virt.CreateVirtualNetworkXML(vnet)
			if xmlErr != nil {
				return fmt.Errorf("failed to build virtual network XML for %s: %w", vnet.Metadata.Name, xmlErr)
			}
			if startErr := m.Virt.DefineAndStartVirtualNetwork(*xml); startErr != nil {
				return fmt.Errorf("failed to define/start virtual network %s: %w", vnet.Metadata.Name, startErr)
			}
			continue
		}

		active, activeErr := libvirtNet.IsActive()
		if activeErr != nil {
			_ = libvirtNet.Free()
			return fmt.Errorf("failed to check libvirt network state %s: %w", vnet.Metadata.Name, activeErr)
		}

		if !active {
			if createErr := libvirtNet.Create(); createErr != nil {
				_ = libvirtNet.Free()
				return fmt.Errorf("failed to start libvirt network %s: %w", vnet.Metadata.Name, createErr)
			}
		}

		if autostartErr := libvirtNet.SetAutostart(true); autostartErr != nil {
			slog.Warn("failed to set network autostart", "network", vnet.Metadata.Name, "err", autostartErr)
		}
		_ = libvirtNet.Free()
	}

	return nil
}

func (m *Marmot) ensureOverlayBridgesForServer(serverConfig api.Server) error {
	if serverConfig.Spec.NetworkInterface == nil {
		return nil
	}

	fabric := networkfabric.NewOVNFabric()
	for _, nic := range *serverConfig.Spec.NetworkInterface {
		networkName := strings.TrimSpace(nic.Networkname)
		if networkName == "" {
			continue
		}

		vnet, err := m.Db.GetVirtualNetworkByName(networkName)
		if err != nil {
			return fmt.Errorf("failed to lookup virtual network %s: %w", networkName, err)
		}
		if !isManagedOverlayNetwork(vnet) {
			continue
		}
		if vnet.Spec.BridgeName == nil || strings.TrimSpace(*vnet.Spec.BridgeName) == "" {
			return fmt.Errorf("overlay network %s has no bridgeName", networkName)
		}

		if err := fabric.EnsureBridge(&vnet); err != nil {
			return fmt.Errorf("failed to ensure bridge for network %s: %w", networkName, err)
		}
	}

	return nil
}

// サーバーの停止 コントローラーから呼び出される
func (m *Marmot) StopServerManage(id string) error {
	slog.Debug("===StopServerManage() is called===", "id", id)
	sv, err := m.Db.GetServerById(id)
	if err != nil {
		slog.Error("GetServerById()", "err", err)
		return err
	}

	if sv.Metadata.InstanceName == nil {
		return fmt.Errorf("server %s has no instance name, cannot stop", id)
	}
	if sv.Status == nil || sv.Status.StatusCode == db.SERVER_ERROR || sv.Status.StatusCode == db.SERVER_DELETING {
		return fmt.Errorf("server %s cannot be stopped in its current state", id)
	}
	if sv.Status.StatusCode == db.SERVER_UNKNOWN {
		return fmt.Errorf("server %s is UNKNOWN, skip stop until the assigned node is Active again", id)
	}
	observedStatus := sv.Status.StatusCode

	l, err := virt.NewLibVirtEp("qemu:///system")
	if err != nil {
		slog.Error("NewLibVirtEp()", "err", err)
		return err
	}
	defer l.Close()

	if err = l.StopDomain(*sv.Metadata.InstanceName); err != nil {
		slog.Error("StopDomain()", "err", err)
		return err
	}

	applied, err := m.Db.UpdateServerStatusIfCodeWithConsole(id, observedStatus, db.SERVER_STOPPED, "", "")
	if err != nil {
		slog.Error("UpdateServerStatusIfCodeWithConsole()", "err", err)
		return err
	}
	if !applied {
		return fmt.Errorf("server %s status changed while stopping", id)
	}

	return nil
}

// サーバーの起動 コントローラーから呼び出される
func (m *Marmot) StartServerManage(id string) error {
	slog.Debug("===StartServerManage() is called===", "id", id)
	sv, err := m.Db.GetServerById(id)
	if err != nil {
		slog.Error("GetServerById()", "err", err)
		return err
	}

	if sv.Metadata.InstanceName == nil {
		return fmt.Errorf("server %s has no instance name, cannot start", id)
	}
	if sv.Status == nil || sv.Status.StatusCode == db.SERVER_ERROR || sv.Status.StatusCode == db.SERVER_DELETING {
		return fmt.Errorf("server %s cannot be started in its current state", id)
	}
	if sv.Status.StatusCode == db.SERVER_UNKNOWN {
		return fmt.Errorf("server %s is UNKNOWN, skip start until the assigned node is Active again", id)
	}
	observedStatus := sv.Status.StatusCode

	l, err := virt.NewLibVirtEp("qemu:///system")
	if err != nil {
		slog.Error("NewLibVirtEp()", "err", err)
		return err
	}
	defer l.Close()

	if err = l.StartDomain(*sv.Metadata.InstanceName); err != nil {
		slog.Error("StartDomain()", "err", err)
		return err
	}

	dom, err := l.Com.LookupDomainByName(*sv.Metadata.InstanceName)
	if err != nil {
		slog.Error("LookupDomainByName()", "err", err)
		return err
	}
	defer func() {
		_ = dom.Free()
	}()

	consolePath, err := virt.GetDomainConsolePath(dom)
	if err != nil {
		slog.Error("GetDomainConsolePath()", "err", err)
		return err
	}

	applied, err := m.Db.UpdateServerStatusIfCodeWithConsole(id, observedStatus, db.SERVER_RUNNING, "", consolePath)
	if err != nil {
		slog.Error("UpdateServerStatusIfCodeWithConsole()", "err", err)
		return err
	}
	if !applied {
		return fmt.Errorf("server %s status changed while starting", id)
	}

	return nil
}

const cloudInitISOBaseDir = "/var/lib/marmot/isos"

// RemoveServerCloudInitISO は、サーバーの cloud-init ISO と、空になったディレクトリを削除する。
// 既に存在しない場合は成功として扱うため、失敗時は繰り返し呼び出して再試行できる。
func RemoveServerCloudInitISO(serverID string) error {
	return removeServerCloudInitISO(cloudInitISOBaseDir, serverID)
}

func removeServerCloudInitISO(baseDir, serverID string) error {
	id := strings.TrimSpace(serverID)
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
		return fmt.Errorf("invalid server id for cloud-init iso cleanup: %q", serverID)
	}

	dir := filepath.Join(baseDir, id)
	if err := os.Remove(filepath.Join(dir, "cloud-init.iso")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to remove cloud-init iso: %w", err)
	}
	// 想定外のファイルが残るディレクトリは削除せず、空の場合のみ削除する。
	if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to remove cloud-init iso directory: %w", err)
	}
	return nil
}

// サーバーの削除 コントローラーから呼び出される
func (m *Marmot) DeleteServerByIdManage(id string) error {
	var domainDeleteErr error
	slog.Debug("===DeleteServerById is called===", "id", id)
	sv, err := m.Db.GetServerById(id)
	if err != nil {
		slog.Error("GetServerById()", "err", err)
		return err
	}

	serverName := sv.Metadata.Name

	if sv.Metadata.InstanceName != nil {
		// サーバーの削除
		l, err := virt.NewLibVirtEp("qemu:///system")
		if err != nil {
			slog.Error("NewLibVirtEp()", "err", err)
			return err
		}
		defer l.Close()

		// この下で異常動作が起きている
		slog.Debug("DeleteServerById()", "deleting domain", *sv.Metadata.InstanceName)

		if err = l.DeleteDomain(*sv.Metadata.InstanceName); err != nil {
			if !errors.Is(err, virt.ErrDomainNotFound) {
				domainDeleteErr = fmt.Errorf("%w: %w", ErrDomainDeletionUnconfirmed, err)
			}
			// ドメインが存在しない場合はスキップしたいが、区別が難しいので意図的にスキップする
			//if *sv.Status != db.SERVER_PROVISIONING {
			//	slog.Error("DeleteDomain()", "err", err)
			//	return err
			//}
			slog.Debug("DeleteServerById()", "server is in PROVISIONING state, skipping domain deletion", serverName)
			// return nil 戻さず、削除処理を続行する
		}
		// VM が残っている可能性があるため、Ceph secret とボリュームを保持し、呼び出し元の再試行に委ねる。
		if domainDeleteErr != nil {
			return domainDeleteErr
		}
		if hasCephStorage(sv.Spec.Storage) {
			if err := removeCephSecretForServer(l, id); err != nil {
				slog.Warn("removeCephSecretForServer()", "err", err, "serverId", id)
			}
		}
	}

	// ブートボリュームの削除タイムスタンプのセット
	if sv.Spec.BootVolume != nil && strings.TrimSpace(api.VolumeID(*sv.Spec.BootVolume)) != "" {
		m.Db.SetVolumeDeletionTimestamp(api.VolumeID(*sv.Spec.BootVolume))
	} else {
		slog.Warn("DeleteServerByIdManage() boot volume is missing, skipping deletion timestamp", "serverId", id, "serverName", serverName)
	}

	// データボリュームの削除タイムスタンプのセット
	if sv.Spec.Storage != nil {
		slog.Debug("アタッチされているボリューム削除のため Deletion Timestamp をセット", "ボリューム数", len(*sv.Spec.Storage))
		for i, vol := range *sv.Spec.Storage {
			volID := api.VolumeID(vol)
			slog.Debug("DeleteServerById()", "index", i, "deleting volume id", volID)
			if shouldSkipVolumeDeletion(vol) {
				slog.Debug("DeleteServerById()", "skipping persistent volume", volID)
				continue
			}
			if strings.TrimSpace(volID) == "" {
				slog.Warn("DeleteServerByIdManage() attached volume id is empty, skipping", "serverId", id, "index", i)
				continue
			}
			m.Db.SetVolumeDeletionTimestamp(volID)
		}
	}

	return nil
}

// サーバーのリストを取得 ラップ関数  コントローラーから呼び出される
func (m *Marmot) GetServersManage() (api.Servers, error) {
	slog.Debug("GetServersManage is called===", "", "")
	serverSpec, err := m.Db.GetServers()
	if err != nil {
		slog.Error("GetServersManage()", "err", err)
		return nil, err
	}
	return serverSpec, nil
}

// サーバーの詳細を取得
func (m *Marmot) GetServerManage(id string) (api.Server, error) {
	slog.Debug("===GetServerById is called===", "id", id)
	serverSpec, err := m.Db.GetServerById(id)
	if err != nil {
		slog.Error("GetServerById()", "err", err)
		return api.Server{}, err
	}

	return serverSpec, nil
}

// サーバーの更新
func (m *Marmot) UpdateServerById(id string, serverSpec api.Server) error {
	slog.Debug("===", "UpdateServerById is called", "===")
	err := m.Db.UpdateServer(id, serverSpec)
	if err != nil {
		slog.Error("UpdateServer()", "err", err)
		return err
	}
	slog.Debug("UpdateServerById()", "svc", nil)
	return nil
}

// SyncServerResourcesManage reconciles CPU/Memory spec against libvirt domain settings.
func (m *Marmot) SyncServerResourcesManage(id string) error {
	sv, err := m.Db.GetServerById(id)
	if err != nil {
		// 読み取りの失敗は VM の異常ではない。エラーを返すと ERROR に更新されるため、次の周期で再試行する
		slog.Warn("サーバー情報を読み取れないため、リソースの照合をスキップ", "serverId", id, "err", err)
		return nil
	}

	if sv.Metadata.InstanceName == nil || strings.TrimSpace(*sv.Metadata.InstanceName) == "" {
		return fmt.Errorf("server %s has no instance name", id)
	}

	if sv.Status != nil && sv.Status.StatusCode == db.SERVER_RUNNING && m.reconcileRunningDomainState(id, *sv.Metadata.InstanceName) {
		return nil
	}

	if sv.Spec.Cpu == nil && sv.Spec.Memory == nil {
		return nil
	}

	liveCheck, err := virt.NewLibVirtEp("qemu:///system")
	if err != nil {
		slog.Error("NewLibVirtEp()", "err", err)
		return err
	}
	needsUpdate, err := liveCheck.HasDomainResourceDrift(*sv.Metadata.InstanceName, sv.Spec.Cpu, sv.Spec.Memory)
	liveCheck.Close()
	if err != nil {
		return err
	}
	if !needsUpdate {
		return nil
	}

	if err := m.StopServerManage(id); err != nil {
		return fmt.Errorf("failed to stop server before applying resource changes: %w", err)
	}

	l, err := virt.NewLibVirtEp("qemu:///system")
	if err != nil {
		slog.Error("NewLibVirtEp()", "err", err)
		return err
	}
	changed, syncErr := l.SyncDomainResources(*sv.Metadata.InstanceName, sv.Spec.Cpu, sv.Spec.Memory)
	l.Close()
	if syncErr != nil {
		if startErr := m.StartServerManage(id); startErr != nil {
			return fmt.Errorf("failed to apply persistent resource changes: %v; additionally failed to restart server: %w", syncErr, startErr)
		}
		return fmt.Errorf("failed to apply persistent resource changes: %w", syncErr)
	}

	if err := m.StartServerManage(id); err != nil {
		return fmt.Errorf("resource changes applied but failed to restart server: %w", err)
	}
	if changed {
		slog.Info("server resource settings reconciled with downtime workflow", "serverId", id, "instanceName", *sv.Metadata.InstanceName)
	}

	return nil
}

func queryLibvirtDomainState(name string) (virt.DomainState, error) {
	l, err := virt.NewLibVirtEp("qemu:///system")
	if err != nil {
		return virt.DomainStateOther, err
	}
	defer l.Close()
	return l.GetDomainState(name)
}

// runningDomainVerdict は、RUNNING の Server に対する libvirt 実状態の判定結果。
type runningDomainVerdict int

const (
	runningDomainConsistent runningDomainVerdict = iota
	runningDomainStoppedExternally
	runningDomainMissing
	runningDomainUnknown
)

// judgeRunningDomain は、RUNNING と記録された Server の libvirt 実状態から、状態の食い違いを判定する。
func judgeRunningDomain(getState func(name string) (virt.DomainState, error), instanceName string) (runningDomainVerdict, error) {
	state, err := getState(instanceName)
	if err != nil {
		return runningDomainUnknown, err
	}
	switch state {
	case virt.DomainStateStopped:
		return runningDomainStoppedExternally, nil
	case virt.DomainStateNotFound:
		return runningDomainMissing, nil
	default:
		return runningDomainConsistent, nil
	}
}

// updateServerStatusIfObserved は、観測時の状態・インスタンスが現在も一致する場合だけ状態を更新する。
// API が STARTING / STOPPING などを記録していた場合は、受理済みの要求を上書きしない。
func (m *Marmot) updateServerStatusIfObserved(id string, observedStatus int, instanceName string, status int, msg string) {
	applied, err := m.Db.UpdateServerStatusIfCurrent(id, observedStatus, instanceName, status, msg)
	if err != nil {
		slog.Error("UpdateServerStatusIfCurrent() failed", "serverId", id, "err", err)
		return
	}
	if !applied {
		slog.Info("サーバーの状態が照合中に変更されたため、更新をスキップ", "serverId", id)
	}
}

// reconcileRunningDomainState は、RUNNING の Server の libvirt 実状態を照合する。
// 外部操作で停止していた場合は STOPPED、定義が消えていた場合は ERROR に更新する。
// 状態を更新した場合、または実状態を取得できない場合に true を返し、呼び出し元は以降の処理を行わない。
// 実状態を取得できない場合は状態を変えず、次の周期で再確認する。
func (m *Marmot) reconcileRunningDomainState(id, instanceName string) bool {
	verdict, err := judgeRunningDomain(queryLibvirtDomainState, instanceName)
	if err != nil {
		slog.Warn("libvirt ドメインの実状態を取得できないため、RUNNING の照合をスキップ", "serverId", id, "instanceName", instanceName, "err", err)
		return true
	}

	switch verdict {
	case runningDomainStoppedExternally:
		slog.Warn("RUNNING のサーバーが外部操作で停止されたことを検知。STOPPED に更新", "serverId", id, "instanceName", instanceName)
		msg := "VM が Marmot の API 以外の操作で停止されたため STOPPED に更新"
		m.updateServerStatusIfObserved(id, db.SERVER_RUNNING, instanceName, db.SERVER_STOPPED, msg)
		return true
	case runningDomainMissing:
		slog.Error("RUNNING のサーバーの libvirt ドメイン定義が存在しない。ERROR に更新", "serverId", id, "instanceName", instanceName)
		msg := "libvirt 上に VM の定義が見つかりません"
		m.updateServerStatusIfObserved(id, db.SERVER_RUNNING, instanceName, db.SERVER_ERROR, msg)
		return true
	default:
		return false
	}
}

// etcdReadFailureMessagePrefix は、サーバー情報の読み取り失敗で ERROR になったサーバーのステータスメッセージ。
const etcdReadFailureMessagePrefix = "サーバー設定(CPU/Memory)の反映に失敗: etcd get failed: "

// judgeErrorRecovery は、ERROR の Server を RUNNING に戻せるかを判定する。
// 対象は、etcd の読み取り失敗で ERROR になり、VM が実行中のものに限る。
func judgeErrorRecovery(getState func(name string) (virt.DomainState, error), sv api.Server) (bool, error) {
	if sv.Status == nil || sv.Status.StatusCode != db.SERVER_ERROR ||
		sv.Status.Message == nil || !strings.HasPrefix(*sv.Status.Message, etcdReadFailureMessagePrefix) {
		return false, nil
	}
	if sv.Metadata.InstanceName == nil || strings.TrimSpace(*sv.Metadata.InstanceName) == "" {
		return false, nil
	}
	state, err := getState(*sv.Metadata.InstanceName)
	if err != nil {
		return false, err
	}
	return state == virt.DomainStateRunning, nil
}

// ReconcileErrorServerManage は、etcd の読み取り失敗で ERROR になった Server を、VM が実行中なら RUNNING に戻す。
// 実状態を取得できない場合は状態を変えず、次の周期で再確認する。
func (m *Marmot) ReconcileErrorServerManage(id string) error {
	sv, err := m.Db.GetServerById(id)
	if err != nil {
		slog.Error("GetServerById()", "err", err)
		return err
	}
	recoverable, err := judgeErrorRecovery(queryLibvirtDomainState, sv)
	if err != nil {
		slog.Warn("libvirt ドメインの実状態を取得できないため、ERROR の復帰をスキップ", "serverId", id, "err", err)
		return nil
	}
	if !recoverable {
		return nil
	}

	slog.Info("etcd の読み取り失敗で ERROR になったサーバーを RUNNING に戻す", "serverId", id, "instanceName", *sv.Metadata.InstanceName)
	msg := "VM が実行中であることを確認したため RUNNING に復帰"
	m.updateServerStatusIfObserved(id, db.SERVER_ERROR, *sv.Metadata.InstanceName, db.SERVER_RUNNING, msg)
	return nil
}

// stoppedDomainVerdict は、STOPPED の Server に対する libvirt 実状態の判定結果。
type stoppedDomainVerdict int

const (
	stoppedDomainConsistent stoppedDomainVerdict = iota
	stoppedDomainStartedExternally
	stoppedDomainUnknown
)

// judgeStoppedDomain は、STOPPED と記録された Server の libvirt 実状態から、状態の食い違いを判定する。
func judgeStoppedDomain(getState func(name string) (virt.DomainState, error), instanceName string) (stoppedDomainVerdict, error) {
	state, err := getState(instanceName)
	if err != nil {
		return stoppedDomainUnknown, err
	}
	if state == virt.DomainStateRunning {
		return stoppedDomainStartedExternally, nil
	}
	return stoppedDomainConsistent, nil
}

// ReconcileStoppedServerManage は、STOPPED の Server の libvirt 実状態を照合する。
// 外部操作（virsh start など）で起動していた場合は RUNNING に更新する。
// 実状態を取得できない場合は状態を変えず、次の周期で再確認する。
func (m *Marmot) ReconcileStoppedServerManage(id string) error {
	sv, err := m.Db.GetServerById(id)
	if err != nil {
		slog.Error("GetServerById()", "err", err)
		return err
	}
	if sv.Status == nil || sv.Status.StatusCode != db.SERVER_STOPPED {
		return nil
	}
	if sv.Metadata.InstanceName == nil || strings.TrimSpace(*sv.Metadata.InstanceName) == "" {
		return nil
	}
	instanceName := *sv.Metadata.InstanceName

	verdict, err := judgeStoppedDomain(queryLibvirtDomainState, instanceName)
	if err != nil {
		slog.Warn("libvirt ドメインの実状態を取得できないため、STOPPED の照合をスキップ", "serverId", id, "instanceName", instanceName, "err", err)
		return nil
	}
	if verdict != stoppedDomainStartedExternally {
		return nil
	}

	slog.Warn("STOPPED のサーバーが外部操作で起動されたことを検知。RUNNING に更新", "serverId", id, "instanceName", instanceName)
	msg := "VM が Marmot の API 以外の操作で起動されたため RUNNING に更新"
	if _, err := m.Db.UpdateServerStatusIfCurrent(id, db.SERVER_STOPPED, instanceName, db.SERVER_RUNNING, msg); err != nil {
		slog.Error("UpdateServerStatusIfCurrent() failed", "serverId", id, "err", err)
		return err
	}
	return nil
}

// ボリュームリクエストに基づいて、新しいボリュームを作成する
func (m *Marmot) CreateNewVolumeWithWait(volReq api.Volume) (api.Volume, error) {
	slog.Debug("===CreateNewVolume is called===", "volume request", volReq)

	requestedName := strings.TrimSpace(volReq.Metadata.Name)
	requestedKind := "data"
	if volReq.Spec.Kind != nil && strings.TrimSpace(*volReq.Spec.Kind) != "" {
		requestedKind = strings.TrimSpace(*volReq.Spec.Kind)
	}

	if requestedName != "" {
		existingVolumes, err := m.Db.FindVolumeByName(requestedName, requestedKind)
		if err != nil {
			slog.Error("FindVolumeByName()", "err", err, "name", requestedName, "kind", requestedKind)
			return api.Volume{}, err
		}
		existingVolume, err := selectReusableVolume(existingVolumes)
		if err != nil {
			slog.Error("selectReusableVolume()", "err", err, "name", requestedName, "kind", requestedKind)
			return api.Volume{}, err
		}
		if existingVolume != nil {
			slog.Debug("existing volume found; reusing it", "name", requestedName, "kind", requestedKind, "volume id", api.VolumeID(*existingVolume))
			return m.waitForVolumeAvailable(api.VolumeID(*existingVolume))
		}
	}

	// この関数が直接 CreateNewVolume を実行するため、PENDING のままだと
	// ボリュームコントローラーが同じボリュームを並行して作成してしまう。
	vol, err := m.Db.CreateVolumeOnDB2Provisioning(volReq)
	if err != nil {
		slog.Error("CreateVolumeOnDB2Provisioning()", "err", err)
		// サーバーとボリュームのステータスをエラーに更新する処理を追加するべき

		return api.Volume{}, err
	}

	if _, err = m.CreateNewVolume(api.VolumeID(*vol)); err != nil {
		slog.Error("CreateNewVolume()", "err", err)
		return api.Volume{}, err
	}

	return m.waitForVolumeAvailable(api.VolumeID(*vol))
}

// サーバーから起動イメージの作成
func (m *Marmot) MakeImageEntryFromRunningVM(serverId, name string, image api.Image) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), CurrentConfig().ImageCreateFromVMTimeout())
	defer cancel()
	return m.MakeImageEntryFromRunningVMWithContext(ctx, serverId, name, image)
}

// サーバーから起動イメージの作成
func (m *Marmot) MakeImageEntryFromRunningVMWithContext(ctx context.Context, serverId, name string, image api.Image) (string, error) {
	slog.Debug("===MakeImageEntryFromRunningVM is called===", "server id", serverId)
	if ctx == nil {
		ctx = context.Background()
	}
	operationTimeout := contextTimeoutHint(ctx)
	markFailed := func(err error) error {
		err = wrapDeadlineExceeded(err, "実行中 VM からのイメージ作成", operationTimeout)
		return m.markImageCreationFailed(image, err)
	}

	if err := ctx.Err(); err != nil {
		return "", markFailed(err)
	}

	// サーバーの情報を取得
	serverSpec, err := m.Db.GetServerById(serverId)
	if err != nil {
		slog.Error("GetServerById()", "err", err, "server id", serverId)
		return "", markFailed(err)
	}

	// ブートボリュームのIDを取得
	//slog.Debug("MakeImageEntryFromRunningVM()", "boot volume id", serverSpec.Spec.BootVolume.Id)

	// ブートボリュームの情報を取得
	bootVol, err := m.GetVolumeById(api.VolumeID(*serverSpec.Spec.BootVolume))
	if err != nil {
		slog.Error("GetVolumeById()", "err", err, "volume id", api.VolumeID(*serverSpec.Spec.BootVolume))
		return "", markFailed(err)
	}
	//slog.Debug("MakeImageEntryFromRunningVM()", "boot volume", bootVol.Spec.Path)

	// イメージIDの取得、名前チェック
	//image, err := m.Db.MakeImageEntryFromRunningVM(serverId, name)
	//if err != nil {
	//	slog.Error("MakeImageEntryFromRunningVM()", "err", err, "server id", serverId)
	//	return "", err
	//}

	// 仮想マシンの一時停止
	if err := m.Virt.StopDomain(*serverSpec.Metadata.InstanceName); err != nil {
		slog.Error("StopDomain()", "err", err)
		//return "", err
	}

	if bootVol.Spec.Type != nil && *bootVol.Spec.Type == "qcow2" {
		if image.Spec.Qcow2Path == nil || strings.TrimSpace(*image.Spec.Qcow2Path) == "" {
			err := fmt.Errorf("image qcow2 path is empty")
			slog.Error("MakeImageEntryFromRunningVMWithContext()", "err", err, "serverId", serverId, "imageName", name)
			return "", markFailed(err)
		}

		// イメージを作成するノード上で出力先ディレクトリを作成する。
		imageDir := filepath.Dir(*image.Spec.Qcow2Path)
		if err := os.MkdirAll(imageDir, 0755); err != nil {
			slog.Error("os.MkdirAll()", "err", err, "imageDir", imageDir, "serverId", serverId, "imageName", name)
			return "", markFailed(err)
		}

		// qcow2ファイルのコピー
		slog.Debug("qcow2ファイルのコピー", "source path", *bootVol.Spec.Path, "destination path", *image.Spec.Qcow2Path)
		if bootVol.Spec.Path != nil {
			// 物理的なボリュームのコピー
			if err := qcow.CopyQcowWithContext(ctx, *bootVol.Spec.Path, *image.Spec.Qcow2Path); err != nil {
				slog.Error("qcow.CopyQcow()", "err", err)
				return "", markFailed(err)
			}
		}
	} else if bootVol.Spec.Type != nil && *bootVol.Spec.Type == "lvm" {
		// LVMのスナップショット作成とコピー
		slog.Debug("LVMのスナップショット作成とコピー", "volume group", *bootVol.Spec.VolumeGroup, "logical volume", *bootVol.Spec.LogicalVolume, "destination logical volume", *image.Spec.LogicalVolume)
		if bootVol.Spec.VolumeGroup != nil && bootVol.Spec.LogicalVolume != nil {
			// スナップショットを取って、コピーする方向に変更が必要。しかし、実装は後にする
			// 同じサイズのボリュームを作成して、dd でコピーを作成する。
			size := uint64(*image.Spec.Size * 1024 * 1024 * 1024) // スナップショットサイズは16GB固定
			//if err := lvm.CreateSnapshot(*bootVol.Spec.VolumeGroup, *bootVol.Spec.LogicalVolume, *image.Spec.LogicalVolume, size); err != nil {
			//	slog.Error("lvm.CreateSnapshot()", "err", err)
			//}

			if err := lvm.CopyLogicalVoulumeWithContext(ctx, *bootVol.Spec.VolumeGroup, *bootVol.Spec.LogicalVolume, CurrentConfig().OSVolumeGroup, *image.Spec.LogicalVolume, size); err != nil {
				slog.Error("lvm.CopyLogicalVoulume()", "err", err)
				return "", markFailed(err)
			}
		}
	} else {
		err := fmt.Errorf("unsupported boot volume type for image creation")
		slog.Error("MakeImageEntryFromRunningVM()", "err", err, "server id", serverId)
		return "", markFailed(err)
	}

	// 仮想マシンの再開
	if err := m.Virt.StartDomain(*serverSpec.Metadata.InstanceName); err != nil {
		slog.Error("StartDomain()", "err", err)
		return "", markFailed(err)
	}

	// イメージ情報の登録
	imageID := image.Metadata.Id
	if imageID == "" {
		err := fmt.Errorf("image metadata.id is empty")
		slog.Error("MakeImageEntryFromRunningVMWithContext()", "err", err, "serverId", serverId, "imageName", name)
		return "", markFailed(err)
	}
	if err := m.Db.UpdateImageStatus(imageID, db.IMAGE_AVAILABLE); err != nil {
		slog.Error("UpdateImageStatus()", "imageId", imageID, "err", err)
		return "", markFailed(err)
	}

	return imageID, nil
}

// resolveSpiceListenAddress は、Windows VM の SPICE が待ち受ける具体的なノードアドレスを返す。
// api-advertise-host-bridge-address を優先し、未設定の場合は dns_listen_addr が具体的な
// IP アドレスであるときのみそれを使う。ワイルドカードやループバックへのフォールバックはしない。
func resolveSpiceListenAddress(cfg *MarmotdConfig) (string, error) {
	if host := strings.TrimSpace(cfg.APIAdvertiseHostBridgeAddress); host != "" {
		if ip := net.ParseIP(host); ip != nil && !ip.IsUnspecified() {
			return ip.String(), nil
		}
		return "", fmt.Errorf("marmotd.json api-advertise-host-bridge-address %q is not a valid IP address", host)
	}
	if host, _, err := net.SplitHostPort(strings.TrimSpace(cfg.DNSListenAddr)); err == nil {
		if ip := net.ParseIP(strings.Trim(strings.TrimSpace(host), "[]")); ip != nil && !ip.IsUnspecified() && !ip.IsLoopback() {
			return ip.String(), nil
		}
	}
	return "", fmt.Errorf("SPICE listen address is not configured: set marmotd.json api-advertise-host-bridge-address")
}
