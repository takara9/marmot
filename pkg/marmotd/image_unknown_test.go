package marmotd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

func imageWithRole(role string) api.Image {
	labels := map[string]interface{}{}
	if role != "" {
		labels[db.ImageLabelSyncRole] = role
	}
	return api.Image{Metadata: api.Metadata{Labels: &labels}}
}

func TestIsFollowerImage(t *testing.T) {
	tests := []struct {
		name  string
		image api.Image
		want  bool
	}{
		{"follower", imageWithRole("follower"), true},
		{"head", imageWithRole("head"), false},
		{"labels without a sync role", imageWithRole(""), false},
		{"no labels", api.Image{}, false},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if got := IsFollowerImage(tc.image); got != tc.want {
				t.Fatalf("IsFollowerImage() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestJudgeUnknownImageRecovery(t *testing.T) {
	image := api.Image{}
	missing := fmt.Errorf("%w: qcow2 file /var/lib/marmot/images/a.qcow2", ErrImageBackingStoreMissing)

	tests := []struct {
		name    string
		check   error
		want    int
		wantErr bool
	}{
		{"entity exists", nil, db.IMAGE_AVAILABLE, false},
		{"entity is missing", missing, db.IMAGE_DELETED, false},
		{"entity cannot be inspected", errors.New("failed to inspect qcow2 file: permission denied"), 0, true},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got, err := judgeUnknownImageRecovery(image, func(api.Image) error { return tc.check })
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

func TestShouldRejectUnknownImageOp(t *testing.T) {
	hostExists := func(exists bool, err error) func(string) (bool, error) {
		return func(string) (bool, error) { return exists, err }
	}
	image := func(status int, node *string) api.Image {
		return api.Image{
			Metadata: api.Metadata{Name: "ubuntu22.04", Id: "img1", NodeName: node},
			Status:   &api.Status{StatusCode: status},
		}
	}
	node := util.StringPtr("node2")

	tests := []struct {
		name                 string
		image                api.Image
		allowWhenNodeRemoved bool
		hostExists           func(string) (bool, error)
		want                 bool
		wantErr              bool
	}{
		{"update is rejected for UNKNOWN", image(db.IMAGE_UNKNOWN, node), false, hostExists(false, nil), true, false},
		{"delete is rejected while the node is in the cluster", image(db.IMAGE_UNKNOWN, node), true, hostExists(true, nil), true, false},
		{"delete is allowed after the node was pruned", image(db.IMAGE_UNKNOWN, node), true, hostExists(false, nil), false, false},
		{"no node is assigned", image(db.IMAGE_UNKNOWN, nil), false, hostExists(true, nil), false, false},
		{"other statuses are allowed", image(db.IMAGE_AVAILABLE, node), true, hostExists(true, nil), false, false},
		{"an image without status is allowed", api.Image{Metadata: api.Metadata{NodeName: node}}, true, hostExists(true, nil), false, false},
		{"a lookup failure is reported", image(db.IMAGE_UNKNOWN, node), true, hostExists(false, errors.New("etcd down")), false, true},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got, err := shouldRejectUnknownImageOp(tc.image, tc.allowWhenNodeRemoved, tc.hostExists)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("reject = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestImageUnknownMessage(t *testing.T) {
	msg := imageUnknownMessage(api.Image{Metadata: api.Metadata{Name: "ubuntu22.04", Id: "img1", NodeName: util.StringPtr("node2")}}, "削除")
	for _, want := range []string{"ubuntu22.04", "img1", "node2", "削除", "UNKNOWN"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q does not contain %q", msg, want)
		}
	}
	if msg := imageUnknownMessage(api.Image{Metadata: api.Metadata{Name: "debian12"}}, "更新"); !strings.Contains(msg, "(不明)") {
		t.Fatalf("message %q does not show an unknown node", msg)
	}
}

func TestCheckImageBackingStoreReportsAMissingEntityWithASentinel(t *testing.T) {
	dir := t.TempDir()
	image := api.Image{Spec: api.ImageSpec{Qcow2Path: util.StringPtr(filepath.Join(dir, "does-not-exist.qcow2"))}}
	if err := CheckImageBackingStore(image); !errors.Is(err, ErrImageBackingStoreMissing) {
		t.Fatalf("error = %v, want ErrImageBackingStoreMissing", err)
	}

	existing := filepath.Join(dir, "exists.qcow2")
	if err := os.WriteFile(existing, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	image.Spec.Qcow2Path = util.StringPtr(existing)
	if err := CheckImageBackingStore(image); err != nil {
		t.Fatalf("an existing entity must not fail: %v", err)
	}
}
