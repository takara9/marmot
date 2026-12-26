package controller

import (
	"errors"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type cordonCall struct {
	node          string
	unschedulable bool
	by            api.HostStatusUnschedulableBy
}

type statusCall struct {
	id   string
	from int
	to   int
	msg  string
}

type fakeClusterStore struct {
	clusterErr  error
	hosts       []api.HostStatus
	hostsErr    error
	servers     api.Servers
	healthErr   error
	healthCalls map[string][]db.HostHealthUpdate
	cordons     []cordonCall
	statuses    []statusCall
	getServers  int
	volumes     []api.Volume
	volStatuses []statusCall
	getVolumes  int
	images      []api.Image
	imgStatuses []statusCall
	getImages   int
	networks    []api.VirtualNetwork
	netStatuses []statusCall
	getNetworks int
	gateways    []api.Gateway
	gwStatuses  []statusCall
	getGateways int
	vpns        []api.VpnGateway
	vpnStatuses []statusCall
	getVpns     int
	lbs         []api.ApplicationLoadBalancer
	lbStatuses  []statusCall
	getLbs      int
	nlbs        []api.NetworkLoadBalancer
	nlbStatuses []statusCall
	getNlbs     int
}

func newFakeClusterStore() *fakeClusterStore {
	return &fakeClusterStore{healthCalls: map[string][]db.HostHealthUpdate{}}
}

func (f *fakeClusterStore) GetClusterInfo() (*api.ClusterInfo, error) {
	if f.clusterErr != nil {
		return nil, f.clusterErr
	}
	return &api.ClusterInfo{}, nil
}

func (f *fakeClusterStore) GetAllHostStatus() ([]api.HostStatus, error) {
	return f.hosts, f.hostsErr
}

func (f *fakeClusterStore) UpdateHostHealth(node string, u db.HostHealthUpdate) error {
	if f.healthErr != nil {
		return f.healthErr
	}
	f.healthCalls[node] = append(f.healthCalls[node], u)
	return nil
}

func (f *fakeClusterStore) SetHostUnschedulable(node string, unschedulable bool, by api.HostStatusUnschedulableBy) error {
	f.cordons = append(f.cordons, cordonCall{node, unschedulable, by})
	return nil
}

func (f *fakeClusterStore) GetServers() (api.Servers, error) {
	f.getServers++
	return f.servers, nil
}

func (f *fakeClusterStore) UpdateServerStatusIfCode(id string, expected, status int, message string) (bool, error) {
	f.statuses = append(f.statuses, statusCall{id, expected, status, message})
	return true, nil
}

func (f *fakeClusterStore) GetVolumes() ([]api.Volume, error) {
	f.getVolumes++
	return f.volumes, nil
}

func (f *fakeClusterStore) UpdateVolumeStatusIfCode(id string, expected, status int, message string) (bool, error) {
	f.volStatuses = append(f.volStatuses, statusCall{id, expected, status, message})
	return true, nil
}

func (f *fakeClusterStore) GetImages() ([]api.Image, error) {
	f.getImages++
	return f.images, nil
}

func (f *fakeClusterStore) UpdateImageStatusIfCode(id string, expected, status int, message string) (bool, error) {
	f.imgStatuses = append(f.imgStatuses, statusCall{id, expected, status, message})
	return true, nil
}

func (f *fakeClusterStore) GetVirtualNetworks() ([]api.VirtualNetwork, error) {
	f.getNetworks++
	return f.networks, nil
}

func (f *fakeClusterStore) UpdateVirtualNetworkStatusIfCode(id string, expected, status int, message string) (bool, error) {
	f.netStatuses = append(f.netStatuses, statusCall{id, expected, status, message})
	return true, nil
}

func (f *fakeClusterStore) GetGateways() ([]api.Gateway, error) {
	f.getGateways++
	return f.gateways, nil
}

func (f *fakeClusterStore) UpdateGatewayStatusIfCode(id string, expected, status int, message string) (bool, error) {
	f.gwStatuses = append(f.gwStatuses, statusCall{id, expected, status, message})
	return true, nil
}

func (f *fakeClusterStore) GetVpnGateways() ([]api.VpnGateway, error) {
	f.getVpns++
	return f.vpns, nil
}

func (f *fakeClusterStore) UpdateVpnGatewayStatusIfCode(id string, expected, status int, message string) (bool, error) {
	f.vpnStatuses = append(f.vpnStatuses, statusCall{id, expected, status, message})
	return true, nil
}

func (f *fakeClusterStore) GetLoadBalancers() ([]api.ApplicationLoadBalancer, error) {
	f.getLbs++
	return f.lbs, nil
}

func (f *fakeClusterStore) UpdateLoadBalancerStatusIfCode(id string, expected, status int, message string) (bool, error) {
	f.lbStatuses = append(f.lbStatuses, statusCall{id, expected, status, message})
	return true, nil
}

func (f *fakeClusterStore) GetNetworkLoadBalancers() ([]api.NetworkLoadBalancer, error) {
	f.getNlbs++
	return f.nlbs, nil
}

func (f *fakeClusterStore) UpdateNetworkLoadBalancerStatusIfCode(id string, expected, status int, message string) (bool, error) {
	f.nlbStatuses = append(f.nlbStatuses, statusCall{id, expected, status, message})
	return true, nil
}

type clusterTestEnv struct {
	store *fakeClusterStore
	c     *clusterController
	now   time.Time
}

func newClusterTestEnv(leader bool) *clusterTestEnv {
	env := &clusterTestEnv{store: newFakeClusterStore(), now: healthTestNow}
	env.c = &clusterController{
		store:    env.store,
		self:     "node1",
		isLeader: func() bool { return leader },
		now:      func() time.Time { return env.now },
		judge:    newClusterHealthJudge(),
	}
	return env
}

// loop は、時刻を5秒進めて、制御ループを1回実行する。
func (e *clusterTestEnv) loop() {
	e.now = e.now.Add(CLUSTER_CONTROLLER_INTERVAL)
	e.c.clusterControllerLoop()
}

// firstDownConfirmation は、node2 のハートビート途絶を1回目に確認する。
func (e *clusterTestEnv) firstDownConfirmation() {
	e.store.hosts = hostsWithDownNode(e.now, healthHost("node2", 0, statePtr(api.Active)))
	e.loop()
}

// secondDownConfirmation は、1回目に保存した Suspect を反映して、2回目の確認で node2 を Down にする。
func (e *clusterTestEnv) secondDownConfirmation() {
	e.store.hosts = hostsWithDownNode(e.now.Add(CLUSTER_CONTROLLER_INTERVAL), healthHost("node2", 0, statePtr(api.Suspect)))
	e.loop()
}

// suspectNode は、node2 のハートビートが Suspect 閾値を超えて止まった状態で、制御ループを1回実行する。
func (e *clusterTestEnv) suspectNode() {
	node1 := withHeartbeat(healthHost("node1", 0, nil), e.now)
	stale := e.now.Add(-(marmotd.SuspectHostThreshold + 5*time.Second))
	e.store.hosts = []api.HostStatus{node1, withHeartbeat(healthHost("node2", 0, statePtr(api.Active)), stale)}
	e.loop()
}

func withHeartbeat(h api.HostStatus, at time.Time) api.HostStatus {
	h.LastUpdated = &at
	return h
}

func serverOn(id, node string, status int) api.Server {
	s := api.Server{
		Metadata: api.Metadata{Name: id, NodeName: util.StringPtr(node)},
		Status:   &api.Status{StatusCode: status},
	}
	api.SetServerID(&s, id)
	return s
}

// hostsWithDownNode は、node1（リーダー）と、ハートビートが90秒を超えて止まった node2 を返す。
func hostsWithDownNode(now time.Time, node2 api.HostStatus) []api.HostStatus {
	node1 := withHeartbeat(healthHost("node1", 0, nil), now)
	stale := now.Add(-(marmotd.DownHostThreshold + 10*time.Second))
	return []api.HostStatus{node1, withHeartbeat(node2, stale)}
}

func volumeOn(id, node, volType string, status int) api.Volume {
	v := api.Volume{
		Metadata: api.Metadata{Name: id},
		Spec:     api.VolSpec{Type: util.StringPtr(volType)},
		Status:   &api.Status{StatusCode: status},
	}
	if node != "" {
		v.Metadata.NodeName = util.StringPtr(node)
	}
	api.SetVolumeID(&v, id)
	return v
}

func imageOn(id, node, role string, status int) api.Image {
	labels := map[string]interface{}{}
	if role != "" {
		labels[db.ImageLabelSyncRole] = role
	}
	img := api.Image{
		Metadata: api.Metadata{Id: id, Name: id, Labels: &labels},
		Status:   &api.Status{StatusCode: status},
	}
	if node != "" {
		img.Metadata.NodeName = util.StringPtr(node)
	}
	return img
}

func networkOn(id, node, role string, status int) api.VirtualNetwork {
	labels := map[string]interface{}{}
	if role != "" {
		labels[db.NetworkLabelSyncRole] = role
	}
	n := api.VirtualNetwork{
		Metadata: api.Metadata{Name: id, Labels: &labels},
		Status:   &api.Status{StatusCode: status},
	}
	if node != "" {
		n.Metadata.NodeName = util.StringPtr(node)
	}
	api.SetVirtualNetworkID(&n, id)
	return n
}

// followerNetworkOn は、headID のヘッドのフォロワーのネットワークを返す。
func followerNetworkOn(id, node, headID string, status int) api.VirtualNetwork {
	n := networkOn(id, node, "follower", status)
	(*n.Metadata.Labels)[db.NetworkLabelHeadNetworkID] = headID
	return n
}

func gatewayOn(id, node string, status int) api.Gateway {
	g := api.Gateway{
		Metadata: api.Metadata{Name: id},
		Status:   &api.Status{StatusCode: status},
	}
	if node != "" {
		g.Metadata.NodeName = util.StringPtr(node)
	}
	api.SetGatewayID(&g, id)
	return g
}

func vpnOn(id, node string, status int) api.VpnGateway {
	g := api.VpnGateway{
		Metadata: api.Metadata{Name: id},
		Status:   &api.Status{StatusCode: status},
	}
	if node != "" {
		g.Metadata.NodeName = util.StringPtr(node)
	}
	api.SetVpnGatewayID(&g, id)
	return g
}

func albOn(id, node string, status int) api.ApplicationLoadBalancer {
	lb := api.ApplicationLoadBalancer{
		Metadata: api.Metadata{Name: id},
		Status:   &api.Status{StatusCode: status},
	}
	if node != "" {
		lb.Metadata.NodeName = util.StringPtr(node)
	}
	api.SetLoadBalancerID(&lb, id)
	return lb
}

func nlbOn(id, node string, status int) api.NetworkLoadBalancer {
	lb := api.NetworkLoadBalancer{
		Metadata: api.Metadata{Name: id},
		Status:   &api.Status{StatusCode: status},
	}
	if node != "" {
		lb.Metadata.NodeName = util.StringPtr(node)
	}
	api.SetNetworkLoadBalancerID(&lb, id)
	return lb
}

// statusCallIDs は、更新対象になったリソースの ID 一覧を返す。
func statusCallIDs(calls []statusCall) []string {
	ids := make([]string, 0, len(calls))
	for _, c := range calls {
		ids = append(ids, c.id)
	}
	return ids
}

// expectStatusCalls は、更新呼び出しがすべて from から to への遷移で、メッセージ付きであることを検証する。
func expectStatusCalls(calls []statusCall, from, to int) {
	GinkgoHelper()
	for _, c := range calls {
		Expect(c.from).To(Equal(from), "id=%s", c.id)
		Expect(c.to).To(Equal(to), "id=%s", c.id)
		Expect(c.msg).NotTo(BeEmpty(), "id=%s", c.id)
	}
}

func unschedulableBy(v api.HostStatusUnschedulableBy) *api.HostStatusUnschedulableBy {
	return &v
}

var _ = Describe("クラスターコントローラー", func() {
	var env *clusterTestEnv

	BeforeEach(func() {
		env = newClusterTestEnv(true)
	})

	Describe("制御ループの実行条件", func() {
		It("リーダーでなければ何もしない", func() {
			env = newClusterTestEnv(false)
			env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, nil))
			env.loop()
			env.loop()

			Expect(env.store.healthCalls).To(BeEmpty())
			Expect(env.store.cordons).To(BeEmpty())
			Expect(env.store.statuses).To(BeEmpty())
		})

		It("クラスターが無効（単一ノード）なら判定しない", func() {
			env.store.clusterErr = db.ErrNotFound
			env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, nil))
			env.loop()
			env.loop()

			Expect(env.store.healthCalls).To(BeEmpty())
			Expect(env.store.cordons).To(BeEmpty())
		})

		It("状態を保存できないときは処置をしない", func() {
			env.store.healthErr = errors.New("etcd down")
			env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, statePtr(api.Down)))
			env.loop()

			Expect(env.store.cordons).To(BeEmpty())
			Expect(env.store.statuses).To(BeEmpty())
		})

		It("判定がスキップされたときは何もしない", func() {
			stale := env.now.Add(-(marmotd.DownHostThreshold + 10*time.Second))
			env.store.hosts = []api.HostStatus{
				withHeartbeat(healthHost("node1", 0, nil), env.now),
				withHeartbeat(healthHost("node2", 0, statePtr(api.Active)), stale),
				withHeartbeat(healthHost("node3", 0, statePtr(api.Active)), stale),
				withHeartbeat(healthHost("node4", 0, statePtr(api.Active)), stale),
			}
			env.loop()
			env.loop()

			Expect(env.store.healthCalls).To(BeEmpty())
			Expect(env.store.cordons).To(BeEmpty())
			Expect(env.store.statuses).To(BeEmpty())
		})

		It("リーダーシップを失うと判定の回数をリセットする", func() {
			leader := true
			env.c.isLeader = func() bool { return leader }
			env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, statePtr(api.Active)))
			env.loop()
			Expect(env.c.judge.nodes["node2"]).NotTo(BeNil(), "リーダーは回数を保持する")

			leader = false
			env.loop()
			Expect(env.c.judge.nodes).To(BeEmpty())
			Expect(env.c.lastRun.IsZero()).To(BeTrue())
		})
	})

	Describe("ノードが Down になったとき", func() {
		It("Down を記録し、コントローラー名義で cordon し、実行中のサーバーを UNKNOWN にする", func() {
			env.store.servers = api.Servers{
				serverOn("running", "node2", db.SERVER_RUNNING),
				serverOn("starting", "node2", db.SERVER_STARTING),
				serverOn("stopping", "node2", db.SERVER_STOPPING),
				serverOn("stopped", "node2", db.SERVER_STOPPED),
				serverOn("provisioning", "node2", db.SERVER_PROVISIONING),
				serverOn("pending", "node2", db.SERVER_PENDING),
				serverOn("other-node", "node3", db.SERVER_RUNNING),
				{Metadata: api.Metadata{Name: "unassigned"}, Status: &api.Status{StatusCode: db.SERVER_RUNNING}},
			}

			env.firstDownConfirmation()
			Expect(env.store.cordons).To(BeEmpty(), "1回目の確認では処置しない")
			Expect(env.store.statuses).To(BeEmpty(), "1回目の確認では処置しない")

			env.secondDownConfirmation()

			calls := env.store.healthCalls["node2"]
			Expect(calls).NotTo(BeEmpty())
			Expect(calls[len(calls)-1].State).To(Equal(api.Down))
			Expect(calls[len(calls)-1].JudgedBy).To(Equal("node1"))
			Expect(env.store.cordons).To(Equal([]cordonCall{{"node2", true, api.Controller}}))

			got := map[string]int{}
			for _, s := range env.store.statuses {
				Expect(s.to).To(Equal(db.SERVER_UNKNOWN))
				Expect(s.msg).NotTo(BeEmpty())
				got[s.id] = s.from
			}
			Expect(got).To(Equal(map[string]int{
				"running":  db.SERVER_RUNNING,
				"starting": db.SERVER_STARTING,
				"stopping": db.SERVER_STOPPING,
			}))
		})

		It("オペレーターが cordon 済みのノードには触れない", func() {
			unschedulable := true
			node2 := healthHost("node2", 0, statePtr(api.Suspect))
			node2.Unschedulable = &unschedulable
			node2.UnschedulableBy = unschedulableBy(api.Operator)

			env.store.hosts = hostsWithDownNode(env.now, node2)
			env.loop()
			env.store.hosts = hostsWithDownNode(env.now, node2)
			env.loop()

			Expect(env.store.cordons).To(BeEmpty())
		})
	})

	Describe("ノードが Suspect のとき", func() {
		It("Suspect を記録するだけで、cordon もサーバーの変更もしない", func() {
			env.suspectNode()

			calls := env.store.healthCalls["node2"]
			Expect(calls).To(HaveLen(1))
			Expect(calls[0].State).To(Equal(api.Suspect))
			Expect(env.store.cordons).To(BeEmpty())
			Expect(env.store.statuses).To(BeEmpty())
			Expect(env.store.getServers).To(BeZero(), "Suspect のノードではサーバーを列挙しない")
		})

		It("ボリュームを変更しない", func() {
			env.store.volumes = []api.Volume{volumeOn("qcow2-vol", "node2", "qcow2", db.VOLUME_AVAILABLE)}
			env.suspectNode()

			Expect(env.store.volStatuses).To(BeEmpty())
			Expect(env.store.getVolumes).To(BeZero())
		})

		It("イメージを変更しない", func() {
			env.store.images = []api.Image{imageOn("follower-available", "node2", "follower", db.IMAGE_AVAILABLE)}
			env.suspectNode()

			Expect(env.store.imgStatuses).To(BeEmpty())
			Expect(env.store.getImages).To(BeZero())
		})

		It("ネットワークを変更しない", func() {
			env.store.networks = []api.VirtualNetwork{networkOn("follower-active", "node2", "follower", db.NETWORK_ACTIVE)}
			env.suspectNode()

			Expect(env.store.netStatuses).To(BeEmpty())
			Expect(env.store.getNetworks).To(BeZero())
		})

		It("ゲートウェイを変更しない", func() {
			env.store.gateways = []api.Gateway{gatewayOn("active", "node2", db.GATEWAY_ACTIVE)}
			env.suspectNode()

			Expect(env.store.gwStatuses).To(BeEmpty())
			Expect(env.store.getGateways).To(BeZero())
		})

		It("VPN ゲートウェイを変更しない", func() {
			env.store.vpns = []api.VpnGateway{vpnOn("active", "node2", db.VPN_GATEWAY_ACTIVE)}
			env.suspectNode()

			Expect(env.store.vpnStatuses).To(BeEmpty())
			Expect(env.store.getVpns).To(BeZero())
		})

		It("ロードバランサーを変更しない", func() {
			env.store.lbs = []api.ApplicationLoadBalancer{albOn("active", "node2", db.LOAD_BALANCER_ACTIVE)}
			env.suspectNode()

			Expect(env.store.lbStatuses).To(BeEmpty())
			Expect(env.store.getLbs).To(BeZero())
		})

		It("ネットワークロードバランサーを変更しない", func() {
			env.store.nlbs = []api.NetworkLoadBalancer{nlbOn("active", "node2", db.NETWORK_LOAD_BALANCER_ACTIVE)}
			env.suspectNode()

			Expect(env.store.nlbStatuses).To(BeEmpty())
			Expect(env.store.getNlbs).To(BeZero())
		})
	})

	Describe("Down ノードのリソースの扱い", func() {
		It("ノードローカルで AVAILABLE のボリュームだけを UNKNOWN にする", func() {
			env.store.volumes = []api.Volume{
				volumeOn("qcow2-vol", "node2", "qcow2", db.VOLUME_AVAILABLE),
				volumeOn("lvm-vol", "node2", "lvm", db.VOLUME_AVAILABLE),
				volumeOn("ceph-vol", "node2", "ceph", db.VOLUME_AVAILABLE),
				volumeOn("pending-vol", "node2", "qcow2", db.VOLUME_PENDING),
				volumeOn("provisioning-vol", "node2", "qcow2", db.VOLUME_PROVISIONING),
				volumeOn("deleting-vol", "node2", "qcow2", db.VOLUME_DELETING),
				volumeOn("error-vol", "node2", "qcow2", db.VOLUME_ERROR),
				volumeOn("unavailable-vol", "node2", "qcow2", db.VOLUME_UNAVAILABLE),
				volumeOn("other-node-vol", "node3", "qcow2", db.VOLUME_AVAILABLE),
				volumeOn("unassigned-vol", "", "qcow2", db.VOLUME_AVAILABLE),
			}

			env.firstDownConfirmation()
			Expect(env.store.volStatuses).To(BeEmpty(), "1回目の確認ではボリュームを変更しない")

			env.secondDownConfirmation()
			Expect(statusCallIDs(env.store.volStatuses)).To(ConsistOf("qcow2-vol", "lvm-vol"))
			expectStatusCalls(env.store.volStatuses, db.VOLUME_AVAILABLE, db.VOLUME_UNKNOWN)
		})

		It("AVAILABLE のフォロワーイメージだけを UNKNOWN にする", func() {
			env.store.images = []api.Image{
				imageOn("follower-available", "node2", "follower", db.IMAGE_AVAILABLE),
				imageOn("head-available", "node2", "head", db.IMAGE_AVAILABLE),
				imageOn("no-role-available", "node2", "", db.IMAGE_AVAILABLE),
				imageOn("follower-waiting", "node2", "follower", db.IMAGE_WAITING),
				imageOn("follower-creating", "node2", "follower", db.IMAGE_CREATING),
				imageOn("follower-failed", "node2", "follower", db.IMAGE_CREATION_FAILED),
				imageOn("follower-deleting", "node2", "follower", db.IMAGE_DELETING),
				imageOn("follower-deleted", "node2", "follower", db.IMAGE_DELETED),
				imageOn("other-node", "node3", "follower", db.IMAGE_AVAILABLE),
				imageOn("unassigned", "", "follower", db.IMAGE_AVAILABLE),
			}

			env.firstDownConfirmation()
			Expect(env.store.imgStatuses).To(BeEmpty(), "1回目の確認ではイメージを変更しない")

			env.secondDownConfirmation()
			Expect(statusCallIDs(env.store.imgStatuses)).To(ConsistOf("follower-available"))
			expectStatusCalls(env.store.imgStatuses, db.IMAGE_AVAILABLE, db.IMAGE_UNKNOWN)
		})

		It("フォロワーと、フォロワーを持たないヘッドのネットワークを UNKNOWN にする", func() {
			env.store.networks = []api.VirtualNetwork{
				// node2 の対象：フォロワー、フォロワーを持たないヘッド（ラベルあり・なし）
				followerNetworkOn("mgmt-follower-node2", "node2", "mgmt-head", db.NETWORK_ACTIVE),
				networkOn("host-bridge-node2", "node2", "head", db.NETWORK_ACTIVE),
				networkOn("labelless-node2", "node2", "", db.NETWORK_ACTIVE),
				// node2 の対象外：フォロワーを持つヘッド
				networkOn("head-with-followers-node2", "node2", "head", db.NETWORK_ACTIVE),
				// node2 の対象外：ACTIVE 以外
				followerNetworkOn("follower-waiting", "node2", "mgmt-head", db.NETWORK_WAITING),
				networkOn("host-bridge-error", "node2", "head", db.NETWORK_ERROR),
				networkOn("host-bridge-inactive", "node2", "head", db.NETWORK_INACTIVE),
				networkOn("host-bridge-deleting", "node2", "head", db.NETWORK_DELETING),
				networkOn("host-bridge-del-pending", "node2", "head", db.NETWORK_DEL_PENDING),
				// 他のノード、割当なし
				networkOn("host-bridge-node3", "node3", "head", db.NETWORK_ACTIVE),
				networkOn("unassigned", "", "head", db.NETWORK_ACTIVE),
				// ヘッドとフォロワーの関係を作る
				networkOn("mgmt-head", "node1", "head", db.NETWORK_ACTIVE),
				followerNetworkOn("follower-of-head-node3", "node3", "head-with-followers-node2", db.NETWORK_ACTIVE),
			}

			env.firstDownConfirmation()
			Expect(env.store.netStatuses).To(BeEmpty(), "1回目の確認ではネットワークを変更しない")

			env.secondDownConfirmation()
			Expect(statusCallIDs(env.store.netStatuses)).To(ConsistOf("mgmt-follower-node2", "host-bridge-node2", "labelless-node2"))
			expectStatusCalls(env.store.netStatuses, db.NETWORK_ACTIVE, db.NETWORK_UNKNOWN)
		})

		It("ACTIVE のゲートウェイだけを UNKNOWN にする", func() {
			env.store.gateways = []api.Gateway{
				gatewayOn("active", "node2", db.GATEWAY_ACTIVE),
				gatewayOn("pending", "node2", db.GATEWAY_PENDING),
				gatewayOn("provisioning", "node2", db.GATEWAY_PROVISIONING),
				gatewayOn("configuring", "node2", db.GATEWAY_CONFIGURING),
				gatewayOn("failed", "node2", db.GATEWAY_FAILED),
				gatewayOn("deleting", "node2", db.GATEWAY_DELETING),
				gatewayOn("other-node", "node3", db.GATEWAY_ACTIVE),
				gatewayOn("unassigned", "", db.GATEWAY_ACTIVE),
			}

			env.firstDownConfirmation()
			Expect(env.store.gwStatuses).To(BeEmpty(), "1回目の確認ではゲートウェイを変更しない")

			env.secondDownConfirmation()
			Expect(statusCallIDs(env.store.gwStatuses)).To(ConsistOf("active"))
			expectStatusCalls(env.store.gwStatuses, db.GATEWAY_ACTIVE, db.GATEWAY_UNKNOWN)
		})

		It("ACTIVE の VPN ゲートウェイだけを UNKNOWN にする", func() {
			env.store.vpns = []api.VpnGateway{
				vpnOn("active", "node2", db.VPN_GATEWAY_ACTIVE),
				vpnOn("pending", "node2", db.VPN_GATEWAY_PENDING),
				vpnOn("provisioning", "node2", db.VPN_GATEWAY_PROVISIONING),
				vpnOn("configuring", "node2", db.VPN_GATEWAY_CONFIGURING),
				vpnOn("failed", "node2", db.VPN_GATEWAY_FAILED),
				vpnOn("deleting", "node2", db.VPN_GATEWAY_DELETING),
				vpnOn("other-node", "node3", db.VPN_GATEWAY_ACTIVE),
				vpnOn("unassigned", "", db.VPN_GATEWAY_ACTIVE),
			}

			env.firstDownConfirmation()
			Expect(env.store.vpnStatuses).To(BeEmpty(), "1回目の確認では VPN ゲートウェイを変更しない")

			env.secondDownConfirmation()
			Expect(statusCallIDs(env.store.vpnStatuses)).To(ConsistOf("active"))
			expectStatusCalls(env.store.vpnStatuses, db.VPN_GATEWAY_ACTIVE, db.VPN_GATEWAY_UNKNOWN)
		})

		It("ACTIVE と DEGRADED のロードバランサーを UNKNOWN にする", func() {
			env.store.lbs = []api.ApplicationLoadBalancer{
				albOn("active", "node2", db.LOAD_BALANCER_ACTIVE),
				albOn("degraded", "node2", db.LOAD_BALANCER_DEGRADED),
				albOn("pending", "node2", db.LOAD_BALANCER_PENDING),
				albOn("provisioning", "node2", db.LOAD_BALANCER_PROVISIONING),
				albOn("configuring", "node2", db.LOAD_BALANCER_CONFIGURING),
				albOn("failed", "node2", db.LOAD_BALANCER_FAILED),
				albOn("deleting", "node2", db.LOAD_BALANCER_DELETING),
				albOn("other-node", "node3", db.LOAD_BALANCER_ACTIVE),
				albOn("unassigned", "", db.LOAD_BALANCER_ACTIVE),
			}

			env.firstDownConfirmation()
			Expect(env.store.lbStatuses).To(BeEmpty(), "1回目の確認ではロードバランサーを変更しない")

			env.secondDownConfirmation()
			Expect(statusCallIDs(env.store.lbStatuses)).To(ConsistOf("active", "degraded"))
			for _, s := range env.store.lbStatuses {
				want := db.LOAD_BALANCER_ACTIVE
				if s.id == "degraded" {
					want = db.LOAD_BALANCER_DEGRADED
				}
				expectStatusCalls([]statusCall{s}, want, db.LOAD_BALANCER_UNKNOWN)
			}
		})

		It("ACTIVE と DEGRADED のネットワークロードバランサーを UNKNOWN にする", func() {
			env.store.nlbs = []api.NetworkLoadBalancer{
				nlbOn("active", "node2", db.NETWORK_LOAD_BALANCER_ACTIVE),
				nlbOn("degraded", "node2", db.NETWORK_LOAD_BALANCER_DEGRADED),
				nlbOn("pending", "node2", db.NETWORK_LOAD_BALANCER_PENDING),
				nlbOn("provisioning", "node2", db.NETWORK_LOAD_BALANCER_PROVISIONING),
				nlbOn("configuring", "node2", db.NETWORK_LOAD_BALANCER_CONFIGURING),
				nlbOn("failed", "node2", db.NETWORK_LOAD_BALANCER_FAILED),
				nlbOn("deleting", "node2", db.NETWORK_LOAD_BALANCER_DELETING),
				nlbOn("other-node", "node3", db.NETWORK_LOAD_BALANCER_ACTIVE),
				nlbOn("unassigned", "", db.NETWORK_LOAD_BALANCER_ACTIVE),
			}

			env.firstDownConfirmation()
			Expect(env.store.nlbStatuses).To(BeEmpty(), "1回目の確認ではネットワークロードバランサーを変更しない")

			env.secondDownConfirmation()
			Expect(statusCallIDs(env.store.nlbStatuses)).To(ConsistOf("active", "degraded"))
			for _, s := range env.store.nlbStatuses {
				want := db.NETWORK_LOAD_BALANCER_ACTIVE
				if s.id == "degraded" {
					want = db.NETWORK_LOAD_BALANCER_DEGRADED
				}
				expectStatusCalls([]statusCall{s}, want, db.NETWORK_LOAD_BALANCER_UNKNOWN)
			}
		})
	})

	Describe("ノードが復帰したとき", func() {
		DescribeTable("cordon の設定者に応じて uncordon するか決める",
			func(by *api.HostStatusUnschedulableBy, wantCalls int) {
				unschedulable := true
				node2 := healthHost("node2", 2*time.Second, statePtr(api.Active))
				node2.Unschedulable = &unschedulable
				node2.UnschedulableBy = by
				node1 := withHeartbeat(healthHost("node1", 0, nil), env.now)
				env.store.hosts = []api.HostStatus{node1, node2}
				env.loop()

				Expect(env.store.cordons).To(HaveLen(wantCalls))
				if wantCalls == 1 {
					Expect(env.store.cordons[0]).To(Equal(cordonCall{"node2", false, api.Controller}))
				}
			},
			Entry("コントローラーが cordon した場合は uncordon する", unschedulableBy(api.Controller), 1),
			Entry("オペレーターが cordon した場合は uncordon しない", unschedulableBy(api.Operator), 0),
			Entry("設定者が不明な場合は uncordon しない", nil, 0),
		)
	})
})
