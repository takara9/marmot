package controller

import (
	"errors"
	"testing"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

func TestBackendServerIsUnknown(t *testing.T) {
	tests := []struct {
		name   string
		server api.Server
		want   bool
	}{
		{"UNKNOWN", api.Server{Status: &api.Status{StatusCode: db.SERVER_UNKNOWN}}, true},
		{"RUNNING", api.Server{Status: &api.Status{StatusCode: db.SERVER_RUNNING}}, false},
		{"ERROR", api.Server{Status: &api.Status{StatusCode: db.SERVER_ERROR}}, false},
		{"no status", api.Server{}, false},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if got := backendServerIsUnknown(tc.server); got != tc.want {
				t.Fatalf("backendServerIsUnknown() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDecideUnknownBackendRecovery(t *testing.T) {
	server := func(status int) api.Server { return api.Server{Status: &api.Status{StatusCode: status}} }

	tests := []struct {
		name      string
		server    api.Server
		lookupErr error
		want      backendRecovery
		wantErr   bool
	}{
		{"the server is still UNKNOWN", server(db.SERVER_UNKNOWN), nil, backendStillUnknown, false},
		{"the server is RUNNING", server(db.SERVER_RUNNING), nil, backendRecovered, false},
		{"the server is STOPPED", server(db.SERVER_STOPPED), nil, backendRecovered, false},
		{"the server is in ERROR (the ACTIVE reconcile turns it into FAILED)", server(db.SERVER_ERROR), nil, backendRecovered, false},
		{"the server is gone", api.Server{}, db.ErrNotFound, backendMissing, false},
		{"the server cannot be read", api.Server{}, errors.New("etcd down"), backendStillUnknown, true},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got, err := decideUnknownBackendRecovery(tc.server, tc.lookupErr)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("decision = %v, want %v", got, tc.want)
			}
		})
	}
}
