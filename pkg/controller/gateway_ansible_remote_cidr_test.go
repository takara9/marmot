package controller

import (
	"bytes"
	"text/template"

	"github.com/takara9/marmot/api"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Describe 名は、make test-gateway の focus（InternetGateway コントローラー）に一致させている。
var _ = Describe("InternetGateway コントローラー Ansible 連携", func() {
	Describe("gatewayRemoteCIDRs", func() {
		It("RemoteCIDRs が未指定なら 0.0.0.0/0 を返す", func() {
			Expect(gatewayRemoteCIDRs(api.GatewaySpec{})).To(Equal([]string{"0.0.0.0/0"}))
		})
	})

	Describe("desiredGatewayConfigHash", func() {
		It("RemoteCIDRs が変わるとハッシュも変わる", func() {
			base := api.Gateway{
				Metadata: api.Metadata{Id: "gw-1"},
				Spec: api.GatewaySpec{
					BindPublicIpAddress:    "192.168.1.100",
					InternalServerName:     "web-1",
					InternalVirtualNetwork: "net-web",
					ServerPorts:            []string{"80/tcp", "443/tcp"},
				},
			}
			withCIDR1 := base
			cidrs1 := []string{"10.0.0.0/24"}
			withCIDR1.Spec.RemoteCIDRs = &cidrs1
			withCIDR2 := base
			cidrs2 := []string{"192.168.0.0/16"}
			withCIDR2.Spec.RemoteCIDRs = &cidrs2

			hash1 := desiredGatewayConfigHash(withCIDR1, "172.16.10.2")
			hash2 := desiredGatewayConfigHash(withCIDR2, "172.16.10.2")

			Expect(hash1).NotTo(Equal(hash2))
		})
	})

	Describe("gatewayPlaybookTemplate", func() {
		It("iptables のルールを永続化し、起動時に復元する設定を出力する", func() {
			tmpl, err := template.New("gateway-playbook").Parse(gatewayPlaybookTemplate)
			Expect(err).NotTo(HaveOccurred())

			data := gatewayPlaybookData{
				TargetIP:    "172.16.10.2",
				RemoteCIDRs: []string{"10.0.0.0/24"},
				Ports: []gatewayPortRule{
					{Protocol: "tcp", Port: 80},
				},
			}

			var buf bytes.Buffer
			Expect(tmpl.Execute(&buf, data)).To(Succeed())
			out := buf.String()

			Expect(out).To(ContainSubstring("marmot-gateway-iptables-restore.service"))
			Expect(out).To(ContainSubstring("/usr/local/sbin/marmot-gateway-iptables-restore.sh"))
			Expect(out).To(ContainSubstring("iptables-save > \"${RULES_FILE}\""))
			// シャットダウン時にもルールを保存する
			Expect(out).To(ContainSubstring("ExecStop=/usr/local/sbin/marmot-gateway-iptables-restore.sh save"))
		})
	})
})
