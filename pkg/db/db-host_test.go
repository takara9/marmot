package db

import (
	"testing"
	"time"

	"github.com/takara9/marmot/api"
)

func TestResolveHostStatusCreationTimestamp(t *testing.T) {
	now := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)
	incomingCreation := now.Add(-48 * time.Hour)
	existingCreation := now.Add(-24 * time.Hour)
	existingUpdated := now.Add(-6 * time.Hour)

	tests := []struct {
		name     string
		incoming api.HostStatus
		existing *api.HostStatus
		want     time.Time
	}{
		{
			name:     "prefers incoming creation timestamp",
			incoming: api.HostStatus{CreationTimeStamp: &incomingCreation},
			existing: &api.HostStatus{CreationTimeStamp: &existingCreation, LastUpdated: &existingUpdated},
			want:     incomingCreation,
		},
		{
			name:     "reuses existing creation timestamp",
			incoming: api.HostStatus{},
			existing: &api.HostStatus{CreationTimeStamp: &existingCreation, LastUpdated: &existingUpdated},
			want:     existingCreation,
		},
		{
			name:     "falls back to existing last updated for upgraded records",
			incoming: api.HostStatus{},
			existing: &api.HostStatus{LastUpdated: &existingUpdated},
			want:     existingUpdated,
		},
		{
			name:     "uses current time when no prior timestamps exist",
			incoming: api.HostStatus{},
			existing: nil,
			want:     now,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := resolveHostStatusCreationTimestamp(tc.incoming, tc.existing, now)
			if got == nil {
				t.Fatal("resolveHostStatusCreationTimestamp() returned nil")
			}
			if !got.Equal(tc.want) {
				t.Fatalf("resolveHostStatusCreationTimestamp() = %s, want %s", got.Format(time.RFC3339), tc.want.Format(time.RFC3339))
			}
		})
	}
}

func TestCarryOverHostStatusControlFields(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	unschedulable := true
	by := api.Operator
	state := api.Down
	judgedBy := "node1"

	existing := &api.HostStatus{
		Unschedulable:         &unschedulable,
		UnschedulableBy:       &by,
		HealthState:           &state,
		HealthStateSince:      &now,
		LastObservedHeartbeat: &now,
		HealthJudgedAt:        &now,
		HealthJudgedBy:        &judgedBy,
	}

	t.Run("a periodic update keeps every control field", func(t *testing.T) {
		status := api.HostStatus{}
		carryOverHostStatusControlFields(&status, existing)
		if status.Unschedulable == nil || !*status.Unschedulable || status.UnschedulableBy == nil || *status.UnschedulableBy != api.Operator {
			t.Fatalf("unschedulable fields were not carried over: %+v", status)
		}
		if status.HealthState == nil || *status.HealthState != api.Down || status.HealthStateSince == nil ||
			status.LastObservedHeartbeat == nil || status.HealthJudgedAt == nil || status.HealthJudgedBy == nil || *status.HealthJudgedBy != "node1" {
			t.Fatalf("health fields were not carried over: %+v", status)
		}
	})

	t.Run("values set by the caller are not replaced", func(t *testing.T) {
		active := api.Active
		schedulable := false
		status := api.HostStatus{HealthState: &active, Unschedulable: &schedulable}
		carryOverHostStatusControlFields(&status, existing)
		if *status.HealthState != api.Active {
			t.Fatalf("healthState = %s, want Active", *status.HealthState)
		}
		if *status.Unschedulable || status.UnschedulableBy != nil {
			t.Fatalf("an explicit unschedulable=false must not inherit the old setter: %+v", status)
		}
	})

	t.Run("a new record has nothing to carry over", func(t *testing.T) {
		status := api.HostStatus{}
		carryOverHostStatusControlFields(&status, nil)
		if status.Unschedulable != nil || status.HealthState != nil || status.HealthJudgedAt != nil {
			t.Fatalf("unexpected values: %+v", status)
		}
	})
}

func TestApplyHostUnschedulable(t *testing.T) {
	boolPtr := func(v bool) *bool { return &v }
	byPtr := func(v api.HostStatusUnschedulableBy) *api.HostStatusUnschedulableBy { return &v }

	tests := []struct {
		name          string
		current       api.HostStatus
		unschedulable bool
		by            api.HostStatusUnschedulableBy
		wantChanged   bool
		wantFlag      bool
		wantBy        *api.HostStatusUnschedulableBy
	}{
		{
			name:          "cordon records the setter",
			current:       api.HostStatus{},
			unschedulable: true,
			by:            api.Controller,
			wantChanged:   true,
			wantFlag:      true,
			wantBy:        byPtr(api.Controller),
		},
		{
			name:          "the controller does not change the setter of an operator cordon",
			current:       api.HostStatus{Unschedulable: boolPtr(true), UnschedulableBy: byPtr(api.Operator)},
			unschedulable: true,
			by:            api.Controller,
			wantChanged:   false,
			wantFlag:      true,
			wantBy:        byPtr(api.Operator),
		},
		{
			name:          "the controller does not change a cordon with an unknown setter",
			current:       api.HostStatus{Unschedulable: boolPtr(true)},
			unschedulable: true,
			by:            api.Controller,
			wantChanged:   false,
			wantFlag:      true,
			wantBy:        nil,
		},
		{
			name:          "an operator cordon replaces the setter of an automatic cordon",
			current:       api.HostStatus{Unschedulable: boolPtr(true), UnschedulableBy: byPtr(api.Controller)},
			unschedulable: true,
			by:            api.Operator,
			wantChanged:   true,
			wantFlag:      true,
			wantBy:        byPtr(api.Operator),
		},
		{
			name:          "uncordon clears the setter",
			current:       api.HostStatus{Unschedulable: boolPtr(true), UnschedulableBy: byPtr(api.Controller)},
			unschedulable: false,
			by:            api.Controller,
			wantChanged:   true,
			wantFlag:      false,
			wantBy:        nil,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			status := tc.current
			changed := applyHostUnschedulable(&status, tc.unschedulable, tc.by)
			if changed != tc.wantChanged {
				t.Fatalf("changed = %v, want %v", changed, tc.wantChanged)
			}
			if status.Unschedulable == nil || *status.Unschedulable != tc.wantFlag {
				t.Fatalf("unschedulable = %v, want %v", status.Unschedulable, tc.wantFlag)
			}
			switch {
			case tc.wantBy == nil && status.UnschedulableBy != nil:
				t.Fatalf("unschedulableBy = %v, want nil", *status.UnschedulableBy)
			case tc.wantBy != nil && (status.UnschedulableBy == nil || *status.UnschedulableBy != *tc.wantBy):
				t.Fatalf("unschedulableBy = %v, want %v", status.UnschedulableBy, *tc.wantBy)
			}
		})
	}
}

func TestApplyHostHealth(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Second)
	heartbeat := t0.Add(-5 * time.Second)

	t.Run("a first judgement records the state and its start time", func(t *testing.T) {
		status := api.HostStatus{LastUpdated: &heartbeat}
		applyHostHealth(&status, HostHealthUpdate{State: api.Active, LastObservedHeartbeat: &heartbeat, JudgedAt: t0, JudgedBy: "node1"})
		if status.HealthState == nil || *status.HealthState != api.Active {
			t.Fatalf("healthState = %v", status.HealthState)
		}
		if status.HealthStateSince == nil || !status.HealthStateSince.Equal(t0) {
			t.Fatalf("healthStateSince = %v, want %v", status.HealthStateSince, t0)
		}
		if status.HealthJudgedAt == nil || !status.HealthJudgedAt.Equal(t0) || status.HealthJudgedBy == nil || *status.HealthJudgedBy != "node1" {
			t.Fatalf("judgement fields = %+v", status)
		}
		if status.LastObservedHeartbeat == nil || !status.LastObservedHeartbeat.Equal(heartbeat) {
			t.Fatalf("lastObservedHeartbeat = %v", status.LastObservedHeartbeat)
		}
	})

	t.Run("the same state keeps its start time", func(t *testing.T) {
		state := api.Down
		status := api.HostStatus{HealthState: &state, HealthStateSince: &t0}
		applyHostHealth(&status, HostHealthUpdate{State: api.Down, JudgedAt: t1, JudgedBy: "node1"})
		if !status.HealthStateSince.Equal(t0) {
			t.Fatalf("healthStateSince = %v, want %v", status.HealthStateSince, t0)
		}
		if !status.HealthJudgedAt.Equal(t1) {
			t.Fatalf("healthJudgedAt = %v, want %v", status.HealthJudgedAt, t1)
		}
	})

	t.Run("a state change moves the start time", func(t *testing.T) {
		state := api.Down
		status := api.HostStatus{HealthState: &state, HealthStateSince: &t0}
		applyHostHealth(&status, HostHealthUpdate{State: api.Active, JudgedAt: t1, JudgedBy: "node1"})
		if *status.HealthState != api.Active || !status.HealthStateSince.Equal(t1) {
			t.Fatalf("status = %+v", status)
		}
	})

	t.Run("the node heartbeat and the cordon are not touched", func(t *testing.T) {
		unschedulable := true
		by := api.Operator
		status := api.HostStatus{LastUpdated: &heartbeat, Unschedulable: &unschedulable, UnschedulableBy: &by}
		applyHostHealth(&status, HostHealthUpdate{State: api.Suspect, JudgedAt: t1, JudgedBy: "node1"})
		if !status.LastUpdated.Equal(heartbeat) {
			t.Fatalf("lastUpdated = %v, want %v", status.LastUpdated, heartbeat)
		}
		if !*status.Unschedulable || *status.UnschedulableBy != api.Operator {
			t.Fatalf("cordon fields changed: %+v", status)
		}
	})
}
