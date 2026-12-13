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
)

const pruneTarget = "hv9"

func newPruneFixture(t *testing.T) *leaveFixture {
	t.Helper()
	f := newLeaveFixture(t)
	stale := f.env.Now().Add(-time.Hour)
	f.master.hosts = append(f.master.hosts, api.HostStatus{NodeName: strp(pruneTarget), LastUpdated: &stale})
	f.master.networks = []api.VirtualNetwork{{Metadata: api.Metadata{Id: "n1", Name: "host-bridge", NodeName: strp(pruneTarget)}}}
	return f
}

func (f *leaveFixture) pruneOpts() PruneOptions {
	return PruneOptions{ClusterID: testClusterID, NodeName: pruneTarget}
}

func TestPruneRemovesDeadNodeObjects(t *testing.T) {
	f := newPruneFixture(t)
	var out bytes.Buffer
	if err := Prune(context.Background(), f.env, f.pruneOpts(), &out); err != nil {
		t.Fatalf("Prune() error = %v\n%s", err, out.String())
	}
	if len(f.master.handedOver) != 1 || len(f.master.handedOverHeads) != 1 || !strings.HasPrefix(f.master.handedOverHeads[0], pruneTarget+"->") {
		t.Fatalf("head hand-over: mgmt=%v heads=%v", f.master.handedOver, f.master.handedOverHeads)
	}
	if len(f.master.deletedFollowers) != 1 || f.master.deletedFollowers[0] != pruneTarget {
		t.Fatalf("follower networks deleted = %v", f.master.deletedFollowers)
	}
	if len(f.master.deletedHosts) != 1 || f.master.deletedHosts[0] != pruneTarget {
		t.Fatalf("host status deleted = %v", f.master.deletedHosts)
	}
	if !strings.Contains(strings.Join(f.runs, "|"), "ovn-sbctl --db=tcp:10.1.0.13:6642 --if-exists chassis-del "+pruneTarget) {
		t.Fatalf("runs = %v", f.runs)
	}
	backups, _ := filepath.Glob(f.env.ConfigPath + ".prune-" + pruneTarget + "-*.json")
	if len(backups) != 1 {
		t.Fatalf("backup files = %v", backups)
	}
	data, _ := os.ReadFile(backups[0])
	if !strings.Contains(string(data), "host-bridge") {
		t.Fatalf("backup lacks the network: %s", data)
	}
	if len(f.calls) != 0 {
		t.Fatalf("local services must not be touched: %v", f.calls)
	}
}

func TestPruneSummaryShowsAllocatedIPs(t *testing.T) {
	f := newPruneFixture(t)
	f.master.allocatedIPs = []AllocatedIP{{IP: "10.1.0.5", Owner: "vm-a", OwnerAlive: true}, {IP: "10.1.0.6", Owner: "gone", OwnerAlive: false}}
	opts := f.pruneOpts()
	opts.DryRun = true
	var out bytes.Buffer
	if err := Prune(context.Background(), f.env, opts, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"10.1.0.5(vm-a) 使用中", "10.1.0.6(gone) 持ち主が不在"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output lacks %q: %s", want, out.String())
		}
	}
}

func TestPruneRefusesAliveNode(t *testing.T) {
	f := newPruneFixture(t)
	alive := f.env.Now().Add(-5 * time.Second)
	f.master.hosts[len(f.master.hosts)-1].LastUpdated = &alive
	err := Prune(context.Background(), f.env, f.pruneOpts(), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "稼働中") {
		t.Fatalf("expected alive-node error, got %v", err)
	}
	if len(f.master.deletedHosts) != 0 || len(f.master.deletedFollowers) != 0 {
		t.Fatalf("must not delete anything: %v %v", f.master.deletedHosts, f.master.deletedFollowers)
	}
}

func TestPruneRefusesMasterAndSelf(t *testing.T) {
	for _, node := range []string{testMasterNode, testNodeName} {
		f := newPruneFixture(t)
		opts := f.pruneOpts()
		opts.NodeName = node
		if err := Prune(context.Background(), f.env, opts, &bytes.Buffer{}); err == nil {
			t.Fatalf("node %s must be refused", node)
		}
		if len(f.master.deletedHosts) != 0 {
			t.Fatalf("must not delete anything for %s", node)
		}
	}
}

func TestPruneDryRunChangesNothing(t *testing.T) {
	f := newPruneFixture(t)
	opts := f.pruneOpts()
	opts.DryRun = true
	var out bytes.Buffer
	if err := Prune(context.Background(), f.env, opts, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "host-bridge") || !strings.Contains(out.String(), "何も変更しません") {
		t.Fatalf("output = %s", out.String())
	}
	if len(f.master.handedOver)+len(f.master.handedOverHeads)+len(f.master.deletedFollowers)+len(f.master.deletedHosts) != 0 || len(f.runs) != 0 {
		t.Fatalf("dry-run must not change anything")
	}
}

func TestPruneAbortsWhenHeadHandOverFails(t *testing.T) {
	f := newPruneFixture(t)
	f.master.handOverHeadsErr = errors.New("conflict")
	if err := Prune(context.Background(), f.env, f.pruneOpts(), &bytes.Buffer{}); err == nil {
		t.Fatal("expected hand-over error")
	}
	if len(f.master.deletedFollowers) != 0 || len(f.master.deletedHosts) != 0 {
		t.Fatalf("must not delete cluster objects: %v %v", f.master.deletedFollowers, f.master.deletedHosts)
	}
}

func TestPruneNothingLeft(t *testing.T) {
	f := newPruneFixture(t)
	f.master.hosts = f.master.hosts[:len(f.master.hosts)-1]
	f.master.networks = nil
	var out bytes.Buffer
	if err := Prune(context.Background(), f.env, f.pruneOpts(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "残っていません") || len(f.master.handedOver) != 0 {
		t.Fatalf("output = %s", out.String())
	}
}

func newPruneNetworksFixture(t *testing.T) *leaveFixture {
	t.Helper()
	f := newLeaveFixture(t)
	f.master.networks = []api.VirtualNetwork{
		{Metadata: api.Metadata{Id: "n1", Name: "host-bridge", NodeName: strp(testNodeName)}},
		{Metadata: api.Metadata{Id: "n2", Name: "host-bridge", NodeName: strp("hv9")}},
		{Metadata: api.Metadata{Id: "n3", Name: "net-a", NodeName: strp("hv8")}},
		{Metadata: api.Metadata{Id: "n4", Name: "no-node"}},
	}
	return f
}

func TestPruneNetworksTargetsOnlyUnknownNodes(t *testing.T) {
	f := newPruneNetworksFixture(t)
	var out bytes.Buffer
	if err := PruneNetworks(context.Background(), f.env, PruneNetworksOptions{ClusterID: testClusterID}, &out); err != nil {
		t.Fatalf("PruneNetworks() error = %v\n%s", err, out.String())
	}
	if got := strings.Join(f.master.deletedFollowers, ","); got != "hv8,hv9" {
		t.Fatalf("pruned nodes = %q, want hv8,hv9\n%s", got, out.String())
	}
	if len(f.master.deletedHosts) != 2 {
		t.Fatalf("host status deleted = %v", f.master.deletedHosts)
	}
	for _, node := range []string{testNodeName, testMasterNode} {
		for _, pruned := range f.master.deletedFollowers {
			if pruned == node {
				t.Fatalf("known node %s must not be pruned", node)
			}
		}
	}
}

func TestPruneNetworksKeepsNodesWithHostStatus(t *testing.T) {
	f := newPruneNetworksFixture(t)
	stale := f.env.Now().Add(-time.Hour)
	f.master.hosts = append(f.master.hosts, api.HostStatus{NodeName: strp("hv9"), LastUpdated: &stale})
	if err := PruneNetworks(context.Background(), f.env, PruneNetworksOptions{ClusterID: testClusterID}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.master.deletedFollowers, ","); got != "hv8" {
		t.Fatalf("pruned nodes = %q, want hv8 only", got)
	}
}

func TestPruneNetworksDryRunAndNothingToDo(t *testing.T) {
	f := newPruneNetworksFixture(t)
	var out bytes.Buffer
	if err := PruneNetworks(context.Background(), f.env, PruneNetworksOptions{ClusterID: testClusterID, DryRun: true}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "hv9") || len(f.master.deletedFollowers) != 0 || len(f.master.deletedHosts) != 0 {
		t.Fatalf("dry-run must only print: %s", out.String())
	}

	f = newLeaveFixture(t)
	out.Reset()
	if err := PruneNetworks(context.Background(), f.env, PruneNetworksOptions{ClusterID: testClusterID}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ありません") {
		t.Fatalf("output = %s", out.String())
	}
}

func TestPruneNetworksRejectsWrongClusterID(t *testing.T) {
	f := newPruneNetworksFixture(t)
	if err := PruneNetworks(context.Background(), f.env, PruneNetworksOptions{ClusterID: "other"}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected cluster id mismatch error")
	}
	if len(f.master.deletedFollowers) != 0 {
		t.Fatal("must not change anything")
	}
}

func TestPruneDeletesOnlyTargetNodeOverrides(t *testing.T) {
	f := newPruneFixture(t)
	f.master.nodeOverrides = map[string]json.RawMessage{
		pruneTarget: json.RawMessage(`{"overlay_mtu":1400}`),
		"other":     json.RawMessage(`{"overlay_mtu":1300}`),
	}
	if err := Prune(context.Background(), f.env, f.pruneOpts(), &bytes.Buffer{}); err != nil {
		t.Fatalf("Prune() error = %v", err)
	}
	if _, ok := f.master.nodeOverrides[pruneTarget]; ok {
		t.Error("the target's node_overrides must be deleted")
	}
	if _, ok := f.master.nodeOverrides["other"]; !ok {
		t.Error("other nodes' node_overrides must be kept")
	}
}

func TestPruneRetryDeletesLeftoverNodeOverrides(t *testing.T) {
	f := newPruneFixture(t)
	f.master.nodeOverrides = map[string]json.RawMessage{pruneTarget: json.RawMessage(`{"overlay_mtu":1400}`)}
	f.master.deleteOverridesErr = errors.New("etcd unavailable")
	if err := Prune(context.Background(), f.env, f.pruneOpts(), &bytes.Buffer{}); err == nil {
		t.Fatal("Prune() must fail when node_overrides cannot be deleted")
	}
	if _, ok := f.master.nodeOverrides[pruneTarget]; !ok {
		t.Fatal("node_overrides must remain after the failure")
	}
	// ホスト情報とネットワークは削除済みの状態で、再実行する
	f.master.hosts = nil
	f.master.networks = nil
	f.master.deleteOverridesErr = nil
	if err := Prune(context.Background(), f.env, f.pruneOpts(), &bytes.Buffer{}); err != nil {
		t.Fatalf("retry Prune() error = %v", err)
	}
	if _, ok := f.master.nodeOverrides[pruneTarget]; ok {
		t.Error("the leftover node_overrides must be deleted on retry")
	}
}
