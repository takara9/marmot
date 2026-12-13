package clusteradm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
)

const (
	testMasterIP   = "10.1.0.13"
	testClusterID  = "6f1c0c0e-test"
	testMasterURL  = "http://10.1.0.13:2379"
	testLocalURL   = "http://127.0.0.1:2379"
	testNodeName   = "hv3"
	testMasterNode = "hv1"
)

func strp(s string) *string { return &s }

type joinFixture struct {
	*fixture
	master *fakeStore
	// systemctl "start marmot.service" で、マスターへ自ノードが登録されたとみなす
	registerOnStart bool
}

func newJoinFixture(t *testing.T) *joinFixture {
	t.Helper()
	f := &joinFixture{fixture: newFixture(t)}
	f.registerOnStart = true
	lastUpdated := time.Now()
	f.master = &fakeStore{
		info:       &api.ClusterInfo{ClusterId: testClusterID, MasterNode: testMasterNode},
		ovnCentral: &db.OvnCentral{NodeName: testMasterNode, IpAddress: testMasterIP},
		candidates: []string{testMasterNode},
		hosts:      []api.HostStatus{{NodeName: strp(testMasterNode), HostId: strp("11111111"), IpAddress: strp(testMasterIP), LastUpdated: &lastUpdated}},
	}
	f.env.OpenStore = func(url string) (ClusterStore, error) {
		switch url {
		case testMasterURL:
			return f.master, nil
		case testLocalURL:
			return f.store, nil
		}
		return nil, errors.New("unexpected url " + url)
	}
	f.env.Systemctl = func(args ...string) error {
		call := strings.Join(args, " ")
		f.calls = append(f.calls, call)
		if call == "start "+MarmotUnit && f.registerOnStart {
			f.master.hosts = append(f.master.hosts, api.HostStatus{NodeName: strp(testNodeName), HostId: strp("ad02fe16"), IpAddress: strp("10.1.0.14")})
		}
		return nil
	}
	return f
}

func (f *joinFixture) opts() JoinOptions {
	return JoinOptions{ClusterID: testClusterID, MasterNode: testMasterIP}
}

func TestJoinSuccess(t *testing.T) {
	f := newJoinFixture(t)
	var out bytes.Buffer
	if err := Join(context.Background(), f.env, f.opts(), &out); err != nil {
		t.Fatalf("Join() error = %v\n%s", err, out.String())
	}

	wantCalls := "stop --no-block marmot.service,kill -s SIGKILL marmot.service,stop marmot.service,disable --now etcd.service,start marmot.service"
	if strings.Join(f.calls, ",") != wantCalls {
		t.Fatalf("systemctl calls = %v, want %s", f.calls, wantCalls)
	}
	cfg := f.config(t)
	if !strings.Contains(cfg, `"etcd_url": "`+testMasterURL+`"`) || !strings.Contains(cfg, `"default_underlay_interface": "br0"`) {
		t.Fatalf("config = %s", cfg)
	}
	if !strings.Contains(cfg, `"overlay_mtu": 1442`) {
		t.Fatalf("overlay_mtu not written (want 1500-58): %s", cfg)
	}
	bak, _ := os.ReadFile(f.env.ConfigPath + ".bak")
	if string(bak) != testConfig {
		t.Fatalf(".bak differs from original")
	}
	for _, s := range []string{"CLUSTER-ID: " + testClusterID, testMasterNode, testNodeName} {
		if !strings.Contains(out.String(), s) {
			t.Fatalf("output missing %q:\n%s", s, out.String())
		}
	}
}

func TestJoinUnderlayInterfaceOption(t *testing.T) {
	f := newJoinFixture(t)
	f.env.InterfaceIPv4 = func(name string) (string, error) {
		if name == "enp2s0" {
			return "172.16.0.202", nil
		}
		return "", errors.New("no such interface")
	}
	f.env.InterfaceMTU = func(name string) (int, error) {
		if name == "enp2s0" {
			return 1500, nil
		}
		return 0, errors.New("no such interface")
	}
	o := f.opts()
	o.UnderlayInterface = "enp2s0"
	if err := Join(context.Background(), f.env, o, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.config(t), `"default_underlay_interface": "enp2s0"`) {
		t.Fatalf("config = %s", f.config(t))
	}
}

func TestJoinJumboUnderlayMTU(t *testing.T) {
	f := newJoinFixture(t)
	f.env.InterfaceMTU = func(string) (int, error) { return 9000, nil }
	if err := Join(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.config(t), `"overlay_mtu": 8942`) {
		t.Fatalf("config = %s", f.config(t))
	}
}

func TestJoinPrecheckErrorsChangeNothing(t *testing.T) {
	tests := []struct {
		name string
		mod  func(f *joinFixture, o *JoinOptions)
	}{
		{"underlay mtu too small", func(f *joinFixture, o *JoinOptions) {
			f.env.InterfaceMTU = func(string) (int, error) { return 600, nil }
		}},
		{"not root", func(f *joinFixture, o *JoinOptions) { f.root = false }},
		{"master node with port", func(f *joinFixture, o *JoinOptions) { o.MasterNode = "10.1.0.13:2379" }},
		{"empty master node", func(f *joinFixture, o *JoinOptions) { o.MasterNode = "" }},
		{"unknown interface", func(f *joinFixture, o *JoinOptions) { o.UnderlayInterface = "nope0" }},
		{"hostid unavailable", func(f *joinFixture, o *JoinOptions) {
			f.env.HostID = func() (string, error) { return "", errors.New("no hostid") }
		}},
		{"already a member", func(f *joinFixture, o *JoinOptions) {
			f.store.info = &api.ClusterInfo{ClusterId: testClusterID}
		}},
		{"local managed objects exist", func(f *joinFixture, o *JoinOptions) {
			f.store.managed = []string{"/marmot/server/abc"}
		}},
		{"cluster id mismatch", func(f *joinFixture, o *JoinOptions) { o.ClusterID = "other-id" }},
		{"master cluster not enabled", func(f *joinFixture, o *JoinOptions) { f.master.info = nil }},
		{"master unreachable", func(f *joinFixture, o *JoinOptions) {
			orig := f.env.OpenStore
			f.env.OpenStore = func(url string) (ClusterStore, error) {
				if url == testMasterURL {
					return nil, errors.New("refused")
				}
				return orig(url)
			}
		}},
		{"duplicate node_name", func(f *joinFixture, o *JoinOptions) {
			f.master.hosts = append(f.master.hosts, api.HostStatus{NodeName: strp(testNodeName), HostId: strp("22222222")})
		}},
		{"duplicate hostid", func(f *joinFixture, o *JoinOptions) {
			f.master.hosts = append(f.master.hosts, api.HostStatus{NodeName: strp("hv9"), HostId: strp("ad02fe16")})
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newJoinFixture(t)
			o := f.opts()
			tc.mod(f, &o)
			if err := Join(context.Background(), f.env, o, &bytes.Buffer{}); err == nil {
				t.Fatal("expected error")
			}
			if f.config(t) != testConfig || len(f.calls) != 0 {
				t.Fatalf("state changed: calls=%v", f.calls)
			}
			if _, err := os.Stat(f.env.ConfigPath + ".bak"); !os.IsNotExist(err) {
				t.Fatalf(".bak must not be created")
			}
		})
	}
}

func TestJoinAllowsNodeWithSmallerHostIDThanExistingMembers(t *testing.T) {
	f := newJoinFixture(t)
	f.env.HostID = func() (string, error) { return "00000001", nil }
	if err := Join(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err != nil {
		t.Fatalf("HOSTID の大小は参加の可否に影響しない: %v", err)
	}
}

func TestJoinRejectsWhenOVNCentralIsNotRegistered(t *testing.T) {
	f := newJoinFixture(t)
	f.master.ovnCentral = nil
	if err := Join(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err == nil {
		t.Fatal("expected join to be rejected")
	}
	if f.config(t) != testConfig || len(f.calls) != 0 {
		t.Fatalf("state changed: calls=%v", f.calls)
	}
}

func TestJoinRejectsWhenActiveMemberIsNotInElection(t *testing.T) {
	f := newJoinFixture(t)
	f.master.candidates = nil
	if err := Join(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err == nil {
		t.Fatal("expected join to be rejected")
	}
	if f.config(t) != testConfig || len(f.calls) != 0 {
		t.Fatalf("state changed: calls=%v", f.calls)
	}
}

func TestJoinDryRunChangesNothing(t *testing.T) {
	f := newJoinFixture(t)
	o := f.opts()
	o.DryRun = true
	if err := Join(context.Background(), f.env, o, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if f.config(t) != testConfig || len(f.calls) != 0 {
		t.Fatalf("dry-run changed state: calls=%v", f.calls)
	}
}

func TestJoinConfirmDeclined(t *testing.T) {
	f := newJoinFixture(t)
	o := f.opts()
	o.Confirm = func(string) bool { return false }
	if err := Join(context.Background(), f.env, o, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if f.config(t) != testConfig || len(f.calls) != 0 {
		t.Fatalf("state changed: calls=%v", f.calls)
	}
}

func TestJoinRollsBackWhenNotRegistered(t *testing.T) {
	f := newJoinFixture(t)
	f.registerOnStart = false
	err := Join(context.Background(), f.env, f.opts(), &bytes.Buffer{})
	if err == nil {
		t.Fatal("expected error")
	}
	if f.config(t) != testConfig {
		t.Fatalf("config not restored:\n%s", f.config(t))
	}
	wantCalls := "stop --no-block marmot.service,kill -s SIGKILL marmot.service,stop marmot.service,disable --now etcd.service,start marmot.service,stop marmot.service,enable --now etcd.service,restart marmot.service"
	if strings.Join(f.calls, ",") != wantCalls {
		t.Fatalf("systemctl calls = %v\nwant %s", f.calls, wantCalls)
	}
	if len(f.master.deletedHosts) != 1 || f.master.deletedHosts[0] != testNodeName {
		t.Fatalf("own host status must be deleted from master: %v", f.master.deletedHosts)
	}
}

func TestJoinRollsBackWhenEtcdDisableFails(t *testing.T) {
	f := newJoinFixture(t)
	f.env.Systemctl = func(args ...string) error {
		call := strings.Join(args, " ")
		f.calls = append(f.calls, call)
		if call == "disable --now "+EtcdUnit {
			return errors.New("disable failed")
		}
		return nil
	}
	if err := Join(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if f.config(t) != testConfig {
		t.Fatalf("config must be unchanged")
	}
	// marmot は停止済みなので、元の稼働状態へ戻す
	if got := f.calls[len(f.calls)-1]; got != "restart "+MarmotUnit {
		t.Fatalf("last call = %q, calls=%v", got, f.calls)
	}
}

func TestJoinKeepsMarmotStoppedWhenItWasNotRunning(t *testing.T) {
	f := newJoinFixture(t)
	f.active[MarmotUnit] = false
	f.registerOnStart = false
	if err := Join(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if got := f.calls[len(f.calls)-1]; strings.HasPrefix(got, "restart") {
		t.Fatalf("marmot must not be restarted when it was not running: %v", f.calls)
	}
}

// sharedForJoin は、initTestConfig と host-bridge の値が同じ、マスターの共有設定。
var sharedForJoin = strings.Replace(joinSharedConfig,
	`{"netmasklen": 24, "routes": [{"to": "default", "via": "192.168.1.1"}]}`, `{"netmasklen": 24}`, 1)

func newSharedJoinFixture(t *testing.T, shared string) *joinFixture {
	t.Helper()
	f := newJoinFixture(t)
	if err := os.WriteFile(f.env.ConfigPath, []byte(initTestConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.master.PutClusterConfig(json.RawMessage(shared), testMasterNode, 0); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *joinFixture) cacheExists() bool {
	_, err := os.Stat(f.env.CachePath)
	return err == nil
}

func TestJoinWithoutSharedConfigWritesNoCache(t *testing.T) {
	f := newJoinFixture(t)
	if err := Join(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if f.cacheExists() {
		t.Fatal("cache must not be written when the cluster has no shared config")
	}
}

func TestJoinWithSharedConfigKeepsOnlyNodeSettings(t *testing.T) {
	f := newSharedJoinFixture(t, sharedForJoin)
	var out bytes.Buffer
	if err := Join(context.Background(), f.env, f.opts(), &out); err != nil {
		t.Fatalf("Join() error = %v\n%s", err, out.String())
	}

	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(f.config(t)), &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"node_name", "dns_listen_addr", "default_underlay_interface", "os_volume_group", "data_volume_group", "iscsi_server", "storage_classes"} {
		if _, ok := got[key]; !ok {
			t.Errorf("node key %q must be kept: %s", key, f.config(t))
		}
	}
	for _, key := range []string{"overlay_mtu", "domain", "os_images", "host-bridge-ip-net-addr", "host-bridge-default", "storage_classes_enabled"} {
		if _, ok := got[key]; ok {
			t.Errorf("shared key %q must be removed: %s", key, f.config(t))
		}
	}
	if string(got["etcd_url"]) != `"`+testMasterURL+`"` {
		t.Errorf("etcd_url = %s", got["etcd_url"])
	}
	if !strings.Contains(string(got["storage_classes"]), "vg-fast") {
		t.Errorf("storage_classes volume_group must be kept: %s", got["storage_classes"])
	}
	bak, _ := os.ReadFile(f.env.ConfigPath + ".bak")
	if string(bak) != initTestConfig {
		t.Error(".bak differs from original")
	}
	if strings.Contains(out.String(), "警告") {
		t.Errorf("unexpected warning:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "共有項目") || !strings.Contains(out.String(), "domain") {
		t.Errorf("removed shared keys must be listed:\n%s", out.String())
	}

	cache, err := marmotd.ReadClusterConfigCache(f.env.CachePath, testNodeName)
	if err != nil {
		t.Fatalf("cache: %v", err)
	}
	if equal, err := jsonEqual(cache.Shared, json.RawMessage(sharedForJoin)); err != nil || !equal {
		t.Errorf("cache shared = %s (err=%v)", cache.Shared, err)
	}
}

func TestJoinCacheHoldsOwnNodeOverrides(t *testing.T) {
	f := newSharedJoinFixture(t, sharedForJoin)
	f.master.nodeOverrides = map[string]json.RawMessage{
		testNodeName: json.RawMessage(`{"overlay_mtu":1400}`),
		"hv9":        json.RawMessage(`{"overlay_mtu":1300}`),
	}
	if err := Join(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	cache, err := marmotd.ReadClusterConfigCache(f.env.CachePath, testNodeName)
	if err != nil {
		t.Fatal(err)
	}
	if string(cache.Overrides) != `{"overlay_mtu":1400}` {
		t.Fatalf("cache overrides = %s", cache.Overrides)
	}
}

func TestJoinWarnsAndConfirmsWhenUnderlayMTUIsTooSmall(t *testing.T) {
	f := newSharedJoinFixture(t, sharedForJoin)
	f.env.InterfaceMTU = func(string) (int, error) { return 1400, nil }

	// 確認を拒否すると、何も変更しない
	var summary string
	o := f.opts()
	o.Confirm = func(s string) bool { summary = s; return false }
	if err := Join(context.Background(), f.env, o, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"警告", "1342", "1442"} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary missing %q:\n%s", want, summary)
		}
	}
	if f.config(t) != initTestConfig || len(f.calls) != 0 || f.cacheExists() {
		t.Fatalf("state changed: calls=%v", f.calls)
	}

	// 確認すれば、警告つきで参加できる（--force は Confirm を設定しない）
	o.Confirm = func(string) bool { return true }
	if err := Join(context.Background(), f.env, o, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	o.Confirm = nil
	f2 := newSharedJoinFixture(t, sharedForJoin)
	f2.env.InterfaceMTU = func(string) (int, error) { return 1400, nil }
	if err := Join(context.Background(), f2.env, o, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
}

func TestJoinWarnsWhenHostBridgeDiffersFromCluster(t *testing.T) {
	f := newSharedJoinFixture(t, joinSharedConfig) // host-bridge-default が、ローカルと異なる
	var out bytes.Buffer
	o := f.opts()
	o.DryRun = true
	if err := Join(context.Background(), f.env, o, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "警告") || !strings.Contains(out.String(), "host-bridge-default") {
		t.Fatalf("host-bridge warning missing:\n%s", out.String())
	}
	if f.config(t) != initTestConfig || f.cacheExists() || len(f.calls) != 0 {
		t.Fatalf("dry-run changed state: calls=%v", f.calls)
	}
}

func TestJoinRejectsInvalidSharedConfigBeforeChanging(t *testing.T) {
	f := newSharedJoinFixture(t, `{"dns_upstream": 53}`)
	if err := Join(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if f.config(t) != initTestConfig || len(f.calls) != 0 || f.cacheExists() {
		t.Fatalf("state changed: calls=%v", f.calls)
	}
}

func TestJoinRollbackRestoresCache(t *testing.T) {
	t.Run("元のキャッシュがあれば戻す", func(t *testing.T) {
		f := newSharedJoinFixture(t, sharedForJoin)
		f.registerOnStart = false
		if err := os.WriteFile(f.env.CachePath, []byte("old-cache"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := Join(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err == nil {
			t.Fatal("expected error")
		}
		got, _ := os.ReadFile(f.env.CachePath)
		if string(got) != "old-cache" || f.config(t) != initTestConfig {
			t.Fatalf("not restored: cache=%q", got)
		}
	})
	t.Run("元のキャッシュが無ければ削除する", func(t *testing.T) {
		f := newSharedJoinFixture(t, sharedForJoin)
		f.registerOnStart = false
		if err := Join(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err == nil {
			t.Fatal("expected error")
		}
		if f.cacheExists() || f.config(t) != initTestConfig {
			t.Fatal("cache must be removed and config restored")
		}
	})
}

func TestJoinShowsMarmotErrorsWhenRollingBack(t *testing.T) {
	f := newJoinFixture(t)
	f.registerOnStart = false
	preflight := `{"time":"2026-12-12T12:46:39Z","level":"ERROR","msg":"Startup preflight check failed","err":"startup preflight failed: failed to check dns listen address 10.1.10.101:53: bind: cannot assign requested address"}`
	var ran []string
	f.env.Run = func(name string, args ...string) (string, error) {
		ran = append(ran, name+" "+strings.Join(args, " "))
		return strings.Join([]string{
			`not json`,
			`{"level":"WARN","msg":"etcd retry"}`,
			preflight,
			preflight,
			`{"level":"ERROR","msg":"second error"}`,
		}, "\n"), nil
	}
	var out bytes.Buffer
	if err := Join(context.Background(), f.env, f.opts(), &out); err == nil {
		t.Fatal("expected error")
	}
	got := out.String()
	for _, want := range []string{"cannot assign requested address", "second error"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "Startup preflight check failed") != 1 || strings.Contains(got, "etcd retry") {
		t.Errorf("duplicates and non-ERROR lines must be omitted:\n%s", got)
	}
	if strings.Index(got, "second error") > strings.Index(got, "cannot assign") {
		t.Errorf("errors must be listed newest first:\n%s", got)
	}
	if strings.Index(got, "cannot assign") > strings.Index(got, "元のシングルノード構成へ戻します") {
		t.Errorf("errors must precede the rollback message:\n%s", got)
	}
	if len(ran) != 1 || !strings.HasPrefix(ran[0], "journalctl -u marmot.service --since @") {
		t.Errorf("journalctl invocation = %v", ran)
	}
}

func TestJoinRollbackWithoutJournalStillReportsCause(t *testing.T) {
	f := newJoinFixture(t)
	f.registerOnStart = false
	f.env.Run = func(string, ...string) (string, error) { return "", errors.New("journalctl: not found") }
	var out bytes.Buffer
	if err := Join(context.Background(), f.env, f.opts(), &out); err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(out.String(), "が出力したエラー") || !strings.Contains(out.String(), "元のシングルノード構成へ戻します") {
		t.Errorf("output = %s", out.String())
	}
	if f.config(t) != testConfig {
		t.Error("config not restored")
	}
}
