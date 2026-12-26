package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/takara9/marmot/api"
)

func TestPrintHostClusterShowsLeaderColumn(t *testing.T) {
	hv1, hv2 := "hv1", "hv2"
	leader := true
	notLeader := false

	out := captureStdoutForIDTest(t, func() {
		printHostCluster([]api.HostStatus{
			{NodeName: &hv2, SchedulerLeader: &notLeader},
			{NodeName: &hv1, SchedulerLeader: &leader},
		})
	})

	if !strings.Contains(out, "LEADER") {
		t.Fatalf("stdout = %q, want LEADER header", out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		t.Fatalf("stdout = %q, want header + 2 rows", out)
	}
	if !strings.HasPrefix(lines[1], "hv1") || !strings.Contains(lines[1], "*") {
		t.Fatalf("row = %q, want hv1 marked with *", lines[1])
	}
	if strings.Contains(lines[2], "*") {
		t.Fatalf("row = %q, want hv2 not marked", lines[2])
	}
}

func TestPrintHostClusterUsesAgeColumn(t *testing.T) {
	nodeName := "hv1"
	hostID := "007f0101"
	ipAddress := "10.1.0.11"
	createdAt := time.Now().Add(-26 * time.Hour)

	out := captureStdoutForIDTest(t, func() {
		printHostCluster([]api.HostStatus{{
			NodeName:          &nodeName,
			HostId:            &hostID,
			IpAddress:         &ipAddress,
			CreationTimeStamp: &createdAt,
		}})
	})

	if !strings.Contains(out, "AGE") {
		t.Fatalf("stdout = %q, want AGE header", out)
	}
	if strings.Contains(out, "UPDATED") {
		t.Fatalf("stdout = %q, want UPDATED header removed", out)
	}
	if !strings.Contains(out, "1d") {
		t.Fatalf("stdout = %q, want creation age text", out)
	}
}

func TestPrintHostClusterShowsMarmotVersion(t *testing.T) {
	nodeNameWithVersion := "hv1"
	version := "0.40.0"
	nodeNameWithoutVersion := "hv2"

	out := captureStdoutForIDTest(t, func() {
		printHostCluster([]api.HostStatus{
			{NodeName: &nodeNameWithoutVersion},
			{NodeName: &nodeNameWithVersion, MarmotVersion: &version},
		})
	})

	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		t.Fatalf("stdout = %q, want header + 2 rows", out)
	}
	if !strings.Contains(lines[0], "VERSION") {
		t.Fatalf("header = %q, want VERSION column", lines[0])
	}
	if fields := strings.Fields(lines[1]); len(fields) < 2 || fields[0] != nodeNameWithVersion || fields[1] != version {
		t.Fatalf("row = %q, want %s version %s", lines[1], nodeNameWithVersion, version)
	}
	if fields := strings.Fields(lines[2]); len(fields) < 2 || fields[0] != nodeNameWithoutVersion || fields[1] != "N/A" {
		t.Fatalf("row = %q, want %s version N/A", lines[2], nodeNameWithoutVersion)
	}
}

func TestHostStateText(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	down := api.Down
	active := api.Active
	judged := func(ago time.Duration) *time.Time { v := now.Add(-ago); return &v }

	tests := []struct {
		name string
		host api.HostStatus
		want string
	}{
		{"DOWN judged recently", api.HostStatus{HealthState: &down, HealthJudgedAt: judged(5 * time.Second)}, "DOWN"},
		{"ACTIVE at the stale limit", api.HostStatus{HealthState: &active, HealthJudgedAt: judged(hostHealthStaleAfter)}, "ACTIVE"},
		{"judgement is stale", api.HostStatus{HealthState: &active, HealthJudgedAt: judged(hostHealthStaleAfter + time.Second)}, "N/A"},
		{"never judged", api.HostStatus{}, "N/A"},
		{"state without a judged time", api.HostStatus{HealthState: &active}, "N/A"},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if got := hostStateText(tc.host, now); got != tc.want {
				t.Fatalf("hostStateText() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHostCordonText(t *testing.T) {
	yes, no := true, false
	controller, operator := api.Controller, api.Operator

	tests := []struct {
		name string
		host api.HostStatus
		want string
	}{
		{"schedulable", api.HostStatus{Unschedulable: &no}, "-"},
		{"never cordoned", api.HostStatus{}, "-"},
		{"cordoned by the controller", api.HostStatus{Unschedulable: &yes, UnschedulableBy: &controller}, "controller"},
		{"cordoned by an operator", api.HostStatus{Unschedulable: &yes, UnschedulableBy: &operator}, "operator"},
		{"cordoned by an unknown setter", api.HostStatus{Unschedulable: &yes}, "N/A"},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if got := hostCordonText(tc.host); got != tc.want {
				t.Fatalf("hostCordonText() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPrintHostClusterShowsHealthColumns(t *testing.T) {
	nodeUp, nodeDown, nodeOld := "hv1", "hv2", "hv3"
	active, down := api.Active, api.Down
	yes := true
	controller := api.Controller
	judgedAt := time.Now().Add(-8 * time.Second)

	out := captureStdoutForIDTest(t, func() {
		printHostCluster([]api.HostStatus{
			{NodeName: &nodeUp, HealthState: &active, HealthJudgedAt: &judgedAt},
			{NodeName: &nodeDown, HealthState: &down, HealthJudgedAt: &judgedAt, Unschedulable: &yes, UnschedulableBy: &controller},
			{NodeName: &nodeOld},
		})
	})

	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("stdout = %q, want header + 3 rows", out)
	}
	for _, col := range []string{"STATE", "CORDON", "JUDGED"} {
		if !strings.Contains(lines[0], col) {
			t.Fatalf("header = %q, want %s column", lines[0], col)
		}
	}
	// NODE VERSION HOSTID IP LEADER STATE CORDON ... のうち、LEADER は空欄のため、空白で分けると、STATE は5番目、CORDON は6番目になる
	if fields := strings.Fields(lines[1]); len(fields) < 6 || fields[4] != "ACTIVE" || fields[5] != "-" {
		t.Fatalf("row = %q, want STATE ACTIVE and CORDON -", lines[1])
	}
	if fields := strings.Fields(lines[2]); len(fields) < 6 || fields[4] != "DOWN" || fields[5] != "controller" {
		t.Fatalf("row = %q, want STATE DOWN and CORDON controller", lines[2])
	}
	if fields := strings.Fields(lines[3]); len(fields) < 6 || fields[4] != "N/A" || fields[5] != "-" {
		t.Fatalf("row = %q, want STATE N/A and CORDON -", lines[3])
	}
	if !strings.Contains(lines[1], "8s") {
		t.Fatalf("row = %q, want the time since the last judgement", lines[1])
	}
}
