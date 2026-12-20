package marmotd

import (
	"errors"
	"fmt"
	"os"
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
