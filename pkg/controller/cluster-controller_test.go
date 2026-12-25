package controller

import (
	"errors"
	"testing"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"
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

func TestClusterControllerDoesNothingWithoutLeadership(t *testing.T) {
	env := newClusterTestEnv(false)
	env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, nil))
	env.loop()
	env.loop()
	if len(env.store.healthCalls) != 0 || len(env.store.cordons) != 0 || len(env.store.statuses) != 0 {
		t.Fatalf("a non-leader must not act: %+v", env.store)
	}
}

func TestClusterControllerDoesNothingWhenTheClusterIsDisabled(t *testing.T) {
	env := newClusterTestEnv(true)
	env.store.clusterErr = db.ErrNotFound
	env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, nil))
	env.loop()
	env.loop()
	if len(env.store.healthCalls) != 0 || len(env.store.cordons) != 0 {
		t.Fatalf("a single node must not be judged: %+v", env.store)
	}
}

func TestClusterControllerMarksADownNode(t *testing.T) {
	env := newClusterTestEnv(true)
	node2 := healthHost("node2", 0, statePtr(api.Active))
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

	env.store.hosts = hostsWithDownNode(env.now, node2)
	env.loop()
	if len(env.store.cordons) != 0 || len(env.store.statuses) != 0 {
		t.Fatalf("the first confirmation must not act: cordons=%+v statuses=%+v", env.store.cordons, env.store.statuses)
	}

	// 1回目に保存した Suspect を反映して、2回目の確認で Down になる
	hosts := hostsWithDownNode(env.now.Add(CLUSTER_CONTROLLER_INTERVAL), healthHost("node2", 0, statePtr(api.Suspect)))
	env.store.hosts = hosts
	env.loop()

	last := env.store.healthCalls["node2"]
	if len(last) == 0 || last[len(last)-1].State != api.Down || last[len(last)-1].JudgedBy != "node1" {
		t.Fatalf("Down must be recorded by the leader: %+v", last)
	}
	if len(env.store.cordons) != 1 || env.store.cordons[0] != (cordonCall{"node2", true, api.Controller}) {
		t.Fatalf("the Down node must be cordoned by the controller: %+v", env.store.cordons)
	}

	got := map[string]int{}
	for _, s := range env.store.statuses {
		if s.to != db.SERVER_UNKNOWN || s.msg == "" {
			t.Fatalf("unexpected update: %+v", s)
		}
		got[s.id] = s.from
	}
	want := map[string]int{"running": db.SERVER_RUNNING, "starting": db.SERVER_STARTING, "stopping": db.SERVER_STOPPING}
	if len(got) != len(want) {
		t.Fatalf("updated servers = %v, want %v", got, want)
	}
	for id, from := range want {
		if got[id] != from {
			t.Fatalf("updated servers = %v, want %v", got, want)
		}
	}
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

func TestClusterControllerMarksOnlyNodeLocalAvailableVolumes(t *testing.T) {
	env := newClusterTestEnv(true)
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

	env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, statePtr(api.Active)))
	env.loop()
	if len(env.store.volStatuses) != 0 {
		t.Fatalf("the first confirmation must not change volumes: %+v", env.store.volStatuses)
	}

	env.store.hosts = hostsWithDownNode(env.now.Add(CLUSTER_CONTROLLER_INTERVAL), healthHost("node2", 0, statePtr(api.Suspect)))
	env.loop()

	got := map[string]statusCall{}
	for _, s := range env.store.volStatuses {
		got[s.id] = s
	}
	if len(got) != 2 {
		t.Fatalf("updated volumes = %+v, want only qcow2-vol and lvm-vol", env.store.volStatuses)
	}
	for _, id := range []string{"qcow2-vol", "lvm-vol"} {
		s, ok := got[id]
		if !ok || s.from != db.VOLUME_AVAILABLE || s.to != db.VOLUME_UNKNOWN || s.msg == "" {
			t.Fatalf("volume %s: %+v", id, s)
		}
	}
}

func TestClusterControllerDoesNotChangeVolumesOfASuspectNode(t *testing.T) {
	env := newClusterTestEnv(true)
	env.store.volumes = []api.Volume{volumeOn("qcow2-vol", "node2", "qcow2", db.VOLUME_AVAILABLE)}
	node1 := withHeartbeat(healthHost("node1", 0, nil), env.now)
	stale := env.now.Add(-(marmotd.SuspectHostThreshold + 5*time.Second))
	env.store.hosts = []api.HostStatus{node1, withHeartbeat(healthHost("node2", 0, statePtr(api.Active)), stale)}
	env.loop()

	if len(env.store.volStatuses) != 0 || env.store.getVolumes != 0 {
		t.Fatalf("a Suspect node must not change volumes: %+v", env.store)
	}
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

func TestClusterControllerMarksOnlyAvailableFollowerImages(t *testing.T) {
	env := newClusterTestEnv(true)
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

	env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, statePtr(api.Active)))
	env.loop()
	if len(env.store.imgStatuses) != 0 {
		t.Fatalf("the first confirmation must not change images: %+v", env.store.imgStatuses)
	}

	env.store.hosts = hostsWithDownNode(env.now.Add(CLUSTER_CONTROLLER_INTERVAL), healthHost("node2", 0, statePtr(api.Suspect)))
	env.loop()

	if len(env.store.imgStatuses) != 1 {
		t.Fatalf("updated images = %+v, want only follower-available", env.store.imgStatuses)
	}
	s := env.store.imgStatuses[0]
	if s.id != "follower-available" || s.from != db.IMAGE_AVAILABLE || s.to != db.IMAGE_UNKNOWN || s.msg == "" {
		t.Fatalf("unexpected update: %+v", s)
	}
}

func TestClusterControllerDoesNotChangeImagesOfASuspectNode(t *testing.T) {
	env := newClusterTestEnv(true)
	env.store.images = []api.Image{imageOn("follower-available", "node2", "follower", db.IMAGE_AVAILABLE)}
	node1 := withHeartbeat(healthHost("node1", 0, nil), env.now)
	stale := env.now.Add(-(marmotd.SuspectHostThreshold + 5*time.Second))
	env.store.hosts = []api.HostStatus{node1, withHeartbeat(healthHost("node2", 0, statePtr(api.Active)), stale)}
	env.loop()

	if len(env.store.imgStatuses) != 0 || env.store.getImages != 0 {
		t.Fatalf("a Suspect node must not change images: %+v", env.store)
	}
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

func TestClusterControllerMarksFollowersAndHeadsWithoutFollowers(t *testing.T) {
	env := newClusterTestEnv(true)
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

	env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, statePtr(api.Active)))
	env.loop()
	if len(env.store.netStatuses) != 0 {
		t.Fatalf("the first confirmation must not change networks: %+v", env.store.netStatuses)
	}

	env.store.hosts = hostsWithDownNode(env.now.Add(CLUSTER_CONTROLLER_INTERVAL), healthHost("node2", 0, statePtr(api.Suspect)))
	env.loop()

	got := map[string]statusCall{}
	for _, s := range env.store.netStatuses {
		got[s.id] = s
	}
	want := []string{"mgmt-follower-node2", "host-bridge-node2", "labelless-node2"}
	if len(got) != len(want) {
		t.Fatalf("updated networks = %+v, want %v", env.store.netStatuses, want)
	}
	for _, id := range want {
		s, ok := got[id]
		if !ok || s.from != db.NETWORK_ACTIVE || s.to != db.NETWORK_UNKNOWN || s.msg == "" {
			t.Fatalf("network %s: %+v", id, s)
		}
	}
}

func TestClusterControllerDoesNotChangeNetworksOfASuspectNode(t *testing.T) {
	env := newClusterTestEnv(true)
	env.store.networks = []api.VirtualNetwork{networkOn("follower-active", "node2", "follower", db.NETWORK_ACTIVE)}
	node1 := withHeartbeat(healthHost("node1", 0, nil), env.now)
	stale := env.now.Add(-(marmotd.SuspectHostThreshold + 5*time.Second))
	env.store.hosts = []api.HostStatus{node1, withHeartbeat(healthHost("node2", 0, statePtr(api.Active)), stale)}
	env.loop()

	if len(env.store.netStatuses) != 0 || env.store.getNetworks != 0 {
		t.Fatalf("a Suspect node must not change networks: %+v", env.store)
	}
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

func TestClusterControllerMarksOnlyActiveGatewaysOfTheDownOwnerNode(t *testing.T) {
	env := newClusterTestEnv(true)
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

	env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, statePtr(api.Active)))
	env.loop()
	if len(env.store.gwStatuses) != 0 {
		t.Fatalf("the first confirmation must not change gateways: %+v", env.store.gwStatuses)
	}

	env.store.hosts = hostsWithDownNode(env.now.Add(CLUSTER_CONTROLLER_INTERVAL), healthHost("node2", 0, statePtr(api.Suspect)))
	env.loop()

	if len(env.store.gwStatuses) != 1 {
		t.Fatalf("updated gateways = %+v, want only the active gateway of node2", env.store.gwStatuses)
	}
	s := env.store.gwStatuses[0]
	if s.id != "active" || s.from != db.GATEWAY_ACTIVE || s.to != db.GATEWAY_UNKNOWN || s.msg == "" {
		t.Fatalf("unexpected update: %+v", s)
	}
}

func TestClusterControllerDoesNotChangeGatewaysOfASuspectNode(t *testing.T) {
	env := newClusterTestEnv(true)
	env.store.gateways = []api.Gateway{gatewayOn("active", "node2", db.GATEWAY_ACTIVE)}
	node1 := withHeartbeat(healthHost("node1", 0, nil), env.now)
	stale := env.now.Add(-(marmotd.SuspectHostThreshold + 5*time.Second))
	env.store.hosts = []api.HostStatus{node1, withHeartbeat(healthHost("node2", 0, statePtr(api.Active)), stale)}
	env.loop()

	if len(env.store.gwStatuses) != 0 || env.store.getGateways != 0 {
		t.Fatalf("a Suspect node must not change gateways: %+v", env.store)
	}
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

func TestClusterControllerMarksOnlyActiveVpnGatewaysOfTheDownOwnerNode(t *testing.T) {
	env := newClusterTestEnv(true)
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

	env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, statePtr(api.Active)))
	env.loop()
	if len(env.store.vpnStatuses) != 0 {
		t.Fatalf("the first confirmation must not change vpn gateways: %+v", env.store.vpnStatuses)
	}

	env.store.hosts = hostsWithDownNode(env.now.Add(CLUSTER_CONTROLLER_INTERVAL), healthHost("node2", 0, statePtr(api.Suspect)))
	env.loop()

	if len(env.store.vpnStatuses) != 1 {
		t.Fatalf("updated vpn gateways = %+v, want only the active one of node2", env.store.vpnStatuses)
	}
	s := env.store.vpnStatuses[0]
	if s.id != "active" || s.from != db.VPN_GATEWAY_ACTIVE || s.to != db.VPN_GATEWAY_UNKNOWN || s.msg == "" {
		t.Fatalf("unexpected update: %+v", s)
	}
}

func TestClusterControllerDoesNotChangeVpnGatewaysOfASuspectNode(t *testing.T) {
	env := newClusterTestEnv(true)
	env.store.vpns = []api.VpnGateway{vpnOn("active", "node2", db.VPN_GATEWAY_ACTIVE)}
	node1 := withHeartbeat(healthHost("node1", 0, nil), env.now)
	stale := env.now.Add(-(marmotd.SuspectHostThreshold + 5*time.Second))
	env.store.hosts = []api.HostStatus{node1, withHeartbeat(healthHost("node2", 0, statePtr(api.Active)), stale)}
	env.loop()

	if len(env.store.vpnStatuses) != 0 || env.store.getVpns != 0 {
		t.Fatalf("a Suspect node must not change vpn gateways: %+v", env.store)
	}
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

func TestClusterControllerMarksActiveAndDegradedLoadBalancersOfTheDownOwnerNode(t *testing.T) {
	env := newClusterTestEnv(true)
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

	env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, statePtr(api.Active)))
	env.loop()
	if len(env.store.lbStatuses) != 0 {
		t.Fatalf("the first confirmation must not change load balancers: %+v", env.store.lbStatuses)
	}

	env.store.hosts = hostsWithDownNode(env.now.Add(CLUSTER_CONTROLLER_INTERVAL), healthHost("node2", 0, statePtr(api.Suspect)))
	env.loop()

	got := map[string]statusCall{}
	for _, s := range env.store.lbStatuses {
		got[s.id] = s
	}
	if len(got) != 2 {
		t.Fatalf("updated load balancers = %+v, want active and degraded of node2", env.store.lbStatuses)
	}
	if s := got["active"]; s.from != db.LOAD_BALANCER_ACTIVE || s.to != db.LOAD_BALANCER_UNKNOWN || s.msg == "" {
		t.Fatalf("active: %+v", s)
	}
	if s := got["degraded"]; s.from != db.LOAD_BALANCER_DEGRADED || s.to != db.LOAD_BALANCER_UNKNOWN || s.msg == "" {
		t.Fatalf("degraded must be updated from DEGRADED: %+v", s)
	}
}

func TestClusterControllerDoesNotChangeLoadBalancersOfASuspectNode(t *testing.T) {
	env := newClusterTestEnv(true)
	env.store.lbs = []api.ApplicationLoadBalancer{albOn("active", "node2", db.LOAD_BALANCER_ACTIVE)}
	node1 := withHeartbeat(healthHost("node1", 0, nil), env.now)
	stale := env.now.Add(-(marmotd.SuspectHostThreshold + 5*time.Second))
	env.store.hosts = []api.HostStatus{node1, withHeartbeat(healthHost("node2", 0, statePtr(api.Active)), stale)}
	env.loop()

	if len(env.store.lbStatuses) != 0 || env.store.getLbs != 0 {
		t.Fatalf("a Suspect node must not change load balancers: %+v", env.store)
	}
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

func TestClusterControllerMarksActiveAndDegradedNetworkLoadBalancersOfTheDownOwnerNode(t *testing.T) {
	env := newClusterTestEnv(true)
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

	env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, statePtr(api.Active)))
	env.loop()
	if len(env.store.nlbStatuses) != 0 {
		t.Fatalf("the first confirmation must not change network load balancers: %+v", env.store.nlbStatuses)
	}

	env.store.hosts = hostsWithDownNode(env.now.Add(CLUSTER_CONTROLLER_INTERVAL), healthHost("node2", 0, statePtr(api.Suspect)))
	env.loop()

	got := map[string]statusCall{}
	for _, s := range env.store.nlbStatuses {
		got[s.id] = s
	}
	if len(got) != 2 {
		t.Fatalf("updated network load balancers = %+v, want active and degraded of node2", env.store.nlbStatuses)
	}
	if s := got["active"]; s.from != db.NETWORK_LOAD_BALANCER_ACTIVE || s.to != db.NETWORK_LOAD_BALANCER_UNKNOWN || s.msg == "" {
		t.Fatalf("active: %+v", s)
	}
	if s := got["degraded"]; s.from != db.NETWORK_LOAD_BALANCER_DEGRADED || s.to != db.NETWORK_LOAD_BALANCER_UNKNOWN || s.msg == "" {
		t.Fatalf("degraded must be updated from DEGRADED: %+v", s)
	}
}

func TestClusterControllerDoesNotChangeNetworkLoadBalancersOfASuspectNode(t *testing.T) {
	env := newClusterTestEnv(true)
	env.store.nlbs = []api.NetworkLoadBalancer{nlbOn("active", "node2", db.NETWORK_LOAD_BALANCER_ACTIVE)}
	node1 := withHeartbeat(healthHost("node1", 0, nil), env.now)
	stale := env.now.Add(-(marmotd.SuspectHostThreshold + 5*time.Second))
	env.store.hosts = []api.HostStatus{node1, withHeartbeat(healthHost("node2", 0, statePtr(api.Active)), stale)}
	env.loop()

	if len(env.store.nlbStatuses) != 0 || env.store.getNlbs != 0 {
		t.Fatalf("a Suspect node must not change network load balancers: %+v", env.store)
	}
}

func TestClusterControllerKeepsAnOperatorCordon(t *testing.T) {
	env := newClusterTestEnv(true)
	unschedulable := true
	by := api.Operator
	node2 := healthHost("node2", 0, statePtr(api.Suspect))
	node2.Unschedulable = &unschedulable
	node2.UnschedulableBy = &by

	env.store.hosts = hostsWithDownNode(env.now, node2)
	env.loop()
	env.store.hosts = hostsWithDownNode(env.now, node2)
	env.loop()

	if len(env.store.cordons) != 0 {
		t.Fatalf("an existing cordon must not be touched: %+v", env.store.cordons)
	}
}

func TestClusterControllerDoesNotCordonASuspectNode(t *testing.T) {
	env := newClusterTestEnv(true)
	node1 := withHeartbeat(healthHost("node1", 0, nil), env.now)
	stale := env.now.Add(-(marmotd.SuspectHostThreshold + 5*time.Second))
	env.store.hosts = []api.HostStatus{node1, withHeartbeat(healthHost("node2", 0, statePtr(api.Active)), stale)}
	env.loop()

	calls := env.store.healthCalls["node2"]
	if len(calls) != 1 || calls[0].State != api.Suspect {
		t.Fatalf("the node must be recorded as Suspect: %+v", calls)
	}
	if len(env.store.cordons) != 0 || len(env.store.statuses) != 0 {
		t.Fatalf("a Suspect node must not be cordoned or have servers changed: %+v", env.store)
	}
	if env.store.getServers != 0 {
		t.Fatalf("servers must not be listed for a Suspect node")
	}
}

func TestClusterControllerUncordonsOnlyItsOwnCordon(t *testing.T) {
	tests := []struct {
		name string
		by   *api.HostStatusUnschedulableBy
		want int
	}{
		{"cordoned by the controller", func() *api.HostStatusUnschedulableBy { v := api.Controller; return &v }(), 1},
		{"cordoned by an operator", func() *api.HostStatusUnschedulableBy { v := api.Operator; return &v }(), 0},
		{"cordoned by an unknown setter", nil, 0},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			env := newClusterTestEnv(true)
			unschedulable := true
			node2 := healthHost("node2", 2*time.Second, statePtr(api.Active))
			node2.Unschedulable = &unschedulable
			node2.UnschedulableBy = tc.by
			node1 := withHeartbeat(healthHost("node1", 0, nil), env.now)
			env.store.hosts = []api.HostStatus{node1, node2}
			env.loop()

			if len(env.store.cordons) != tc.want {
				t.Fatalf("cordon calls = %+v, want %d", env.store.cordons, tc.want)
			}
			if tc.want == 1 && env.store.cordons[0] != (cordonCall{"node2", false, api.Controller}) {
				t.Fatalf("unexpected call: %+v", env.store.cordons[0])
			}
		})
	}
}

func TestClusterControllerDoesNotActWhenTheStateCannotBeSaved(t *testing.T) {
	env := newClusterTestEnv(true)
	env.store.healthErr = errors.New("etcd down")
	env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, statePtr(api.Down)))
	env.loop()
	if len(env.store.cordons) != 0 || len(env.store.statuses) != 0 {
		t.Fatalf("no action is allowed when the state is not saved: %+v", env.store)
	}
}

func TestClusterControllerDoesNothingWhenTheJudgementIsSkipped(t *testing.T) {
	env := newClusterTestEnv(true)
	stale := env.now.Add(-(marmotd.DownHostThreshold + 10*time.Second))
	env.store.hosts = []api.HostStatus{
		withHeartbeat(healthHost("node1", 0, nil), env.now),
		withHeartbeat(healthHost("node2", 0, statePtr(api.Active)), stale),
		withHeartbeat(healthHost("node3", 0, statePtr(api.Active)), stale),
		withHeartbeat(healthHost("node4", 0, statePtr(api.Active)), stale),
	}
	env.loop()
	env.loop()
	if len(env.store.healthCalls) != 0 || len(env.store.cordons) != 0 || len(env.store.statuses) != 0 {
		t.Fatalf("a skipped judgement must not act: %+v", env.store)
	}
}

func TestClusterControllerResetsCountsWhenLeadershipIsLost(t *testing.T) {
	leader := true
	env := newClusterTestEnv(true)
	env.c.isLeader = func() bool { return leader }
	env.store.hosts = hostsWithDownNode(env.now, healthHost("node2", 0, statePtr(api.Active)))
	env.loop()
	if env.c.judge.nodes["node2"] == nil {
		t.Fatalf("the leader must keep counts")
	}

	leader = false
	env.loop()
	if len(env.c.judge.nodes) != 0 || !env.c.lastRun.IsZero() {
		t.Fatalf("counts must be discarded when leadership is lost: %+v", env.c.judge.nodes)
	}
}
