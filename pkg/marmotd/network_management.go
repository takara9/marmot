package marmotd

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"

	"github.com/google/uuid"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/networkfabric"
	"github.com/takara9/marmot/pkg/util"
	"github.com/takara9/marmot/pkg/virt"
)

// ManagementNetworkName はマネジメント専用ネットワークの予約名(issue #696)。
const ManagementNetworkName = db.ManagementNetworkName

// DefaultManagementNetworkCIDR は management_network_cidr を省略した場合の mgmt の IP ネットワーク(issue #696)。
const DefaultManagementNetworkCIDR = "10.245.0.0/16"

// ManagementCIDR は、マネジメント専用ネットワークの IP ネットワークを返す。
func (c *MarmotdConfig) ManagementCIDR() string {
	if c == nil || strings.TrimSpace(c.ManagementNetworkCIDR) == "" {
		return DefaultManagementNetworkCIDR
	}
	return strings.TrimSpace(c.ManagementNetworkCIDR)
}

// ManagementHostAddress は、Marmotホスト自身がmgmtネットワーク上で使用する固定IP
// (ネットワークアドレス+1)を、プレフィックス長付きで返す(issue #696)。AllocateIP()はこのアドレスを
// 予約領域として自動的にスキップするため、ゲストVMへのIPAM払い出しと衝突しない。
func (c *MarmotdConfig) ManagementHostAddress() string {
	prefix, err := netip.ParsePrefix(c.ManagementCIDR())
	if err != nil {
		return ""
	}
	return netip.PrefixFrom(prefix.Masked().Addr().Next(), prefix.Bits()).String()
}

func validateManagementNetworkCIDR(cfg *MarmotdConfig) error {
	prefix, err := netip.ParsePrefix(cfg.ManagementCIDR())
	if err != nil || !prefix.Addr().Is4() || prefix != prefix.Masked() || prefix.Bits() > 29 {
		return fmt.Errorf("management_network_cidr must be an IPv4 network address with a prefix of /29 or shorter: %q", cfg.ManagementCIDR())
	}
	return nil
}

// MaxGuestNetworkInterfaces は、ゲストOS側のインターフェース名対応表
// (CreateNetplanInterfaces/CreateAlpineInterfaces の固定6要素配列)が
// 扱えるNICの最大本数(issue #696)。これを超えるインデックスへアクセスすると
// ブートボリューム設定時にpanicするため、mgmt NICの自動追加もこの上限を守る。
const MaxGuestNetworkInterfaces = 6

// ManagementNetworkACLAllowPriority / ManagementNetworkACLDenyPriority は
// mgmtネットワークのOVN ACL優先度(issue #696)。数値が大きいほど優先されるため、
// 許可リストを拒否ルールより高い優先度にすることで例外的に通信を許可する。
const (
	ManagementNetworkACLAllowPriority = 2000
	ManagementNetworkACLDenyPriority  = 1000
)

// EnsureManagementNetwork は予約名 "mgmt" の仮想ネットワークが存在しなければ作成する。
// etcdはクラスタで共有されるため、既に他ノードが作成済みであれば何もしない(冪等)。
// geneveオーバーレイで作成することで、クラスタ横断のOVN論理スイッチとして疎通できるようにする。
func (m *Marmot) EnsureManagementNetwork() error {
	if m == nil || m.Db == nil {
		return nil
	}

	if existing, err := m.Db.GetVirtualNetworkByName(ManagementNetworkName); err == nil {
		if existing.Spec.IpNetworkId == nil {
			// libvirt上に残存するmgmtがetcd再作成時にIPAM未紐付けのまま自動インポートされたケースを修復する(issue #696)。
			// 実際のIPAM作成/libvirt反映はDeployVirtualNetwork()に委ねるため、ここではPENDINGへ戻すのみ行う。
			return m.resetManagementNetworkForReprovisioning(existing)
		}
		if err := validateExistingManagementNetwork(existing); err != nil {
			return err
		}
		return nil
	} else if err != db.ErrNotFound {
		return err
	}

	labels := map[string]interface{}{}
	db.SetNetworkSyncLabels(labels, "head", "", m.NodeName)
	// OVN ACLを実トラフィックへ適用するため、ゲストNICをOVN論理ポートとして正式に束縛する(issue #696)。
	labels[api.NetworkLabelACLEnforced] = "true"

	network := api.VirtualNetwork{
		ApiVersion: "v1",
		Kind:       "VirtualNetwork",
		Metadata: api.Metadata{
			Name:   ManagementNetworkName,
			Labels: &labels,
		},
		Spec: api.VirtualNetworkSpec{
			IPNetworkAddress: util.StringPtr(CurrentConfig().ManagementCIDR()),
			// ゲストNICをOVN統合ブリッジへ直接接続し、OVN ACLを実効化する(issue #696)。
			BridgeName: util.StringPtr(api.OVNIntegrationBridgeName),
		},
	}
	if strings.TrimSpace(m.NodeName) != "" {
		network.Metadata.NodeName = util.StringPtr(m.NodeName)
	}

	if err := applyVirtualNetworkDefaults(&network, CurrentConfig(), m.Db); err != nil {
		return err
	}

	if _, err := m.Db.CreateVirtualNetwork(network); err != nil {
		// 他ノードが並行して作成した場合はエラーにしない
		if strings.Contains(err.Error(), "already exists") {
			slog.Debug("management network already created by another node", "name", ManagementNetworkName)
			return nil
		}
		return err
	}

	slog.Debug("management network created", "name", ManagementNetworkName, "cidr", CurrentConfig().ManagementCIDR())
	return nil
}

// ApplyManagementNetworkCIDR は、management_network_cidr が変更されていた場合に mgmt の IP ネットワークを
// 作り直す。起動時にだけ呼ぶ。作り直すのは mgmt の head ノードで、ゲストに IP を割り当てていない場合に限る。
func (m *Marmot) ApplyManagementNetworkCIDR() error {
	vnet, err := m.Db.GetVirtualNetworkByName(ManagementNetworkName)
	if errors.Is(err, db.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}

	cidr := CurrentConfig().ManagementCIDR()
	if vnet.Spec.IpNetworkId == nil || vnet.Spec.IPNetworkAddress == nil || strings.TrimSpace(*vnet.Spec.IPNetworkAddress) == cidr {
		return nil
	}
	// 設定が古いノードの再起動で CIDR が戻らないように、head ノードの設定だけを反映する
	if vnet.Metadata.NodeName != nil && *vnet.Metadata.NodeName != m.NodeName {
		return nil
	}

	vnetID := api.VirtualNetworkID(vnet)
	oldCIDR := *vnet.Spec.IPNetworkAddress
	allocated, err := m.Db.GetAllocatedIPs(vnetID, *vnet.Spec.IpNetworkId)
	switch {
	case errors.Is(err, db.ErrNotFound):
		// 前回の作り直しが、古い IP ネットワークの削除後に中断した
	case err != nil:
		return err
	case len(allocated) > 0:
		return fmt.Errorf("cannot change the management network CIDR from %s to %s: %d addresses are allocated to guests; restore management_network_cidr", oldCIDR, cidr, len(allocated))
	default:
		if err := m.Db.DeleteIpNetworkById(vnetID, *vnet.Spec.IpNetworkId); err != nil {
			return err
		}
	}

	ipNetID, err := m.Db.CreateIpNetwork(vnetID, &api.IPNetwork{AddressMaskLen: util.StringPtr(cidr)})
	if err != nil && (ipNetID == "" || !strings.Contains(err.Error(), db.ErrAlreadyExists)) {
		return fmt.Errorf("failed to create the management network %s: %w", cidr, err)
	}
	patch := api.VirtualNetwork{Spec: api.VirtualNetworkSpec{IPNetworkAddress: util.StringPtr(cidr), IpNetworkId: util.StringPtr(ipNetID)}}
	if err := m.Db.UpdateVirtualNetworkById(vnetID, patch); err != nil {
		return err
	}
	slog.Info("management network CIDR changed", "from", oldCIDR, "to", cidr)
	return nil
}

// resetManagementNetworkForReprovisioning は、libvirt上に残存していたmgmtネットワークが
// GetVirtualNetworksAndPutDB()によってIpNetworkId未設定のままACTIVEでetcdにインポートされた
// ケースを検知し、状態をPENDINGへ戻す(issue #696)。実際のIPネットワーク作成とlibvirt反映は
// 通常のプロビジョニング経路(reconcileHeadProvisioningNetwork / DeployVirtualNetwork)に委ねる。
func (m *Marmot) resetManagementNetworkForReprovisioning(vnet api.VirtualNetwork) error {
	vnetID := api.VirtualNetworkID(vnet)
	slog.Warn("management network found without IpNetworkId; resetting to PENDING for reprovisioning", "name", ManagementNetworkName, "id", vnetID)

	reconcileManagementNetworkSpec(&vnet)
	// libvirt XMLからの自動インポートはOverlayMode/VNIを設定しないため、新規作成時と同じ
	// 既定値ロジックで補完する。未補完だとOVN論理スイッチが作成されない(issue #696)。
	if err := applyVirtualNetworkDefaults(&vnet, CurrentConfig(), m.Db); err != nil {
		return fmt.Errorf("failed to apply defaults to management network for reprovisioning: %w", err)
	}
	if err := m.Db.UpdateVirtualNetworkById(vnetID, vnet); err != nil {
		return fmt.Errorf("failed to prepare management network for reprovisioning: %w", err)
	}
	m.Db.UpdateVirtualNetworkStatus(vnetID, db.NETWORK_PENDING)
	return nil
}

func validateExistingManagementNetwork(vnet api.VirtualNetwork) error {
	drift := managementNetworkDrift(&vnet)
	if len(drift) == 0 {
		return nil
	}
	return fmt.Errorf("management network %q exists with incompatible settings: %s", ManagementNetworkName, strings.Join(drift, ", "))
}

func reconcileManagementNetworkSpec(vnet *api.VirtualNetwork) {
	if vnet == nil {
		return
	}
	vnet.Spec.IPNetworkAddress = util.StringPtr(CurrentConfig().ManagementCIDR())
	vnet.Spec.BridgeName = util.StringPtr(api.OVNIntegrationBridgeName)
	overlayMode := api.Geneve
	vnet.Spec.OverlayMode = &overlayMode
	if vnet.Metadata.Labels == nil {
		labels := map[string]interface{}{}
		vnet.Metadata.Labels = &labels
	}
	(*vnet.Metadata.Labels)[api.NetworkLabelACLEnforced] = "true"
}

func managementNetworkDrift(vnet *api.VirtualNetwork) []string {
	if vnet == nil {
		return []string{"network object is nil"}
	}

	var drift []string
	cidr := CurrentConfig().ManagementCIDR()
	if vnet.Spec.IPNetworkAddress == nil || strings.TrimSpace(*vnet.Spec.IPNetworkAddress) != cidr {
		drift = append(drift, fmt.Sprintf("cidr must be %s", cidr))
	}
	if vnet.Spec.OverlayMode == nil || !strings.EqualFold(strings.TrimSpace(string(*vnet.Spec.OverlayMode)), string(api.Geneve)) {
		drift = append(drift, "overlayMode must be geneve")
	}
	if vnet.Spec.BridgeName == nil || strings.TrimSpace(*vnet.Spec.BridgeName) != api.OVNIntegrationBridgeName {
		drift = append(drift, fmt.Sprintf("bridgeName must be %s", api.OVNIntegrationBridgeName))
	}
	if !networkfabric.IsACLEnforcedNetwork(vnet) {
		drift = append(drift, fmt.Sprintf("label %s must be true", api.NetworkLabelACLEnforced))
	}
	return drift
}

// attachManagementNetworkInterface は、マニフェストの指定有無に関わらず、
// 予約名 "mgmt" ネットワーク用のNICを1本強制的に追加する(issue #696)。
// 既にマニフェストで "mgmt" が明示指定されている場合は何もしない。
// 他のNICのインデックス(PCIバス番号/ゲストOS側のインターフェース名対応)を変えないよう、
// 常に配列の末尾に追加する。
func (m *Marmot) attachManagementNetworkInterface(serverConfig *api.Server, virtSpec *virt.ServerSpec) error {
	if serverConfig.Spec.NetworkInterface != nil && len(*serverConfig.Spec.NetworkInterface) > MaxGuestNetworkInterfaces {
		return fmt.Errorf("server has %d network interfaces, exceeding the maximum supported for guest interface naming (%d)",
			len(*serverConfig.Spec.NetworkInterface), MaxGuestNetworkInterfaces)
	}

	if serverConfig.Spec.NetworkInterface != nil {
		for _, nic := range *serverConfig.Spec.NetworkInterface {
			if strings.TrimSpace(nic.Networkname) == ManagementNetworkName {
				return nil
			}
		}
	}

	if serverConfig.Spec.NetworkInterface != nil && len(*serverConfig.Spec.NetworkInterface) >= MaxGuestNetworkInterfaces {
		return fmt.Errorf("cannot attach management network interface '%s': server already has %d network interfaces, which is the maximum supported for guest interface naming",
			ManagementNetworkName, len(*serverConfig.Spec.NetworkInterface))
	}

	vnet, err := m.Db.GetVirtualNetworkByName(ManagementNetworkName)
	if err != nil {
		slog.Error("GetVirtualNetworkByName(mgmt)", "err", err)
		return fmt.Errorf("management network '%s' is not found", ManagementNetworkName)
	}
	if vnet.Spec.IpNetworkId == nil {
		// ネットワークコントローラーのIPAM初期化が未完了。呼び出し元での再試行に委ねる。
		return fmt.Errorf("management network '%s' is not ready for IP allocation", ManagementNetworkName)
	}

	mac, err := util.GenerateRandomMAC()
	if err != nil {
		slog.Error("GenerateRandomMAC()", "err", err)
		return err
	}

	ipaddr, bitmask, err := m.Db.AllocateIP(api.VirtualNetworkID(vnet), *vnet.Spec.IpNetworkId, serverConfig.Metadata.Name)
	if err != nil {
		slog.Error("AllocateIP(mgmt)", "err", err)
		return err
	}
	releaseAllocatedIP := func() {
		if err := m.Db.ReleaseIP(api.VirtualNetworkID(vnet), *vnet.Spec.IpNetworkId, ipaddr); err != nil {
			slog.Error("ReleaseIP(mgmt rollback)", "err", err, "networkId", api.VirtualNetworkID(vnet), "ipNetworkId", *vnet.Spec.IpNetworkId, "ip", ipaddr)
		}
	}
	ipnet, err := m.Db.GetIpNetworkById(api.VirtualNetworkID(vnet), *vnet.Spec.IpNetworkId)
	if err != nil {
		slog.Error("GetIpNetworkById(mgmt)", "err", err)
		releaseAllocatedIP()
		return err
	}
	if err := m.Db.PutDnsEntry(serverConfig.Metadata.Name, ManagementNetworkName, ipaddr); err != nil {
		slog.Error("PutDnsEntry(mgmt)", "err", err)
		releaseAllocatedIP()
		return err
	}

	existing := 0
	if serverConfig.Spec.NetworkInterface != nil {
		existing = len(*serverConfig.Spec.NetworkInterface)
	}
	busno := uint(existing + 1)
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
	// OVN ACLを実トラフィックへ適用するため、ゲストNICをOVN論理ポートとして正式に束縛する(issue #696)。
	if networkfabric.IsACLEnforcedNetwork(&vnet) {
		if err := networkfabric.NewOVNFabric().EnsureGuestLogicalPort(&vnet, ns.PortID, ns.MAC, ipaddr); err != nil {
			slog.Error("EnsureGuestLogicalPort(mgmt)", "err", err)
			if dnsErr := m.Db.DeleteDnsEntryByName(serverConfig.Metadata.Name, ManagementNetworkName); dnsErr != nil {
				slog.Error("DeleteDnsEntryByName(mgmt rollback)", "err", dnsErr, "hostId", serverConfig.Metadata.Name)
			}
			releaseAllocatedIP()
			return err
		}
	}
	virtSpec.NetSpecs = append(virtSpec.NetSpecs, ns)

	ni := api.NetworkInterface{
		Networkname: vnet.Metadata.Name,
		Networkid:   api.VirtualNetworkID(vnet),
		Mac:         &ns.MAC,
		Address:     util.StringPtr(ipaddr),
		IpNetworkId: util.StringPtr(*vnet.Spec.IpNetworkId),
	}
	if networkfabric.IsACLEnforcedNetwork(&vnet) {
		ni.InterfaceId = util.StringPtr(ns.PortID)
	}
	if bitmask > 0 {
		ni.Netmasklen = util.IntPtrInt(bitmask)
	} else if ipnet.Netmasklen != nil {
		ni.Netmasklen = util.IntPtrInt(*ipnet.Netmasklen)
	}
	if ipnet.Netmask != nil {
		ni.Netmask = util.StringPtr(*ipnet.Netmask)
	}
	if ipnet.Nameservers != nil {
		ni.Nameservers = ipnet.Nameservers
	}
	if ni.Nameservers == nil {
		// mgmtネットワーク専用DNSフォワーダー(10.245.0.1)を問い合わせ先とする(issue #696)。
		ni.Nameservers = managementNetworkNameserversFromConfig()
	}

	if serverConfig.Spec.NetworkInterface == nil {
		serverConfig.Spec.NetworkInterface = &[]api.NetworkInterface{ni}
	} else {
		updated := append(*serverConfig.Spec.NetworkInterface, ni)
		serverConfig.Spec.NetworkInterface = &updated
	}

	return nil
}

// BuildManagementNetworkACLRules は marmotd.json の許可リスト(management_network_acl_allow)から、
// mgmtネットワークに適用するOVN ACLルール一覧を組み立てる(issue #696)。
// 許可リストに一致する通信は allow-related、それ以外の発信通信はすべて drop する。
func BuildManagementNetworkACLRules(cfg *MarmotdConfig) []networkfabric.ACLRule {
	rules := make([]networkfabric.ACLRule, 0)

	if cfg != nil {
		for _, entry := range cfg.ManagementNetworkACLAllow {
			match, ok := managementNetworkACLAllowMatch(entry)
			if !ok {
				slog.Warn("skip invalid management_network_acl_allow entry", "description", entry.Description, "cidr", entry.CIDR, "protocol", entry.Protocol, "port", entry.Port)
				continue
			}
			rules = append(rules, networkfabric.ACLRule{
				Direction: "from-lport",
				Priority:  ManagementNetworkACLAllowPriority,
				Match:     match,
				Action:    "allow-related",
			})
		}
	}

	// 許可リストに一致しない発信通信はすべて拒否する(ゲストVM同士の通信を含む)。
	// IPv4だけでなくIPv6も対象にし、許可リストに存在しない経路での通信を防ぐ。
	rules = append(rules, networkfabric.ACLRule{
		Direction: "from-lport",
		Priority:  ManagementNetworkACLDenyPriority,
		Match:     "ip4",
		Action:    "drop",
	})
	rules = append(rules, networkfabric.ACLRule{
		Direction: "from-lport",
		Priority:  ManagementNetworkACLDenyPriority,
		Match:     "ip6",
		Action:    "drop",
	})

	return rules
}

func managementNetworkACLAllowMatch(entry ManagementNetworkACLAllowEntry) (string, bool) {
	cidr := normalizeManagementNetworkACLCIDR(entry.CIDR)
	if cidr == "" {
		return "", false
	}
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return "", false
	}
	proto := strings.ToLower(strings.TrimSpace(entry.Protocol))
	if proto != "tcp" && proto != "udp" {
		return "", false
	}
	if entry.Port <= 0 || entry.Port > 65535 {
		return "", false
	}
	family := "ip4"
	if prefix.Addr().Is6() {
		family = "ip6"
	}
	return fmt.Sprintf("%s && %s.dst==%s && %s.dst==%d", family, family, prefix.String(), proto, entry.Port), true
}

func normalizeManagementNetworkACLCIDR(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if prefix, err := netip.ParsePrefix(trimmed); err == nil {
		return prefix.Masked().String()
	}
	if addr, err := netip.ParseAddr(trimmed); err == nil {
		return netip.PrefixFrom(addr, addr.BitLen()).String()
	}
	return ""
}
