package networkfabric

import (
	"strings"
	"testing"
)

func TestBuildFlowBundleScript_UsesBundleKeywords(t *testing.T) {
	script := buildFlowBundleScript([]string{
		"cookie=" + splitHorizonCookie + ",priority=0,actions=NORMAL",
		"cookie=" + splitHorizonCookie + ",priority=300,in_port=2,actions=output:3",
	})
	lines := strings.Split(strings.TrimSpace(script), "\n")
	if len(lines) != 3 {
		t.Fatalf("unexpected line count: %d (%q)", len(lines), script)
	}
	if want := "flow delete cookie=" + splitHorizonCookie + "/-1"; lines[0] != want {
		t.Fatalf("first line = %q, want %q", lines[0], want)
	}
	for _, l := range lines[1:] {
		if !strings.HasPrefix(l, "flow add cookie=") {
			t.Fatalf("flow line must start with \"flow add \": %q", l)
		}
	}
	if strings.Contains(script, "del_flows") || strings.Contains(script, "add_flow") {
		t.Fatalf("subcommand names must not appear in bundle script: %q", script)
	}
}

func TestNormalizeFlows_DumpMatchesDesired(t *testing.T) {
	dumped := []string{
		"priority=300,in_port=2,dl_dst=01:00:00:00:00:00/01:00:00:00:00:00 actions=output:3,output:4",
		"priority=0 actions=NORMAL",
	}
	desired := []string{
		"cookie=" + splitHorizonCookie + ",priority=0,actions=NORMAL",
		"cookie=" + splitHorizonCookie + ",priority=300,in_port=2,dl_dst=01:00:00:00:00:00/01:00:00:00:00:00,actions=output:3,output:4",
	}
	if !flowSetsEqual(normalizeFlows(dumped), normalizeFlows(desired)) {
		t.Fatalf("normalized flow sets should be equal: %v vs %v", normalizeFlows(dumped), normalizeFlows(desired))
	}

	changed := []string{
		"cookie=" + splitHorizonCookie + ",priority=0,actions=NORMAL",
		"cookie=" + splitHorizonCookie + ",priority=300,in_port=2,dl_dst=01:00:00:00:00:00/01:00:00:00:00:00,actions=output:3",
	}
	if flowSetsEqual(normalizeFlows(dumped), normalizeFlows(changed)) {
		t.Fatalf("different actions must not compare equal")
	}
}
