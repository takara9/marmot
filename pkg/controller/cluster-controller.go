package controller

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
)

const CLUSTER_CONTROLLER_INTERVAL = 5 * time.Second

// clusterStore は、クラスタコントローラーが使うデータベースの操作。
type clusterStore interface {
	GetClusterInfo() (*api.ClusterInfo, error)
	GetAllHostStatus() ([]api.HostStatus, error)
	UpdateHostHealth(nodeName string, u db.HostHealthUpdate) error
	SetHostUnschedulable(nodeName string, unschedulable bool, by api.HostStatusUnschedulableBy) error
	GetServers() (api.Servers, error)
	UpdateServerStatusIfCode(id string, expectedStatus, status int, message string) (bool, error)
	GetVolumes() ([]api.Volume, error)
	UpdateVolumeStatusIfCode(id string, expectedStatus, status int, message string) (bool, error)
	GetImages() ([]api.Image, error)
	UpdateImageStatusIfCode(id string, expectedStatus, status int, message string) (bool, error)
	GetVirtualNetworks() ([]api.VirtualNetwork, error)
	UpdateVirtualNetworkStatusIfCode(id string, expectedStatus, status int, message string) (bool, error)
	GetGateways() ([]api.Gateway, error)
	UpdateGatewayStatusIfCode(id string, expectedStatus, status int, message string) (bool, error)
	GetVpnGateways() ([]api.VpnGateway, error)
	UpdateVpnGatewayStatusIfCode(id string, expectedStatus, status int, message string) (bool, error)
	GetLoadBalancers() ([]api.ApplicationLoadBalancer, error)
	UpdateLoadBalancerStatusIfCode(id string, expectedStatus, status int, message string) (bool, error)
	GetNetworkLoadBalancers() ([]api.NetworkLoadBalancer, error)
	UpdateNetworkLoadBalancerStatusIfCode(id string, expectedStatus, status int, message string) (bool, error)
}

// clusterController は、スケジューラーのリーダーで動き、ノードの状態を判定して、必要な処置をとる。
// 処置は、判定結果の保存、自動 cordon と uncordon、サーバーの UNKNOWN への更新、ログへの出力まで。
// サーバーの再配置、強制停止、自動フェイルオーバーは行わない。
type clusterController struct {
	store    clusterStore
	self     string
	isLeader func() bool
	now      func() time.Time

	judge          *clusterHealthJudge
	lastRun        time.Time
	lastSkipReason string
	stopChan       chan struct{}
	doneChan       chan struct{}
	stopOnce       sync.Once
}

// StartClusterController はクラスタコントローラーを起動する。
// スケジューラーコントローラーより後に起動する。停止は、起動の逆順になるため、先に止まる。
func StartClusterController(node string, etcdUrl string) (*clusterController, error) {
	m, err := marmotd.NewMarmot(node, etcdUrl)
	if err != nil {
		slog.Error("Failed to create marmot instance for cluster controller", "err", err)
		return nil, err
	}

	c := &clusterController{
		store: m.Db,
		self:  node,
		isLeader: func() bool {
			return marmotd.IsSchedulerLeader(node, nil)
		},
		now:      time.Now,
		judge:    newClusterHealthJudge(),
		stopChan: make(chan struct{}),
		doneChan: make(chan struct{}),
	}

	ticker := time.NewTicker(CLUSTER_CONTROLLER_INTERVAL)
	go func() {
		defer ticker.Stop()
		defer close(c.doneChan)
		for {
			select {
			case <-ticker.C:
				c.clusterControllerLoop()
			case <-c.stopChan:
				slog.Debug("クラスタコントローラー停止")
				return
			}
		}
	}()
	return c, nil
}

// Stop はクラスタコントローラーを停止する。
func (c *clusterController) Stop() {
	if c == nil {
		return
	}
	c.stopOnce.Do(func() {
		if c.stopChan != nil {
			close(c.stopChan)
		}
	})
	if c.doneChan != nil {
		<-c.doneChan
	}
}

// clusterControllerLoop は、制御ループの1回分。
func (c *clusterController) clusterControllerLoop() {
	if !c.isLeader() {
		// リーダーでなくなったら、連続確認の回数を捨てる。次にリーダーになったときに、数え直す
		c.judge = newClusterHealthJudge()
		c.lastRun = time.Time{}
		c.lastSkipReason = ""
		return
	}

	// クラスタが有効でない（シングルノード）場合は、何もしない
	if _, err := c.store.GetClusterInfo(); err != nil {
		if !errors.Is(err, db.ErrNotFound) {
			slog.Warn("GetClusterInfo() failed; クラスタコントローラーの判定をスキップ", "err", err)
		}
		return
	}

	hosts, err := c.store.GetAllHostStatus()
	if err != nil {
		slog.Error("GetAllHostStatus() failed; クラスタコントローラーの判定をスキップ", "err", err)
		return
	}

	// 読み取りの間にリーダーでなくなった場合は、古い情報で保存や処置をしない
	if !c.isLeader() {
		return
	}

	now := c.now()
	// 壁時計と単調時計の差で、時刻の飛びを検出するため、判定には単調時計を含まない時刻を渡す
	wall := now.Round(0)
	var monoSinceLast time.Duration
	if !c.lastRun.IsZero() {
		monoSinceLast = now.Sub(c.lastRun)
	}
	c.lastRun = now

	result := c.judge.Judge(c.self, hosts, wall, monoSinceLast)
	if result.SkipReason != "" {
		if result.SkipReason != c.lastSkipReason {
			slog.Warn("判定側の異常の疑いがあるため、ノードの状態判定と処置をスキップ", "reason", result.SkipReason)
		}
		c.lastSkipReason = result.SkipReason
		return
	}
	c.lastSkipReason = ""

	byName := make(map[string]api.HostStatus, len(hosts))
	for _, h := range hosts {
		if h.NodeName != nil {
			byName[strings.TrimSpace(*h.NodeName)] = h
		}
	}

	for _, v := range result.Verdicts {
		// 各ノードの保存と処置の前に、リーダー資格を再確認する
		if !c.isLeader() {
			slog.Warn("リーダーでなくなったため、残りのノードの保存と処置を中断")
			return
		}
		host := byName[v.NodeName]
		if shouldWriteHealth(host, v, c.self, wall) {
			err := c.store.UpdateHostHealth(v.NodeName, db.HostHealthUpdate{
				State:                 v.State,
				LastObservedHeartbeat: v.LastHeartbeat,
				JudgedAt:              wall,
				JudgedBy:              c.self,
			})
			if err != nil {
				// 保存できなかった場合は、保存済みの状態と食い違うため、処置せず、次の周期でやり直す
				slog.Info("UpdateHostHealth() failed, next attempt will retry", "node", v.NodeName, "state", v.State, "err", err)
				continue
			}
			logHealthTransition(v)
		}
		c.act(v, host)
	}
}

// logHealthTransition は、ノードの状態が変わったときに、ログへ出力する。
// 未判定からの最初の判定は、遷移として扱わない。
func logHealthTransition(v healthVerdict) {
	if !v.Changed || v.Previous == nil {
		return
	}
	attrs := []any{"node", v.NodeName, "from", string(*v.Previous), "to", string(v.State)}
	if v.LastHeartbeat != nil {
		attrs = append(attrs, "lastHeartbeat", v.LastHeartbeat.Format(time.RFC3339))
	}
	switch v.State {
	case api.Down, api.Suspect:
		slog.Warn("ノードの状態が変わりました", attrs...)
	default:
		slog.Info("ノードの状態が変わりました", attrs...)
	}
}

// act は、判定結果に応じて、cordon の設定と、サーバーとボリュームの状態更新を行う。どの処置も、繰り返して実行しても安全。
func (c *clusterController) act(v healthVerdict, host api.HostStatus) {
	switch v.State {
	case api.Down:
		c.cordon(v.NodeName, host)
		c.markServersUnknown(v.NodeName)
		c.markVolumesUnknown(v.NodeName)
		c.markImagesUnknown(v.NodeName)
		c.markNetworksUnknown(v.NodeName)
		c.markGatewaysUnknown(v.NodeName)
		c.markVpnGatewaysUnknown(v.NodeName)
		c.markLoadBalancersUnknown(v.NodeName)
		c.markNetworkLoadBalancersUnknown(v.NodeName)
	case api.Active:
		c.uncordon(v.NodeName, host)
	}
}

// cordon は、Down のノードを、配置対象から外す。すでに配置禁止のノードは、設定者を含めて変えない。
func (c *clusterController) cordon(node string, host api.HostStatus) {
	if host.Unschedulable != nil && *host.Unschedulable {
		return
	}
	if err := c.store.SetHostUnschedulable(node, true, api.Controller); err != nil {
		slog.Error("SetHostUnschedulable() failed", "node", node, "err", err)
		return
	}
	slog.Warn("停止したノードを自動で cordon しました", "node", node)
}

// uncordon は、コントローラーが cordon したノードだけを、配置対象に戻す。
// 運用者が cordon したノードと、設定者が不明なノードは、戻さない。
func (c *clusterController) uncordon(node string, host api.HostStatus) {
	if host.Unschedulable == nil || !*host.Unschedulable {
		return
	}
	if host.UnschedulableBy == nil || *host.UnschedulableBy != api.Controller {
		return
	}
	if err := c.store.SetHostUnschedulable(node, false, api.Controller); err != nil {
		slog.Error("SetHostUnschedulable() failed", "node", node, "err", err)
		return
	}
	slog.Info("復帰したノードの cordon を自動で解除しました", "node", node)
}

// serverStatusesMarkedUnknown は、割当ノードが Down のときに、UNKNOWN にするサーバーの状態。
// STOPPED、PROVISIONING、PENDING などは、そのまま残す。
var serverStatusesMarkedUnknown = []int{db.SERVER_RUNNING, db.SERVER_STARTING, db.SERVER_STOPPING}

// markServersUnknown は、Down のノードに割り当てられたサーバーを、UNKNOWN にする。
// 再配置、強制停止、起動、停止、削除は行わない。VM は動作を続けている可能性がある。
func (c *clusterController) markServersUnknown(node string) {
	servers, err := c.store.GetServers()
	if err != nil {
		slog.Error("GetServers() failed", "node", node, "err", err)
		return
	}
	message := fmt.Sprintf("ノード %s と疎通がありません。VM は動作を続けている可能性があります。別ノードでの起動は、二重起動（Split Brain）の危険があります", node)
	for _, s := range servers {
		if s.Metadata.NodeName == nil || strings.TrimSpace(*s.Metadata.NodeName) != node || s.Status == nil {
			continue
		}
		from := s.Status.StatusCode
		if !isServerStatusMarkedUnknown(from) {
			continue
		}
		applied, err := c.store.UpdateServerStatusIfCode(api.ServerID(s), from, db.SERVER_UNKNOWN, message)
		if err != nil {
			slog.Error("UpdateServerStatusIfCode() failed", "serverId", api.ServerID(s), "node", node, "err", err)
			continue
		}
		if applied {
			slog.Warn("割当ノードと疎通がないため、サーバーを UNKNOWN にしました。VM は動作を続けている可能性があり、別ノードでの起動は Split Brain の危険があります",
				"serverId", api.ServerID(s), "serverName", s.Metadata.Name, "node", node, "from", db.ServerStatus[from])
		}
	}
}

func isServerStatusMarkedUnknown(status int) bool {
	for _, s := range serverStatusesMarkedUnknown {
		if s == status {
			return true
		}
	}
	return false
}

// markLoadBalancersUnknown は、所有ノード（metadata.nodeName）が Down の ALB の ACTIVE と DEGRADED を、UNKNOWN にする。
// 所有ノードのコントローラーが動かず、状態が固定されるため。作成中、エラー、削除中などの状態は、そのまま残す。
// バックエンドのサーバーが Down のノードにある場合は、所有ノードのコントローラーが、UNKNOWN にする。
func (c *clusterController) markLoadBalancersUnknown(node string) {
	loadBalancers, err := c.store.GetLoadBalancers()
	if err != nil {
		slog.Error("GetLoadBalancers() failed", "node", node, "err", err)
		return
	}
	message := fmt.Sprintf("所有ノード %s と疎通がありません。ALB の状態を確認できません", node)
	for _, lb := range loadBalancers {
		if lb.Metadata.NodeName == nil || strings.TrimSpace(*lb.Metadata.NodeName) != node || lb.Status == nil {
			continue
		}
		from := lb.Status.StatusCode
		if from != db.LOAD_BALANCER_ACTIVE && from != db.LOAD_BALANCER_DEGRADED {
			continue
		}
		applied, err := c.store.UpdateLoadBalancerStatusIfCode(api.LoadBalancerID(lb), from, db.LOAD_BALANCER_UNKNOWN, message)
		if err != nil {
			slog.Error("UpdateLoadBalancerStatusIfCode() failed", "id", api.LoadBalancerID(lb), "node", node, "err", err)
			continue
		}
		if applied {
			slog.Warn("所有ノードと疎通がないため、ALB を UNKNOWN にしました",
				"id", api.LoadBalancerID(lb), "name", lb.Metadata.Name, "node", node, "from", db.LoadBalancerStatus[from])
		}
	}
}

// markNetworkLoadBalancersUnknown は、所有ノード（metadata.nodeName）が Down の NLB の ACTIVE と DEGRADED を、UNKNOWN にする。
// 所有ノードのコントローラーが動かず、状態が固定されるため。作成中、エラー、削除中などの状態は、そのまま残す。
// バックエンドのサーバーが Down のノードにある場合は、所有ノードのコントローラーが、UNKNOWN にする。
func (c *clusterController) markNetworkLoadBalancersUnknown(node string) {
	loadBalancers, err := c.store.GetNetworkLoadBalancers()
	if err != nil {
		slog.Error("GetNetworkLoadBalancers() failed", "node", node, "err", err)
		return
	}
	message := fmt.Sprintf("所有ノード %s と疎通がありません。NLB の状態を確認できません", node)
	for _, lb := range loadBalancers {
		if lb.Metadata.NodeName == nil || strings.TrimSpace(*lb.Metadata.NodeName) != node || lb.Status == nil {
			continue
		}
		from := lb.Status.StatusCode
		if from != db.NETWORK_LOAD_BALANCER_ACTIVE && from != db.NETWORK_LOAD_BALANCER_DEGRADED {
			continue
		}
		applied, err := c.store.UpdateNetworkLoadBalancerStatusIfCode(api.NetworkLoadBalancerID(lb), from, db.NETWORK_LOAD_BALANCER_UNKNOWN, message)
		if err != nil {
			slog.Error("UpdateNetworkLoadBalancerStatusIfCode() failed", "id", api.NetworkLoadBalancerID(lb), "node", node, "err", err)
			continue
		}
		if applied {
			slog.Warn("所有ノードと疎通がないため、NLB を UNKNOWN にしました",
				"id", api.NetworkLoadBalancerID(lb), "name", lb.Metadata.Name, "node", node, "from", db.NetworkLoadBalancerStatus[from])
		}
	}
}

// markVpnGatewaysUnknown は、所有ノード（metadata.nodeName）が Down の VPN ゲートウェイの ACTIVE を、UNKNOWN にする。
// 所有ノードのコントローラーが動かず、状態が固定されるため。作成中、エラー、削除中などの状態は、そのまま残す。
// バックエンドのサーバーが Down のノードにある場合は、所有ノードのコントローラーが、UNKNOWN にする。
func (c *clusterController) markVpnGatewaysUnknown(node string) {
	vpnGateways, err := c.store.GetVpnGateways()
	if err != nil {
		slog.Error("GetVpnGateways() failed", "node", node, "err", err)
		return
	}
	message := fmt.Sprintf("所有ノード %s と疎通がありません。VPN ゲートウェイの状態を確認できません", node)
	for _, vpn := range vpnGateways {
		if vpn.Metadata.NodeName == nil || strings.TrimSpace(*vpn.Metadata.NodeName) != node || vpn.Status == nil {
			continue
		}
		if vpn.Status.StatusCode != db.VPN_GATEWAY_ACTIVE {
			continue
		}
		applied, err := c.store.UpdateVpnGatewayStatusIfCode(api.VpnGatewayID(vpn), db.VPN_GATEWAY_ACTIVE, db.VPN_GATEWAY_UNKNOWN, message)
		if err != nil {
			slog.Error("UpdateVpnGatewayStatusIfCode() failed", "id", api.VpnGatewayID(vpn), "node", node, "err", err)
			continue
		}
		if applied {
			slog.Warn("所有ノードと疎通がないため、VPN ゲートウェイを UNKNOWN にしました",
				"id", api.VpnGatewayID(vpn), "name", vpn.Metadata.Name, "node", node)
		}
	}
}

// markGatewaysUnknown は、所有ノード（metadata.nodeName）が Down のゲートウェイの ACTIVE を、UNKNOWN にする。
// 所有ノードのコントローラーが動かず、状態が固定されるため。作成中、エラー、削除中などの状態は、そのまま残す。
// バックエンドのサーバーが Down のノードにある場合は、所有ノードのコントローラーが、UNKNOWN にする。
func (c *clusterController) markGatewaysUnknown(node string) {
	gateways, err := c.store.GetGateways()
	if err != nil {
		slog.Error("GetGateways() failed", "node", node, "err", err)
		return
	}
	message := fmt.Sprintf("所有ノード %s と疎通がありません。ゲートウェイの状態を確認できません", node)
	for _, gw := range gateways {
		if gw.Metadata.NodeName == nil || strings.TrimSpace(*gw.Metadata.NodeName) != node || gw.Status == nil {
			continue
		}
		if gw.Status.StatusCode != db.GATEWAY_ACTIVE {
			continue
		}
		applied, err := c.store.UpdateGatewayStatusIfCode(api.GatewayID(gw), db.GATEWAY_ACTIVE, db.GATEWAY_UNKNOWN, message)
		if err != nil {
			slog.Error("UpdateGatewayStatusIfCode() failed", "gatewayId", api.GatewayID(gw), "node", node, "err", err)
			continue
		}
		if applied {
			slog.Warn("所有ノードと疎通がないため、ゲートウェイを UNKNOWN にしました",
				"gatewayId", api.GatewayID(gw), "gatewayName", gw.Metadata.Name, "node", node)
		}
	}
}

// markNetworksUnknown は、Down のノードに割り当てられたネットワークの ACTIVE を、UNKNOWN にする。
// 対象は、フォロワーと、他のノードにフォロワーを持たないヘッド（ノード専用の host-bridge など）。
// フォロワーを持つヘッドは、オーバーレイ全体の整合の処理への影響を確認するまで、対象外とする。
// 作成中、同期待ち、削除中、エラーなどの状態は、そのまま残す。
func (c *clusterController) markNetworksUnknown(node string) {
	networks, err := c.store.GetVirtualNetworks()
	if err != nil {
		slog.Error("GetVirtualNetworks() failed", "node", node, "err", err)
		return
	}
	headsWithFollowers := marmotd.HeadNetworkIDsWithFollowers(networks)
	message := fmt.Sprintf("ノード %s と疎通がありません。ネットワークの実体を確認できません", node)
	for _, vnet := range networks {
		if vnet.Metadata.NodeName == nil || strings.TrimSpace(*vnet.Metadata.NodeName) != node || vnet.Status == nil {
			continue
		}
		if vnet.Status.StatusCode != db.NETWORK_ACTIVE || !marmotd.IsNetworkUnknownTarget(vnet, headsWithFollowers) {
			continue
		}
		applied, err := c.store.UpdateVirtualNetworkStatusIfCode(api.VirtualNetworkID(vnet), db.NETWORK_ACTIVE, db.NETWORK_UNKNOWN, message)
		if err != nil {
			slog.Error("UpdateVirtualNetworkStatusIfCode() failed", "networkId", api.VirtualNetworkID(vnet), "node", node, "err", err)
			continue
		}
		if applied {
			slog.Warn("割当ノードと疎通がないため、ネットワークを UNKNOWN にしました",
				"networkId", api.VirtualNetworkID(vnet), "networkName", vnet.Metadata.Name, "node", node)
		}
	}
}

// markImagesUnknown は、Down のノードに割り当てられたフォロワーのイメージの AVAILABLE を、UNKNOWN にする。
// ヘッドのイメージは、他のノードのフォロワーの同期元になるため、影響を確認するまで、対象外とする。
// 作成中、同期待ち、削除中などの状態は、そのまま残す。
func (c *clusterController) markImagesUnknown(node string) {
	images, err := c.store.GetImages()
	if err != nil {
		slog.Error("GetImages() failed", "node", node, "err", err)
		return
	}
	message := fmt.Sprintf("ノード %s と疎通がありません。イメージの実体を確認できません", node)
	for _, image := range images {
		if image.Metadata.NodeName == nil || strings.TrimSpace(*image.Metadata.NodeName) != node || image.Status == nil {
			continue
		}
		if image.Status.StatusCode != db.IMAGE_AVAILABLE || !marmotd.IsFollowerImage(image) {
			continue
		}
		applied, err := c.store.UpdateImageStatusIfCode(image.Metadata.Id, db.IMAGE_AVAILABLE, db.IMAGE_UNKNOWN, message)
		if err != nil {
			slog.Error("UpdateImageStatusIfCode() failed", "imageId", image.Metadata.Id, "node", node, "err", err)
			continue
		}
		if applied {
			slog.Warn("割当ノードと疎通がないため、イメージを UNKNOWN にしました",
				"imageId", image.Metadata.Id, "imageName", image.Metadata.Name, "node", node)
		}
	}
}

// markVolumesUnknown は、Down のノードに割り当てられたボリュームのうち、実体がノードのローカルにある
// もの（qcow2、lvm）の AVAILABLE を、UNKNOWN にする。
// ceph のボリュームは、実体がノードにないため、対象外。作成中や削除中などの状態は、そのまま残す。
func (c *clusterController) markVolumesUnknown(node string) {
	volumes, err := c.store.GetVolumes()
	if err != nil {
		slog.Error("GetVolumes() failed", "node", node, "err", err)
		return
	}
	message := fmt.Sprintf("ノード %s と疎通がありません。ボリュームの実体を確認できません", node)
	for _, vol := range volumes {
		if vol.Metadata.NodeName == nil || strings.TrimSpace(*vol.Metadata.NodeName) != node || vol.Status == nil {
			continue
		}
		if vol.Status.StatusCode != db.VOLUME_AVAILABLE || !marmotd.IsNodeLocalVolume(vol) {
			continue
		}
		applied, err := c.store.UpdateVolumeStatusIfCode(api.VolumeID(vol), db.VOLUME_AVAILABLE, db.VOLUME_UNKNOWN, message)
		if err != nil {
			slog.Error("UpdateVolumeStatusIfCode() failed", "volumeId", api.VolumeID(vol), "node", node, "err", err)
			continue
		}
		if applied {
			slog.Warn("割当ノードと疎通がないため、ボリュームを UNKNOWN にしました",
				"volumeId", api.VolumeID(vol), "volumeName", vol.Metadata.Name, "node", node)
		}
	}
}
