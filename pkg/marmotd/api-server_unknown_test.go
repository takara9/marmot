package marmotd

import (
	"errors"
	"strings"
	"testing"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

func TestShouldRejectUnknownServerDelete(t *testing.T) {
	hostExists := func(exists bool, err error) func(string) (bool, error) {
		return func(string) (bool, error) { return exists, err }
	}
	server := func(status int, node *string) api.Server {
		return api.Server{
			Metadata: api.Metadata{Name: "vm1", NodeName: node},
			Status:   &api.Status{StatusCode: status},
		}
	}

	tests := []struct {
		name       string
		server     api.Server
		hostExists func(string) (bool, error)
		want       bool
		wantErr    bool
	}{
		{"rejects while the assigned node is still in the cluster", server(db.SERVER_UNKNOWN, util.StringPtr("node2")), hostExists(true, nil), true, false},
		{"allows after the assigned node was pruned", server(db.SERVER_UNKNOWN, util.StringPtr("node2")), hostExists(false, nil), false, false},
		{"allows when no node is assigned", server(db.SERVER_UNKNOWN, nil), hostExists(true, nil), false, false},
		{"allows when the assigned node name is blank", server(db.SERVER_UNKNOWN, util.StringPtr("  ")), hostExists(true, nil), false, false},
		{"allows other statuses", server(db.SERVER_RUNNING, util.StringPtr("node2")), hostExists(true, nil), false, false},
		{"allows a server without status", api.Server{Metadata: api.Metadata{NodeName: util.StringPtr("node2")}}, hostExists(true, nil), false, false},
		{"reports a lookup failure", server(db.SERVER_UNKNOWN, util.StringPtr("node2")), hostExists(false, errors.New("etcd down")), false, true},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got, err := shouldRejectUnknownServerDelete(tc.server, tc.hostExists)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("reject = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestServerUnknownMessage(t *testing.T) {
	withNode := api.Server{Metadata: api.Metadata{Name: "vm1", NodeName: util.StringPtr("node2")}}
	msg := serverUnknownMessage(withNode, "起動")
	for _, want := range []string{"vm1", "node2", "起動", "Split Brain"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q does not contain %q", msg, want)
		}
	}
	if msg := serverUnknownMessage(api.Server{Metadata: api.Metadata{Name: "vm2"}}, "停止"); !strings.Contains(msg, "(不明)") {
		t.Fatalf("message %q does not show an unknown node", msg)
	}
}
