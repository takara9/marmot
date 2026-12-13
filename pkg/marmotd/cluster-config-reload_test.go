package marmotd

import (
	"reflect"
	"sort"
	"testing"
)

func TestReloadClassification_CoversEveryClusterConfigKey(t *testing.T) {
	all := keySet(configJSONKeys(reflect.TypeOf(ClusterConfig{})))
	listed := map[string]int{}
	for _, key := range reloadableClusterConfigKeys {
		listed[key]++
	}
	for _, key := range restartRequiredClusterConfigKeys {
		listed[key]++
	}
	for key := range all {
		if listed[key] != 1 {
			t.Errorf("cluster config key %q is listed %d times; classify it as reloadable or restart-required exactly once", key, listed[key])
		}
	}
	for key := range listed {
		if _, ok := all[key]; !ok {
			t.Errorf("%q is classified but is not a ClusterConfig key", key)
		}
	}
}

func reloadBase() *MarmotdConfig {
	cfg := defaultConfig()
	cfg.NodeName = "hv1"
	cfg.OSVolumeGroup = "vg-os"
	return normalizeConfig(cfg)
}

func TestPlanConfigReload_AppliesOnlyReloadableKeys(t *testing.T) {
	current := reloadBase()
	next := reloadBase()
	next.ImageDownloadTimeoutSeconds = 99
	next.APIAdvertiseHostBridgeAddress = "192.168.1.10"
	next.DNSUpstream = "1.1.1.1:53"
	next.DeletionDelaySeconds = 77
	next.NodeName = "other"
	next.OSVolumeGroup = "vg-other"

	plan, err := PlanConfigReload(current, next)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Config.ImageDownloadTimeoutSeconds != 99 || plan.Config.APIAdvertiseHostBridgeAddress != "192.168.1.10" {
		t.Errorf("reloadable keys must be applied: %+v", plan.Config.ClusterConfig)
	}
	if plan.Config.DNSUpstream != current.DNSUpstream || plan.Config.DeletionDelaySeconds != current.DeletionDelaySeconds {
		t.Errorf("restart-required keys must keep the running value: %+v", plan.Config.ClusterConfig)
	}
	if plan.Config.NodeName != "hv1" || plan.Config.OSVolumeGroup != "vg-os" {
		t.Errorf("node settings must keep the running value: %+v", plan.Config.NodeConfig)
	}
	applied := append([]string(nil), plan.Applied...)
	restart := append([]string(nil), plan.RestartRequired...)
	sort.Strings(applied)
	sort.Strings(restart)
	if !reflect.DeepEqual(applied, []string{"api-advertise-host-bridge-address", "image_download_timeout_seconds"}) {
		t.Errorf("Applied = %v", applied)
	}
	if !reflect.DeepEqual(restart, []string{"deletion_delay_seconds", "dns_upstream"}) {
		t.Errorf("RestartRequired = %v", restart)
	}
}

func TestPlanConfigReload_StorageClassesFollowTheSharedConfig(t *testing.T) {
	current := reloadBase()
	next := reloadBase()
	next.StorageClassesEnabled = true
	next.StorageClasses = []StorageClassEntry{{Name: "fast", VolumeGroup: "vg-fast"}}

	plan, err := PlanConfigReload(current, next)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Config.StorageClassesEnabled || len(plan.Config.StorageClasses) != 1 {
		t.Errorf("storage classes must follow the new config: %+v", plan.Config)
	}
	if len(plan.RestartRequired) != 0 {
		t.Errorf("RestartRequired = %v", plan.RestartRequired)
	}
}

func TestPlanConfigReload_NilAndEmptyCollectionsAreNotADifference(t *testing.T) {
	current := reloadBase()
	next := reloadBase()
	current.ImageSyncHTTPAllowedHeads = nil
	next.ImageSyncHTTPAllowedHeads = []string{}
	current.DNSUpstreamAllowCIDRs = nil
	next.DNSUpstreamAllowCIDRs = []string{}

	plan, err := PlanConfigReload(current, next)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Applied) != 0 || len(plan.RestartRequired) != 0 {
		t.Errorf("Applied = %v, RestartRequired = %v, want none", plan.Applied, plan.RestartRequired)
	}
}

func withRuntimeConfig(t *testing.T, cfg *MarmotdConfig) {
	t.Helper()
	orig := CurrentConfig()
	t.Cleanup(func() { SetRuntimeConfig(orig) })
	SetRuntimeConfig(cfg)
}

func TestReloadRuntimeConfig_SwapsReloadableValues(t *testing.T) {
	withRuntimeConfig(t, reloadBase())
	next := reloadBase()
	next.ImageResizeTimeoutSeconds = 4321
	next.SessionIdleTimeout = "2h"
	next.LokiPushURL = "http://loki:3100"

	plan, err := ReloadRuntimeConfig(next)
	if err != nil {
		t.Fatal(err)
	}
	got := CurrentConfig()
	if got.ImageResizeTimeoutSeconds != 4321 || got.SessionIdleTimeout != "2h" {
		t.Errorf("reloadable values were not applied: %+v", got.ClusterConfig)
	}
	if got.LokiPushURL != "" || !reflect.DeepEqual(plan.RestartRequired, []string{"loki_push_url"}) {
		t.Errorf("restart-required value must not change: loki=%q plan=%v", got.LokiPushURL, plan.RestartRequired)
	}
}

func TestReloadRuntimeConfig_InvalidValueKeepsCurrentConfig(t *testing.T) {
	withRuntimeConfig(t, reloadBase())
	next := reloadBase()
	next.SessionIdleTimeout = "forever"
	next.ImageResizeTimeoutSeconds = 4321

	if _, err := ReloadRuntimeConfig(next); err == nil {
		t.Fatal("expected a validation error")
	}
	if got := CurrentConfig(); got.SessionIdleTimeout != "1h" || got.ImageResizeTimeoutSeconds == 4321 {
		t.Errorf("the running config must be kept: %+v", got.ClusterConfig)
	}
}

func TestReloadRuntimeConfig_NoChangeIsANoop(t *testing.T) {
	withRuntimeConfig(t, reloadBase())

	plan, err := ReloadRuntimeConfig(reloadBase())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Applied) != 0 || len(plan.RestartRequired) != 0 {
		t.Errorf("plan = %+v", plan)
	}
}
