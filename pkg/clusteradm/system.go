// Package clusteradm は maadm cluster コマンドの実処理を提供する。
package clusteradm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	etcd "go.etcd.io/etcd/client/v3"
)

const (
	DefaultConfigPath = "/etc/marmot/marmotd.json"
	// etcd.service 本体は変更せず、drop-in で DAEMON_ARGS を上書きする
	DefaultDropInPath = "/etc/systemd/system/etcd.service.d/marmot-cluster.conf"

	EtcdUnit   = "etcd.service"
	MarmotUnit = "marmot.service"

	DefaultUnderlayInterface = "br0"
	etcdClientPort           = 2379

	// GeneveOverhead は、OVN の Geneve カプセル化（外側 IP/UDP/Geneve とオプション、内側 Ethernet）で
	// 失われるバイト数。ゲスト MTU = underlay MTU - GeneveOverhead とする。
	GeneveOverhead = 58
	minOverlayMTU  = 576
)

// ClusterStore はクラスタ情報の保存先（etcd）を抽象化する。
type ClusterStore interface {
	// クラスタが無効なら db.ErrNotFound を返す
	GetClusterInfo() (*api.ClusterInfo, error)
	PutClusterInfo(info api.ClusterInfo) error
	DeleteClusterInfo() error
	ListHostStatus() ([]api.HostStatus, error)
	// OVN central（ovn-remote の接続先）のノード。未登録なら db.ErrNotFound を返す
	GetOvnCentral() (*db.OvnCentral, error)
	// スケジューラーの選挙に立候補中のノード名。選挙方式に対応済みのノードだけが含まれる
	ListSchedulerElectionCandidates() ([]string, error)
	DeleteHostStatus(nodeName string) error
	// 離脱ノードが mgmt ネットワークの head なら、remainingNodes のいずれかへ head を引き継ぐ。
	// 引き継がないと、残りのノードに 10.245.0.1 (DNS/apt-cacher) を提供する head が不在になる
	HandOverManagementHead(nodeName string, remainingNodes []string) error
	// 離脱ノードが head の mgmt 以外のネットワークを、remainingNodes のいずれかへ引き継ぐ。
	// 引き継げる follower が無いネットワークは、他のノードで使われないため、etcd から削除する。
	// 残すと、存在しないノードの head が残り続ける
	HandOverHeadNetworks(nodeName string, remainingNodes []string) error
	// 離脱ノードの follower ネットワークを削除する。残すと、再参加時のメンバー同期で削除日時が設定され、
	// 同名ネットワークへの削除伝播により head の mgmt 等が削除対象になる
	DeleteFollowerNetworks(nodeName string) error
	// すべての仮想ネットワーク（head と follower）を返す
	ListNetworks() ([]api.VirtualNetwork, error)
	// 指定ノードが保持する仮想ネットワーク（head と follower）を返す
	ListNetworksOnNode(nodeName string) ([]api.VirtualNetwork, error)
	// 仮想ネットワークの IP アドレスの割り当て記録を、持ち主が存続するかとともに返す
	ListAllocatedIPs(network api.VirtualNetwork) ([]AllocatedIP, error)
	// 離脱ノードの follower ネットワークに対応する、ローカルの libvirt ネットワーク名を返す
	ListFollowerNetworkNames(nodeName string) ([]string, error)
	// スケジューラーが、ノードへ新しい VM を配置しないようにする
	CordonNode(nodeName string) error
	// VM やネットワークなど、クラスタへ引き継がれない管理対象のキーを返す
	ListManagedObjects() ([]string, error)
	// 指定ノードに割り当てられた VM を返す
	ListServersOnNode(nodeName string) ([]ServerRef, error)
	// ステータスを STOPPING にして、ノードのコントローラーにシャットダウンを依頼する
	StopServer(id string) error
	// 削除日時をセットして、ノードのコントローラーに削除を依頼する
	DeleteServer(id string) error
	// 指定したボリュームのうち、etcd にまだ残っているものの ID を返す
	ExistingVolumeIDs(ids []string) ([]string, error)

	// クラスタ共有設定。GetClusterConfig は、楽観ロックに使う ModRevision も返す。未登録なら db.ErrNotFound。
	// PutClusterConfig は、expectedRev が ModRevision と一致するときだけ更新する（未登録なら 0 を指定）。
	// 一致しなければ db.ErrUpdateConflict を返す
	GetClusterConfig() (*db.ClusterConfigRecord, int64, error)
	PutClusterConfig(config json.RawMessage, updatedBy string, expectedRev int64) error
	// 共有設定を削除する（init のロールバック用）。登録されていなくても、エラーにしない
	DeleteClusterConfig() error
	// ノードごとの上書き。ListNodeOverrides は、ノード名をキーにして返す（1 件も無ければ空のマップ）
	ListNodeOverrides() (map[string]json.RawMessage, error)
	PutNodeOverrides(node string, overrides json.RawMessage) error
	DeleteNodeOverrides(node string) error
	// クラスタ共有の TLS の証明書と鍵。未登録なら db.ErrNotFound
	GetClusterTLS() (*db.ClusterTLS, error)
	PutClusterTLS(certPEM, keyPEM []byte, updatedBy string) error
	DeleteClusterTLS() error
	// クラスタ共有設定、node_overrides、TLS を更新する操作（push）を直列化するロックを取得する
	LockClusterConfig() (unlock func(), err error)
	Close() error
}

// ServerRef は、離脱するノード上の VM の識別情報
type ServerRef struct {
	ID         string
	Name       string
	StatusCode int
	// サーバーの削除と共に削除されるボリューム（ブート／非永続データ）の ID
	VolumeIDs []string
}

// AllocatedIP は、IP アドレスの割り当て記録。Owner は、割り当て時に渡された名前（VM 名など）
type AllocatedIP struct {
	IP         string
	Owner      string
	OwnerAlive bool
}

func (a AllocatedIP) String() string {
	return fmt.Sprintf("%s(%s)", a.IP, a.Owner)
}

// Env は OS への副作用をまとめたもので、テストで差し替える。
type Env struct {
	ConfigPath string
	DropInPath string
	// 共有設定のキャッシュの保存先
	CachePath string

	IsRoot        func() bool
	InterfaceIPv4 func(name string) (string, error)
	InterfaceMTU  func(name string) (int, error)
	Systemctl     func(args ...string) error
	// etcd.service に設定された環境変数（systemctl show -p Environment の値）を返す
	EtcdEnvironment func() (string, error)
	UnitActive      func(unit string) bool
	HostID          func() (string, error)
	EtcdHealth      func(ctx context.Context, url string) error
	OpenStore       func(url string) (ClusterStore, error)
	NewClusterID    func() string
	Now             func() time.Time

	// 外部コマンドを実行して標準出力を返す（ovs-vsctl など）
	Run func(name string, args ...string) (string, error)

	WaitTimeout     time.Duration
	ShutdownTimeout time.Duration
	DeleteTimeout   time.Duration
	PollInterval    time.Duration
}

func DefaultEnv() *Env {
	return &Env{
		ConfigPath:      DefaultConfigPath,
		DropInPath:      DefaultDropInPath,
		CachePath:       marmotd.DefaultClusterConfigCachePath,
		IsRoot:          func() bool { return os.Geteuid() == 0 },
		InterfaceIPv4:   interfaceIPv4,
		InterfaceMTU:    interfaceMTU,
		Systemctl:       systemctl,
		EtcdEnvironment: etcdEnvironment,
		UnitActive:      unitActive,
		HostID:          hostID,
		EtcdHealth:      etcdHealth,
		OpenStore:       openDBStore,
		NewClusterID:    uuid.NewString,
		Now:             time.Now,
		Run:             runCommand,
		WaitTimeout:     30 * time.Second,
		ShutdownTimeout: 120 * time.Second,
		DeleteTimeout:   300 * time.Second,
		PollInterval:    time.Second,
	}
}

func interfaceIPv4(name string) (string, error) {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return "", fmt.Errorf("interface %q not found: %w", name, err)
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return "", fmt.Errorf("failed to get addresses of %q: %w", name, err)
	}
	for _, addr := range addrs {
		if ipNet, ok := addr.(*net.IPNet); ok {
			if ip4 := ipNet.IP.To4(); ip4 != nil {
				return ip4.String(), nil
			}
		}
	}
	return "", fmt.Errorf("interface %q has no IPv4 address", name)
}

func interfaceMTU(name string) (int, error) {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return 0, fmt.Errorf("interface %q not found: %w", name, err)
	}
	return iface.MTU, nil
}

// overlayMTU は、underlay の MTU から Geneve カプセル化のオーバーヘッドを引いた、
// ゲスト NIC に設定すべき MTU を返す。
func overlayMTU(underlayMTU int) (int, error) {
	mtu := underlayMTU - GeneveOverhead
	if mtu < minOverlayMTU {
		return 0, fmt.Errorf("underlay の MTU %d が小さすぎます（Geneve のオーバーヘッド %d を引いた %d が最小値 %d 未満）", underlayMTU, GeneveOverhead, mtu, minOverlayMTU)
	}
	return mtu, nil
}

func systemctl(args ...string) error {
	out, err := exec.Command("systemctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s failed: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func etcdEnvironment() (string, error) {
	out, err := exec.Command("systemctl", "show", EtcdUnit, "-p", "Environment", "--value").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func runCommand(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", fmt.Errorf("%s %s failed: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func unitActive(unit string) bool {
	return exec.Command("systemctl", "is-active", "--quiet", unit).Run() == nil
}

// marmotd が HOSTID として登録する値と同じ形式（8桁の16進数）で返す
func hostID() (string, error) {
	out, err := exec.Command("hostid").Output()
	if err != nil {
		return "", fmt.Errorf("hostid command failed: %w", err)
	}
	text := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(string(out))), "0x")
	v, err := strconv.ParseUint(text, 16, 32)
	if err != nil || v == 0 {
		return "", fmt.Errorf("hostid command returned an unexpected value: %q", strings.TrimSpace(string(out)))
	}
	return fmt.Sprintf("%08x", v), nil
}

func etcdHealth(ctx context.Context, url string) error {
	cli, err := etcd.New(etcd.Config{Endpoints: []string{url}, DialTimeout: 3 * time.Second})
	if err != nil {
		return err
	}
	defer func() { _ = cli.Close() }()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err = cli.Status(ctx, url)
	return err
}

type dbStore struct {
	d *db.Database
}

func openDBStore(url string) (ClusterStore, error) {
	d, err := db.NewDatabase(url)
	if err != nil {
		return nil, err
	}
	return &dbStore{d: d}, nil
}

func (s *dbStore) GetClusterInfo() (*api.ClusterInfo, error) { return s.d.GetClusterInfo() }
func (s *dbStore) PutClusterInfo(info api.ClusterInfo) error { return s.d.PutClusterInfo(info) }
func (s *dbStore) Close() error                              { return s.d.Close() }

func (s *dbStore) GetClusterConfig() (*db.ClusterConfigRecord, int64, error) {
	return s.d.GetClusterConfig()
}

func (s *dbStore) LockClusterConfig() (func(), error) {
	return s.d.LockClusterConfig()
}

func (s *dbStore) PutClusterConfig(config json.RawMessage, updatedBy string, expectedRev int64) error {
	return s.d.PutClusterConfig(config, updatedBy, expectedRev)
}

func (s *dbStore) DeleteClusterConfig() error { return s.d.DeleteClusterConfig() }

func (s *dbStore) ListNodeOverrides() (map[string]json.RawMessage, error) {
	return s.d.ListNodeOverrides()
}

func (s *dbStore) PutNodeOverrides(node string, overrides json.RawMessage) error {
	return s.d.PutNodeOverrides(node, overrides)
}

func (s *dbStore) DeleteNodeOverrides(node string) error { return s.d.DeleteNodeOverrides(node) }

func (s *dbStore) GetClusterTLS() (*db.ClusterTLS, error) { return s.d.GetClusterTLS() }

func (s *dbStore) PutClusterTLS(certPEM, keyPEM []byte, updatedBy string) error {
	return s.d.PutClusterTLS(certPEM, keyPEM, updatedBy)
}

func (s *dbStore) DeleteClusterTLS() error { return s.d.DeleteClusterTLS() }

func (s *dbStore) DeleteClusterInfo() error {
	ctx, cancel := context.WithTimeout(s.d.Ctx, 5*time.Second)
	defer cancel()
	_, err := s.d.Cli.Delete(ctx, db.ClusterInfoKey)
	return err
}

func (s *dbStore) ListHostStatus() ([]api.HostStatus, error) { return s.d.GetAllHostStatus() }

func (s *dbStore) GetOvnCentral() (*db.OvnCentral, error) { return s.d.GetOvnCentral() }

func (s *dbStore) ListSchedulerElectionCandidates() ([]string, error) {
	return s.d.ListSchedulerElectionCandidates()
}

func (s *dbStore) CordonNode(nodeName string) error {
	return s.d.SetHostUnschedulable(nodeName, true, api.Operator)
}

func (s *dbStore) DeleteHostStatus(nodeName string) error {
	ctx, cancel := context.WithTimeout(s.d.Ctx, 5*time.Second)
	defer cancel()
	_, err := s.d.Cli.Delete(ctx, db.HostStatusPrefix+"/"+nodeName)
	return err
}

func (s *dbStore) HandOverManagementHead(nodeName string, remainingNodes []string) error {
	if len(remainingNodes) == 0 {
		return nil
	}
	networks, err := s.d.GetVirtualNetworks()
	if err != nil {
		return err
	}
	for _, n := range networks {
		if n.Metadata.Name != db.ManagementNetworkName || n.Metadata.NodeName == nil || strings.TrimSpace(*n.Metadata.NodeName) != nodeName {
			continue
		}
		if n.Metadata.Labels != nil && db.GetNetworkSyncRole(*n.Metadata.Labels) == "follower" {
			continue
		}
		if _, err := s.d.HandOverNetworkHead(api.VirtualNetworkID(n), remainingNodes); err != nil {
			return err
		}
	}
	return nil
}

func (s *dbStore) HandOverHeadNetworks(nodeName string, remainingNodes []string) error {
	networks, err := s.d.GetVirtualNetworks()
	if err != nil {
		return err
	}
	for _, n := range networks {
		if n.Metadata.Name == db.ManagementNetworkName || n.Metadata.NodeName == nil || strings.TrimSpace(*n.Metadata.NodeName) != nodeName {
			continue
		}
		if n.Metadata.Labels != nil && db.GetNetworkSyncRole(*n.Metadata.Labels) == "follower" {
			continue
		}
		id := api.VirtualNetworkID(n)
		_, err := s.d.HandOverNetworkHead(id, remainingNodes)
		if errors.Is(err, db.ErrNoHeadCandidate) {
			err = s.deleteUnsharedNetwork(n)
		}
		if err != nil {
			return fmt.Errorf("ネットワーク %s(%s): %w", n.Metadata.Name, id, err)
		}
	}
	return nil
}

// deleteUnsharedNetwork は、引き継ぎ先の follower が無いネットワークを削除する。
// 持ち主が存続する IP アドレスの割り当てがある場合は、同名の他の head ネットワークへ IPAM を付け替えてから削除する。
// 付け替えは n の削除と同じトランザクションで行う。付け替えられない場合は、何も削除せずにエラーを返す。
func (s *dbStore) deleteUnsharedNetwork(n api.VirtualNetwork) error {
	// VIP の割り当てから DNS 登録までの途中の予約を、持ち主不在と誤判定しないよう排他する
	unlockVip, err := s.d.LockLoadBalancerVip()
	if err != nil {
		return err
	}
	defer unlockVip()

	ips, err := s.ListAllocatedIPs(n)
	if err != nil {
		return err
	}
	var inUse []string
	for _, ip := range ips {
		if ip.OwnerAlive {
			inUse = append(inUse, ip.String())
		}
	}
	if len(inUse) > 0 {
		if err := s.rehomeIPAM(n); err != nil {
			return fmt.Errorf("使用中の IP アドレス（%s）の IPAM を付け替えられないため、削除しません: %w", strings.Join(inUse, ", "), err)
		}
		return nil
	}
	for _, ip := range ips {
		if strings.TrimSpace(ip.Owner) == "" {
			if err := s.d.ReleaseIP(api.VirtualNetworkID(n), *n.Spec.IpNetworkId, ip.IP); err != nil {
				return err
			}
			continue
		}
		if err := s.d.ReleaseIPIfOwned(api.VirtualNetworkID(n), *n.Spec.IpNetworkId, ip.IP, ip.Owner); err != nil {
			return fmt.Errorf("IP アドレス %s の解放に失敗したため、削除を中止します: %w", ip, err)
		}
	}
	return s.d.DeleteVirtualNetworkById(api.VirtualNetworkID(n))
}

// rehomeIPAM は、n の IPAM を、n の削除後に名前引きされる同名の head ネットワークへ付け替え、n を削除する。
func (s *dbStore) rehomeIPAM(n api.VirtualNetwork) error {
	target, err := s.d.FindIPAMRehomeTarget(n)
	if errors.Is(err, db.ErrNotFound) {
		return fmt.Errorf("付け替え先となる同名の head ネットワークがありません")
	} else if err != nil {
		return err
	}
	if target.Status != nil && target.Status.DeletionTimeStamp != nil {
		return fmt.Errorf("付け替え先のネットワーク %s は削除要求済みです", api.VirtualNetworkID(target))
	}
	return s.d.RehomeIPNetwork(api.VirtualNetworkID(n), api.VirtualNetworkID(target))
}

func (s *dbStore) ListAllocatedIPs(n api.VirtualNetwork) ([]AllocatedIP, error) {
	if n.Spec.IpNetworkId == nil {
		return nil, nil
	}
	records, err := s.d.GetAllocatedIPs(api.VirtualNetworkID(n), *n.Spec.IpNetworkId)
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, nil
	}

	servers, err := s.d.GetServers()
	if err != nil {
		return nil, err
	}
	engines, err := s.d.GetKubernetesEngines()
	if err != nil {
		return nil, err
	}
	serverNames := map[string]bool{}
	for _, sv := range servers {
		serverNames[sv.Metadata.Name] = true
	}
	engineIDs := map[string]bool{}
	for _, ke := range engines {
		engineIDs[api.KubernetesEngineID(ke)] = true
	}

	ips := make([]AllocatedIP, 0, len(records))
	for _, rec := range records {
		ip := AllocatedIP{IP: rec.IpAddress, Owner: strings.TrimSpace(derefString(rec.HostId))}
		switch {
		case serverNames[ip.Owner]:
			ip.OwnerAlive = true
		case strings.HasPrefix(ip.Owner, "mke-control-plane-host-"):
			ip.OwnerAlive = engineIDs[strings.TrimPrefix(ip.Owner, "mke-control-plane-host-")]
		case strings.HasPrefix(ip.Owner, "mke-control-plane-"):
			ip.OwnerAlive = engineIDs[strings.TrimPrefix(ip.Owner, "mke-control-plane-")]
		case ip.Owner != "":
			// Kubernetes の LoadBalancer VIP は、FQDN を持ち主にして、内部 DNS に登録される
			vip, err := s.d.GetDnsEntryFQDN(ip.Owner)
			if err != nil && !errors.Is(err, db.ErrNotFound) {
				return nil, err
			}
			ip.OwnerAlive = err == nil && strings.TrimSpace(vip) != ""
		}
		ips = append(ips, ip)
	}
	return ips, nil
}

func (s *dbStore) ListNetworks() ([]api.VirtualNetwork, error) {
	return s.d.GetVirtualNetworks()
}

func (s *dbStore) ListNetworksOnNode(nodeName string) ([]api.VirtualNetwork, error) {
	networks, err := s.d.GetVirtualNetworks()
	if err != nil {
		return nil, err
	}
	var onNode []api.VirtualNetwork
	for _, n := range networks {
		if n.Metadata.NodeName != nil && strings.TrimSpace(*n.Metadata.NodeName) == nodeName {
			onNode = append(onNode, n)
		}
	}
	return onNode, nil
}

func (s *dbStore) ListFollowerNetworkNames(nodeName string) ([]string, error) {
	networks, err := s.d.GetVirtualNetworks()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, n := range networks {
		if n.Metadata.NodeName == nil || strings.TrimSpace(*n.Metadata.NodeName) != nodeName {
			continue
		}
		if n.Metadata.Labels == nil || db.GetNetworkSyncRole(*n.Metadata.Labels) != "follower" {
			continue
		}
		if name := strings.TrimSpace(n.Metadata.Name); name != "" {
			names = append(names, name)
		}
	}
	return names, nil
}

func (s *dbStore) DeleteFollowerNetworks(nodeName string) error {
	networks, err := s.d.GetVirtualNetworks()
	if err != nil {
		return err
	}
	for _, n := range networks {
		if n.Metadata.NodeName == nil || strings.TrimSpace(*n.Metadata.NodeName) != nodeName {
			continue
		}
		if n.Metadata.Labels == nil || db.GetNetworkSyncRole(*n.Metadata.Labels) != "follower" {
			continue
		}
		ctx, cancel := context.WithTimeout(s.d.Ctx, 5*time.Second)
		_, err := s.d.Cli.Delete(ctx, db.NetworkPrefix+"/"+api.VirtualNetworkID(n))
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *dbStore) ListServersOnNode(nodeName string) ([]ServerRef, error) {
	servers, err := s.d.GetServers()
	if err != nil {
		return nil, err
	}
	var refs []ServerRef
	for _, sv := range servers {
		if sv.Metadata.NodeName == nil || *sv.Metadata.NodeName != nodeName {
			continue
		}
		ref := ServerRef{ID: api.ServerID(sv), Name: sv.Metadata.Name}
		if sv.Status != nil {
			ref.StatusCode = sv.Status.StatusCode
		}
		if sv.Spec.BootVolume != nil && api.VolumeID(*sv.Spec.BootVolume) != "" {
			ref.VolumeIDs = append(ref.VolumeIDs, api.VolumeID(*sv.Spec.BootVolume))
		}
		if sv.Spec.Storage != nil {
			for _, vol := range *sv.Spec.Storage {
				if (vol.Spec.Persistent != nil && *vol.Spec.Persistent) || api.VolumeID(vol) == "" {
					continue
				}
				ref.VolumeIDs = append(ref.VolumeIDs, api.VolumeID(vol))
			}
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

func (s *dbStore) StopServer(id string) error {
	return s.d.UpdateServerStatus(id, db.SERVER_STOPPING, "")
}

func (s *dbStore) DeleteServer(id string) error { return s.d.SetDeleteTimestamp(id) }

func (s *dbStore) ExistingVolumeIDs(ids []string) ([]string, error) {
	var existing []string
	for _, id := range ids {
		ctx, cancel := context.WithTimeout(s.d.Ctx, 5*time.Second)
		resp, err := s.d.Cli.Get(ctx, db.VolumePrefix+"/"+id, etcd.WithCountOnly())
		cancel()
		if err != nil {
			return nil, err
		}
		if resp.Count > 0 {
			existing = append(existing, id)
		}
	}
	return existing, nil
}

// marmotd が自動作成する予約ネットワーク。管理対象としては数えない
// host-bridge は libvirt 上の実体が etcd へ自動インポートされるため、同様に除外する
var autoManagedNetworkNames = map[string]bool{
	"mgmt":        true,
	"host-bridge": true,
}

func (s *dbStore) ListManagedObjects() ([]string, error) {
	prefixes := []string{
		db.ServerPrefix, db.VolumePrefix, db.NetworkPrefix, db.GatewayPrefix, db.VpnGatewayPrefix,
		db.LoadBalancerPrefix, db.NetworkLoadBalancerPrefix, db.KubernetesEnginePrefix,
	}
	var found []string
	for _, prefix := range prefixes {
		ctx, cancel := context.WithTimeout(s.d.Ctx, 5*time.Second)
		resp, err := s.d.Cli.Get(ctx, prefix+"/", etcd.WithPrefix())
		cancel()
		if err != nil {
			return nil, err
		}
		for _, kv := range resp.Kvs {
			key := string(kv.Key)
			if prefix == db.NetworkPrefix {
				if strings.Contains(key, "/ip_network/") {
					continue
				}
				var vnet api.VirtualNetwork
				if json.Unmarshal(kv.Value, &vnet) == nil && autoManagedNetworkNames[vnet.Metadata.Name] {
					continue
				}
			}
			found = append(found, key)
		}
	}
	return found, nil
}

func isNotFound(err error) bool {
	return errors.Is(err, db.ErrNotFound)
}
