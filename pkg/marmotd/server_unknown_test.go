package marmotd

import (
	"errors"
	"testing"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/virt"
)

func TestJudgeUnknownRecovery(t *testing.T) {
	tests := []struct {
		name    string
		state   virt.DomainState
		err     error
		want    int
		wantNil bool
		wantErr bool
	}{
		{name: "running VM returns to RUNNING", state: virt.DomainStateRunning, want: db.SERVER_RUNNING},
		{name: "stopped VM returns to STOPPED", state: virt.DomainStateStopped, want: db.SERVER_STOPPED},
		{name: "missing definition becomes ERROR", state: virt.DomainStateNotFound, want: db.SERVER_ERROR},
		{name: "paused or crashed VM stays UNKNOWN", state: virt.DomainStateOther, wantNil: true},
		{name: "libvirt failure is reported", err: errors.New("libvirt down"), wantErr: true},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			getState := func(string) (virt.DomainState, error) { return tc.state, tc.err }
			got, err := judgeUnknownRecovery(getState, "vm1")
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantNil || tc.wantErr {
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

func TestHostHealthIsActive(t *testing.T) {
	active, down, suspect := api.Active, api.Down, api.Suspect
	tests := []struct {
		name   string
		status api.HostStatus
		want   bool
	}{
		{"Active", api.HostStatus{HealthState: &active}, true},
		{"Down", api.HostStatus{HealthState: &down}, false},
		{"Suspect", api.HostStatus{HealthState: &suspect}, false},
		{"not judged yet", api.HostStatus{}, false},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if got := hostHealthIsActive(tc.status); got != tc.want {
				t.Fatalf("hostHealthIsActive() = %v, want %v", got, tc.want)
			}
		})
	}
}
