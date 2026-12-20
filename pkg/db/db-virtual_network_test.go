package db_test

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

var _ = Describe("Networks", Ordered, func() {
	var port string = "16379"
	var url string = fmt.Sprintf("http://127.0.0.1:%s", port)
	var containerID string

	BeforeAll(func(ctx SpecContext) {
		// Dockerコンテナを起動
		cmd := exec.Command("docker", "run", "-d", "--rm", "-p", fmt.Sprintf("%s:2379", port), "ghcr.io/takara9/etcd:3.6.5")
		output, err := cmd.CombinedOutput()
		if err != nil {
			Fail(fmt.Sprintf("Failed to start container: %s, %v", string(output), err))
		}
		containerID = string(output[:12]) // 最初の12文字をIDとして取得
		fmt.Printf("Container started with ID: %s\n", containerID)

		time.Sleep(10 * time.Second) // コンテナが起動するまで待機
	}, NodeTimeout(20*time.Second))

	AfterAll(func(ctx SpecContext) {
		// Dockerコンテナを停止・削除
		fmt.Println("STOPPING CONTAINER:", containerID)
		cmd := exec.Command("docker", "stop", containerID)
		_, err := cmd.CombinedOutput()
		if err != nil {
			fmt.Printf("Failed to stop container: %v\n", err)
		}
	}, NodeTimeout(20*time.Second))

	Describe("ネットワーク管理テスト", func() {
		var v *db.Database
		var netSpec api.VirtualNetwork
		var nets []api.VirtualNetwork
		Context("基本アクセス", func() {
			var err error
			It("データベース接続の生成", func() {
				v, err = db.NewDatabase(url)
				Expect(err).NotTo(HaveOccurred())
			})

			It("ネットワークの作成 #1", func() {
				net := &api.VirtualNetwork{
					Metadata: api.Metadata{
						Name: "net01",
					},
					Spec: api.VirtualNetworkSpec{
						BridgeName: util.StringPtr("br01"),
						DhcpEndAddress:   util.StringPtr("192.168.122.0"),
						DhcpStartAddress: util.StringPtr("192.168.122.254"),
						MacAddress:       util.StringPtr("52:54:00:6b:3c:58"),
						ForwardMode:      util.StringPtr("NAT"),
					},
				}
				netSpec, err = v.CreateVirtualNetwork(*net)
				Expect(err).NotTo(HaveOccurred())
				fmt.Println("Created network with ID:", api.VirtualNetworkID(netSpec))
			})

			It("Keyからネットワーク情報を取得", func() {
				GinkgoWriter.Printf("ネットワークID: %s\n", api.VirtualNetworkID(netSpec))
				net, err := v.GetVirtualNetworkById(api.VirtualNetworkID(netSpec))
				Expect(err).NotTo(HaveOccurred())
				bytes, err := json.MarshalIndent(net, "", "  ")
				Expect(err).NotTo(HaveOccurred())
				fmt.Println(string(bytes))
			})

			It("ネットワークの状態更新 #1", func() {
				net := api.VirtualNetwork{
					Status: &api.Status{
						StatusCode: db.NETWORK_ACTIVE,
						Status:     util.StringPtr(db.NetworkStatus[db.NETWORK_ACTIVE]),
					},
				}
				err = v.UpdateVirtualNetworkById(api.VirtualNetworkID(netSpec), net)
				Expect(err).NotTo(HaveOccurred())
			})

			It("UpdateVirtualNetworkStatusWithMessage は ACTIVE 遷移時に status.message をクリアする", func() {
				if v == nil {
					var createErr error
					v, createErr = db.NewDatabase(url)
					Expect(createErr).NotTo(HaveOccurred())
				}

				if strings.TrimSpace(api.VirtualNetworkID(netSpec)) == "" {
					net := &api.VirtualNetwork{
						Metadata: api.Metadata{
							Name: "net-status-reset",
						},
						Spec: api.VirtualNetworkSpec{
							BridgeName:       util.StringPtr("br-status-reset"),
							DhcpEndAddress:   util.StringPtr("192.168.123.254"),
							DhcpStartAddress: util.StringPtr("192.168.123.10"),
							MacAddress:       util.StringPtr("52:54:00:6b:3c:59"),
							ForwardMode:      util.StringPtr("NAT"),
						},
					}
					created, createErr := v.CreateVirtualNetwork(*net)
					Expect(createErr).NotTo(HaveOccurred())
					netSpec = created
				}

				id := api.VirtualNetworkID(netSpec)

				v.UpdateVirtualNetworkStatusWithMessage(id, db.NETWORK_PROVISIONING, "provisioning:in-progress")
				provisioning, getErr := v.GetVirtualNetworkById(id)
				Expect(getErr).NotTo(HaveOccurred())
				Expect(provisioning.Status).NotTo(BeNil())
				Expect(provisioning.Status.Message).NotTo(BeNil())
				Expect(*provisioning.Status.Message).To(Equal("provisioning:in-progress"))

				v.UpdateVirtualNetworkStatusWithMessage(id, db.NETWORK_ACTIVE, "")
				active, getErr := v.GetVirtualNetworkById(id)
				Expect(getErr).NotTo(HaveOccurred())
				Expect(active.Status).NotTo(BeNil())
				Expect(active.Status.StatusCode).To(Equal(db.NETWORK_ACTIVE))
				Expect(active.Status.Message).To(BeNil())
			})

			It("Keyからネットワーク情報を取得", func() {
				net, err := v.GetVirtualNetworkById(api.VirtualNetworkID(netSpec))
				Expect(err).NotTo(HaveOccurred())
				jsonData, err := json.MarshalIndent(net, "", "  ")
				Expect(err).NotTo(HaveOccurred())
				fmt.Println(string(jsonData))
				Expect(net.Status.StatusCode).To(Equal(db.NETWORK_ACTIVE))
			})

			It("ネットワークの作成 #2", func() {
				net := &api.VirtualNetwork{
					Metadata: api.Metadata{
						Name: "net02",
					},
					Spec: api.VirtualNetworkSpec{
						BridgeName: util.StringPtr("br01"),
						DhcpEndAddress:   util.StringPtr("192.168.122.0"),
						DhcpStartAddress: util.StringPtr("192.168.122.254"),
						MacAddress:       util.StringPtr("52:54:00:6b:3c:58"),
						ForwardMode:      util.StringPtr("NAT"),
					},
				}
				netSpec, err := v.CreateVirtualNetwork(*net)
				Expect(err).NotTo(HaveOccurred())
				fmt.Println("Created network with ID:", api.VirtualNetworkID(netSpec))
			})

			It("ネットワークの作成 #3", func() {
				net := &api.VirtualNetwork{
					Metadata: api.Metadata{
						Name: "net03",
					},
					Spec: api.VirtualNetworkSpec{
						BridgeName: util.StringPtr("br01"),
						DhcpEndAddress:   util.StringPtr("192.168.122.0"),
						DhcpStartAddress: util.StringPtr("192.168.122.254"),
						MacAddress:       util.StringPtr("52:54:00:6b:3c:58"),
						ForwardMode:      util.StringPtr("NAT"),
					},
				}
				netSpec, err := v.CreateVirtualNetwork(*net)
				Expect(err).NotTo(HaveOccurred())
				fmt.Println("Created network with ID:", api.VirtualNetworkID(netSpec))
			})

			It("ネットワークの一覧取得", func() {
				nets, err = v.GetVirtualNetworks()
				Expect(err).NotTo(HaveOccurred())
				Expect(len(nets)).To(Equal(3))
				fmt.Println("ネットワーク一覧:")
				for _, net := range nets {
					jsonData, err := json.MarshalIndent(net, "", "  ")
					Expect(err).NotTo(HaveOccurred())
					fmt.Println(string(jsonData))
				}
			})

			It("ネットワークの削除", func() {
				err = v.DeleteVirtualNetworkById(api.VirtualNetworkID(nets[0]))
				Expect(err).NotTo(HaveOccurred())
			})

			It("ネットワークの一覧取得", func() {
				nets, err = v.GetVirtualNetworks()
				Expect(err).NotTo(HaveOccurred())
				Expect(len(nets)).To(Equal(2))
				fmt.Println("ネットワーク一覧:")
				for _, net := range nets {
					jsonData, err := json.MarshalIndent(net, "", "  ")
					Expect(err).NotTo(HaveOccurred())
					fmt.Println(string(jsonData))
				}
			})

			It("UpdateVirtualNetworkStatusIfCode は、期待する状態のときだけ更新する", func() {
				created, err := v.CreateVirtualNetwork(api.VirtualNetwork{
					Metadata: api.Metadata{Name: "net-ifcode"},
					Spec: api.VirtualNetworkSpec{
						BridgeName:       util.StringPtr("br-ifcode"),
						DhcpEndAddress:   util.StringPtr("192.168.124.254"),
						DhcpStartAddress: util.StringPtr("192.168.124.2"),
						MacAddress:       util.StringPtr("52:54:00:6b:3c:59"),
						ForwardMode:      util.StringPtr("NAT"),
					},
				})
				Expect(err).NotTo(HaveOccurred())
				id := api.VirtualNetworkID(created)
				v.UpdateVirtualNetworkStatus(id, db.NETWORK_ACTIVE)

				applied, err := v.UpdateVirtualNetworkStatusIfCode(id, db.NETWORK_ACTIVE, db.NETWORK_UNKNOWN, "no contact")
				Expect(err).NotTo(HaveOccurred())
				Expect(applied).To(BeTrue())
				got, err := v.GetVirtualNetworkById(id)
				Expect(err).NotTo(HaveOccurred())
				Expect(got.Status.StatusCode).To(Equal(db.NETWORK_UNKNOWN))
				Expect(*got.Status.Status).To(Equal("UNKNOWN"))
				Expect(*got.Status.Message).To(Equal("no contact"))

				applied, err = v.UpdateVirtualNetworkStatusIfCode(id, db.NETWORK_ACTIVE, db.NETWORK_ERROR, "must not apply")
				Expect(err).NotTo(HaveOccurred())
				Expect(applied).To(BeFalse())
				got, err = v.GetVirtualNetworkById(id)
				Expect(err).NotTo(HaveOccurred())
				Expect(got.Status.StatusCode).To(Equal(db.NETWORK_UNKNOWN))

				By("ACTIVE に戻すと、メッセージが消える")
				applied, err = v.UpdateVirtualNetworkStatusIfCode(id, db.NETWORK_UNKNOWN, db.NETWORK_ACTIVE, "")
				Expect(err).NotTo(HaveOccurred())
				Expect(applied).To(BeTrue())
				got, err = v.GetVirtualNetworkById(id)
				Expect(err).NotTo(HaveOccurred())
				Expect(got.Status.StatusCode).To(Equal(db.NETWORK_ACTIVE))
				Expect(got.Status.Message).To(BeNil())
			})

			It("UpdateVirtualNetworkUnless と SetDeleteTimestampVirtualNetworkUnless は、拒否された場合に更新しない", func() {
				created, err := v.CreateVirtualNetwork(api.VirtualNetwork{
					Metadata: api.Metadata{Name: "net-unless"},
					Spec: api.VirtualNetworkSpec{
						BridgeName:       util.StringPtr("br-unless"),
						DhcpEndAddress:   util.StringPtr("192.168.125.254"),
						DhcpStartAddress: util.StringPtr("192.168.125.2"),
						MacAddress:       util.StringPtr("52:54:00:6b:3c:5a"),
						ForwardMode:      util.StringPtr("NAT"),
					},
				})
				Expect(err).NotTo(HaveOccurred())
				id := api.VirtualNetworkID(created)
				rejectUnknown := func(n api.VirtualNetwork) (bool, error) {
					return n.Status != nil && n.Status.StatusCode == db.NETWORK_UNKNOWN, nil
				}
				patch := api.VirtualNetwork{Spec: api.VirtualNetworkSpec{BridgeName: util.StringPtr("br-patched")}}

				By("UNKNOWN のときは、更新も削除タイムスタンプのセットも拒否する")
				v.UpdateVirtualNetworkStatus(id, db.NETWORK_UNKNOWN)
				applied, err := v.UpdateVirtualNetworkUnless(id, patch, rejectUnknown)
				Expect(err).NotTo(HaveOccurred())
				Expect(applied).To(BeFalse())
				applied, err = v.SetDeleteTimestampVirtualNetworkUnless(id, rejectUnknown)
				Expect(err).NotTo(HaveOccurred())
				Expect(applied).To(BeFalse())
				got, err := v.GetVirtualNetworkById(id)
				Expect(err).NotTo(HaveOccurred())
				Expect(*got.Spec.BridgeName).To(Equal("br-unless"))
				Expect(got.Status.DeletionTimeStamp).To(BeNil())

				By("UNKNOWN 以外のときは、更新する")
				v.UpdateVirtualNetworkStatus(id, db.NETWORK_ACTIVE)
				applied, err = v.UpdateVirtualNetworkUnless(id, patch, rejectUnknown)
				Expect(err).NotTo(HaveOccurred())
				Expect(applied).To(BeTrue())
				applied, err = v.SetDeleteTimestampVirtualNetworkUnless(id, rejectUnknown)
				Expect(err).NotTo(HaveOccurred())
				Expect(applied).To(BeTrue())
				got, err = v.GetVirtualNetworkById(id)
				Expect(err).NotTo(HaveOccurred())
				Expect(*got.Spec.BridgeName).To(Equal("br-patched"))
				Expect(got.Status.DeletionTimeStamp).NotTo(BeNil())
			})
		})
	})
})
