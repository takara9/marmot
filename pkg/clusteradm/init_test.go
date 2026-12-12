package clusteradm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

const testConfig = `{
  "node_name": "hv3",
  "etcd_url": "http://127.0.0.1:2379",
  "default_underlay_interface": "br0",
  "os_images": [{"name": "ubuntu22.04"}],
  "host-bridge-default": {"netmasklen": 24}
}`

// initTestConfig は、init のテスト用の marmotd.json。クラスタの共有設定に必須の host-bridge-ip-* と、
// ノード固有項目、共有項目、storage_classes（名前と volume_group）を持つ。
const initTestConfig = `{
  "node_name": "hv3",
  "etcd_url": "http://127.0.0.1:2379",
  "default_underlay_interface": "br0",
  "os_volume_group": "vg-os",
  "data_volume_group": "vg-data",
  "iscsi_server": true,
  "storage_classes_enabled": true,
  "storage_classes": [{"name": "fast", "volume_group": "vg-fast"}],
  "domain": "labo.local",
  "dns_listen_addr": "192.168.1.8:53",
  "os_images": [{"name": "ubuntu22.04"}],
  "host-bridge-ip-net-addr": "192.168.1.0/24",
  "host-bridge-ip-addr-start": "192.168.1.170",
  "host-bridge-ip-addr-end": "192.168.1.189",
  "host-bridge-default": {"netmasklen": 24}
}`

// newInitFixture は、init のテスト用の fixture。marmotd.json は initTestConfig（共有項目を持つ）にする。
func newInitFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	if err := os.WriteFile(f.env.ConfigPath, []byte(initTestConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

type fakeStore struct {
	info      *api.ClusterInfo
	putErr    error
	deleted   bool
	getErr    error
	openCount int

	hosts            []api.HostStatus
	ovnCentral       *db.OvnCentral
	candidates       []string
	servers          []ServerRef
	stopped          []string
	deletedSrv       []string
	neverStop        bool
	stuckDelete      bool
	managed          []string
	deletedHosts     []string
	deletedFollowers []string
	followerNetworks []string
	networks         []api.VirtualNetwork
	allocatedIPs     []AllocatedIP
	handedOver       []string
	handOverErr      error
	handedOverHeads  []string
	handOverHeadsErr error
	cordoned         []string
	volumes          map[string]bool

	// クラスタ共有設定。clusterConfigRev は ModRevision の代わりで、更新のたびに増える（0 は未登録）
	clusterConfig    *db.ClusterConfigRecord
	clusterConfigRev int64
	clusterConfigErr error
	// 保存した後に、応答を返せずエラーとなる状況を再現する
	configPutAckErr error
	tlsPutAckErr    error
	nodeOverrides   map[string]json.RawMessage
	clusterTLS      *db.ClusterTLS
	// 書き込みの順序を、検証するための記録
	configWrites []string
}

func (s *fakeStore) GetClusterConfig() (*db.ClusterConfigRecord, int64, error) {
	if s.clusterConfigErr != nil {
		return nil, 0, s.clusterConfigErr
	}
	if s.clusterConfig == nil {
		return nil, 0, db.ErrNotFound
	}
	return s.clusterConfig, s.clusterConfigRev, nil
}

func (s *fakeStore) PutClusterConfig(config json.RawMessage, updatedBy string, expectedRev int64) error {
	if s.clusterConfigErr != nil {
		return s.clusterConfigErr
	}
	if expectedRev != s.clusterConfigRev {
		return db.ErrUpdateConflict
	}
	s.clusterConfig = &db.ClusterConfigRecord{Config: config, UpdatedAt: time.Unix(1_700_000_000, 0).UTC(), UpdatedBy: updatedBy}
	s.clusterConfigRev++
	s.configWrites = append(s.configWrites, "config")
	return s.configPutAckErr
}

func (s *fakeStore) DeleteClusterConfig() error {
	s.clusterConfig = nil
	s.clusterConfigRev = 0
	s.configWrites = append(s.configWrites, "delete-config")
	return nil
}

func (s *fakeStore) ListNodeOverrides() (map[string]json.RawMessage, error) {
	out := make(map[string]json.RawMessage, len(s.nodeOverrides))
	for node, overrides := range s.nodeOverrides {
		out[node] = overrides
	}
	return out, nil
}

func (s *fakeStore) PutNodeOverrides(node string, overrides json.RawMessage) error {
	if s.nodeOverrides == nil {
		s.nodeOverrides = map[string]json.RawMessage{}
	}
	s.nodeOverrides[node] = overrides
	s.configWrites = append(s.configWrites, "put-overrides:"+node)
	return nil
}

func (s *fakeStore) DeleteNodeOverrides(node string) error {
	delete(s.nodeOverrides, node)
	s.configWrites = append(s.configWrites, "delete-overrides:"+node)
	return nil
}

func (s *fakeStore) GetClusterTLS() (*db.ClusterTLS, error) {
	if s.clusterTLS == nil {
		return nil, db.ErrNotFound
	}
	return s.clusterTLS, nil
}

func (s *fakeStore) PutClusterTLS(certPEM, keyPEM []byte, updatedBy string) error {
	s.clusterTLS = &db.ClusterTLS{
		CertPEM: string(certPEM), KeyPEM: string(keyPEM),
		CertSHA256: db.SHA256Hex(certPEM), KeySHA256: db.SHA256Hex(keyPEM), UpdatedBy: updatedBy,
	}
	s.configWrites = append(s.configWrites, "put-tls")
	return s.tlsPutAckErr
}

func (s *fakeStore) LockClusterConfig() (func(), error) { return func() {}, nil }

func (s *fakeStore) DeleteClusterTLS() error {
	s.clusterTLS = nil
	s.configWrites = append(s.configWrites, "delete-tls")
	return nil
}

func (s *fakeStore) GetClusterInfo() (*api.ClusterInfo, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	if s.info == nil {
		return nil, db.ErrNotFound
	}
	return s.info, nil
}
func (s *fakeStore) PutClusterInfo(i api.ClusterInfo) error {
	if s.putErr != nil {
		return s.putErr
	}
	s.info = &i
	return nil
}
func (s *fakeStore) DeleteClusterInfo() error { s.deleted = true; s.info = nil; return nil }
func (s *fakeStore) Close() error             { return nil }

func (s *fakeStore) ListHostStatus() ([]api.HostStatus, error) { return s.hosts, nil }
func (s *fakeStore) GetOvnCentral() (*db.OvnCentral, error) {
	if s.ovnCentral == nil {
		return nil, db.ErrNotFound
	}
	return s.ovnCentral, nil
}
func (s *fakeStore) ListSchedulerElectionCandidates() ([]string, error) {
	return append([]string(nil), s.candidates...), nil
}
func (s *fakeStore) ListManagedObjects() ([]string, error) { return s.managed, nil }
func (s *fakeStore) ListServersOnNode(string) ([]ServerRef, error) {
	return append([]ServerRef(nil), s.servers...), nil
}

func (s *fakeStore) StopServer(id string) error {
	s.stopped = append(s.stopped, id)
	if s.neverStop {
		return nil
	}
	for i := range s.servers {
		if s.servers[i].ID == id {
			s.servers[i].StatusCode = db.SERVER_STOPPED
		}
	}
	return nil
}

func (s *fakeStore) DeleteServer(id string) error {
	s.deletedSrv = append(s.deletedSrv, id)
	if s.stuckDelete {
		return nil
	}
	for i := range s.servers {
		if s.servers[i].ID == id {
			s.servers = append(s.servers[:i], s.servers[i+1:]...)
			break
		}
	}
	return nil
}

func (s *fakeStore) ExistingVolumeIDs(ids []string) ([]string, error) {
	var existing []string
	for _, id := range ids {
		if s.volumes[id] {
			existing = append(existing, id)
		}
	}
	return existing, nil
}

func (s *fakeStore) CordonNode(name string) error {
	s.cordoned = append(s.cordoned, name)
	return nil
}

func (s *fakeStore) DeleteHostStatus(name string) error {
	s.deletedHosts = append(s.deletedHosts, name)
	return nil
}

func (s *fakeStore) HandOverManagementHead(name string, remaining []string) error {
	s.handedOver = append(s.handedOver, name+"->"+strings.Join(remaining, ","))
	return s.handOverErr
}

func (s *fakeStore) HandOverHeadNetworks(name string, remaining []string) error {
	s.handedOverHeads = append(s.handedOverHeads, name+"->"+strings.Join(remaining, ","))
	return s.handOverHeadsErr
}

func (s *fakeStore) ListAllocatedIPs(api.VirtualNetwork) ([]AllocatedIP, error) {
	return s.allocatedIPs, nil
}

func (s *fakeStore) ListNetworks() ([]api.VirtualNetwork, error) {
	return s.networks, nil
}

func (s *fakeStore) ListNetworksOnNode(name string) ([]api.VirtualNetwork, error) {
	return s.networks, nil
}

func (s *fakeStore) ListFollowerNetworkNames(name string) ([]string, error) {
	return s.followerNetworks, nil
}

func (s *fakeStore) DeleteFollowerNetworks(name string) error {
	s.deletedFollowers = append(s.deletedFollowers, name)
	return nil
}

type fixture struct {
	env       *Env
	store     *fakeStore
	dir       string
	calls     []string
	active    map[string]bool
	healthErr error
	root      bool
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{
		dir:    dir,
		store:  &fakeStore{},
		active: map[string]bool{EtcdUnit: true, MarmotUnit: true},
		root:   true,
	}
	cfgPath := filepath.Join(dir, "marmotd.json")
	if err := os.WriteFile(cfgPath, []byte(testConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	f.env = &Env{
		ConfigPath: cfgPath,
		DropInPath: filepath.Join(dir, "etcd.service.d", "marmot-cluster.conf"),
		IsRoot:     func() bool { return f.root },
		InterfaceIPv4: func(name string) (string, error) {
			if name == "br0" {
				return "10.1.0.13", nil
			}
			return "", errors.New("no such interface")
		},
		Systemctl: func(args ...string) error {
			f.calls = append(f.calls, strings.Join(args, " "))
			return nil
		},
		InterfaceMTU: func(name string) (int, error) {
			if name == "br0" {
				return 1500, nil
			}
			return 0, errors.New("no such interface")
		},
		UnitActive:      func(u string) bool { return f.active[u] },
		HostID:          func() (string, error) { return "ad02fe16", nil },
		EtcdHealth:      func(context.Context, string) error { return f.healthErr },
		OpenStore:       func(string) (ClusterStore, error) { f.store.openCount++; return f.store, nil },
		NewClusterID:    func() string { return "6f1c0c0e-test" },
		Now:             func() time.Time { return time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC) },
		WaitTimeout:     50 * time.Millisecond,
		ShutdownTimeout: 50 * time.Millisecond,
		DeleteTimeout:   50 * time.Millisecond,
		PollInterval:    10 * time.Millisecond,
		Run:             func(string, ...string) (string, error) { return "", nil },
	}
	return f
}

func (f *fixture) config(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(f.env.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInitSuccess(t *testing.T) {
	f := newInitFixture(t)
	var out bytes.Buffer
	if err := Init(context.Background(), f.env, InitOptions{}, &out); err != nil {
		t.Fatalf("Init() error = %v\n%s", err, out.String())
	}

	if f.store.info == nil || f.store.info.ClusterId != "6f1c0c0e-test" || f.store.info.MasterNode != "hv3" {
		t.Fatalf("cluster info = %+v", f.store.info)
	}

	dropIn, err := os.ReadFile(f.env.DropInPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "--listen-client-urls http://10.1.0.13:2379 --advertise-client-urls http://10.1.0.13:2379"
	if !strings.Contains(string(dropIn), want) {
		t.Fatalf("drop-in = %q, want to contain %q", dropIn, want)
	}

	var cfg map[string]json.RawMessage
	if err := json.Unmarshal([]byte(f.config(t)), &cfg); err != nil {
		t.Fatal(err)
	}
	if string(cfg["etcd_url"]) != `"http://10.1.0.13:2379"` || string(cfg["default_underlay_interface"]) != `"br0"` {
		t.Fatalf("config = %s", f.config(t))
	}
	if _, err := os.Stat(f.env.ConfigPath + ".bak"); err != nil {
		t.Fatalf("marmotd.json.bak not created: %v", err)
	}
	bak, _ := os.ReadFile(f.env.ConfigPath + ".bak")
	if string(bak) != initTestConfig {
		t.Fatalf(".bak differs from original")
	}

	wantCalls := []string{"daemon-reload", "restart etcd.service", "restart marmot.service"}
	if strings.Join(f.calls, ",") != strings.Join(wantCalls, ",") {
		t.Fatalf("systemctl calls = %v, want %v", f.calls, wantCalls)
	}
	for _, s := range []string{"CLUSTER-ID: 6f1c0c0e-test", "maadm cluster join 6f1c0c0e-test --master-node 10.1.0.13 --underlay-interface br0"} {
		if !strings.Contains(out.String(), s) {
			t.Fatalf("output missing %q:\n%s", s, out.String())
		}
	}
}

func TestInitUsesExplicitEtcdIPAndInterface(t *testing.T) {
	f := newInitFixture(t)
	f.env.InterfaceIPv4 = func(name string) (string, error) {
		if name == "enp2s0" {
			return "172.16.0.201", nil
		}
		return "", errors.New("no such interface")
	}
	var out bytes.Buffer
	if err := Init(context.Background(), f.env, InitOptions{EtcdIP: "192.168.1.5", UnderlayInterface: "enp2s0"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.config(t), `"etcd_url": "http://192.168.1.5:2379"`) || !strings.Contains(f.config(t), `"default_underlay_interface": "enp2s0"`) {
		t.Fatalf("config = %s", f.config(t))
	}
}

// init は、ノード固有の項目（と、その値、キーの順序）を保ち、共有項目だけを marmotd.json から取り除く
func TestInitKeepsNodeItemsAndRemovesSharedItems(t *testing.T) {
	f := newInitFixture(t)
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var got, orig map[string]json.RawMessage
	if err := json.Unmarshal([]byte(f.config(t)), &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(initTestConfig), &orig); err != nil {
		t.Fatal(err)
	}

	wantKept := []string{"node_name", "os_volume_group", "data_volume_group", "iscsi_server", "storage_classes"}
	for _, k := range wantKept {
		gb, _ := json.Marshal(got[k])
		ob, _ := json.Marshal(orig[k])
		if string(gb) != string(ob) {
			t.Errorf("node key %q changed: %s -> %s", k, ob, gb)
		}
	}
	var gotClasses []map[string]string
	if err := json.Unmarshal(got["storage_classes"], &gotClasses); err != nil || len(gotClasses) != 1 || gotClasses[0]["name"] != "fast" || gotClasses[0]["volume_group"] != "vg-fast" {
		t.Errorf("storage_classes must keep volume_group on the node side: %s (err=%v)", got["storage_classes"], err)
	}
	wantRemoved := []string{"domain", "dns_listen_addr", "os_images", "storage_classes_enabled", "host-bridge-ip-net-addr", "host-bridge-ip-addr-start", "host-bridge-ip-addr-end", "host-bridge-default"}
	for _, k := range wantRemoved {
		if _, ok := got[k]; ok {
			t.Errorf("shared key %q must be removed from marmotd.json", k)
		}
	}
	if len(got) != len(wantKept)+2 { // + etcd_url, default_underlay_interface
		t.Errorf("marmotd.json has unexpected keys: %s", f.config(t))
	}
	if !strings.HasPrefix(strings.TrimSpace(f.config(t)), "{\n  \"node_name\"") {
		t.Fatalf("key order not preserved:\n%s", f.config(t))
	}
}

func TestInitAlreadyEnabledIsIdempotent(t *testing.T) {
	f := newInitFixture(t)
	f.store.info = &api.ClusterInfo{ClusterId: "existing-id", MasterNode: "hv3"}
	var out bytes.Buffer
	if err := Init(context.Background(), f.env, InitOptions{}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "existing-id") {
		t.Fatalf("output = %q", out.String())
	}
	if f.config(t) != initTestConfig || len(f.calls) != 0 {
		t.Fatalf("must not change anything: calls=%v", f.calls)
	}
	if _, err := os.Stat(f.env.DropInPath); !os.IsNotExist(err) {
		t.Fatalf("drop-in must not be created")
	}
}

func TestInitDryRunChangesNothing(t *testing.T) {
	f := newInitFixture(t)
	var out bytes.Buffer
	if err := Init(context.Background(), f.env, InitOptions{DryRun: true}, &out); err != nil {
		t.Fatal(err)
	}
	if f.config(t) != initTestConfig || len(f.calls) != 0 || f.store.info != nil {
		t.Fatalf("dry-run changed state: calls=%v info=%v", f.calls, f.store.info)
	}
	if _, err := os.Stat(f.env.DropInPath); !os.IsNotExist(err) {
		t.Fatalf("drop-in must not be created")
	}
}

func TestInitConfirmDeclined(t *testing.T) {
	f := newInitFixture(t)
	err := Init(context.Background(), f.env, InitOptions{Confirm: func(string) bool { return false }}, &bytes.Buffer{})
	if err == nil {
		t.Fatal("expected error")
	}
	if f.config(t) != initTestConfig || len(f.calls) != 0 {
		t.Fatalf("state changed: calls=%v", f.calls)
	}
}

func TestInitPrecheckErrorsChangeNothing(t *testing.T) {
	tests := []struct {
		name string
		mod  func(f *fixture)
		opts InitOptions
	}{
		{"not root", func(f *fixture) { f.root = false }, InitOptions{}},
		{"etcd stopped", func(f *fixture) { f.active[EtcdUnit] = false }, InitOptions{}},
		{"marmot stopped", func(f *fixture) { f.active[MarmotUnit] = false }, InitOptions{}},
		{"unknown interface", func(f *fixture) {}, InitOptions{UnderlayInterface: "nope0"}},
		{"invalid etcd ip", func(f *fixture) {}, InitOptions{EtcdIP: "not-an-ip"}},
		{"ipv6 etcd ip", func(f *fixture) {}, InitOptions{EtcdIP: "fe80::1"}},
		{"etcd unreachable", func(f *fixture) {
			f.env.OpenStore = func(string) (ClusterStore, error) { return nil, errors.New("refused") }
		}, InitOptions{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newInitFixture(t)
			tc.mod(f)
			if err := Init(context.Background(), f.env, tc.opts, &bytes.Buffer{}); err == nil {
				t.Fatal("expected error")
			}
			if f.config(t) != initTestConfig || len(f.calls) != 0 {
				t.Fatalf("state changed: calls=%v", f.calls)
			}
			if _, err := os.Stat(f.env.DropInPath); !os.IsNotExist(err) {
				t.Fatalf("drop-in must not be created")
			}
		})
	}
}

func TestInitRollsBackOnEtcdHealthFailure(t *testing.T) {
	f := newInitFixture(t)
	f.healthErr = errors.New("unhealthy")
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if f.config(t) != initTestConfig {
		t.Fatalf("config must be unchanged")
	}
	if _, err := os.Stat(f.env.DropInPath); !os.IsNotExist(err) {
		t.Fatalf("drop-in must be removed on rollback")
	}
	if f.store.info != nil {
		t.Fatalf("cluster info must not be stored")
	}
	// etcd のみ再起動し、marmot には触れない
	if strings.Contains(strings.Join(f.calls, ","), MarmotUnit) {
		t.Fatalf("marmot must not be restarted: %v", f.calls)
	}
}

func TestInitRollsBackOnClusterInfoSaveFailure(t *testing.T) {
	f := newInitFixture(t)
	f.store.putErr = errors.New("put failed")
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if f.config(t) != initTestConfig {
		t.Fatalf("config not restored:\n%s", f.config(t))
	}
	if _, err := os.Stat(f.env.DropInPath); !os.IsNotExist(err) {
		t.Fatalf("drop-in must be removed on rollback")
	}
	wantTail := "restart etcd.service,restart marmot.service"
	if !strings.HasSuffix(strings.Join(f.calls, ","), wantTail) {
		t.Fatalf("rollback calls = %v", f.calls)
	}
}

func TestInitRollsBackOnMarmotStartFailure(t *testing.T) {
	f := newInitFixture(t)
	f.env.Systemctl = func(args ...string) error {
		f.calls = append(f.calls, strings.Join(args, " "))
		if len(f.calls) == 3 && args[1] == MarmotUnit {
			return errors.New("start failed")
		}
		return nil
	}
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if f.config(t) != initTestConfig {
		t.Fatalf("config not restored")
	}
	if !f.store.deleted || f.store.info != nil {
		t.Fatalf("cluster info must be deleted on rollback")
	}
}

func TestInitRestoresExistingDropIn(t *testing.T) {
	f := newInitFixture(t)
	if err := os.MkdirAll(filepath.Dir(f.env.DropInPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const orig = "[Service]\nEnvironment=\"DAEMON_ARGS=--name old\"\n"
	if err := os.WriteFile(f.env.DropInPath, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	f.store.putErr = errors.New("put failed")
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	got, _ := os.ReadFile(f.env.DropInPath)
	if string(got) != orig {
		t.Fatalf("drop-in = %q, want original", got)
	}
}

func TestUpdateJSONStringsAddsMissingKey(t *testing.T) {
	out, err := updateJSONStrings([]byte(`{"a":1}`), map[string]string{"b": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"a": 1`) || !strings.Contains(string(out), `"b": "x"`) {
		t.Fatalf("out = %s", out)
	}
}

func TestInitDropInUnsetsConflictingEtcdEnvironment(t *testing.T) {
	f := newInitFixture(t)
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	dropIn, err := os.ReadFile(f.env.DropInPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "UnsetEnvironment=ETCD_LISTEN_CLIENT_URLS ETCD_ADVERTISE_CLIENT_URLS"
	if !strings.Contains(string(dropIn), want) {
		t.Fatalf("drop-in = %q, want to contain %q", dropIn, want)
	}
}

func TestInitWarnsAboutConflictingEtcdEnvironment(t *testing.T) {
	f := newInitFixture(t)
	f.env.EtcdEnvironment = func() (string, error) {
		return "DAEMON_ARGS= ETCD_NAME=hv1 ETCD_LISTEN_CLIENT_URLS=http://0.0.0.0:2379 ETCD_ADVERTISE_CLIENT_URLS=http://0.0.0.0:2379", nil
	}
	var out bytes.Buffer
	if err := Init(context.Background(), f.env, InitOptions{DryRun: true}, &out); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"ETCD_LISTEN_CLIENT_URLS=http://0.0.0.0:2379", "ETCD_ADVERTISE_CLIENT_URLS=http://0.0.0.0:2379", "UnsetEnvironment"} {
		if !strings.Contains(out.String(), s) {
			t.Fatalf("output missing %q:\n%s", s, out.String())
		}
	}
	if strings.Contains(out.String(), "ETCD_NAME") {
		t.Fatalf("unrelated variable must not be reported:\n%s", out.String())
	}
}

func TestInitDoesNotWarnWithoutConflictingEtcdEnvironment(t *testing.T) {
	f := newInitFixture(t)
	f.env.EtcdEnvironment = func() (string, error) { return "DAEMON_ARGS= ETCD_NAME=hv1", nil }
	var out bytes.Buffer
	if err := Init(context.Background(), f.env, InitOptions{DryRun: true}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "注意") {
		t.Fatalf("unexpected warning:\n%s", out.String())
	}
}

func TestInitIgnoresEtcdEnvironmentLookupFailure(t *testing.T) {
	f := newInitFixture(t)
	f.env.EtcdEnvironment = func() (string, error) { return "", errors.New("systemctl failed") }
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
}

func (f *fixture) clusterConfigFile() string {
	return filepath.Join(filepath.Dir(f.env.ConfigPath), "cluster-config.json")
}

func (f *fixture) storedSharedConfig(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	record, _, err := f.store.GetClusterConfig()
	if err != nil {
		t.Fatalf("GetClusterConfig() error = %v", err)
	}
	var shared map[string]json.RawMessage
	if err := json.Unmarshal(record.Config, &shared); err != nil {
		t.Fatal(err)
	}
	return shared
}

func TestInitInstallsSharedConfigAndWritesClusterConfigFile(t *testing.T) {
	f := newInitFixture(t)
	var out bytes.Buffer
	if err := Init(context.Background(), f.env, InitOptions{}, &out); err != nil {
		t.Fatalf("Init() error = %v\n%s", err, out.String())
	}

	shared := f.storedSharedConfig(t)
	if string(shared["domain"]) != `"labo.local"` || string(shared["host-bridge-ip-addr-start"]) != `"192.168.1.170"` {
		t.Errorf("etcd shared config = %v", shared)
	}
	if string(shared["etcd_url"]) != `"http://10.1.0.13:2379"` {
		t.Errorf("etcd_url in the shared config = %s, want the published URL", shared["etcd_url"])
	}
	var classes []map[string]any
	if err := json.Unmarshal(shared["storage_classes"], &classes); err != nil || len(classes) != 1 || classes[0]["name"] != "fast" || classes[0]["volume_group"] != nil {
		t.Errorf("shared storage_classes must hold names only: %s (%v)", shared["storage_classes"], err)
	}
	for _, nodeKey := range []string{"node_name", "os_volume_group", "data_volume_group", "iscsi_server", "default_underlay_interface"} {
		if _, ok := shared[nodeKey]; ok {
			t.Errorf("node-only key %q must not be in the shared config", nodeKey)
		}
	}
	record, _, _ := f.store.GetClusterConfig()
	if record.UpdatedBy != "hv3" {
		t.Errorf("UpdatedBy = %q, want the node name", record.UpdatedBy)
	}

	info, err := os.Stat(f.clusterConfigFile())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("cluster-config.json: %v, %v (want 0600)", info, err)
	}
	file, err := ReadClusterConfigFile(f.clusterConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Validate(); err != nil {
		t.Errorf("the written cluster-config.json must pass the push validation: %v", err)
	}
	if string(file.Shared["domain"]) != `"labo.local"` || len(file.NodeOverrides) != 0 {
		t.Errorf("cluster-config.json = %+v", file)
	}
	if f.store.clusterTLS != nil {
		t.Error("no tls_* in marmotd.json, so no TLS must be stored")
	}
}

func TestInitCreatedClusterConfigFileIsInSyncWithEtcd(t *testing.T) {
	f := newInitFixture(t)
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	// init が書き出したファイルは、そのまま push しても、etcd との差分が無い
	var out bytes.Buffer
	if err := ClusterConfigDiff(context.Background(), f.env, ClusterConfigDiffOptions{File: f.clusterConfigFile()}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "差分はありません") {
		t.Errorf("diff after init = %q, want no difference", out.String())
	}
}

func TestInitStoresTLSFromTheOriginalPaths(t *testing.T) {
	f := newInitFixture(t)
	certPath, keyPath := filepath.Join(f.dir, "marmot.crt"), filepath.Join(f.dir, "marmot.key")
	if err := os.WriteFile(certPath, []byte(syncCert), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte(syncKey), 0o600); err != nil {
		t.Fatal(err)
	}
	withTLS := strings.Replace(initTestConfig, `"domain": "labo.local",`, `"domain": "labo.local", "tls_cert_file": "`+certPath+`", "tls_key_file": "`+keyPath+`",`, 1)
	if err := os.WriteFile(f.env.ConfigPath, []byte(withTLS), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Init(context.Background(), f.env, InitOptions{}, &out); err != nil {
		t.Fatalf("Init() error = %v\n%s", err, out.String())
	}
	if f.store.clusterTLS == nil || f.store.clusterTLS.CertPEM != syncCert || f.store.clusterTLS.KeyPEM != syncKey {
		t.Fatalf("stored TLS = %+v", f.store.clusterTLS)
	}
	shared := f.storedSharedConfig(t)
	if string(shared["tls_cert_file"]) != `"/etc/marmot/tls/cluster.crt"` || string(shared["tls_key_file"]) != `"/etc/marmot/tls/cluster.key"` {
		t.Errorf("etcd must hold the destination paths: %s %s", shared["tls_cert_file"], shared["tls_key_file"])
	}
	if strings.Contains(f.config(t), "tls_") {
		t.Errorf("marmotd.json must not keep tls_*:\n%s", f.config(t))
	}
	for _, leak := range []string{"PRIVATE KEY", keyPath} {
		if strings.Contains(out.String(), leak) {
			t.Errorf("the output leaks %q", leak)
		}
	}
	if got := f.store.configWrites; len(got) < 2 || got[0] != "put-tls" {
		t.Errorf("TLS must be stored before the shared config: %v", got)
	}
	file, _ := ReadClusterConfigFile(f.clusterConfigFile())
	if string(file.Shared["tls_cert_file"]) != `"`+certPath+`"` {
		t.Errorf("cluster-config.json must keep the original path for later pushes: %s", file.Shared["tls_cert_file"])
	}
}

func TestInitPrechecksFailBeforeChangingAnything(t *testing.T) {
	tests := map[string]struct {
		config  func(f *fixture) string
		wantErr string
	}{
		"missing host-bridge range": {
			config:  func(*fixture) string { return testConfig }, // host-bridge-ip-* が無い
			wantErr: "host-bridge-ip-net-addr",
		},
		"unknown key": {
			config: func(*fixture) string {
				return strings.Replace(initTestConfig, `"domain"`, `"typo_key": 1, "domain"`, 1)
			},
			wantErr: "typo_key",
		},
		"unreadable TLS file": {
			config: func(f *fixture) string {
				return strings.Replace(initTestConfig, `"domain"`, `"tls_cert_file": "`+filepath.Join(f.dir, "none.crt")+`", "tls_key_file": "`+filepath.Join(f.dir, "none.key")+`", "domain"`, 1)
			},
			wantErr: "TLS",
		},
		"only one of tls_*": {
			config: func(f *fixture) string {
				return strings.Replace(initTestConfig, `"domain"`, `"tls_cert_file": "/x.crt", "domain"`, 1)
			},
			wantErr: "tls_",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newInitFixture(t)
			cfg := tt.config(f)
			if err := os.WriteFile(f.env.ConfigPath, []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to mention %q", err, tt.wantErr)
			}
			// etcd の再起動などの変更を、始める前に失敗する
			if f.config(t) != cfg || len(f.calls) != 0 || f.store.info != nil || f.store.clusterConfig != nil {
				t.Errorf("nothing may be changed: calls=%v info=%v", f.calls, f.store.info)
			}
			if _, err := os.Stat(f.env.DropInPath); !os.IsNotExist(err) {
				t.Error("the drop-in must not be created")
			}
			if _, err := os.Stat(f.clusterConfigFile()); !os.IsNotExist(err) {
				t.Error("cluster-config.json must not be created")
			}
		})
	}
}

func TestInitDryRunShowsSharedConfigPlanAndWritesNothing(t *testing.T) {
	f := newInitFixture(t)
	var out bytes.Buffer
	if err := Init(context.Background(), f.env, InitOptions{DryRun: true}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"共有項目", "cluster-config.json", "共有設定"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the plan lacks %q:\n%s", want, out.String())
		}
	}
	if _, err := os.Stat(f.clusterConfigFile()); !os.IsNotExist(err) || f.store.clusterConfig != nil || len(f.store.configWrites) != 0 {
		t.Error("dry-run must not write cluster-config.json or etcd")
	}
}

func TestInitBacksUpAnExistingClusterConfigFileWithTimestamp(t *testing.T) {
	f := newInitFixture(t)
	if err := os.WriteFile(f.clusterConfigFile(), []byte(`{"domain":"previous-cluster"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Init(context.Background(), f.env, InitOptions{}, &out); err != nil {
		t.Fatalf("Init() error = %v\n%s", err, out.String())
	}
	backups, _ := filepath.Glob(f.clusterConfigFile() + ".*.bak")
	if len(backups) != 1 || !strings.HasSuffix(backups[0], ".20261106000000.bak") {
		t.Fatalf("backups = %v, want one timestamped .bak", backups)
	}
	if data, _ := os.ReadFile(backups[0]); string(data) != `{"domain":"previous-cluster"}` {
		t.Errorf("the backup must keep the previous content: %s", data)
	}
	file, err := ReadClusterConfigFile(f.clusterConfigFile())
	if err != nil || string(file.Shared["domain"]) != `"labo.local"` {
		t.Errorf("the new cluster-config.json must replace it: %+v, %v", file, err)
	}
	if !strings.Contains(out.String(), backups[0]) {
		t.Error("the output must tell where the previous file went")
	}
}

// 途中で失敗したら、cluster-config.json、etcd に投入した共有設定と TLS、marmotd.json を、すべて元に戻す
func TestInitRollbackRemovesEverythingItInstalled(t *testing.T) {
	for name, fail := range map[string]func(f *fixture){
		"cluster info cannot be saved": func(f *fixture) { f.store.putErr = errors.New("put failed") },
		"marmot does not start":        func(f *fixture) { f.active[MarmotUnit] = false },
	} {
		t.Run(name, func(t *testing.T) {
			f := newInitFixture(t)
			certPath, keyPath := filepath.Join(f.dir, "marmot.crt"), filepath.Join(f.dir, "marmot.key")
			_ = os.WriteFile(certPath, []byte(syncCert), 0o600)
			_ = os.WriteFile(keyPath, []byte(syncKey), 0o600)
			cfg := strings.Replace(initTestConfig, `"domain"`, `"tls_cert_file": "`+certPath+`", "tls_key_file": "`+keyPath+`", "domain"`, 1)
			_ = os.WriteFile(f.env.ConfigPath, []byte(cfg), 0o600)
			previous := `{"domain":"previous-cluster"}`
			_ = os.WriteFile(f.clusterConfigFile(), []byte(previous), 0o600)
			fail(f)

			if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err == nil {
				t.Fatal("expected error")
			}
			if f.config(t) != cfg {
				t.Errorf("marmotd.json not restored:\n%s", f.config(t))
			}
			if f.store.clusterConfig != nil || f.store.clusterTLS != nil || f.store.info != nil {
				t.Errorf("etcd must be rolled back: config=%v tls=%v info=%v", f.store.clusterConfig, f.store.clusterTLS != nil, f.store.info)
			}
			if data, err := os.ReadFile(f.clusterConfigFile()); err != nil || string(data) != previous {
				t.Errorf("the previous cluster-config.json must be restored: %q, %v", data, err)
			}
			if backups, _ := filepath.Glob(f.clusterConfigFile() + ".*.bak"); len(backups) != 0 {
				t.Errorf("the timestamped backup must be moved back, not left behind: %v", backups)
			}
		})
	}
}

func TestInitRollbackWithoutAPreviousClusterConfigFileLeavesNoFile(t *testing.T) {
	f := newInitFixture(t)
	f.store.putErr = errors.New("put failed")
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if _, err := os.Stat(f.clusterConfigFile()); !os.IsNotExist(err) {
		t.Errorf("cluster-config.json must be removed on rollback: %v", err)
	}
}

func TestInitRollsBackWhenSharedConfigCannotBeStored(t *testing.T) {
	f := newInitFixture(t)
	f.store.clusterConfigErr = errors.New("etcd write failed")
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if f.config(t) != initTestConfig {
		t.Errorf("marmotd.json not restored:\n%s", f.config(t))
	}
	if _, err := os.Stat(f.clusterConfigFile()); !os.IsNotExist(err) {
		t.Error("cluster-config.json must be removed")
	}
	if _, err := os.Stat(f.env.DropInPath); !os.IsNotExist(err) {
		t.Error("the etcd drop-in must be rolled back")
	}
}

// etcd が保存した後に応答を返せずエラーとなっても、保存した内容は取り消す
func TestInitRollsBackWhenStoreErrorsAfterCommit(t *testing.T) {
	for name, fail := range map[string]func(f *fixture){
		"shared config": func(f *fixture) { f.store.configPutAckErr = errors.New("timeout") },
		"tls":           func(f *fixture) { f.store.tlsPutAckErr = errors.New("timeout") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newInitFixture(t)
			certPath, keyPath := filepath.Join(f.dir, "marmot.crt"), filepath.Join(f.dir, "marmot.key")
			_ = os.WriteFile(certPath, []byte(syncCert), 0o600)
			_ = os.WriteFile(keyPath, []byte(syncKey), 0o600)
			cfg := strings.Replace(initTestConfig, `"domain"`, `"tls_cert_file": "`+certPath+`", "tls_key_file": "`+keyPath+`", "domain"`, 1)
			_ = os.WriteFile(f.env.ConfigPath, []byte(cfg), 0o600)
			fail(f)
			if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err == nil {
				t.Fatal("expected error")
			}
			if f.store.clusterConfig != nil || f.store.clusterTLS != nil {
				t.Errorf("etcd must be rolled back: config=%v tls=%v", f.store.clusterConfig, f.store.clusterTLS != nil)
			}
		})
	}
}

func TestInitDoesNotDeleteExistingSharedConfigOnWriteError(t *testing.T) {
	f := newInitFixture(t)
	f.store.clusterConfig = &db.ClusterConfigRecord{Config: json.RawMessage(`{"domain":"other"}`)}
	f.store.clusterConfigRev = 1
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if f.store.clusterConfig == nil {
		t.Error("an existing shared config must not be deleted")
	}
}

func TestInitKeepsExistingTLSWhenSharedConfigExists(t *testing.T) {
	f := newInitFixture(t)
	certPath, keyPath := filepath.Join(f.dir, "marmot.crt"), filepath.Join(f.dir, "marmot.key")
	_ = os.WriteFile(certPath, []byte(syncCert), 0o600)
	_ = os.WriteFile(keyPath, []byte(syncKey), 0o600)
	cfg := strings.Replace(initTestConfig, `"domain"`, `"tls_cert_file": "`+certPath+`", "tls_key_file": "`+keyPath+`", "domain"`, 1)
	_ = os.WriteFile(f.env.ConfigPath, []byte(cfg), 0o600)
	f.store.clusterConfig = &db.ClusterConfigRecord{Config: json.RawMessage(`{"domain":"other"}`)}
	f.store.clusterConfigRev = 1
	f.store.clusterTLS = &db.ClusterTLS{CertPEM: "orig-cert", KeyPEM: "orig-key"}
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if f.store.clusterConfig == nil {
		t.Error("an existing shared config must not be deleted")
	}
	if f.store.clusterTLS == nil || f.store.clusterTLS.CertPEM != "orig-cert" || f.store.clusterTLS.KeyPEM != "orig-key" {
		t.Errorf("existing TLS must be kept: %+v", f.store.clusterTLS)
	}
}

func TestInitAbortsBeforeTLSWriteWhenSharedConfigReadFails(t *testing.T) {
	f := newInitFixture(t)
	certPath, keyPath := filepath.Join(f.dir, "marmot.crt"), filepath.Join(f.dir, "marmot.key")
	_ = os.WriteFile(certPath, []byte(syncCert), 0o600)
	_ = os.WriteFile(keyPath, []byte(syncKey), 0o600)
	cfg := strings.Replace(initTestConfig, `"domain"`, `"tls_cert_file": "`+certPath+`", "tls_key_file": "`+keyPath+`", "domain"`, 1)
	_ = os.WriteFile(f.env.ConfigPath, []byte(cfg), 0o600)
	f.store.clusterConfigErr = errors.New("decode failure")
	f.store.clusterTLS = &db.ClusterTLS{CertPEM: "orig-cert", KeyPEM: "orig-key"}
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if f.store.clusterTLS == nil || f.store.clusterTLS.CertPEM != "orig-cert" || f.store.clusterTLS.KeyPEM != "orig-key" {
		t.Errorf("existing TLS must be kept: %+v", f.store.clusterTLS)
	}
}

func TestInitRestartsMarmotdExactlyOnce(t *testing.T) {
	f := newInitFixture(t)
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, c := range f.calls {
		if c == "restart marmot.service" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("marmotd restarts = %d (calls %v), want exactly 1 (after the shared config is in etcd)", count, f.calls)
	}
}

func TestInitAlreadyEnabledDoesNotTouchClusterConfig(t *testing.T) {
	f := newInitFixture(t)
	f.store.info = &api.ClusterInfo{ClusterId: "existing-id", MasterNode: "hv3"}
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.clusterConfigFile()); !os.IsNotExist(err) || f.store.clusterConfig != nil || len(f.store.configWrites) != 0 {
		t.Error("an already-enabled cluster must not get a cluster-config.json or an etcd write")
	}
	if f.config(t) != initTestConfig {
		t.Errorf("marmotd.json must not change:\n%s", f.config(t))
	}
}
