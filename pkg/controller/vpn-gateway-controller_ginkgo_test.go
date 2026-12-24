package controller

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// デフォルトロガーの出力を取得し、テスト終了時に元へ戻す。
func captureVpnGatewayLogs() *bytes.Buffer {
	GinkgoHelper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	DeferCleanup(func() { slog.SetDefault(old) })
	return &buf
}

var _ = Describe("VpnGateway コントローラー", func() {
	var (
		database *db.Database
		ctrl     *vpnController
	)

	BeforeEach(func() {
		database = newGatewayTestDatabase(GinkgoT())
		ctrl = &vpnController{
			db:     database,
			marmot: &marmotd.Marmot{NodeName: "hvc", Db: database},
		}
	})

	createVpnGateway := func(name, internalNetwork, publicIP string) api.VpnGateway {
		GinkgoHelper()
		vpnGateway, err := database.CreateVpnGateway(api.VpnGateway{
			ApiVersion: "v1",
			Kind:       "VpnGateway",
			Metadata:   api.Metadata{Name: name, NodeName: util.StringPtr("hvc")},
			Spec: api.VpnGatewaySpec{
				BindPublicIpAddress:    publicIP,
				InternalVirtualNetwork: internalNetwork,
			},
		})
		Expect(err).NotTo(HaveOccurred())
		return vpnGateway
	}

	getVpnGateway := func(id string) api.VpnGateway {
		GinkgoHelper()
		vpnGateway, err := database.GetVpnGatewayById(id)
		Expect(err).NotTo(HaveOccurred())
		return vpnGateway
	}

	Describe("buildVpnGatewayServerSpec", func() {
		It("bindPublicIpAddress が空の場合はエラーを返す", func() {
			_, err := ctrl.buildVpnGatewayServerSpec(api.VpnGateway{
				Spec: api.VpnGatewaySpec{InternalVirtualNetwork: "app-net"},
			}, "vgw-x")
			Expect(err).To(MatchError(ContainSubstring("bindPublicIpAddress")))
		})

		It("internalVirtualNetwork が空の場合はエラーを返す", func() {
			_, err := ctrl.buildVpnGatewayServerSpec(api.VpnGateway{
				Spec: api.VpnGatewaySpec{BindPublicIpAddress: "192.168.1.10"},
			}, "vgw-x")
			Expect(err).To(MatchError(ContainSubstring("internalVirtualNetwork")))
		})

		It("リソースの nodeName を VM にコピーせず、スケジューラーに配置を任せる", func() {
			server, err := ctrl.buildVpnGatewayServerSpec(api.VpnGateway{
				Metadata: api.Metadata{Name: "vpn", NodeName: util.StringPtr("hvc")},
				Spec: api.VpnGatewaySpec{
					BindPublicIpAddress:    "192.168.1.10",
					InternalVirtualNetwork: "missing-net",
				},
			}, "vgw-vpn")
			Expect(err).NotTo(HaveOccurred())
			Expect(server.Metadata.NodeName).To(BeNil())
		})

		It("ネットワーク参照に失敗した場合は警告を出し、値を未設定のままにする", func() {
			logs := captureVpnGatewayLogs()

			server, err := ctrl.buildVpnGatewayServerSpec(api.VpnGateway{
				Metadata: api.Metadata{Name: "vpn"},
				Spec: api.VpnGatewaySpec{
					BindPublicIpAddress:    "192.168.1.10",
					InternalVirtualNetwork: "missing-net",
				},
			}, "vgw-vpn")
			Expect(err).NotTo(HaveOccurred())

			nics := *server.Spec.NetworkInterface
			Expect(nics).To(HaveLen(2))
			Expect(nics[0].Netmasklen).To(BeNil())
			Expect(nics[0].Routes).To(BeNil())
			Expect(nics[1].Address).To(BeNil())
			Expect(logs.String()).To(And(
				ContainSubstring("level=WARN"),
				ContainSubstring("lookupNetworkMaskLen() failed"),
				ContainSubstring("lookupNetworkGateway() failed"),
				ContainSubstring("network=host-bridge"),
				ContainSubstring("deriveGatewayInternalInterfaceAddress() failed"),
				ContainSubstring("network=missing-net"),
			))
		})

		It("routes を明示した場合はゲートウェイ参照を行わず、その警告も出さない", func() {
			logs := captureVpnGatewayLogs()
			routes := []api.Route{{To: util.StringPtr("10.0.0.0/8"), Via: util.StringPtr("192.168.1.1")}}

			server, err := ctrl.buildVpnGatewayServerSpec(api.VpnGateway{
				Metadata: api.Metadata{Name: "vpn"},
				Spec: api.VpnGatewaySpec{
					BindPublicIpAddress:    "192.168.1.10",
					InternalVirtualNetwork: "missing-net",
					Routes:                 &routes,
				},
			}, "vgw-vpn")
			Expect(err).NotTo(HaveOccurred())

			Expect(*(*server.Spec.NetworkInterface)[0].Routes).To(Equal(routes))
			Expect(logs.String()).NotTo(ContainSubstring("lookupNetworkGateway() failed"))
		})
	})

	Describe("ensureVpnGatewayServerEntry", func() {
		It("管理サーバーが存在しない場合は警告を出して新規作成し、同名サーバーは再利用する", func() {
			vpnGateway := createVpnGateway("ensure", "app-net", "192.168.1.11")
			vpnGatewayID := api.VpnGatewayID(vpnGateway)
			Expect(ctrl.ensureVpnGatewayManagedServerLabel(vpnGatewayID, "stale1")).To(Succeed())
			vpnGateway = getVpnGateway(vpnGatewayID)
			logs := captureVpnGatewayLogs()

			serverID, err := ctrl.ensureVpnGatewayServerEntry(vpnGateway)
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

			again, err := ctrl.ensureVpnGatewayServerEntry(vpnGateway)
			Expect(err).NotTo(HaveOccurred())
			Expect(again).To(Equal(serverID))
		})
	})

	Describe("handleVpnGatewayConfigFailure", func() {
		applyErr := errors.New("ansible exited 2")

		It("上限に達するまで Configuring に留め、上限到達で Failed にする", func() {
			vpnGateway := createVpnGateway("retry", "app-net", "192.168.1.12")
			vpnGatewayID := api.VpnGatewayID(vpnGateway)

			ctrl.handleVpnGatewayConfigFailure(vpnGatewayID, applyErr)
			afterFirst := getVpnGateway(vpnGatewayID)
			Expect(afterFirst.Status.StatusCode).To(Equal(db.VPN_GATEWAY_CONFIGURING))
			Expect(afterFirst.Status.Message).NotTo(BeNil())
			Expect(*afterFirst.Status.Message).To(ContainSubstring(fmt.Sprintf("(1/%d)", vpnGatewayAnsibleMaxRetryCount)))

			for i := 1; i < vpnGatewayAnsibleMaxRetryCount; i++ {
				ctrl.handleVpnGatewayConfigFailure(vpnGatewayID, applyErr)
			}
			Expect(getVpnGateway(vpnGatewayID).Status.StatusCode).To(Equal(db.VPN_GATEWAY_FAILED))
		})

		It("エラーが nil の場合は何もしない", func() {
			vpnGateway := createVpnGateway("noop", "app-net", "192.168.1.13")
			vpnGatewayID := api.VpnGatewayID(vpnGateway)

			ctrl.handleVpnGatewayConfigFailure(vpnGatewayID, nil)

			Expect(getVpnGateway(vpnGatewayID).Status.StatusCode).To(Equal(db.VPN_GATEWAY_PENDING))
		})

		It("対象の VpnGateway が存在しない場合は ERROR ログを出力する", func() {
			logs := captureVpnGatewayLogs()

			ctrl.handleVpnGatewayConfigFailure("nope1", applyErr)

			Expect(logs.String()).To(And(
				ContainSubstring("level=ERROR"),
				ContainSubstring("status update failed"),
				ContainSubstring("resource=vpn-gateway"),
				ContainSubstring("id=nope1"),
			))
		})
	})
})
