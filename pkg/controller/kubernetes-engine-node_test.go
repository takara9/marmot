package controller

import (
	"errors"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("KubernetesEngineNode", func() {
	It("リソース、ネットワーク、ラベルを持つノードのサーバー仕様を組み立てる", func() {
		external := "host-bridge"
		cpu := 4
		memory := 8192
		ke := api.KubernetesEngine{
			Metadata: api.Metadata{Name: "demo"},
			Spec: api.KubernetesEngineSpec{
				Nodes: 2,
				NodeSpec: &api.KubernetesEngineNodeSpec{
					Cpu:     &cpu,
					Memory:  &memory,
					Network: &api.KubernetesEngineNodeNetwork{External: &external},
				},
			},
		}
		api.SetKubernetesEngineID(&ke, "ke123")

		server, err := buildKubernetesEngineNodeServerSpec(ke, 1, "ssh-rsa AAAA")
		Expect(err).NotTo(HaveOccurred())
		Expect(server.Metadata.Name).To(Equal("mke-demo-node-2"))
		Expect(server.Spec.Cpu).To(HaveValue(Equal(cpu)))
		Expect(server.Spec.Memory).To(HaveValue(Equal(memory)))
		Expect(server.Spec.NetworkInterface).To(HaveValue(HaveLen(2)))
		// 1つ目が host-bridge、2つ目がクラスター専用のネットワーク
		nics := *server.Spec.NetworkInterface
		Expect(nics[0].Networkname).To(Equal("host-bridge"))
		Expect(nics[1].Networkname).To(Equal("mke-demo"))
		Expect(server.Metadata.Labels).NotTo(BeNil())
		Expect((*server.Metadata.Labels)[kubernetesEngineNodeLabelOwner]).To(Equal("ke123"))
		Expect(server.Spec.Auth).NotTo(BeNil())
		Expect(server.Spec.Auth.PublicKey).To(HaveValue(Equal("ssh-rsa AAAA")))
	})

	It("spec.nodeSpec.auth のユーザーと鍵を、MKE 自身が管理する root の鍵とマージする", func() {
		ke := api.KubernetesEngine{
			Metadata: api.Metadata{Name: "demo"},
			Spec: api.KubernetesEngineSpec{
				Nodes: 1,
				NodeSpec: &api.KubernetesEngineNodeSpec{
					Auth: &api.Auth{
						Users:     &[]string{"alice", "root"},
						PublicKey: util.StringPtr("ssh-rsa USERKEY"),
					},
				},
			},
		}
		api.SetKubernetesEngineID(&ke, "ke123")

		server, err := buildKubernetesEngineNodeServerSpec(ke, 0, "ssh-rsa MKEKEY")
		Expect(err).NotTo(HaveOccurred())
		Expect(server.Spec.Auth).NotTo(BeNil())
		// MKE の鍵が先頭で、root が先頭のユーザーになる
		Expect(server.Spec.Auth.PublicKey).To(HaveValue(Equal("ssh-rsa MKEKEY\nssh-rsa USERKEY")))
		Expect(server.Spec.Auth.Users).To(HaveValue(Equal([]string{"root", "alice"})))
	})

	It("spec.nodeSpec.auth に user と users の両方が指定されていたら拒否する", func() {
		ke := api.KubernetesEngine{
			Metadata: api.Metadata{Name: "demo"},
			Spec: api.KubernetesEngineSpec{
				Nodes: 1,
				NodeSpec: &api.KubernetesEngineNodeSpec{
					Auth: &api.Auth{
						User:  util.StringPtr("alice"),
						Users: &[]string{"bob"},
					},
				},
			},
		}
		api.SetKubernetesEngineID(&ke, "ke123")

		_, err := buildKubernetesEngineNodeServerSpec(ke, 0, "ssh-rsa MKEKEY")
		Expect(err).To(HaveOccurred())
	})

	It("一覧のすべてのノードの Ready 条件が True のときだけ、ノードの準備完了と判定する", func() {
		data := []byte(`{"items":[
			{"metadata":{"name":"node-1"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
			{"metadata":{"name":"node-2"},"status":{"conditions":[{"type":"Ready","status":"False"}]}}
		]}`)
		ready, err := kubernetesEngineNodesReady(data, []string{"node-1", "node-2"})
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeFalse())

		readyData := []byte(`{"items":[
			{"metadata":{"name":"node-1"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
			{"metadata":{"name":"node-2"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}
		]}`)
		ready, err = kubernetesEngineNodesReady(readyData, []string{"node-1", "node-2"})
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeTrue())
	})

	It("ノードのネットワークインターフェースから、内部 IP アドレスを解決する", func() {
		server := api.Server{Metadata: api.Metadata{Name: "node-1"}, Spec: api.ServerSpec{
			NetworkInterface: &[]api.NetworkInterface{
				{Networkname: "default"},
				{Networkname: "mke-demo", Address: util.StringPtr("172.16.1.10")},
			},
		}}
		address, err := kubernetesEngineNodeInternalIP(server, "mke-demo")
		Expect(err).NotTo(HaveOccurred())
		Expect(address).To(Equal("172.16.1.10"))
	})

	It("サポートしていない nodeSpec.network.cni-plugin を拒否する", func() {
		kind := "flannel"
		ke := api.KubernetesEngine{
			Metadata: api.Metadata{Name: "demo"},
			Spec: api.KubernetesEngineSpec{
				Nodes:    1,
				NodeSpec: &api.KubernetesEngineNodeSpec{Network: &api.KubernetesEngineNodeNetwork{CniPlugin: &kind}},
			},
		}
		_, err := buildKubernetesEngineNodeServerSpec(ke, 0, "ssh-rsa AAAA")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("nodeSpec.network.cni-plugin"))
	})

	It("nodeSpec.network.cni-plugin が未指定なら、bridge（none）を既定にする", func() {
		ke := api.KubernetesEngine{Metadata: api.Metadata{Name: "demo"}}
		Expect(kubernetesEngineNodeNetworkKind(ke)).To(Equal(kubernetesEngineNetworkKindBridge))
	})

	It("cilium を有効な nodeSpec.network.cni-plugin として認識する（大文字小文字は区別しない）", func() {
		kind := "Cilium"
		ke := api.KubernetesEngine{
			Metadata: api.Metadata{Name: "demo"},
			Spec: api.KubernetesEngineSpec{
				NodeSpec: &api.KubernetesEngineNodeSpec{Network: &api.KubernetesEngineNodeNetwork{CniPlugin: &kind}},
			},
		}
		Expect(kubernetesEngineNodeNetworkKind(ke)).To(Equal(kubernetesEngineNetworkKindCilium))
	})

	It("ノードのインデックスから Pod の CIDR を決める", func() {
		Expect(kubernetesEnginePodCIDR(0)).To(Equal("10.244.1.0/24"))
		Expect(kubernetesEnginePodCIDR(4)).To(Equal("10.244.5.0/24"))
	})

	It("kubelet が自己ループしないよう、systemd-resolved の上流の resolv.conf を指す", func() {
		Expect(renderKubernetesEngineKubeletConfig()).To(ContainSubstring("resolvConf: /run/systemd/resolve/resolv.conf"))
	})

	It("ノード名からノードのインデックスを求める", func() {
		index, err := kubernetesEngineNodeIndex("mke-demo-node-3")
		Expect(err).NotTo(HaveOccurred())
		Expect(index).To(Equal(2))

		_, err = kubernetesEngineNodeIndex("not-a-node-name")
		Expect(err).To(HaveOccurred())
	})

	It("bridge CNI の場合、稼働中のすべてのノードについて、ノード間の Pod ルートを reconcile する", func() {
		// SSH 経由のルーティング処理を記録用の関数に差し替え、テスト終了時に元へ戻す
		origRouting := runKubernetesEngineNodeRouting
		DeferCleanup(func() { runKubernetesEngineNodeRouting = origRouting })

		type call struct {
			address string
			nodeID  string
			routes  []kubernetesEngineNodeRoute
		}
		var calls []call
		runKubernetesEngineNodeRouting = func(address, privateKeyPath, namespace, nodeID string, routes []kubernetesEngineNodeRoute) error {
			calls = append(calls, call{address: address, nodeID: nodeID, routes: routes})
			return nil
		}

		ke := api.KubernetesEngine{Metadata: api.Metadata{Name: "demo"}}
		api.SetKubernetesEngineID(&ke, "ke123")
		servers := []api.Server{
			{
				Metadata: api.Metadata{Name: "mke-demo-node-1"},
				Spec: api.ServerSpec{NetworkInterface: &[]api.NetworkInterface{
					{Networkname: "mke-demo", Address: util.StringPtr("172.16.1.10")},
				}},
				Status: &api.Status{StatusCode: db.SERVER_RUNNING},
			},
			{
				Metadata: api.Metadata{Name: "mke-demo-node-2"},
				Spec: api.ServerSpec{NetworkInterface: &[]api.NetworkInterface{
					{Networkname: "mke-demo", Address: util.StringPtr("172.16.1.11")},
				}},
				Status: &api.Status{StatusCode: db.SERVER_RUNNING},
			},
			{
				Metadata: api.Metadata{Name: "mke-demo-node-3"},
				Spec: api.ServerSpec{NetworkInterface: &[]api.NetworkInterface{
					{Networkname: "mke-demo", Address: util.StringPtr("172.16.1.12")},
				}},
				Status: &api.Status{StatusCode: db.SERVER_PENDING},
			},
		}

		// 稼働中の 2 ノードだけが対象で、PENDING の 3 つ目のノードは対象外
		Expect(reconcileKubernetesEngineNodeRoutes(ke, servers)).To(Succeed())
		Expect(calls).To(HaveLen(2))
		for _, c := range calls {
			Expect(c.routes).To(HaveLen(1))
		}
	})

	Describe("reconcileIptablesPersistenceForNode", func() {
		var (
			origReconcile func(address, privateKeyPath, namespace, nodeID string) error
			calls         []struct{ address, namespace, nodeID string }
		)
		BeforeEach(func() {
			origReconcile = runKubernetesEngineNodeIptablesReconcile
			calls = nil
		})
		AfterEach(func() { runKubernetesEngineNodeIptablesReconcile = origReconcile })

		It("Bridge ノードに対して、reconcile の関数を正しい引数で呼ぶ", func() {
			runKubernetesEngineNodeIptablesReconcile = func(address, privateKeyPath, namespace, nodeID string) error {
				calls = append(calls, struct{ address, namespace, nodeID string }{address, namespace, nodeID})
				return nil
			}

			ke := api.KubernetesEngine{Metadata: api.Metadata{Name: "demo"}}
			api.SetKubernetesEngineID(&ke, "ke123")

			Expect(reconcileIptablesPersistenceForNode(ke, "mke-demo-node-1", "172.16.1.10")).To(Succeed())
			Expect(calls).To(HaveLen(1))
			Expect(calls[0].address).To(Equal("172.16.1.10"))
			Expect(calls[0].namespace).To(Equal("mke-demo"))
			Expect(calls[0].nodeID).To(Equal("ke123-mke-demo-node-1"))
		})

		It("reconcile の関数が返したエラーを、そのまま呼び出し元に返す", func() {
			runKubernetesEngineNodeIptablesReconcile = func(address, privateKeyPath, namespace, nodeID string) error {
				return errors.New("ssh connection refused")
			}

			ke := api.KubernetesEngine{Metadata: api.Metadata{Name: "demo"}}
			api.SetKubernetesEngineID(&ke, "ke123")

			err := reconcileIptablesPersistenceForNode(ke, "mke-demo-node-1", "172.16.1.10")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("ssh connection refused"))
		})
	})
})
