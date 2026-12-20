package marmotd

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

func volumeOfType(volType string) api.Volume {
	return api.Volume{Spec: api.VolSpec{Type: util.StringPtr(volType)}}
}

func TestIsNodeLocalVolume(t *testing.T) {
	tests := []struct {
		name string
		vol  api.Volume
		want bool
	}{
		{"qcow2", volumeOfType("qcow2"), true},
		{"lvm", volumeOfType("lvm"), true},
		{"case and spaces are ignored", volumeOfType(" LVM "), true},
		{"ceph has no entity on the node", volumeOfType("ceph"), false},
		{"unknown type", volumeOfType("nfs"), false},
		{"no type", api.Volume{}, false},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if got := IsNodeLocalVolume(tc.vol); got != tc.want {
				t.Fatalf("IsNodeLocalVolume() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestJudgeUnknownVolumeRecovery(t *testing.T) {
	vol := volumeOfType("qcow2")
	missing := fmt.Errorf("%w: qcow2 file /var/lib/marmot/volumes/a.qcow2", ErrVolumeBackingStoreMissing)

	tests := []struct {
		name    string
		check   error
		want    int
		wantErr bool
	}{
		{"entity exists", nil, db.VOLUME_AVAILABLE, false},
		{"entity is missing", missing, db.VOLUME_UNAVAILABLE, false},
		{"entity cannot be inspected", errors.New("failed to inspect: permission denied"), 0, true},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got, err := judgeUnknownVolumeRecovery(vol, func(api.Volume) error { return tc.check })
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr {
				if got != nil {
					t.Fatalf("recovery = %+v, want nil", got)
				}
				return
			}
			if got == nil || got.Status != tc.want || got.Message == "" {
				t.Fatalf("recovery = %+v, want status %d with a message", got, tc.want)
			}
		})
	}
}

func TestShouldRejectUnknownVolumeOp(t *testing.T) {
	hostExists := func(exists bool, err error) func(string) (bool, error) {
		return func(string) (bool, error) { return exists, err }
	}
	volume := func(status int, node *string) api.Volume {
		return api.Volume{
			Metadata: api.Metadata{Name: "vol1", NodeName: node},
			Status:   &api.Status{StatusCode: status},
		}
	}
	node := util.StringPtr("node2")

	tests := []struct {
		name                 string
		vol                  api.Volume
		allowWhenNodeRemoved bool
		hostExists           func(string) (bool, error)
		want                 bool
		wantErr              bool
	}{
		{"update is rejected for UNKNOWN", volume(db.VOLUME_UNKNOWN, node), false, hostExists(false, nil), true, false},
		{"delete is rejected while the node is in the cluster", volume(db.VOLUME_UNKNOWN, node), true, hostExists(true, nil), true, false},
		{"delete is allowed after the node was pruned", volume(db.VOLUME_UNKNOWN, node), true, hostExists(false, nil), false, false},
		{"no node is assigned", volume(db.VOLUME_UNKNOWN, nil), false, hostExists(true, nil), false, false},
		{"other statuses are allowed", volume(db.VOLUME_AVAILABLE, node), true, hostExists(true, nil), false, false},
		{"a volume without status is allowed", api.Volume{Metadata: api.Metadata{NodeName: node}}, true, hostExists(true, nil), false, false},
		{"a lookup failure is reported", volume(db.VOLUME_UNKNOWN, node), true, hostExists(false, errors.New("etcd down")), false, true},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got, err := shouldRejectUnknownVolumeOp(tc.vol, tc.allowWhenNodeRemoved, tc.hostExists)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("reject = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestVolumeUnknownMessage(t *testing.T) {
	msg := volumeUnknownMessage(api.Volume{Metadata: api.Metadata{Name: "vol1", NodeName: util.StringPtr("node2")}}, "削除")
	for _, want := range []string{"vol1", "node2", "削除", "UNKNOWN"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q does not contain %q", msg, want)
		}
	}
	if msg := volumeUnknownMessage(api.Volume{Metadata: api.Metadata{Name: "vol2"}}, "更新"); !strings.Contains(msg, "(不明)") {
		t.Fatalf("message %q does not show an unknown node", msg)
	}
}

func TestCheckVolumeBackingStoreReportsAMissingEntityWithASentinel(t *testing.T) {
	vol := api.Volume{Spec: api.VolSpec{
		Type: util.StringPtr("qcow2"),
		Path: util.StringPtr(t.TempDir() + "/does-not-exist.qcow2"),
	}}
	if err := CheckVolumeBackingStore(vol); !errors.Is(err, ErrVolumeBackingStoreMissing) {
		t.Fatalf("error = %v, want ErrVolumeBackingStoreMissing", err)
	}

	existing := t.TempDir() + "/exists.qcow2"
	if err := os.WriteFile(existing, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	vol.Spec.Path = util.StringPtr(existing)
	if err := CheckVolumeBackingStore(vol); err != nil {
		t.Fatalf("an existing entity must not fail: %v", err)
	}
}
