package marmotd

import (
	"errors"
	"strings"
	"testing"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

func TestShouldRejectUnknownOwnedOp(t *testing.T) {
	hostExists := func(exists bool, err error) func(string) (bool, error) {
		return func(string) (bool, error) { return exists, err }
	}
	node := util.StringPtr("node2")

	tests := []struct {
		name                 string
		isUnknown            bool
		owner                *string
		allowWhenNodeRemoved bool
		hostExists           func(string) (bool, error)
		want                 bool
		wantErr              bool
	}{
		{"update is rejected for UNKNOWN", true, node, false, hostExists(false, nil), true, false},
		{"delete is rejected while the owner node is in the cluster", true, node, true, hostExists(true, nil), true, false},
		{"delete is allowed after the owner node was pruned", true, node, true, hostExists(false, nil), false, false},
		{"no owner node", true, nil, false, hostExists(true, nil), false, false},
		{"blank owner node", true, util.StringPtr("  "), false, hostExists(true, nil), false, false},
		{"not UNKNOWN", false, node, true, hostExists(true, nil), false, false},
		{"a lookup failure is reported", true, node, true, hostExists(false, errors.New("etcd down")), false, true},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got, err := shouldRejectUnknownOwnedOp(tc.isUnknown, tc.owner, tc.allowWhenNodeRemoved, tc.hostExists)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("reject = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUnknownOwnedMessage(t *testing.T) {
	msg := unknownOwnedMessage("ゲートウェイ", "gw1", util.StringPtr("node2"), "削除")
	for _, want := range []string{"ゲートウェイ", "gw1", "node2", "削除", "UNKNOWN"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q does not contain %q", msg, want)
		}
	}
	if msg := unknownOwnedMessage("ゲートウェイ", "gw2", nil, "更新"); !strings.Contains(msg, "(不明)") {
		t.Fatalf("message %q does not show an unknown node", msg)
	}
}

func TestShouldRejectUnknownLoadBalancerOp(t *testing.T) {
	exists := func(string) (bool, error) { return true, nil }
	lb := func(status int) api.ApplicationLoadBalancer {
		return api.ApplicationLoadBalancer{
			Metadata: api.Metadata{Name: "alb1", NodeName: util.StringPtr("node2")},
			Status:   &api.Status{StatusCode: status},
		}
	}
	if got, err := shouldRejectUnknownLoadBalancerOp(lb(db.LOAD_BALANCER_UNKNOWN), true, exists); err != nil || !got {
		t.Fatalf("an UNKNOWN load balancer must be rejected: %v, %v", got, err)
	}
	for _, status := range []int{db.LOAD_BALANCER_ACTIVE, db.LOAD_BALANCER_DEGRADED, db.LOAD_BALANCER_FAILED, db.LOAD_BALANCER_CONFIGURING, db.LOAD_BALANCER_DELETING} {
		if got, err := shouldRejectUnknownLoadBalancerOp(lb(status), true, exists); err != nil || got {
			t.Fatalf("status %d must not be rejected: %v, %v", status, got, err)
		}
	}
	if got, err := shouldRejectUnknownLoadBalancerOp(api.ApplicationLoadBalancer{Metadata: api.Metadata{NodeName: util.StringPtr("node2")}}, true, exists); err != nil || got {
		t.Fatalf("a load balancer without status must not be rejected: %v, %v", got, err)
	}
}

func TestShouldRejectUnknownNetworkLoadBalancerOp(t *testing.T) {
	exists := func(string) (bool, error) { return true, nil }
	lb := func(status int) api.NetworkLoadBalancer {
		return api.NetworkLoadBalancer{
			Metadata: api.Metadata{Name: "nlb1", NodeName: util.StringPtr("node2")},
			Status:   &api.Status{StatusCode: status},
		}
	}
	if got, err := shouldRejectUnknownNetworkLoadBalancerOp(lb(db.NETWORK_LOAD_BALANCER_UNKNOWN), true, exists); err != nil || !got {
		t.Fatalf("an UNKNOWN network load balancer must be rejected: %v, %v", got, err)
	}
	for _, status := range []int{db.NETWORK_LOAD_BALANCER_ACTIVE, db.NETWORK_LOAD_BALANCER_DEGRADED, db.NETWORK_LOAD_BALANCER_FAILED, db.NETWORK_LOAD_BALANCER_CONFIGURING, db.NETWORK_LOAD_BALANCER_DELETING} {
		if got, err := shouldRejectUnknownNetworkLoadBalancerOp(lb(status), true, exists); err != nil || got {
			t.Fatalf("status %d must not be rejected: %v, %v", status, got, err)
		}
	}
	if got, err := shouldRejectUnknownNetworkLoadBalancerOp(api.NetworkLoadBalancer{Metadata: api.Metadata{NodeName: util.StringPtr("node2")}}, true, exists); err != nil || got {
		t.Fatalf("a network load balancer without status must not be rejected: %v, %v", got, err)
	}
}

func TestShouldRejectUnknownVpnGatewayOp(t *testing.T) {
	exists := func(string) (bool, error) { return true, nil }
	vpn := func(status int) api.VpnGateway {
		return api.VpnGateway{
			Metadata: api.Metadata{Name: "vpn1", NodeName: util.StringPtr("node2")},
			Status:   &api.Status{StatusCode: status},
		}
	}
	if got, err := shouldRejectUnknownVpnGatewayOp(vpn(db.VPN_GATEWAY_UNKNOWN), true, exists); err != nil || !got {
		t.Fatalf("an UNKNOWN vpn gateway must be rejected: %v, %v", got, err)
	}
	for _, status := range []int{db.VPN_GATEWAY_ACTIVE, db.VPN_GATEWAY_FAILED, db.VPN_GATEWAY_CONFIGURING, db.VPN_GATEWAY_DELETING} {
		if got, err := shouldRejectUnknownVpnGatewayOp(vpn(status), true, exists); err != nil || got {
			t.Fatalf("status %d must not be rejected: %v, %v", status, got, err)
		}
	}
	if got, err := shouldRejectUnknownVpnGatewayOp(api.VpnGateway{Metadata: api.Metadata{NodeName: util.StringPtr("node2")}}, true, exists); err != nil || got {
		t.Fatalf("a vpn gateway without status must not be rejected: %v, %v", got, err)
	}
}

func TestShouldRejectUnknownGatewayOp(t *testing.T) {
	exists := func(string) (bool, error) { return true, nil }
	gateway := func(status int) api.Gateway {
		return api.Gateway{
			Metadata: api.Metadata{Name: "gw1", NodeName: util.StringPtr("node2")},
			Status:   &api.Status{StatusCode: status},
		}
	}
	if got, err := shouldRejectUnknownGatewayOp(gateway(db.GATEWAY_UNKNOWN), true, exists); err != nil || !got {
		t.Fatalf("an UNKNOWN gateway must be rejected: %v, %v", got, err)
	}
	for _, status := range []int{db.GATEWAY_ACTIVE, db.GATEWAY_FAILED, db.GATEWAY_CONFIGURING, db.GATEWAY_DELETING} {
		if got, err := shouldRejectUnknownGatewayOp(gateway(status), true, exists); err != nil || got {
			t.Fatalf("status %d must not be rejected: %v, %v", status, got, err)
		}
	}
	if got, err := shouldRejectUnknownGatewayOp(api.Gateway{Metadata: api.Metadata{NodeName: util.StringPtr("node2")}}, true, exists); err != nil || got {
		t.Fatalf("a gateway without status must not be rejected: %v, %v", got, err)
	}
}
