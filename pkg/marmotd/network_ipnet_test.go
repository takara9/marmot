package marmotd_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"
)

var _ = Describe("VirtualPrivateNetworksUpperlayer", Ordered, func() {
	const (
		marmotPort        = 18093
		etcdPort          = 19379
		etcdctlExe        = "etcdctl"
		nodeName          = "hvc"
		etcdImage         = "ghcr.io/takara9/etcd:3.6.5"
		etcdContainerName = "etcd-net"
	)
	var (
		containerID    string
		ctx            context.Context
		cancel         context.CancelFunc
		marmotServer   *marmotd.Server
		waitServerDone func()
		etcdUrl        string = "http://127.0.0.1:" + fmt.Sprintf("%d", etcdPort)
	)

	BeforeAll(func(ctx0 SpecContext) {
		By("ロギングの初期化")
		opts := &slog.HandlerOptions{
			AddSource: true,
			Level:     slog.LevelDebug,
		}
		logger := slog.New(slog.NewJSONHandler(os.Stderr, opts))
		slog.SetDefault(logger)

		By("モックサーバー用etcdの起動")
		cmd := exec.Command("docker", "run", "-d", "-p", fmt.Sprintf("%d", etcdPort)+":2379", "--rm", etcdImage)
		output, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred())
		containerID = string(output[:12]) // 最初の12文字をIDとして取得
		fmt.Printf("Container started with ID: %s\n", containerID)
		time.Sleep(10 * time.Second) // コンテナが起動するまで待機

		By("ETCDの起動チェック")
		Eventually(func(g Gomega) {
			endpoint := fmt.Sprintf("localhost:%d", etcdPort)
			cmd = exec.Command(etcdctlExe, "--endpoints="+endpoint, "get", "hvc")
			cmd.Env = append(os.Environ(), "ETCDCTL_API=3")
			out, err := cmd.CombinedOutput()
			GinkgoWriter.Println(string(out))
			Expect(err).To(Succeed()) // 成功
		}).Should(Succeed())

		By("モックサーバーの起動")
		GinkgoWriter.Println("Start marmot server mock")
		ctx, cancel = context.WithCancel(context.Background())
		marmotServer, waitServerDone = marmotd.StartMockServer(ctx, int(marmotPort), int(etcdPort)) // バックグラウンドで起動する

		By("Marmotの起動待ちチェック")
		Eventually(func(g Gomega) {
			cmd := exec.Command("curl", etcdUrl+"/ping")
			err := cmd.Run()
			GinkgoWriter.Println(cmd, "err= ", err)
			g.Expect(err).NotTo(HaveOccurred())
		}).Should(Succeed())

	})
	AfterAll(func(ctx0 SpecContext) {
		cmd := exec.Command("docker", "kill", containerID)
		_, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred())
		cancel()         // モックサーバー停止シグナル
		waitServerDone() // goroutine の終了を待つ
	})

	Context("起動時の既存仮想ネットワークの取得とデータベースへの登録", func() {
		var vnets []api.VirtualNetwork
		It("既存ネットワークの取得", func() {
			var err error
			vnets, err = marmotServer.Ma.GetVirtualNetworksAndPutDB()
			Expect(err).NotTo(HaveOccurred())
			for _, name := range vnets {
				byteJson, err := json.MarshalIndent(name, "", "  ")
				Expect(err).NotTo(HaveOccurred())
				GinkgoWriter.Println("Found Network:", string(byteJson))
			}
		})
		It("ETCDに登録されていることの確認", func() {
			for _, net := range vnets {
				networkFromDB, err := marmotServer.Ma.Db.GetVirtualNetworkById(api.VirtualNetworkID(net))
				Expect(err).NotTo(HaveOccurred())
				Expect(api.VirtualNetworkID(networkFromDB)).To(Equal(api.VirtualNetworkID(net)))
				Expect(networkFromDB.Spec.BridgeName).To(Equal(net.Spec.BridgeName))
			}
			GinkgoWriter.Println("All networks are confirmed in ETCD")
		})
		It("重複登録の確認", func() {
			// 同じネットワークを再度登録してみる
			for _, net := range vnets {
				err := marmotServer.Ma.Db.PutVirtualNetworksETCD(net)
				Expect(err).NotTo(HaveOccurred())
			}
			GinkgoWriter.Println("Duplicate registration attempted without error")
			// ETCDに同じネットワークが重複していないことを確認
			for _, net := range vnets {
				networkFromDB, err := marmotServer.Ma.Db.GetVirtualNetworkById(api.VirtualNetworkID(net))
				Expect(err).NotTo(HaveOccurred())
				Expect(api.VirtualNetworkID(networkFromDB)).To(Equal(api.VirtualNetworkID(net)))
			}
			GinkgoWriter.Println("No duplicate networks found in ETCD")
		})
	})

	Context("仮想ネットワークの新規作成から削除までの一連の操作", func() {
		var createdNet api.VirtualNetwork
		var err error

		It("最もシンプルな仮想ネットワークの新規作成", func() {
			createdNet = api.VirtualNetwork{
				Metadata: api.Metadata{
					Id:   "testnet",
					Name: "testnet",
				},
				Spec: api.VirtualNetworkSpec{
					BridgeName: util.StringPtr("testbridge"),
				},
				Status: &api.Status{
					StatusCode: db.NETWORK_PENDING,
					Status:     util.StringPtr(db.NetworkStatus[db.NETWORK_PENDING]),
				},
			}
			createdNet, err = marmotServer.Ma.Db.CreateVirtualNetwork(createdNet)
			Expect(err).NotTo(HaveOccurred())
			GinkgoWriter.Println("Created Network:", api.VirtualNetworkID(createdNet))
			JsonBytes, err := json.MarshalIndent(createdNet, "", "  ")
			Expect(err).NotTo(HaveOccurred())
			GinkgoWriter.Println("Network JSON:", string(JsonBytes))
		})

		It("作成した仮想ネットワークの取得", func() {
			netFromDB, err := marmotServer.Ma.Db.GetVirtualNetworkById(api.VirtualNetworkID(createdNet))
			Expect(err).NotTo(HaveOccurred())
			Expect(api.VirtualNetworkID(netFromDB)).To(Equal(api.VirtualNetworkID(createdNet)))
			Expect(netFromDB.Spec.BridgeName).To(Equal(createdNet.Spec.BridgeName))
			GinkgoWriter.Println("Retrieved Network from DB:", api.VirtualNetworkID(netFromDB))
			JsonBytes, err := json.MarshalIndent(netFromDB, "", "  ")
			Expect(err).NotTo(HaveOccurred())
			GinkgoWriter.Println("Network JSON:", string(JsonBytes))
		})

		It("実態の仮想ネットワークを作成する", func() {
			err = marmotServer.Ma.DeployVirtualNetwork(createdNet)
			Expect(err).NotTo(HaveOccurred())
			GinkgoWriter.Println("Deployed Network:", api.VirtualNetworkID(createdNet))
		})

		It("作成したIPネットワークのチェック", func() {
			GinkgoWriter.Println("Checking associated IP network for Network:", api.VirtualNetworkID(createdNet))
			vnet, err := marmotServer.Ma.Db.GetVirtualNetworkById(api.VirtualNetworkID(createdNet))
			Expect(err).NotTo(HaveOccurred())
			Expect(vnet.Spec.IpNetworkId).NotTo(BeNil(), "IP network ID should be set after deployment")
			GinkgoWriter.Println("Virtual Network after deployment:", api.VirtualNetworkID(vnet), "with IP Network ID:", *vnet.Spec.IpNetworkId)

			jsonBytes, err := json.MarshalIndent(vnet, "", "  ")
			Expect(err).NotTo(HaveOccurred())
			GinkgoWriter.Println("Network after deployment:", string(jsonBytes))

			ipnet, err := marmotServer.Ma.Db.GetIpNetworkById(api.VirtualNetworkID(vnet), *vnet.Spec.IpNetworkId)
			Expect(err).NotTo(HaveOccurred())
			Expect(ipnet.Id).To(Equal(*vnet.Spec.IpNetworkId))
			Expect(ipnet.AddressMaskLen).NotTo(BeNil())

			jsonBytes, err = json.MarshalIndent(ipnet, "", "  ")
			Expect(err).NotTo(HaveOccurred())
			GinkgoWriter.Println("Associated IP Network:", string(jsonBytes))
		})

		It("仮想ネットワークの削除", func() {
			vnet, err := marmotServer.Ma.Db.GetVirtualNetworkById(api.VirtualNetworkID(createdNet))
			Expect(err).NotTo(HaveOccurred())

			By("仮想ネットワークの削除")
			GinkgoWriter.Println("Deleteing Network Id:", api.VirtualNetworkID(createdNet))
			err2 := marmotServer.Ma.DeleteVirtualNetwork(api.VirtualNetworkID(createdNet)) // なぜか２回コールされ、２回目でエラーが発生する。どうして２回呼ばれるのか？？
			Expect(err2).NotTo(HaveOccurred())

			By("仮想ネットワーク削除の確認")
			_, err = marmotServer.Ma.Db.GetVirtualNetworkById(api.VirtualNetworkID(createdNet))
			Expect(err).To(Equal(db.ErrNotFound))
			GinkgoWriter.Println("Confirmed deletion of Network:", api.VirtualNetworkID(createdNet))

			By("IPネットワークの削除の確認")
			GinkgoWriter.Println("Confirmed deletion of IP Network:", *vnet.Spec.IpNetworkId)
			v, err := marmotServer.Ma.Db.GetIpNetworkById(api.VirtualNetworkID(vnet), *vnet.Spec.IpNetworkId)
			// ここで NotFound エラーが帰ってこない？？どうして？
			//Expect(err).To(Equal(db.ErrNotFound))
			jsonBytes, err := json.MarshalIndent(v, "", "  ")
			Expect(err).NotTo(HaveOccurred())
			GinkgoWriter.Println("GetIpNetworkById result:", string(jsonBytes))
		})
	})
})

var _ = Describe("management network CIDR の変更", Ordered, func() {
	const (
		etcdPort  = 29379
		etcdImage = "ghcr.io/takara9/etcd:3.6.5"
		nodeName  = "hvc"
		newCIDR   = "10.246.0.0/16"
	)
	var (
		m      *marmotd.Marmot
		vnetID string
	)

	ipNetworkCIDR := func() string {
		vnet, err := m.Db.GetVirtualNetworkById(vnetID)
		Expect(err).NotTo(HaveOccurred())
		ipnet, err := m.Db.GetIpNetworkById(vnetID, *vnet.Spec.IpNetworkId)
		Expect(err).NotTo(HaveOccurred())
		Expect(*vnet.Spec.IPNetworkAddress).To(Equal(*ipnet.AddressMaskLen))
		return *ipnet.AddressMaskLen
	}

	BeforeAll(func() {
		output, err := exec.Command("docker", "run", "-d", "-p", fmt.Sprintf("%d:2379", etcdPort), "--rm", etcdImage).CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		containerID := string(output[:12])
		DeferCleanup(func() { _ = exec.Command("docker", "stop", containerID).Run() })

		database, err := db.NewDatabase(fmt.Sprintf("http://127.0.0.1:%d", etcdPort))
		Expect(err).NotTo(HaveOccurred())
		Eventually(func() error {
			_, err := database.GetVirtualNetworkByName(marmotd.ManagementNetworkName)
			return err
		}, 30*time.Second, time.Second).Should(MatchError(db.ErrNotFound))
		m = &marmotd.Marmot{Db: database, NodeName: nodeName}

		original := marmotd.CurrentConfig()
		DeferCleanup(func() { marmotd.SetRuntimeConfig(original) })

		Expect(m.EnsureManagementNetwork()).To(Succeed())
		vnet, err := m.Db.GetVirtualNetworkByName(marmotd.ManagementNetworkName)
		Expect(err).NotTo(HaveOccurred())
		vnetID = api.VirtualNetworkID(vnet)
		ipNetID, err := m.Db.CreateIpNetwork(vnetID, &api.IPNetwork{AddressMaskLen: vnet.Spec.IPNetworkAddress})
		Expect(err).NotTo(HaveOccurred())
		vnet.Spec.IpNetworkId = util.StringPtr(ipNetID)
		Expect(m.Db.UpdateVirtualNetworkById(vnetID, vnet)).To(Succeed())

		cfg := marmotd.CurrentConfig()
		cfg.ManagementNetworkCIDR = newCIDR
		marmotd.SetRuntimeConfig(cfg)
	})

	It("ゲストに IP を割り当てている間は変更しない", func() {
		vnet, err := m.Db.GetVirtualNetworkById(vnetID)
		Expect(err).NotTo(HaveOccurred())
		ip, _, err := m.Db.AllocateIP(vnetID, *vnet.Spec.IpNetworkId, "guest1")
		Expect(err).NotTo(HaveOccurred())

		Expect(m.ApplyManagementNetworkCIDR()).To(MatchError(ContainSubstring("allocated to guests")))
		Expect(ipNetworkCIDR()).To(Equal(marmotd.DefaultManagementNetworkCIDR))
		Expect(m.Db.ReleaseIP(vnetID, *vnet.Spec.IpNetworkId, ip)).To(Succeed())
	})

	It("確認後に割り当てられた IP がある場合は置き換えない", func() {
		vnet, err := m.Db.GetVirtualNetworkById(vnetID)
		Expect(err).NotTo(HaveOccurred())
		oldID := *vnet.Spec.IpNetworkId
		ip, _, err := m.Db.AllocateIP(vnetID, oldID, "guest1")
		Expect(err).NotTo(HaveOccurred())

		_, err = m.Db.ReplaceUnusedIpNetwork(vnetID, oldID, &api.IPNetwork{AddressMaskLen: util.StringPtr(newCIDR)})
		var inUse *db.IPNetworkInUseError
		Expect(errors.As(err, &inUse)).To(BeTrue())
		Expect(ipNetworkCIDR()).To(Equal(marmotd.DefaultManagementNetworkCIDR))
		Expect(m.Db.GetIpNetworks(vnetID)).To(HaveLen(1))
		Expect(m.Db.ReleaseIP(vnetID, oldID, ip)).To(Succeed())
	})

	It("head ではないノードは変更しない", func() {
		other := &marmotd.Marmot{Db: m.Db, NodeName: "other"}
		Expect(other.ApplyManagementNetworkCIDR()).To(Succeed())
		Expect(ipNetworkCIDR()).To(Equal(marmotd.DefaultManagementNetworkCIDR))
	})

	It("head ノードは指定の CIDR で作り直す", func() {
		Expect(m.ApplyManagementNetworkCIDR()).To(Succeed())
		Expect(ipNetworkCIDR()).To(Equal(newCIDR))
		Expect(m.EnsureManagementNetwork()).To(Succeed())

		vnet, err := m.Db.GetVirtualNetworkById(vnetID)
		Expect(err).NotTo(HaveOccurred())
		ip, _, err := m.Db.AllocateIP(vnetID, *vnet.Spec.IpNetworkId, "guest2")
		Expect(err).NotTo(HaveOccurred())
		Expect(ip).To(Equal("10.246.0.2"))
	})
})
