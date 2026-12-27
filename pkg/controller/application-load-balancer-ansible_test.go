package controller

import (
	"errors"
	"time"

	"github.com/takara9/marmot/api"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// newAnsibleTestLoadBalancer は、リスナーを1つ持つテスト用のロードバランサーを返す。
func newAnsibleTestLoadBalancer(name, id, bindIP, network string, listener api.ApplicationLoadBalancerListener) api.ApplicationLoadBalancer {
	return api.ApplicationLoadBalancer{
		ApiVersion: "v1",
		Kind:       "ApplicationLoadBalancer",
		Metadata: api.Metadata{
			Name: name,
			Id:   id,
		},
		Spec: api.ApplicationLoadBalancerSpec{
			BindPublicIpAddress:    bindIP,
			InternalVirtualNetwork: network,
			Listeners:              []api.ApplicationLoadBalancerListener{listener},
		},
	}
}

func webHTTPListener() api.ApplicationLoadBalancerListener {
	return api.ApplicationLoadBalancerListener{
		Name:                   "web-http",
		Protocol:               "HTTP",
		VipPort:                80,
		BackendPort:            8080,
		LoadBalancingAlgorithm: "roundrobin",
		BackendSelector: api.ApplicationLoadBalancerLabelSelector{
			MatchLabels: map[string]string{"app": "web"},
		},
	}
}

func dbTCPListener() api.ApplicationLoadBalancerListener {
	return api.ApplicationLoadBalancerListener{
		Name:                   "db-tcp",
		Protocol:               "TCP",
		VipPort:                3306,
		BackendPort:            3306,
		LoadBalancingAlgorithm: "roundrobin",
		BackendSelector: api.ApplicationLoadBalancerLabelSelector{
			MatchLabels: map[string]string{"app": "db"},
		},
	}
}

var _ = Describe("buildApplicationLoadBalancerHAProxyConfig", func() {
	It("解決済みのバックエンドから HTTP ヘッダー付きの設定を生成する", func() {
		loadBalancer := newAnsibleTestLoadBalancer("lb-web", "lb123", "192.168.1.120", "web-servers", webHTTPListener())
		backends := map[string][]applicationLoadBalancerBackendServer{
			"web-http": {
				{Name: "web-a", IP: "172.16.10.11"},
				{Name: "web-b", IP: "172.16.10.12"},
			},
		}

		cfg, err := buildApplicationLoadBalancerHAProxyConfig(loadBalancer, backends)
		Expect(err).NotTo(HaveOccurred())
		// クライアント IP を X-Forwarded-For と X-Real-IP で伝搬する
		Expect(cfg).To(ContainSubstring("option forwardfor if-none"))
		Expect(cfg).To(ContainSubstring("http-request set-header X-Real-IP %[src]"))
		Expect(cfg).To(ContainSubstring("server srv-1-web-a 172.16.10.11:8080 check"))
		Expect(cfg).To(ContainSubstring("server srv-2-web-b 172.16.10.12:8080 check"))
	})

	It("TCP リスナーには HTTP ヘッダーを挿入しない", func() {
		loadBalancer := newAnsibleTestLoadBalancer("lb-tcp", "lb-tcp-1", "192.168.1.130", "db-net", dbTCPListener())

		cfg, err := buildApplicationLoadBalancerHAProxyConfig(loadBalancer, map[string][]applicationLoadBalancerBackendServer{
			"db-tcp": {{Name: "db-a", IP: "172.16.20.11"}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg).NotTo(ContainSubstring("option forwardfor if-none"))
		Expect(cfg).NotTo(ContainSubstring("http-request set-header X-Real-IP %[src]"))
	})

	It("CIDR 形式のバインドアドレスを IP アドレスに正規化する", func() {
		loadBalancer := newAnsibleTestLoadBalancer("lb-cidr", "lb-cidr-1", "192.168.1.130/24", "db-net", dbTCPListener())

		cfg, err := buildApplicationLoadBalancerHAProxyConfig(loadBalancer, map[string][]applicationLoadBalancerBackendServer{
			"db-tcp": {{Name: "db-a", IP: "172.16.20.11"}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg).To(ContainSubstring("bind 192.168.1.130:3306"))
	})
})

var _ = Describe("desiredApplicationLoadBalancerConfigHash", func() {
	It("バックエンドが変わるとハッシュも変わる", func() {
		loadBalancer := newAnsibleTestLoadBalancer("lb-web", "lb123", "192.168.1.120", "web-servers", webHTTPListener())

		hashA, err := desiredApplicationLoadBalancerConfigHash(loadBalancer, map[string][]applicationLoadBalancerBackendServer{
			"web-http": {{Name: "web-a", IP: "172.16.10.11"}},
		})
		Expect(err).NotTo(HaveOccurred())
		hashB, err := desiredApplicationLoadBalancerConfigHash(loadBalancer, map[string][]applicationLoadBalancerBackendServer{
			"web-http": {{Name: "web-b", IP: "172.16.10.12"}},
		})
		Expect(err).NotTo(HaveOccurred())

		Expect(hashA).NotTo(Equal(hashB))
	})
})

var _ = Describe("decodeApplicationLoadBalancerAgentState", func() {
	It("正しい JSON をデコードできる", func() {
		state, err := decodeApplicationLoadBalancerAgentState([]byte(`{"lastAppliedHash":"abc","lastAppliedAt":"2026-06-06T00:00:00Z"}`))
		Expect(err).NotTo(HaveOccurred())
		Expect(state.LastAppliedHash).To(Equal("abc"))
		Expect(state.LastAppliedAt.Equal(time.Date(2026, 6, 6, 0, 0, 0, 0, time.UTC))).To(BeTrue())
	})

	It("SSH の警告メッセージなど JSON ではない入力はエラーにする", func() {
		_, err := decodeApplicationLoadBalancerAgentState([]byte("Warning: Permanently added '10.0.0.10' (ED25519) to the list of known hosts."))
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("isRetryableApplicationLoadBalancerPendingError", func() {
	DescribeTable("エラーメッセージから再試行できるか判定する",
		func(msg string, want bool) {
			var err error
			if msg != "" {
				err = errors.New(msg)
			}
			Expect(isRetryableApplicationLoadBalancerPendingError(err)).To(Equal(want))
		},
		Entry("internalVirtualNetwork が見つからない場合は再試行できる",
			`internalVirtualNetwork "app-net" is not found`, true),
		Entry("ネットワーク名が大文字を含んでも再試行できる",
			`internalVirtualNetwork "WebServers" is not found`, true),
		Entry("無関係なエラーは再試行しない",
			"spec.internalVirtualNetwork is required", false),
		Entry("予約済みネットワークのエラーは再試行しない",
			`spec.internalVirtualNetwork "default" is reserved`, false),
		Entry("エラーなし（nil）は再試行しない",
			"", false),
	)
})
