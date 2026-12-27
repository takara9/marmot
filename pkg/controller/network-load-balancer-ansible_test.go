package controller

import (
	"bytes"
	"text/template"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Describe 名は、make test-nlb の focus（NetworkLoadBalancer）に一致させている。
var _ = Describe("NetworkLoadBalancer Ansible プレイブックテンプレート", func() {
	// renderPlaybook は、プレイブックのテンプレートを data で描画した結果を返す。
	renderPlaybook := func(data networkLoadBalancerPlaybookData) string {
		GinkgoHelper()
		tmpl, err := template.New("network-load-balancer-playbook").Parse(networkLoadBalancerPlaybookTemplate)
		Expect(err).NotTo(HaveOccurred(), "テンプレートの解析に失敗")

		var buf bytes.Buffer
		Expect(tmpl.Execute(&buf, data)).To(Succeed(), "テンプレートの実行に失敗")
		return buf.String()
	}

	It("バックエンドごとの DNAT・MASQUERADE のルールと、ルールの永続化を出力する", func() {
		out := renderPlaybook(networkLoadBalancerPlaybookData{
			RemoteCIDR: "10.0.0.0/24",
			Listeners: []networkLoadBalancerPlaybookListener{
				{
					Name:        "tcp-80",
					ChainName:   "MARMOT-NLB-NLB1-TCP-80",
					Protocol:    "tcp",
					VipPort:     80,
					BackendPort: 8080,
					BackendRules: []networkLoadBalancerBackendRule{
						{IP: "172.16.8.11", Probability: "0.500000"},
						{IP: "172.16.8.12"},
					},
				},
			},
		})

		// 確率付きの DNAT ルールと、最後のバックエンドへの DNAT ルール
		Expect(out).To(ContainSubstring("iptables -t nat -A MARMOT-NLB-NLB1-TCP-80 -p tcp -m statistic --mode random --probability 0.500000 -j DNAT --to-destination 172.16.8.11:8080"))
		Expect(out).To(ContainSubstring("iptables -t nat -A MARMOT-NLB-NLB1-TCP-80 -p tcp -j DNAT --to-destination 172.16.8.12:8080"))
		// リスナーのチェーンは、専用の PREROUTING チェーン経由で結び付ける
		Expect(out).To(ContainSubstring("iptables -t nat -I MARMOT-NLB-PREROUTING 1 -p tcp --dport 80 -j MARMOT-NLB-NLB1-TCP-80"))
		Expect(out).To(ContainSubstring("iptables -t nat -A MARMOT-NLB-POSTROUTING -p tcp -d 172.16.8.11 --dport 8080 -j MASQUERADE"))
		// iptables のルールを永続化し、起動時に復元する
		Expect(out).To(ContainSubstring("marmot-nlb-iptables-restore.service"))
		Expect(out).To(ContainSubstring("iptables-save > /etc/marmot/iptables/nlb-rules.v4"))
		// シェルブロック内のインデントが保たれていること（崩れると YAML が壊れる）
		Expect(out).To(ContainSubstring("\n        iptables -t nat -A MARMOT-NLB-NLB1-TCP-80 -p tcp -m statistic --mode random --probability 0.500000 -j DNAT --to-destination 172.16.8.11:8080"))
	})

	It("remoteCIDR が空なら、送信元を指定せずに転送を許可する", func() {
		out := renderPlaybook(networkLoadBalancerPlaybookData{
			Listeners: []networkLoadBalancerPlaybookListener{
				{
					Name:        "http",
					ChainName:   "MARMOT-NLB-NLB1-HTTP",
					Protocol:    "tcp",
					VipPort:     80,
					BackendPort: 80,
					BackendRules: []networkLoadBalancerBackendRule{
						{IP: "172.16.8.4"},
					},
				},
			},
		})

		Expect(out).To(ContainSubstring("iptables -t filter -I MARMOT-NLB-FORWARD 1 -p tcp --dport 80 -j ACCEPT"))
		Expect(out).NotTo(ContainSubstring("-s  -p tcp --dport 80 -j ACCEPT"), "空の送信元の指定を含んではならない")
		Expect(out).NotTo(ContainSubstring("\n  done\n"), "インデントが崩れたシェルの終端があると YAML が壊れる")
	})
})
