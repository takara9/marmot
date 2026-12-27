package controller

import (
	"sort"

	"github.com/takara9/marmot/api"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("collectNetworkDeleteDependencies", func() {
	It("ネットワーク名またはネットワーク ID が一致するリソースを、依存先として集める", func() {
		networkName := "app-net"
		networkID := "n1234"

		servers := []api.Server{
			// 名前も ID も一致しない
			{
				Metadata: api.Metadata{Name: "web-1"},
				Spec:     api.ServerSpec{NetworkInterface: &[]api.NetworkInterface{{Networkname: "other-net", Networkid: "x1"}}},
			},
			// 名前が一致する
			{
				Metadata: api.Metadata{Name: "web-2"},
				Spec:     api.ServerSpec{NetworkInterface: &[]api.NetworkInterface{{Networkname: "app-net", Networkid: "x2"}}},
			},
			// ID だけが一致する
			{
				Metadata: api.Metadata{Name: "web-3"},
				Spec:     api.ServerSpec{NetworkInterface: &[]api.NetworkInterface{{Networkname: "mismatch", Networkid: "n1234"}}},
			},
		}

		loadBalancers := []api.ApplicationLoadBalancer{
			{Metadata: api.Metadata{Name: "alb-app"}, Spec: api.ApplicationLoadBalancerSpec{InternalVirtualNetwork: "app-net"}},
			{Metadata: api.Metadata{Name: "alb-other"}, Spec: api.ApplicationLoadBalancerSpec{InternalVirtualNetwork: "other-net"}},
		}
		gateways := []api.Gateway{
			{Metadata: api.Metadata{Name: "gw-app"}, Spec: api.GatewaySpec{InternalVirtualNetwork: "app-net"}},
		}
		vpnGateways := []api.VpnGateway{
			{Metadata: api.Metadata{Name: "vpngw-app"}, Spec: api.VpnGatewaySpec{InternalVirtualNetwork: "app-net"}},
		}

		deps := collectNetworkDeleteDependencies(networkName, networkID, servers, loadBalancers, gateways, vpnGateways)
		Expect(deps.hasAny()).To(BeTrue(), "依存先が検出されるはず")

		sort.Strings(deps.servers)
		Expect(deps.servers).To(Equal([]string{"web-2", "web-3"}))
		Expect(deps.loadBalancers).To(Equal([]string{"alb-app"}))
		Expect(deps.gateways).To(Equal([]string{"gw-app"}))
		Expect(deps.vpnGateways).To(Equal([]string{"vpngw-app"}))
	})

	It("依存先がなければ、hasAny は false を返し、ステータスメッセージの件数はすべて 0 になる", func() {
		deps := collectNetworkDeleteDependencies("app-net", "n1234", nil, nil, nil, nil)
		Expect(deps.hasAny()).To(BeFalse())
		Expect(deps.statusMessage()).To(Equal("deletion:blocked-by-dependents servers=0 loadBalancers=0 gateways=0 vpnGateways=0"))
	})
})
