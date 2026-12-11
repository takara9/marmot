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
	nodeOverrides    map[string]json.RawMessage
	clusterTLS       *db.ClusterTLS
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
	return nil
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
	f := newFixture(t)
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
	if string(bak) != testConfig {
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
	f := newFixture(t)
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

func TestInitPreservesOtherConfigItems(t *testing.T) {
	f := newFixture(t)
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var got, orig map[string]any
	if err := json.Unmarshal([]byte(f.config(t)), &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(testConfig), &orig); err != nil {
		t.Fatal(err)
	}
	for k, v := range orig {
		if k == "etcd_url" || k == "default_underlay_interface" {
			continue
		}
		gb, _ := json.Marshal(got[k])
		ob, _ := json.Marshal(v)
		if string(gb) != string(ob) {
			t.Errorf("key %q changed: %s -> %s", k, ob, gb)
		}
	}
	if !strings.HasPrefix(strings.TrimSpace(f.config(t)), "{\n  \"node_name\"") {
		t.Fatalf("key order not preserved:\n%s", f.config(t))
	}
}

func TestInitAlreadyEnabledIsIdempotent(t *testing.T) {
	f := newFixture(t)
	f.store.info = &api.ClusterInfo{ClusterId: "existing-id", MasterNode: "hv3"}
	var out bytes.Buffer
	if err := Init(context.Background(), f.env, InitOptions{}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "existing-id") {
		t.Fatalf("output = %q", out.String())
	}
	if f.config(t) != testConfig || len(f.calls) != 0 {
		t.Fatalf("must not change anything: calls=%v", f.calls)
	}
	if _, err := os.Stat(f.env.DropInPath); !os.IsNotExist(err) {
		t.Fatalf("drop-in must not be created")
	}
}

func TestInitDryRunChangesNothing(t *testing.T) {
	f := newFixture(t)
	var out bytes.Buffer
	if err := Init(context.Background(), f.env, InitOptions{DryRun: true}, &out); err != nil {
		t.Fatal(err)
	}
	if f.config(t) != testConfig || len(f.calls) != 0 || f.store.info != nil {
		t.Fatalf("dry-run changed state: calls=%v info=%v", f.calls, f.store.info)
	}
	if _, err := os.Stat(f.env.DropInPath); !os.IsNotExist(err) {
		t.Fatalf("drop-in must not be created")
	}
}

func TestInitConfirmDeclined(t *testing.T) {
	f := newFixture(t)
	err := Init(context.Background(), f.env, InitOptions{Confirm: func(string) bool { return false }}, &bytes.Buffer{})
	if err == nil {
		t.Fatal("expected error")
	}
	if f.config(t) != testConfig || len(f.calls) != 0 {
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
			f := newFixture(t)
			tc.mod(f)
			if err := Init(context.Background(), f.env, tc.opts, &bytes.Buffer{}); err == nil {
				t.Fatal("expected error")
			}
			if f.config(t) != testConfig || len(f.calls) != 0 {
				t.Fatalf("state changed: calls=%v", f.calls)
			}
			if _, err := os.Stat(f.env.DropInPath); !os.IsNotExist(err) {
				t.Fatalf("drop-in must not be created")
			}
		})
	}
}

func TestInitRollsBackOnEtcdHealthFailure(t *testing.T) {
	f := newFixture(t)
	f.healthErr = errors.New("unhealthy")
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if f.config(t) != testConfig {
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
	f := newFixture(t)
	f.store.putErr = errors.New("put failed")
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if f.config(t) != testConfig {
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
	f := newFixture(t)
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
	if f.config(t) != testConfig {
		t.Fatalf("config not restored")
	}
	if !f.store.deleted || f.store.info != nil {
		t.Fatalf("cluster info must be deleted on rollback")
	}
}

func TestInitRestoresExistingDropIn(t *testing.T) {
	f := newFixture(t)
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
	f := newFixture(t)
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
	f := newFixture(t)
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
	f := newFixture(t)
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
	f := newFixture(t)
	f.env.EtcdEnvironment = func() (string, error) { return "", errors.New("systemctl failed") }
	if err := Init(context.Background(), f.env, InitOptions{}, &bytes.Buffer{}); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
}
