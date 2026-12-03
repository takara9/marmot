package marmotd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/takara9/marmot/api"
)

func TestApiListStorageClasses(t *testing.T) {
	prev := CurrentConfig()
	t.Cleanup(func() { SetRuntimeConfig(prev) })

	list := func(t *testing.T) []api.StorageClass {
		t.Helper()
		e := echo.New()
		rec := httptest.NewRecorder()
		ctx := e.NewContext(httptest.NewRequest(http.MethodGet, "/storage-class", nil), rec)
		if err := (&Server{}).ApiListStorageClasses(ctx); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var got []api.StorageClass
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	setup := func(lvmEnabled, cephEnabled bool) {
		cfg := defaultConfig()
		cfg.StorageClassesEnabled = lvmEnabled
		cfg.StorageClasses = []StorageClassEntry{{Name: "high-class", VolumeGroup: "hi-speed-lv"}, {Name: "standard", VolumeGroup: "vg1"}}
		cfg.CephEnabled = cephEnabled
		cfg.CephPoolByClass = map[string]string{"ssd": "marmot-ssd", "hdd": "marmot-hdd"}
		SetRuntimeConfig(cfg)
	}

	t.Run("returns lvm classes followed by ceph classes sorted by name", func(t *testing.T) {
		setup(true, true)
		got := list(t)
		if len(got) != 4 {
			t.Fatalf("got %+v, want 4 classes", got)
		}
		if got[0].Name != "high-class" || got[0].Type != api.Lvm || got[0].VolumeGroup == nil || *got[0].VolumeGroup != "hi-speed-lv" || got[0].Pool != nil {
			t.Errorf("unexpected lvm class: %+v", got[0])
		}
		if got[2].Name != "hdd" || got[2].Type != api.Ceph || got[2].Pool == nil || *got[2].Pool != "marmot-hdd" || got[2].VolumeGroup != nil {
			t.Errorf("unexpected ceph class: %+v", got[2])
		}
		if got[3].Name != "ssd" {
			t.Errorf("ceph classes must be sorted by name: %+v", got[3])
		}
	})

	t.Run("omits lvm classes when storage_classes_enabled is false", func(t *testing.T) {
		setup(false, true)
		got := list(t)
		if len(got) != 2 || got[0].Type != api.Ceph || got[1].Type != api.Ceph {
			t.Fatalf("got %+v, want ceph classes only", got)
		}
	})

	t.Run("omits ceph classes when ceph_enabled is false", func(t *testing.T) {
		setup(true, false)
		got := list(t)
		if len(got) != 2 || got[0].Type != api.Lvm || got[1].Type != api.Lvm {
			t.Fatalf("got %+v, want lvm classes only", got)
		}
	})

	t.Run("uses default ceph classes when ceph_pool_by_class is empty", func(t *testing.T) {
		setup(false, true)
		cfg := CurrentConfig()
		cfg.CephPoolByClass = map[string]string{}
		SetRuntimeConfig(cfg)
		got := list(t)
		if len(got) != 3 || got[0].Name != "hdd" || got[1].Name != "nvme" || got[2].Name != "ssd" {
			t.Fatalf("got %+v, want default hdd/nvme/ssd", got)
		}
	})

	t.Run("omits unsupported ceph class names", func(t *testing.T) {
		setup(false, true)
		cfg := CurrentConfig()
		cfg.CephPoolByClass = map[string]string{"sas": "marmot-sas", "ssd": "marmot-ssd"}
		SetRuntimeConfig(cfg)
		got := list(t)
		if len(got) != 1 || got[0].Name != "ssd" {
			t.Fatalf("got %+v, want ssd only", got)
		}
	})

	t.Run("returns an empty list when both are disabled", func(t *testing.T) {
		setup(false, false)
		if got := list(t); got == nil || len(got) != 0 {
			t.Fatalf("got %+v, want empty list", got)
		}
	})
}
