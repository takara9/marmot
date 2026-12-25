package marmotd

import (
	"errors"
	"strings"
	"testing"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

func networkWithRole(role string) api.VirtualNetwork {
	labels := map[string]interface{}{}
	if role != "" {
		labels[db.NetworkLabelSyncRole] = role
	}
	return api.VirtualNetwork{Metadata: api.Metadata{Labels: &labels}}
}

func TestShouldRejectUnknownNetworkOp(t *testing.T) {
	hostExists := func(exists bool, err error) func(string) (bool, error) {
		return func(string) (bool, error) { return exists, err }
	}
	network := func(status int, node *string) api.VirtualNetwork {
		return api.VirtualNetwork{
			Metadata: api.Metadata{Name: "net1", NodeName: node},
			Status:   &api.Status{StatusCode: status},
		}
	}
	node := util.StringPtr("node2")

	tests := []struct {
		name                 string
		vnet                 api.VirtualNetwork
		allowWhenNodeRemoved bool
		hostExists           func(string) (bool, error)
		want                 bool
		wantErr              bool
	}{
		{"update is rejected for UNKNOWN", network(db.NETWORK_UNKNOWN, node), false, hostExists(false, nil), true, false},
		{"delete is rejected while the node is in the cluster", network(db.NETWORK_UNKNOWN, node), true, hostExists(true, nil), true, false},
		{"delete is allowed after the node was pruned", network(db.NETWORK_UNKNOWN, node), true, hostExists(false, nil), false, false},
		{"no node is assigned", network(db.NETWORK_UNKNOWN, nil), false, hostExists(true, nil), false, false},
		{"other statuses are allowed", network(db.NETWORK_ACTIVE, node), true, hostExists(true, nil), false, false},
		{"DEL-PENDING is not UNKNOWN", network(db.NETWORK_DEL_PENDING, node), true, hostExists(true, nil), false, false},
		{"a network without status is allowed", api.VirtualNetwork{Metadata: api.Metadata{NodeName: node}}, true, hostExists(true, nil), false, false},
		{"a lookup failure is reported", network(db.NETWORK_UNKNOWN, node), true, hostExists(false, errors.New("etcd down")), false, true},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got, err := shouldRejectUnknownNetworkOp(tc.vnet, tc.allowWhenNodeRemoved, tc.hostExists)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("reject = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNetworkUnknownMessage(t *testing.T) {
	msg := networkUnknownMessage(api.VirtualNetwork{Metadata: api.Metadata{Name: "net1", NodeName: util.StringPtr("node2")}}, "削除")
	for _, want := range []string{"net1", "node2", "削除", "UNKNOWN"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q does not contain %q", msg, want)
		}
	}
	if msg := networkUnknownMessage(api.VirtualNetwork{Metadata: api.Metadata{Name: "net2"}}, "更新"); !strings.Contains(msg, "(不明)") {
		t.Fatalf("message %q does not show an unknown node", msg)
	}
}

func TestIsNetworkUnknownTarget(t *testing.T) {
	head := func(id string) api.VirtualNetwork {
		n := networkWithRole("head")
		api.SetVirtualNetworkID(&n, id)
		return n
	}
	follower := func(id, headID string) api.VirtualNetwork {
		n := networkWithRole("follower")
		(*n.Metadata.Labels)[db.NetworkLabelHeadNetworkID] = headID
		api.SetVirtualNetworkID(&n, id)
		return n
	}
	labelless := api.VirtualNetwork{}
	api.SetVirtualNetworkID(&labelless, "host-bridge-node2")

	all := []api.VirtualNetwork{
		head("mgmt-head"), follower("mgmt-follower", "mgmt-head"),
		head("host-bridge-node2"), labelless,
	}
	withFollowers := HeadNetworkIDsWithFollowers(all)
	if _, ok := withFollowers["mgmt-head"]; !ok || len(withFollowers) != 1 {
		t.Fatalf("heads with followers = %v, want only mgmt-head", withFollowers)
	}

	tests := []struct {
		name string
		vnet api.VirtualNetwork
		want bool
	}{
		{"a follower", follower("mgmt-follower", "mgmt-head"), true},
		{"a head with followers", head("mgmt-head"), false},
		{"a head without followers", head("host-bridge-node2"), true},
		{"a network without labels", labelless, true},
		{"a follower of another head", follower("other-follower", "other-head"), true},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if got := IsNetworkUnknownTarget(tc.vnet, withFollowers); got != tc.want {
				t.Fatalf("IsNetworkUnknownTarget() = %v, want %v", got, tc.want)
			}
		})
	}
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
