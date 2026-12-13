package marmotd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

func newTestReloader(t *testing.T, src ClusterConfigSource) *ClusterConfigReloader {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "marmotd.json")
	if err := os.WriteFile(path, []byte(`{"node_name":"hv2","etcd_url":"http://10.1.0.13:2379"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return &ClusterConfigReloader{ConfigPath: path, NodeName: "hv2", CachePath: filepath.Join(dir, "cache.json"), Source: src}
}

func TestClusterConfigReloader_ReloadOnceAppliesReloadableKeysAndWritesCache(t *testing.T) {
	withRuntimeConfig(t, reloadBase())
	src := enabledClusterSource(`{"image_resize_timeout_seconds":4321,"dns_upstream":"1.1.1.1:53"}`, "")
	r := newTestReloader(t, src)

	plan, err := r.ReloadOnce()
	if err != nil {
		t.Fatal(err)
	}
	if plan == nil || len(plan.Applied) != 1 || len(plan.RestartRequired) != 1 {
		t.Fatalf("plan = %+v", plan)
	}
	got := CurrentConfig()
	if got.ImageResizeTimeoutSeconds != 4321 || got.DNSUpstream == "1.1.1.1:53" {
		t.Errorf("reloadable must apply and restart-required must not: %+v", got.ClusterConfig)
	}
	if _, err := os.Stat(r.CachePath); err != nil {
		t.Errorf("the cache must be refreshed: %v", err)
	}
}

func TestClusterConfigReloader_ReloadOnceKeepsConfigWhenEtcdIsUnreachable(t *testing.T) {
	withRuntimeConfig(t, reloadBase())
	src := enabledClusterSource(`{"image_resize_timeout_seconds":4321}`, "")
	src.infoErr = os.ErrDeadlineExceeded
	r := newTestReloader(t, src)
	// 起動時と違い、キャッシュがあっても、使わない
	cached := enabledClusterSource(`{"image_resize_timeout_seconds":9999}`, "")
	if _, err := ResolveClusterConfig(cached, &MarmotdConfig{NodeConfig: NodeConfig{NodeName: "hv2", EtcdURL: "http://10.1.0.13:2379"}}, nil, r.CachePath); err != nil {
		t.Fatal(err)
	}

	plan, err := r.ReloadOnce()
	if !errors.Is(err, errClusterConfigUnreadable) || plan != nil {
		t.Fatalf("plan = %+v, err = %v; want errClusterConfigUnreadable", plan, err)
	}
	if got := CurrentConfig().ImageResizeTimeoutSeconds; got == 9999 || got == 4321 {
		t.Errorf("the running config must be kept, got %d", got)
	}
}

func TestClusterConfigReloader_ReloadOnceKeepsConfigWhenSharedConfigIsInvalid(t *testing.T) {
	withRuntimeConfig(t, reloadBase())
	r := newTestReloader(t, enabledClusterSource(`{"session_idle_timeout":"forever","image_resize_timeout_seconds":4321}`, ""))

	if _, err := r.ReloadOnce(); err == nil {
		t.Fatal("expected a validation error")
	}
	if got := CurrentConfig(); got.SessionIdleTimeout != "1h" || got.ImageResizeTimeoutSeconds == 4321 {
		t.Errorf("the running config must be kept: %+v", got.ClusterConfig)
	}
}

func TestClusterConfigReloader_ReloadOnceIgnoresClusterWithoutSharedConfig(t *testing.T) {
	withRuntimeConfig(t, reloadBase())
	src := &fakeClusterSource{info: &api.ClusterInfo{ClusterId: "id"}, record: nil, recordErr: db.ErrNotFound, overridesErr: db.ErrNotFound}
	r := newTestReloader(t, src)

	if plan, err := r.ReloadOnce(); err != nil || plan != nil {
		t.Fatalf("plan = %+v, err = %v", plan, err)
	}
}

// countingSource は、読み直しの回数を数える。
type countingSource struct {
	*fakeClusterSource
	loads atomic.Int32
}

func (c *countingSource) GetClusterInfo() (*api.ClusterInfo, error) {
	c.loads.Add(1)
	return c.fakeClusterSource.GetClusterInfo()
}

func TestClusterConfigReloader_RunDebouncesBurstsAndStopsOnCancel(t *testing.T) {
	withRuntimeConfig(t, reloadBase())
	src := &countingSource{fakeClusterSource: enabledClusterSource(`{"image_resize_timeout_seconds":4321}`, "")}
	r := newTestReloader(t, src)
	changes := make(chan struct{}, 8)
	r.Changes = changes
	r.Debounce = 50 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	for i := 0; i < 5; i++ {
		changes <- struct{}{}
	}

	deadline := time.Now().Add(3 * time.Second)
	for CurrentConfig().ImageResizeTimeoutSeconds != 4321 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if got := CurrentConfig().ImageResizeTimeoutSeconds; got != 4321 {
		t.Fatalf("the change was not applied: %d", got)
	}
	if n := src.loads.Load(); n != 1 {
		t.Errorf("a burst of 5 notifications caused %d reloads, want 1", n)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after the context was canceled")
	}
}

func TestStartClusterConfigReloader_IsANoopForSingleNode(t *testing.T) {
	stop, err := StartClusterConfigReloader(context.Background(), "unused", "hv1", "http://127.0.0.1:2379")
	if err != nil {
		t.Fatal(err)
	}
	stop()
}
