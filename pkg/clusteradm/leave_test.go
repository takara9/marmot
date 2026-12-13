package clusteradm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
)

const memberConfig = `{
  "node_name": "hv3",
  "etcd_url": "http://10.1.0.13:2379",
  "default_underlay_interface": "br0",
  "os_images": [{"name": "ubuntu22.04"}]
}`

type leaveFixture struct {
	*fixture
	master *fakeStore
	runs   []string
	// ovs-vsctl の get に対する応答
	ovnRemote string
	systemID  string
	runErr    map[string]error
}

func newLeaveFixture(t *testing.T) *leaveFixture {
	t.Helper()
	f := &leaveFixture{
		fixture:   newFixture(t),
		ovnRemote: `"tcp:10.1.0.13:6642"`,
		systemID:  `"sys-hv3"`,
		runErr:    map[string]error{},
	}
	if err := os.WriteFile(f.env.ConfigPath, []byte(memberConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	f.active[EtcdUnit] = false // メンバーのノードでは、ローカル etcd は停止している
	f.master = &fakeStore{
		info:       &api.ClusterInfo{ClusterId: testClusterID, MasterNode: testMasterNode},
		ovnCentral: &db.OvnCentral{NodeName: testMasterNode},
		hosts: []api.HostStatus{
			{NodeName: strp(testMasterNode)},
			{NodeName: strp(testNodeName)},
		},
	}
	f.env.OpenStore = func(url string) (ClusterStore, error) {
		if url == testMasterURL {
			return f.master, nil
		}
		return nil, errors.New("unexpected url " + url)
	}
	f.env.Run = func(name string, args ...string) (string, error) {
		cmd := name + " " + strings.Join(args, " ")
		f.runs = append(f.runs, cmd)
		if err, ok := f.runErr[name]; ok {
			return "", err
		}
		switch {
		case strings.Contains(cmd, "external_ids:ovn-remote"):
			return f.ovnRemote, nil
		case strings.Contains(cmd, "external_ids:system-id"):
			return f.systemID, nil
		}
		return "", nil
	}
	return f
}

func (f *leaveFixture) opts() LeaveOptions { return LeaveOptions{ClusterID: testClusterID} }

func TestLeaveWithoutServers(t *testing.T) {
	f := newLeaveFixture(t)
	var out bytes.Buffer
	if err := Leave(context.Background(), f.env, f.opts(), &out); err != nil {
		t.Fatalf("Leave() error = %v\n%s", err, out.String())
	}

	wantCalls := "stop marmot.service,stop marmot.service,enable --now etcd.service,start marmot.service"
	if strings.Join(f.calls, ",") != wantCalls {
		t.Fatalf("systemctl calls = %v, want %s", f.calls, wantCalls)
	}
	if !strings.Contains(f.config(t), `"etcd_url": "http://127.0.0.1:2379"`) || !strings.Contains(f.config(t), `"default_underlay_interface": "br0"`) {
		t.Fatalf("config = %s", f.config(t))
	}
	bak, _ := os.ReadFile(f.env.ConfigPath + ".bak")
	if string(bak) != memberConfig {
		t.Fatalf(".bak differs from original")
	}
	if len(f.master.deletedHosts) != 1 || f.master.deletedHosts[0] != testNodeName {
		t.Fatalf("host status deleted = %v", f.master.deletedHosts)
	}
	wantRuns := []string{
		"ovs-vsctl --if-exists del-port mgmt-host",
		"ovs-vsctl --if-exists get port mgmt-host _uuid",
		"ovs-vsctl get open . external_ids:ovn-remote",
		"ovs-vsctl get open . external_ids:system-id",
		"ovs-vsctl remove open . external_ids ovn-remote",
		"ovn-sbctl --db=tcp:10.1.0.13:6642 chassis-del sys-hv3",
	}
	if strings.Join(f.runs, "|") != strings.Join(wantRuns, "|") {
		t.Fatalf("runs = %v\nwant %v", f.runs, wantRuns)
	}
	if len(f.master.handedOver) != 1 || f.master.handedOver[0] != testNodeName+"->"+testMasterNode {
		t.Fatalf("management head hand-over = %v", f.master.handedOver)
	}
	if len(f.master.handedOverHeads) != 1 || f.master.handedOverHeads[0] != testNodeName+"->"+testMasterNode {
		t.Fatalf("head networks hand-over = %v", f.master.handedOverHeads)
	}
	if len(f.master.deletedFollowers) != 1 || f.master.deletedFollowers[0] != testNodeName {
		t.Fatalf("follower networks deleted = %v", f.master.deletedFollowers)
	}
	if !strings.Contains(out.String(), "シングルノードとして起動しました") {
		t.Fatalf("output = %s", out.String())
	}
}

func TestLeaveAbortsWhenManagementHeadHandOverFails(t *testing.T) {
	f := newLeaveFixture(t)
	f.master.handOverErr = errors.New("no follower")
	err := Leave(context.Background(), f.env, f.opts(), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "head") {
		t.Fatalf("expected hand-over error, got %v", err)
	}
	if len(f.master.deletedFollowers) != 0 || len(f.master.deletedHosts) != 0 {
		t.Fatalf("must not delete cluster objects: followers=%v hosts=%v", f.master.deletedFollowers, f.master.deletedHosts)
	}
}

func TestLeaveAbortsWhenHeadNetworksHandOverFails(t *testing.T) {
	f := newLeaveFixture(t)
	f.master.handOverHeadsErr = errors.New("conflict")
	err := Leave(context.Background(), f.env, f.opts(), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "mgmt 以外") {
		t.Fatalf("expected hand-over error, got %v", err)
	}
	if len(f.master.deletedFollowers) != 0 || len(f.master.deletedHosts) != 0 {
		t.Fatalf("must not delete cluster objects: followers=%v hosts=%v", f.master.deletedFollowers, f.master.deletedHosts)
	}
}

func TestLeaveDeletesServers(t *testing.T) {
	f := newLeaveFixture(t)
	f.master.servers = []ServerRef{
		{ID: "a1", Name: "vm-run", StatusCode: db.SERVER_RUNNING},
		{ID: "b2", Name: "vm-stop", StatusCode: db.SERVER_STOPPED},
	}
	var out bytes.Buffer
	if err := Leave(context.Background(), f.env, f.opts(), &out); err != nil {
		t.Fatalf("Leave() error = %v\n%s", err, out.String())
	}
	if strings.Join(f.master.stopped, ",") != "a1" {
		t.Fatalf("only running VMs must be stopped: %v", f.master.stopped)
	}
	if strings.Join(f.master.deletedSrv, ",") != "a1,b2" || len(f.master.servers) != 0 {
		t.Fatalf("deleted = %v, remaining = %v", f.master.deletedSrv, f.master.servers)
	}
}

func TestLeaveForceDeletesWhenShutdownTimesOut(t *testing.T) {
	f := newLeaveFixture(t)
	f.master.neverStop = true
	f.master.servers = []ServerRef{{ID: "a1", Name: "vm-run", StatusCode: db.SERVER_RUNNING}}
	var out bytes.Buffer
	if err := Leave(context.Background(), f.env, f.opts(), &out); err != nil {
		t.Fatalf("Leave() error = %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "強制停止") || len(f.master.servers) != 0 {
		t.Fatalf("output = %s, remaining = %v", out.String(), f.master.servers)
	}
}

func TestLeaveAbortsWhenServerDeletionFails(t *testing.T) {
	f := newLeaveFixture(t)
	f.master.stuckDelete = true
	f.master.servers = []ServerRef{{ID: "a1", Name: "vm-stop", StatusCode: db.SERVER_STOPPED}}
	if err := Leave(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if f.config(t) != memberConfig || len(f.calls) != 0 || len(f.master.deletedHosts) != 0 {
		t.Fatalf("must stay a member: calls=%v hosts=%v", f.calls, f.master.deletedHosts)
	}
}

func TestLeaveAbortsWhenVolumeDeletionIsPending(t *testing.T) {
	f := newLeaveFixture(t)
	f.master.volumes = map[string]bool{"v1": true}
	f.master.servers = []ServerRef{{ID: "a1", Name: "vm-stop", StatusCode: db.SERVER_STOPPED, VolumeIDs: []string{"v1"}}}
	if err := Leave(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if f.config(t) != memberConfig || len(f.calls) != 0 || len(f.master.deletedHosts) != 0 {
		t.Fatalf("must stay a member: calls=%v hosts=%v", f.calls, f.master.deletedHosts)
	}
}

func TestLeaveRerunKeepsWaitingForPendingVolumes(t *testing.T) {
	f := newLeaveFixture(t)
	f.master.volumes = map[string]bool{"v1": true}
	f.master.servers = []ServerRef{{ID: "a1", Name: "vm-stop", StatusCode: db.SERVER_STOPPED, VolumeIDs: []string{"v1"}}}
	if err := Leave(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if len(f.master.servers) != 0 {
		t.Fatalf("servers must be gone: %v", f.master.servers)
	}
	if err := Leave(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err == nil {
		t.Fatal("rerun must still wait for the pending volume")
	}
	if f.config(t) != memberConfig || len(f.master.deletedHosts) != 0 {
		t.Fatalf("must stay a member: hosts=%v", f.master.deletedHosts)
	}
	f.master.volumes = map[string]bool{}
	if err := Leave(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err != nil {
		t.Fatalf("rerun after volumes are gone: %v", err)
	}
}

func TestLeavePrecheckErrorsChangeNothing(t *testing.T) {
	tests := []struct {
		name string
		mod  func(f *leaveFixture, o *LeaveOptions)
	}{
		{"not root", func(f *leaveFixture, o *LeaveOptions) { f.root = false }},
		{"cluster id mismatch", func(f *leaveFixture, o *LeaveOptions) { o.ClusterID = "other" }},
		{"not a member", func(f *leaveFixture, o *LeaveOptions) { f.master.info = nil }},
		{"this node is the master", func(f *leaveFixture, o *LeaveOptions) {
			f.master.info.MasterNode = testNodeName
		}},
		{"this node is the OVN central node", func(f *leaveFixture, o *LeaveOptions) {
			f.master.ovnCentral = &db.OvnCentral{NodeName: testNodeName}
		}},
		{"OVN central is not registered", func(f *leaveFixture, o *LeaveOptions) {
			f.master.ovnCentral = nil
		}},
		{"master unreachable", func(f *leaveFixture, o *LeaveOptions) {
			f.env.OpenStore = func(string) (ClusterStore, error) { return nil, errors.New("refused") }
		}},
		{"servers exist but marmot is stopped", func(f *leaveFixture, o *LeaveOptions) {
			f.master.servers = []ServerRef{{ID: "a1", Name: "vm", StatusCode: db.SERVER_RUNNING}}
			f.active[MarmotUnit] = false
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newLeaveFixture(t)
			o := f.opts()
			tc.mod(f, &o)
			if err := Leave(context.Background(), f.env, o, &bytes.Buffer{}); err == nil {
				t.Fatal("expected error")
			}
			if f.config(t) != memberConfig || len(f.calls) != 0 || len(f.master.deletedHosts) != 0 || len(f.master.deletedSrv) != 0 {
				t.Fatalf("state changed: calls=%v", f.calls)
			}
		})
	}
}

func TestLeaveDryRunAndConfirm(t *testing.T) {
	f := newLeaveFixture(t)
	f.master.servers = []ServerRef{{ID: "a1", Name: "vm-run", StatusCode: db.SERVER_RUNNING}}
	var out bytes.Buffer
	o := f.opts()
	o.DryRun = true
	if err := Leave(context.Background(), f.env, o, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "vm-run") {
		t.Fatalf("dry-run must list VMs to delete: %s", out.String())
	}
	o = f.opts()
	o.Confirm = func(string) bool { return false }
	if err := Leave(context.Background(), f.env, o, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error when declined")
	}
	if f.config(t) != memberConfig || len(f.calls) != 0 || len(f.master.deletedSrv) != 0 || len(f.master.stopped) != 0 {
		t.Fatalf("state changed: calls=%v", f.calls)
	}
}

func TestLeaveOVNFailureIsOnlyAWarning(t *testing.T) {
	f := newLeaveFixture(t)
	f.runErr["ovn-sbctl"] = errors.New("connection refused")
	var out bytes.Buffer
	if err := Leave(context.Background(), f.env, f.opts(), &out); err != nil {
		t.Fatalf("Leave() error = %v", err)
	}
	if !strings.Contains(out.String(), "警告") || !strings.Contains(out.String(), "chassis-del sys-hv3") {
		t.Fatalf("output = %s", out.String())
	}
	if f.calls[len(f.calls)-1] != "start marmot.service" {
		t.Fatalf("marmot must be started: %v", f.calls)
	}
}

func TestLeaveSkipsOVNWhenOvsIsMissing(t *testing.T) {
	f := newLeaveFixture(t)
	f.runErr["ovs-vsctl"] = exec.ErrNotFound
	if err := Leave(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if len(f.runs) != 2 {
		t.Fatalf("runs = %v", f.runs)
	}
}

func TestLeaveAbortsBeforeHandOverWhenMgmtHostPortRemains(t *testing.T) {
	f := newLeaveFixture(t)
	f.runErr["ovs-vsctl"] = errors.New("ovsdb busy")
	err := Leave(context.Background(), f.env, f.opts(), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "mgmt-host") {
		t.Fatalf("expected mgmt-host error, got %v", err)
	}
	if len(f.master.handedOver) != 0 {
		t.Fatalf("head must not be handed over: %v", f.master.handedOver)
	}
}

func TestLeaveResumesAfterInterruptedRun(t *testing.T) {
	f := newLeaveFixture(t)
	// 前回: 設定を戻したが、ローカル etcd の起動で失敗した状態
	if err := os.WriteFile(f.env.ConfigPath+".bak", []byte(memberConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	local := strings.Replace(memberConfig, "http://10.1.0.13:2379", "http://127.0.0.1:2379", 1)
	if err := os.WriteFile(f.env.ConfigPath, []byte(local), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.env.ConfigPath+".leave", []byte(testClusterID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.env.OpenStore = func(string) (ClusterStore, error) {
		t.Fatal("resume must not connect to etcd")
		return nil, nil
	}
	var out bytes.Buffer
	if err := Leave(context.Background(), f.env, f.opts(), &out); err != nil {
		t.Fatalf("Leave() error = %v\n%s", err, out.String())
	}
	if strings.Join(f.calls, ",") != "stop marmot.service,enable --now etcd.service,start marmot.service" {
		t.Fatalf("calls = %v", f.calls)
	}
	bak, _ := os.ReadFile(f.env.ConfigPath + ".bak")
	if string(bak) != memberConfig {
		t.Fatalf(".bak must keep the original configuration")
	}
}

func TestLeaveDoesNotResumeOnPlainSingleNode(t *testing.T) {
	f := newLeaveFixture(t)
	if err := os.WriteFile(f.env.ConfigPath, []byte(testConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	f.env.OpenStore = func(string) (ClusterStore, error) { return &fakeStore{}, nil }
	err := Leave(context.Background(), f.env, f.opts(), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "メンバーではありません") {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestLeaveReportsIncompleteStep(t *testing.T) {
	f := newLeaveFixture(t)
	f.env.Systemctl = func(args ...string) error {
		call := strings.Join(args, " ")
		f.calls = append(f.calls, call)
		if call == "enable --now "+EtcdUnit {
			return errors.New("enable failed")
		}
		return nil
	}
	err := Leave(context.Background(), f.env, f.opts(), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "手順4") {
		t.Fatalf("err = %v", err)
	}
	if len(f.master.deletedHosts) != 1 {
		t.Fatalf("step 3 must be done before step 4")
	}
}

func TestLeaveResumesBeforeConfigChange(t *testing.T) {
	f := newLeaveFixture(t)
	// 前回: HostStatus の削除後、設定の変更前に中断された状態
	if err := os.WriteFile(f.env.ConfigPath+".leave", []byte(testClusterID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Leave(context.Background(), f.env, f.opts(), &out); err != nil {
		t.Fatalf("Leave() error = %v\n%s", err, out.String())
	}
	if len(f.master.deletedHosts) != 1 {
		t.Fatalf("deletedHosts = %v", f.master.deletedHosts)
	}
	if _, err := os.Stat(f.env.ConfigPath + ".leave"); !os.IsNotExist(err) {
		t.Fatalf("state file must be removed: %v", err)
	}
}

func TestLeaveRemovesLocalFollowerNetworks(t *testing.T) {
	f := newLeaveFixture(t)
	f.master.followerNetworks = []string{"net-a", "net-b"}
	var out bytes.Buffer
	if err := Leave(context.Background(), f.env, f.opts(), &out); err != nil {
		t.Fatalf("Leave() error = %v\n%s", err, out.String())
	}
	runs := strings.Join(f.runs, "|")
	for _, want := range []string{
		"virsh net-destroy net-a", "virsh net-undefine net-a",
		"virsh net-destroy net-b", "virsh net-undefine net-b",
	} {
		if !strings.Contains(runs, want) {
			t.Fatalf("runs = %v, missing %q", f.runs, want)
		}
	}
	if strings.Contains(runs, "ovn-nbctl") {
		t.Fatalf("shared OVN logical switch must not be deleted: %v", f.runs)
	}
}

func TestLeaveDeletesOwnNodeOverridesAndCache(t *testing.T) {
	f := newLeaveFixture(t)
	f.master.nodeOverrides = map[string]json.RawMessage{
		testNodeName: json.RawMessage(`{"overlay_mtu":1400}`),
		"other":      json.RawMessage(`{"overlay_mtu":1300}`),
	}
	if err := os.WriteFile(f.env.CachePath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Leave(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err != nil {
		t.Fatalf("Leave() error = %v", err)
	}
	if _, ok := f.master.nodeOverrides[testNodeName]; ok {
		t.Error("the node's node_overrides must be deleted")
	}
	if _, ok := f.master.nodeOverrides["other"]; !ok {
		t.Error("other nodes' node_overrides must be kept")
	}
	if _, err := os.Stat(f.env.CachePath); !os.IsNotExist(err) {
		t.Errorf("the cache must be removed: %v", err)
	}
}

const leaveSharedConfig = `{
  "domain": "labo.local",
  "etcd_url": "http://10.1.0.13:2379",
  "overlay_mtu": 1442,
  "host-bridge-ip-net-addr": "192.168.1.0/24",
  "host-bridge-ip-addr-start": "192.168.1.170",
  "host-bridge-ip-addr-end": "192.168.1.189",
  "host-bridge-default": {"netmasklen": 24},
  "storage_classes_enabled": true,
  "storage_classes": [{"name": "fast"}]
}`

func readConfigKeys(t *testing.T, path string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return keys
}

func TestLeaveWritesBackEffectiveSharedConfig(t *testing.T) {
	f := newLeaveFixture(t)
	node := `{"node_name":"hv3","etcd_url":"http://10.1.0.13:2379","default_underlay_interface":"br0","storage_classes":[{"name":"fast","volume_group":"vg-fast"}]}`
	if err := os.WriteFile(f.env.ConfigPath, []byte(node), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.master.PutClusterConfig(json.RawMessage(leaveSharedConfig), "hv1", 0); err != nil {
		t.Fatal(err)
	}
	if err := f.master.PutNodeOverrides(testNodeName, json.RawMessage(`{"overlay_mtu":1400}`)); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Leave(context.Background(), f.env, f.opts(), &out); err != nil {
		t.Fatalf("Leave() error = %v\n%s", err, out.String())
	}

	if _, err := marmotd.LoadConfig(f.env.ConfigPath); err != nil {
		t.Fatalf("the restored config must be loadable by marmotd: %v", err)
	}
	got := readConfigKeys(t, f.env.ConfigPath)
	for key, want := range map[string]string{
		"overlay_mtu":             "1400",
		"domain":                  `"labo.local"`,
		"host-bridge-ip-net-addr": `"192.168.1.0/24"`,
		"etcd_url":                `"http://127.0.0.1:2379"`,
	} {
		if string(got[key]) != want {
			t.Errorf("%s = %s, want %s", key, got[key], want)
		}
	}
	if string(got["storage_classes_enabled"]) != "true" {
		t.Errorf("storage_classes_enabled = %s", got["storage_classes_enabled"])
	}
	if !strings.Contains(string(got["storage_classes"]), "vg-fast") {
		t.Errorf("the node's storage_classes (volume_group) must be kept: %s", got["storage_classes"])
	}
	if _, err := os.Stat(f.env.ConfigPath + leaveSharedSuffix); !os.IsNotExist(err) {
		t.Errorf("the shared keys record must be removed: %v", err)
	}
	if !strings.Contains(out.String(), "書き戻し") {
		t.Errorf("the summary must mention the write-back:\n%s", out.String())
	}
}

func TestLeaveResumeAppliesRecordedSharedConfig(t *testing.T) {
	f := newLeaveFixture(t)
	if err := os.WriteFile(f.env.ConfigPath+".bak", []byte(memberConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	local := strings.Replace(memberConfig, "http://10.1.0.13:2379", "http://127.0.0.1:2379", 1)
	if err := os.WriteFile(f.env.ConfigPath, []byte(local), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.env.ConfigPath+".leave", []byte(testClusterID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeLeaveShared(f.env.ConfigPath+leaveSharedSuffix, map[string]json.RawMessage{"overlay_mtu": json.RawMessage("1400")}); err != nil {
		t.Fatal(err)
	}
	f.env.OpenStore = func(string) (ClusterStore, error) {
		t.Fatal("resume must not connect to etcd")
		return nil, nil
	}

	if err := Leave(context.Background(), f.env, f.opts(), &bytes.Buffer{}); err != nil {
		t.Fatalf("Leave() error = %v", err)
	}
	if got := readConfigKeys(t, f.env.ConfigPath); string(got["overlay_mtu"]) != "1400" {
		t.Errorf("overlay_mtu = %s, want the recorded value", got["overlay_mtu"])
	}
	if _, err := os.Stat(f.env.ConfigPath + leaveSharedSuffix); !os.IsNotExist(err) {
		t.Errorf("the shared keys record must be removed: %v", err)
	}
}

func TestLeaveSharedKeysFollowApplyClusterConfig(t *testing.T) {
	tests := []struct {
		name      string
		shared    string
		overrides string
		check     func(t *testing.T, cfg *marmotd.MarmotdConfig)
	}{
		{
			name:      "null override keeps the shared api_listen_addr",
			shared:    `{"api_listen_addr":"127.0.0.1:8750"}`,
			overrides: `{"api_listen_addr":null}`,
			check: func(t *testing.T, cfg *marmotd.MarmotdConfig) {
				if cfg.APIListenAddr != "127.0.0.1:8750" {
					t.Errorf("api_listen_addr = %q, want 127.0.0.1:8750", cfg.APIListenAddr)
				}
			},
		},
		{
			name:      "legacy override key wins over the shared canonical key",
			shared:    `{"dns_client_allow_cidrs":["10.0.0.0/8"]}`,
			overrides: `{"dns_upstream_allow_cidrs":["192.168.0.0/16"]}`,
			check: func(t *testing.T, cfg *marmotd.MarmotdConfig) {
				if got := strings.Join(cfg.DNSUpstreamAllowCIDRs, ","); got != "192.168.0.0/16" {
					t.Errorf("dns_client_allow_cidrs = %q, want 192.168.0.0/16", got)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newLeaveFixture(t)
			node := `{"node_name":"hv3","etcd_url":"http://10.1.0.13:2379","default_underlay_interface":"br0"}`
			if err := os.WriteFile(f.env.ConfigPath, []byte(node), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := f.master.PutClusterConfig(json.RawMessage(tt.shared), "hv1", 0); err != nil {
				t.Fatal(err)
			}
			if err := f.master.PutNodeOverrides(testNodeName, json.RawMessage(tt.overrides)); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			if err := Leave(context.Background(), f.env, f.opts(), &out); err != nil {
				t.Fatalf("Leave() error = %v\n%s", err, out.String())
			}
			cfg, err := marmotd.LoadConfig(f.env.ConfigPath)
			if err != nil {
				t.Fatalf("the restored config must be loadable by marmotd: %v", err)
			}
			tt.check(t, cfg)
		})
	}
}

func TestLeaveRemovesEtcdDropIn(t *testing.T) {
	f := newLeaveFixture(t)
	if err := os.MkdirAll(filepath.Dir(f.env.DropInPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.env.DropInPath, []byte("[Service]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Leave(context.Background(), f.env, f.opts(), &out); err != nil {
		t.Fatalf("Leave() error = %v\n%s", err, out.String())
	}
	if _, err := os.Stat(f.env.DropInPath); !os.IsNotExist(err) {
		t.Errorf("the drop-in must be removed: %v", err)
	}
	wantCalls := "stop marmot.service,stop marmot.service,daemon-reload,enable --now etcd.service,start marmot.service"
	if strings.Join(f.calls, ",") != wantCalls {
		t.Errorf("systemctl calls = %v, want %s", f.calls, wantCalls)
	}
	if !strings.Contains(out.String(), f.env.DropInPath) {
		t.Errorf("the summary must mention the drop-in:\n%s", out.String())
	}
}
