package controller

import (
	"bytes"
	"log/slog"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// デフォルトロガーの出力を取得し、テスト終了時に元へ戻す。
func captureGatewayLogs() *bytes.Buffer {
	GinkgoHelper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	DeferCleanup(func() { slog.SetDefault(old) })
	return &buf
}

var _ = Describe("InternetGateway コントローラー", func() {
	var (
		database *db.Database
		ctrl     *gwController
	)

	BeforeEach(func() {
		database = newGatewayTestDatabase(GinkgoT())
		ctrl = &gwController{
			db:     database,
			marmot: &marmotd.Marmot{NodeName: "hvc", Db: database},
		}
	})

	createGateway := func(name, internalNetwork, publicIP string) api.Gateway {
		GinkgoHelper()
		gateway, err := database.CreateGateway(api.Gateway{
			ApiVersion: "v1",
			Kind:       "Gateway",
			Metadata:   api.Metadata{Name: name, NodeName: util.StringPtr("hvc")},
			Spec: api.GatewaySpec{
				BindPublicIpAddress:    publicIP,
				InternalServerName:     "server-10",
				InternalVirtualNetwork: internalNetwork,
				ServerPorts:            []string{"80/tcp"},
			},
		})
		Expect(err).NotTo(HaveOccurred())
		return gateway
	}

	getGateway := func(id string) api.Gateway {
		GinkgoHelper()
		gateway, err := database.GetGatewayById(id)
		Expect(err).NotTo(HaveOccurred())
		return gateway
	}

	Describe("buildGatewayServerSpec", func() {
		It("リソースの nodeName を VM にコピーせず、スケジューラーに配置を任せる", func() {
			server, err := ctrl.buildGatewayServerSpec(api.Gateway{
				Metadata: api.Metadata{Name: "gw", NodeName: util.StringPtr("hvc")},
				Spec: api.GatewaySpec{
					BindPublicIpAddress:    "192.168.1.10",
					InternalVirtualNetwork: "missing-net",
				},
			}, "igw-gw")
			Expect(err).NotTo(HaveOccurred())
			Expect(server.Metadata.NodeName).To(BeNil())
		})

		It("bindPublicIpAddress が空の場合はエラーを返す", func() {
			_, err := ctrl.buildGatewayServerSpec(api.Gateway{
				Spec: api.GatewaySpec{InternalVirtualNetwork: "app-net"},
			}, "igw-x")
			Expect(err).To(MatchError(ContainSubstring("bindPublicIpAddress")))
		})

		It("internalVirtualNetwork が空の場合はエラーを返す", func() {
			_, err := ctrl.buildGatewayServerSpec(api.Gateway{
				Spec: api.GatewaySpec{BindPublicIpAddress: "192.168.1.10"},
			}, "igw-x")
			Expect(err).To(MatchError(ContainSubstring("internalVirtualNetwork")))
		})

		It("ネットワーク参照に失敗した場合は警告を出し、値を未設定のままにする", func() {
			logs := captureGatewayLogs()

			server, err := ctrl.buildGatewayServerSpec(api.Gateway{
				Metadata: api.Metadata{Name: "gw"},
				Spec: api.GatewaySpec{
					BindPublicIpAddress:    "192.168.1.10",
					InternalVirtualNetwork: "missing-net",
				},
			}, "igw-gw")
			Expect(err).NotTo(HaveOccurred())

			nics := *server.Spec.NetworkInterface
			Expect(nics).To(HaveLen(2))
			Expect(nics[0].Netmasklen).To(BeNil())
			Expect(nics[1].Address).To(BeNil())
			Expect(logs.String()).To(And(
				ContainSubstring("level=WARN"),
				ContainSubstring("lookupNetworkMaskLen() failed"),
				ContainSubstring("network=host-bridge"),
				ContainSubstring("deriveGatewayInternalInterfaceAddress() failed"),
				ContainSubstring("network=missing-net"),
			))
		})
	})

	Describe("ensureGatewayServerEntry", func() {
		It("管理サーバーが存在しない場合は警告を出して新規作成し、同名サーバーは再利用する", func() {
			gateway := createGateway("ensure", "app-net", "192.168.1.11")
			gatewayID := api.GatewayID(gateway)
			Expect(ctrl.ensureGatewayManagedServerLabel(gatewayID, "stale1")).To(Succeed())
			gateway = getGateway(gatewayID)
			logs := captureGatewayLogs()

			serverID, err := ctrl.ensureGatewayServerEntry(gateway)
			Expect(err).NotTo(HaveOccurred())
			Expect(serverID).NotTo(BeEmpty())
			Expect(serverID).NotTo(Equal("stale1"))
			Expect(logs.String()).To(And(
				ContainSubstring("level=WARN"),
				ContainSubstring("GetServerById() failed for managed server"),
				ContainSubstring("serverId=stale1"),
			))
			// ErrNotFound は通常の流れなのでログに出さない。
			Expect(logs.String()).NotTo(ContainSubstring("findServerByName() failed"))

			again, err := ctrl.ensureGatewayServerEntry(gateway)
			Expect(err).NotTo(HaveOccurred())
			Expect(again).To(Equal(serverID))
		})
	})

	Describe("clearGatewayConfiguringSince", func() {
		It("構成開始時刻ラベルを消去し、ログを出力しない", func() {
			gateway := createGateway("clear", "app-net", "192.168.1.12")
			gatewayID := api.GatewayID(gateway)
			Expect(ctrl.updateGatewayLabels(gatewayID, func(labels map[string]interface{}) {
				db.SetGatewayConfiguringSince(labels, time.Now())
			})).To(Succeed())
			_, hasSince := gatewayConfiguringSince(getGateway(gatewayID))
			Expect(hasSince).To(BeTrue())
			logs := captureGatewayLogs()

			ctrl.clearGatewayConfiguringSince(gatewayID)

			_, hasSince = gatewayConfiguringSince(getGateway(gatewayID))
			Expect(hasSince).To(BeFalse())
			Expect(logs.String()).To(BeEmpty())
		})

		It("ラベル更新に失敗した場合は警告ログを出力する", func() {
			logs := captureGatewayLogs()

			ctrl.clearGatewayConfiguringSince("nope1")

			Expect(logs.String()).To(And(
				ContainSubstring("level=WARN"),
				ContainSubstring("failed to clear configuring-since label"),
				ContainSubstring("gatewayId=nope1"),
			))
		})
	})
})
