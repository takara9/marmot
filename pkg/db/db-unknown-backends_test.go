package db_test

import (
	"fmt"
	"os/exec"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

// ゲートウェイ、VPN ゲートウェイ、ロードバランサーの UNKNOWN に関する、状態の更新と、拒否の判定付きの更新を確認する
var _ = Describe("UnknownBackends", Ordered, func() {
	port := "23379"
	url := fmt.Sprintf("http://127.0.0.1:%s", port)
	var containerID string
	var v *db.Database

	BeforeAll(func(ctx SpecContext) {
		cmd := exec.Command("docker", "run", "-d", "--rm", "-p", fmt.Sprintf("%s:2379", port), "ghcr.io/takara9/etcd:3.6.5")
		output, err := cmd.CombinedOutput()
		if err != nil {
			Fail(fmt.Sprintf("Failed to start container: %s, %v", string(output), err))
		}
		containerID = string(output[:12])
		time.Sleep(10 * time.Second) // コンテナが起動するまで待機

		v, err = db.NewDatabase(url)
		Expect(err).NotTo(HaveOccurred())
	}, NodeTimeout(30*time.Second))

	AfterAll(func(ctx SpecContext) {
		if v != nil {
			_ = v.Close()
		}
		cmd := exec.Command("docker", "stop", containerID)
		if _, err := cmd.CombinedOutput(); err != nil {
			fmt.Printf("Failed to stop container: %v\n", err)
		}
	}, NodeTimeout(20*time.Second))

	Describe("ゲートウェイ", func() {
		var id string

		It("ゲートウェイの作成", func() {
			created, err := v.CreateGateway(api.Gateway{
				Metadata: api.Metadata{Name: "gw-unknown", NodeName: util.StringPtr("node2")},
				Spec: api.GatewaySpec{
					BindPublicIpAddress:    "192.0.2.10",
					InternalServerName:     "srv1",
					InternalVirtualNetwork: "net1",
					ServerPorts:            []string{"22"},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			id = api.GatewayID(created)
			Expect(v.UpdateGatewayStatusWithMessage(id, db.GATEWAY_ACTIVE, "")).NotTo(HaveOccurred())
		})

		It("UpdateGatewayStatusIfCode は、期待する状態のときだけ更新する", func() {
			applied, err := v.UpdateGatewayStatusIfCode(id, db.GATEWAY_ACTIVE, db.GATEWAY_UNKNOWN, "no contact")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			got, err := v.GetGatewayById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.GATEWAY_UNKNOWN))
			Expect(*got.Status.Status).To(Equal("UNKNOWN"))
			Expect(*got.Status.Message).To(Equal("no contact"))

			applied, err = v.UpdateGatewayStatusIfCode(id, db.GATEWAY_ACTIVE, db.GATEWAY_FAILED, "must not apply")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeFalse())
			got, err = v.GetGatewayById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.GATEWAY_UNKNOWN))

			By("ACTIVE に戻すと、メッセージが消える")
			applied, err = v.UpdateGatewayStatusIfCode(id, db.GATEWAY_UNKNOWN, db.GATEWAY_ACTIVE, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			got, err = v.GetGatewayById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.GATEWAY_ACTIVE))
			Expect(got.Status.Message).To(BeNil())
		})

		It("UpdateGatewayUnless と SetDeleteTimestampGatewayUnless は、拒否された場合に更新しない", func() {
			rejectUnknown := func(g api.Gateway) (bool, error) {
				return g.Status != nil && g.Status.StatusCode == db.GATEWAY_UNKNOWN, nil
			}
			patch := api.Gateway{Spec: api.GatewaySpec{ServerPorts: []string{"22", "443"}}}

			By("UNKNOWN のときは、更新も削除の受け付けも拒否する")
			applied, err := v.UpdateGatewayStatusIfCode(id, db.GATEWAY_ACTIVE, db.GATEWAY_UNKNOWN, "no contact")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			applied, err = v.UpdateGatewayUnless(id, patch, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeFalse())
			applied, err = v.SetDeleteTimestampGatewayUnless(id, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeFalse())
			got, err := v.GetGatewayById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Spec.ServerPorts).To(Equal([]string{"22"}))
			Expect(got.Status.StatusCode).To(Equal(db.GATEWAY_UNKNOWN))
			Expect(got.Status.DeletionTimeStamp).To(BeNil())

			By("UNKNOWN 以外のときは、更新して、削除を受け付ける（DELETING になる）")
			applied, err = v.UpdateGatewayStatusIfCode(id, db.GATEWAY_UNKNOWN, db.GATEWAY_ACTIVE, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			applied, err = v.UpdateGatewayUnless(id, patch, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			applied, err = v.SetDeleteTimestampGatewayUnless(id, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			got, err = v.GetGatewayById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Spec.ServerPorts).To(Equal([]string{"22", "443"}))
			Expect(got.Status.StatusCode).To(Equal(db.GATEWAY_DELETING))
			Expect(got.Status.DeletionTimeStamp).NotTo(BeNil())
		})
	})

	Describe("VPN ゲートウェイ", func() {
		var id string

		It("VPN ゲートウェイの作成", func() {
			created, err := v.CreateVpnGateway(api.VpnGateway{
				Metadata: api.Metadata{Name: "vpn-unknown", NodeName: util.StringPtr("node2")},
				Spec: api.VpnGatewaySpec{
					BindPublicIpAddress:    "192.0.2.20",
					InternalVirtualNetwork: "net-vpn",
				},
			})
			Expect(err).NotTo(HaveOccurred())
			id = api.VpnGatewayID(created)
			Expect(v.UpdateVpnGatewayStatusWithMessage(id, db.VPN_GATEWAY_ACTIVE, "")).NotTo(HaveOccurred())
		})

		It("UpdateVpnGatewayStatusIfCode は、期待する状態のときだけ更新する", func() {
			applied, err := v.UpdateVpnGatewayStatusIfCode(id, db.VPN_GATEWAY_ACTIVE, db.VPN_GATEWAY_UNKNOWN, "no contact")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			got, err := v.GetVpnGatewayById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.VPN_GATEWAY_UNKNOWN))
			Expect(*got.Status.Status).To(Equal("UNKNOWN"))
			Expect(*got.Status.Message).To(Equal("no contact"))

			applied, err = v.UpdateVpnGatewayStatusIfCode(id, db.VPN_GATEWAY_ACTIVE, db.VPN_GATEWAY_FAILED, "must not apply")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeFalse())
			got, err = v.GetVpnGatewayById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.VPN_GATEWAY_UNKNOWN))

			By("ACTIVE に戻すと、メッセージが消える")
			applied, err = v.UpdateVpnGatewayStatusIfCode(id, db.VPN_GATEWAY_UNKNOWN, db.VPN_GATEWAY_ACTIVE, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			got, err = v.GetVpnGatewayById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.VPN_GATEWAY_ACTIVE))
			Expect(got.Status.Message).To(BeNil())
		})

		It("UpdateVpnGatewayUnless と SetDeleteTimestampVpnGatewayUnless は、拒否された場合に更新しない", func() {
			rejectUnknown := func(g api.VpnGateway) (bool, error) {
				return g.Status != nil && g.Status.StatusCode == db.VPN_GATEWAY_UNKNOWN, nil
			}
			patch := api.VpnGateway{Spec: api.VpnGatewaySpec{RemoteCIDRs: &[]string{"198.51.100.0/24"}}}

			By("UNKNOWN のときは、更新も削除の受け付けも拒否する")
			applied, err := v.UpdateVpnGatewayStatusIfCode(id, db.VPN_GATEWAY_ACTIVE, db.VPN_GATEWAY_UNKNOWN, "no contact")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			applied, err = v.UpdateVpnGatewayUnless(id, patch, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeFalse())
			applied, err = v.SetDeleteTimestampVpnGatewayUnless(id, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeFalse())
			got, err := v.GetVpnGatewayById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Spec.RemoteCIDRs).To(BeNil())
			Expect(got.Status.StatusCode).To(Equal(db.VPN_GATEWAY_UNKNOWN))
			Expect(got.Status.DeletionTimeStamp).To(BeNil())

			By("UNKNOWN 以外のときは、更新して、削除を受け付ける（DELETING になる）")
			applied, err = v.UpdateVpnGatewayStatusIfCode(id, db.VPN_GATEWAY_UNKNOWN, db.VPN_GATEWAY_ACTIVE, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			applied, err = v.UpdateVpnGatewayUnless(id, patch, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			applied, err = v.SetDeleteTimestampVpnGatewayUnless(id, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			got, err = v.GetVpnGatewayById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(*got.Spec.RemoteCIDRs).To(Equal([]string{"198.51.100.0/24"}))
			Expect(got.Status.StatusCode).To(Equal(db.VPN_GATEWAY_DELETING))
			Expect(got.Status.DeletionTimeStamp).NotTo(BeNil())
		})
	})

	Describe("ALB", func() {
		var id string

		It("ALB の作成", func() {
			created, err := v.CreateLoadBalancer(api.ApplicationLoadBalancer{
				Metadata: api.Metadata{Name: "alb-unknown", NodeName: util.StringPtr("node2")},
				Spec: api.ApplicationLoadBalancerSpec{
					BindPublicIpAddress:    "192.0.2.30",
					InternalVirtualNetwork: "net-alb",
				},
			})
			Expect(err).NotTo(HaveOccurred())
			id = api.LoadBalancerID(created)
			Expect(v.UpdateLoadBalancerStatusWithMessage(id, db.LOAD_BALANCER_DEGRADED, "backend down")).NotTo(HaveOccurred())
		})

		It("UpdateLoadBalancerStatusIfCode は、期待する状態のときだけ更新する（DEGRADED からも更新できる）", func() {
			applied, err := v.UpdateLoadBalancerStatusIfCode(id, db.LOAD_BALANCER_DEGRADED, db.LOAD_BALANCER_UNKNOWN, "no contact")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			got, err := v.GetLoadBalancerById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.LOAD_BALANCER_UNKNOWN))
			Expect(*got.Status.Status).To(Equal("UNKNOWN"))
			Expect(*got.Status.Message).To(Equal("no contact"))

			applied, err = v.UpdateLoadBalancerStatusIfCode(id, db.LOAD_BALANCER_ACTIVE, db.LOAD_BALANCER_FAILED, "must not apply")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeFalse())
			got, err = v.GetLoadBalancerById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.LOAD_BALANCER_UNKNOWN))

			By("ACTIVE に戻すと、メッセージが消える")
			applied, err = v.UpdateLoadBalancerStatusIfCode(id, db.LOAD_BALANCER_UNKNOWN, db.LOAD_BALANCER_ACTIVE, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			got, err = v.GetLoadBalancerById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.LOAD_BALANCER_ACTIVE))
			Expect(got.Status.Message).To(BeNil())
		})

		It("UpdateLoadBalancerUnless と SetDeleteTimestampLoadBalancerUnless は、拒否された場合に更新しない", func() {
			rejectUnknown := func(lb api.ApplicationLoadBalancer) (bool, error) {
				return lb.Status != nil && lb.Status.StatusCode == db.LOAD_BALANCER_UNKNOWN, nil
			}
			patch := api.ApplicationLoadBalancer{Spec: api.ApplicationLoadBalancerSpec{RemoteCIDR: "198.51.100.0/24"}}

			By("UNKNOWN のときは、更新も削除の受け付けも拒否する")
			applied, err := v.UpdateLoadBalancerStatusIfCode(id, db.LOAD_BALANCER_ACTIVE, db.LOAD_BALANCER_UNKNOWN, "no contact")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			applied, err = v.UpdateLoadBalancerUnless(id, patch, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeFalse())
			applied, err = v.SetDeleteTimestampLoadBalancerUnless(id, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeFalse())
			got, err := v.GetLoadBalancerById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Spec.RemoteCIDR).To(BeEmpty())
			Expect(got.Status.StatusCode).To(Equal(db.LOAD_BALANCER_UNKNOWN))
			Expect(got.Status.DeletionTimeStamp).To(BeNil())

			By("UNKNOWN 以外のときは、更新して、削除を受け付ける（DELETING になる）")
			applied, err = v.UpdateLoadBalancerStatusIfCode(id, db.LOAD_BALANCER_UNKNOWN, db.LOAD_BALANCER_ACTIVE, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			applied, err = v.UpdateLoadBalancerUnless(id, patch, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			applied, err = v.SetDeleteTimestampLoadBalancerUnless(id, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			got, err = v.GetLoadBalancerById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Spec.RemoteCIDR).To(Equal("198.51.100.0/24"))
			Expect(got.Status.StatusCode).To(Equal(db.LOAD_BALANCER_DELETING))
			Expect(got.Status.DeletionTimeStamp).NotTo(BeNil())
		})
	})

	Describe("NLB", func() {
		var id string

		It("NLB の作成", func() {
			created, err := v.CreateNetworkLoadBalancer(api.NetworkLoadBalancer{
				Metadata: api.Metadata{Name: "nlb-unknown", NodeName: util.StringPtr("node2")},
				Spec: api.NetworkLoadBalancerSpec{
					BindPublicIpAddress:    "192.0.2.40",
					InternalVirtualNetwork: "net-nlb",
				},
			})
			Expect(err).NotTo(HaveOccurred())
			id = api.NetworkLoadBalancerID(created)
			Expect(v.UpdateNetworkLoadBalancerStatusWithMessage(id, db.NETWORK_LOAD_BALANCER_DEGRADED, "backend down")).NotTo(HaveOccurred())
		})

		It("UpdateNetworkLoadBalancerStatusIfCode は、期待する状態のときだけ更新する（DEGRADED からも更新できる）", func() {
			applied, err := v.UpdateNetworkLoadBalancerStatusIfCode(id, db.NETWORK_LOAD_BALANCER_DEGRADED, db.NETWORK_LOAD_BALANCER_UNKNOWN, "no contact")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			got, err := v.GetNetworkLoadBalancerById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.NETWORK_LOAD_BALANCER_UNKNOWN))
			Expect(*got.Status.Status).To(Equal("UNKNOWN"))
			Expect(*got.Status.Message).To(Equal("no contact"))

			applied, err = v.UpdateNetworkLoadBalancerStatusIfCode(id, db.NETWORK_LOAD_BALANCER_ACTIVE, db.NETWORK_LOAD_BALANCER_FAILED, "must not apply")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeFalse())
			got, err = v.GetNetworkLoadBalancerById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.NETWORK_LOAD_BALANCER_UNKNOWN))

			By("ACTIVE に戻すと、メッセージが消える")
			applied, err = v.UpdateNetworkLoadBalancerStatusIfCode(id, db.NETWORK_LOAD_BALANCER_UNKNOWN, db.NETWORK_LOAD_BALANCER_ACTIVE, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			got, err = v.GetNetworkLoadBalancerById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.NETWORK_LOAD_BALANCER_ACTIVE))
			Expect(got.Status.Message).To(BeNil())
		})

		It("UpdateNetworkLoadBalancerUnless と SetDeleteTimestampNetworkLoadBalancerUnless は、拒否された場合に更新しない", func() {
			rejectUnknown := func(lb api.NetworkLoadBalancer) (bool, error) {
				return lb.Status != nil && lb.Status.StatusCode == db.NETWORK_LOAD_BALANCER_UNKNOWN, nil
			}
			patch := api.NetworkLoadBalancer{Spec: api.NetworkLoadBalancerSpec{RemoteCIDR: "198.51.100.0/24"}}

			By("UNKNOWN のときは、更新も削除の受け付けも拒否する")
			applied, err := v.UpdateNetworkLoadBalancerStatusIfCode(id, db.NETWORK_LOAD_BALANCER_ACTIVE, db.NETWORK_LOAD_BALANCER_UNKNOWN, "no contact")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			applied, err = v.UpdateNetworkLoadBalancerUnless(id, patch, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeFalse())
			applied, err = v.SetDeleteTimestampNetworkLoadBalancerUnless(id, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeFalse())
			got, err := v.GetNetworkLoadBalancerById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Spec.RemoteCIDR).To(BeEmpty())
			Expect(got.Status.StatusCode).To(Equal(db.NETWORK_LOAD_BALANCER_UNKNOWN))
			Expect(got.Status.DeletionTimeStamp).To(BeNil())

			By("UNKNOWN 以外のときは、更新して、削除を受け付ける（DELETING になる）")
			applied, err = v.UpdateNetworkLoadBalancerStatusIfCode(id, db.NETWORK_LOAD_BALANCER_UNKNOWN, db.NETWORK_LOAD_BALANCER_ACTIVE, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			applied, err = v.UpdateNetworkLoadBalancerUnless(id, patch, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			applied, err = v.SetDeleteTimestampNetworkLoadBalancerUnless(id, rejectUnknown)
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			got, err = v.GetNetworkLoadBalancerById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Spec.RemoteCIDR).To(Equal("198.51.100.0/24"))
			Expect(got.Status.StatusCode).To(Equal(db.NETWORK_LOAD_BALANCER_DELETING))
			Expect(got.Status.DeletionTimeStamp).NotTo(BeNil())
		})
	})
})
