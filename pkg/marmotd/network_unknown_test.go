package marmotd

import (
	"testing"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

func networkWithRole(role string) api.VirtualNetwork {
	labels := map[string]interface{}{}
	if role != "" {
		labels[db.NetworkLabelSyncRole] = role
	}
	return api.VirtualNetwork{Metadata: api.Metadata{Labels: &labels}}
}

func TestIsFollowerNetwork(t *testing.T) {
	tests := []struct {
		name string
		vnet api.VirtualNetwork
		want bool
	}{
		{"follower", networkWithRole("follower"), true},
		{"head", networkWithRole("head"), false},
		{"labels without a sync role", networkWithRole(""), false},
		{"no labels", api.VirtualNetwork{}, false},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if got := IsFollowerNetwork(tc.vnet); got != tc.want {
				t.Fatalf("IsFollowerNetwork() = %v, want %v", got, tc.want)
			}
		})
	}
}
