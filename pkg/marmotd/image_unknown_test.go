package marmotd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
