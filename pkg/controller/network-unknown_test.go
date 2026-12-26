package controller

import (
	"errors"
	"testing"

	"github.com/takara9/marmot/pkg/db"
)

func TestJudgeUnknownHeadNetworkRecovery(t *testing.T) {
	exists := func(found bool, err error) func(string) (bool, error) {
		return func(string) (bool, error) { return found, err }
	}
	overlay := func(err error) func() error { return func() error { return err } }

	tests := []struct {
		name       string
		exists     func(string) (bool, error)
		overlay    func() error
		wantStatus int
		wantErr    bool
		wantMsg    bool
	}{
		{"defined and the overlay is fine", exists(true, nil), overlay(nil), db.NETWORK_ACTIVE, false, false},
		{"not defined in libvirt", exists(false, nil), overlay(nil), db.NETWORK_ERROR, false, true},
		{"defined but the overlay fails", exists(true, nil), overlay(errors.New("ensure bridge failed")), db.NETWORK_ERROR, false, true},
		{"libvirt cannot be asked", exists(false, errors.New("connection refused")), overlay(nil), 0, true, false},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got, err := judgeUnknownHeadNetworkRecovery("host-bridge", tc.exists, tc.overlay)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr {
				if got != nil {
					t.Fatalf("recovery = %+v, want nil", got)
				}
				return
			}
			if got == nil || got.Status != tc.wantStatus || (got.Message != "") != tc.wantMsg {
				t.Fatalf("recovery = %+v, want status %d (message: %v)", got, tc.wantStatus, tc.wantMsg)
			}
		})
	}
}

func TestJudgeUnknownHeadNetworkRecoverySkipsTheOverlayWhenTheDefinitionIsMissing(t *testing.T) {
	called := false
	got, err := judgeUnknownHeadNetworkRecovery("host-bridge",
		func(string) (bool, error) { return false, nil },
		func() error { called = true; return nil })
	if err != nil || got == nil || got.Status != db.NETWORK_ERROR {
		t.Fatalf("recovery = %+v, err = %v", got, err)
	}
	if called {
		t.Fatalf("the overlay must not be checked for a missing definition")
	}
}
