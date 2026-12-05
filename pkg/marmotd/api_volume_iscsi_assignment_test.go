package marmotd

import (
	"testing"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/util"
)

func testHostStatus(nodeName, hostID string, updatedSecondsAgo int) api.HostStatus {
	t := time.Now().Add(-time.Duration(updatedSecondsAgo) * time.Second)
	return api.HostStatus{
		NodeName:    util.StringPtr(nodeName),
		HostId:      util.StringPtr(hostID),
		LastUpdated: &t,
	}
}

func TestFindISCSIServerNodeName_ExplicitServer(t *testing.T) {
	statuses := []api.HostStatus{
		testHostStatus("hv1", "00000010", 5),
		testHostStatus("hv2", "00000020", 5),
	}
	statuses[1].IscsiServer = util.BoolPtr(true)

	node := findISCSIServerNodeName(statuses)
	if node != "hv2" {
		t.Fatalf("findISCSIServerNodeName() = %q, want %q", node, "hv2")
	}
}

func TestFindISCSIServerNodeName_FallbackToSchedulerLeader(t *testing.T) {
	SetSchedulerLeaderResolver(func() string { return "hv2" })
	t.Cleanup(func() { SetSchedulerLeaderResolver(nil) })
	statuses := []api.HostStatus{
		testHostStatus("hv3", "00000030", 5),
		testHostStatus("hv1", "00000010", 5),
		testHostStatus("hv2", "00000020", 5),
	}

	node := findISCSIServerNodeName(statuses)
	if node != "hv2" {
		t.Fatalf("findISCSIServerNodeName() = %q, want %q", node, "hv2")
	}
}

func TestFindISCSIServerNodeName_IgnoreInactiveExplicitServer(t *testing.T) {
	SetSchedulerLeaderResolver(func() string { return "hv2" })
	t.Cleanup(func() { SetSchedulerLeaderResolver(nil) })
	statuses := []api.HostStatus{
		testHostStatus("hv1", "00000010", 60), // inactive
		testHostStatus("hv2", "00000005", 5),
		testHostStatus("hv3", "00000030", 5),
	}
	statuses[0].IscsiServer = util.BoolPtr(true)

	node := findISCSIServerNodeName(statuses)
	if node != "hv2" {
		t.Fatalf("findISCSIServerNodeName() = %q, want %q", node, "hv2")
	}
}

func TestFindISCSIServerNodeName_NoActiveHosts(t *testing.T) {
	statuses := []api.HostStatus{
		testHostStatus("hv1", "00000010", 120),
		testHostStatus("hv2", "00000020", 180),
	}

	node := findISCSIServerNodeName(statuses)
	if node != "" {
		t.Fatalf("findISCSIServerNodeName() = %q, want empty", node)
	}
}

func TestNormalizeIncomingVolumeSpecForCompatibility_TypeIscsiAlias(t *testing.T) {
	volume := api.Volume{
		Spec: api.VolSpec{Type: util.StringPtr(" ISCSI ")},
	}

	normalizeIncomingVolumeSpecForCompatibility(&volume)

	if volume.Spec.Type == nil || *volume.Spec.Type != "lvm" {
		t.Fatalf("type = %#v, want lvm", volume.Spec.Type)
	}
	if volume.Spec.Kind == nil || *volume.Spec.Kind != "data" {
		t.Fatalf("kind = %#v, want data", volume.Spec.Kind)
	}
	if volume.Spec.Iscsi == nil || !*volume.Spec.Iscsi {
		t.Fatalf("iscsi = %#v, want true", volume.Spec.Iscsi)
	}
}

func TestNormalizeIncomingVolumeSpecForCompatibility_IscsiFlagWithoutType(t *testing.T) {
	volume := api.Volume{
		Spec: api.VolSpec{Iscsi: util.BoolPtr(true)},
	}

	normalizeIncomingVolumeSpecForCompatibility(&volume)

	if volume.Spec.Type == nil || *volume.Spec.Type != "lvm" {
		t.Fatalf("type = %#v, want lvm", volume.Spec.Type)
	}
	if volume.Spec.Kind == nil || *volume.Spec.Kind != "data" {
		t.Fatalf("kind = %#v, want data", volume.Spec.Kind)
	}
}

func TestResolveISCSIServerNode(t *testing.T) {
	t.Cleanup(func() { SetSchedulerLeaderResolver(nil) })

	t.Run("明示指定が複数ならNodeName昇順で先頭（HostIdに依存しない）", func(t *testing.T) {
		statuses := []api.HostStatus{
			testHostStatus("hv3", "00000001", 5),
			testHostStatus("hv2", "00000020", 5),
			testHostStatus("hv1", "00000030", 5),
		}
		statuses[0].IscsiServer = util.BoolPtr(true)
		statuses[1].IscsiServer = util.BoolPtr(true)
		if got := resolveISCSIServerNode(statuses); got != "hv2" {
			t.Fatalf("resolveISCSIServerNode() = %q, want hv2", got)
		}
	})

	t.Run("HostId未設定でも明示指定を選べる", func(t *testing.T) {
		statuses := []api.HostStatus{testHostStatus("hv1", "00000010", 5)}
		statuses[0].HostId = nil
		statuses[0].IscsiServer = util.BoolPtr(true)
		if got := resolveISCSIServerNode(statuses); got != "hv1" {
			t.Fatalf("resolveISCSIServerNode() = %q, want hv1", got)
		}
	})

	t.Run("非アクティブな明示指定は除外し、明示がなければ選挙リーダー", func(t *testing.T) {
		SetSchedulerLeaderResolver(func() string { return "hv3" })
		statuses := []api.HostStatus{
			testHostStatus("hv1", "00000010", 60),
			testHostStatus("hv2", "00000020", 5),
			testHostStatus("hv3", "00000030", 5),
		}
		statuses[0].IscsiServer = util.BoolPtr(true)
		if got := resolveISCSIServerNode(statuses); got != "hv3" {
			t.Fatalf("resolveISCSIServerNode() = %q, want hv3", got)
		}
	})
}
