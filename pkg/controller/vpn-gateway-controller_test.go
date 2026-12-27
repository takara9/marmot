package controller

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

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

	// createNetworks は、IPAM を持つ host-bridge と、内部ネットワーク app-net を作成する。
	createNetworks := func() {
		GinkgoHelper()
		hostBridge, err := database.CreateVirtualNetwork(api.VirtualNetwork{
			ApiVersion: "v1",
			Kind:       "VirtualNetwork",
			Metadata:   api.Metadata{Name: "host-bridge"},
			Spec: api.VirtualNetworkSpec{
				IPNetworkAddress: util.StringPtr("10.10.0.0/24"),
			},
		})
		Expect(err).NotTo(HaveOccurred())
		ipNetID, err := database.CreateIpNetwork(api.VirtualNetworkID(hostBridge), &api.IPNetwork{AddressMaskLen: util.StringPtr("10.10.0.0/24")})
		Expect(err).NotTo(HaveOccurred())
		hostBridge.Spec.IpNetworkId = util.StringPtr(ipNetID)
		Expect(database.UpdateVirtualNetworkById(api.VirtualNetworkID(hostBridge), hostBridge)).To(Succeed())

		_, err = database.CreateVirtualNetwork(api.VirtualNetwork{
			ApiVersion: "v1",
			Kind:       "VirtualNetwork",
			Metadata:   api.Metadata{Name: "app-net"},
			Spec: api.VirtualNetworkSpec{
				IPNetworkAddress: util.StringPtr("172.16.20.0/24"),
			},
		})
		Expect(err).NotTo(HaveOccurred())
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

		It("routes が未指定なら、host-bridge のゲートウェイを public NIC のデフォルトルートにする", func() {
			createNetworks()

			serverSpec, err := ctrl.buildVpnGatewayServerSpec(api.VpnGateway{
				ApiVersion: "v1",
				Kind:       "VpnGateway",
				Metadata:   api.Metadata{Name: "vpn-gw"},
				Spec: api.VpnGatewaySpec{
					BindPublicIpAddress:    "10.10.0.40",
					InternalVirtualNetwork: "app-net",
				},
			}, "vgw-vpn-gw")
			Expect(err).NotTo(HaveOccurred())
			Expect(serverSpec.Spec.NetworkInterface).NotTo(BeNil())
			Expect(*serverSpec.Spec.NetworkInterface).NotTo(BeEmpty(), "NetworkInterface が空")

			publicNIC := (*serverSpec.Spec.NetworkInterface)[0]
			Expect(publicNIC.Routes).NotTo(BeNil())
			Expect(*publicNIC.Routes).NotTo(BeEmpty(), "public NIC の routes が空")
			route := (*publicNIC.Routes)[0]
			Expect(route.To).NotTo(BeNil())
			Expect(strings.TrimSpace(*route.To)).To(Equal("default"))
			Expect(route.Via).NotTo(BeNil())
			Expect(strings.TrimSpace(*route.Via)).To(Equal("10.10.0.1"))
		})

		It("routes を明示した場合は、そのルートを public NIC にそのまま使う", func() {
			createNetworks()

			to := "default"
			via := "10.10.0.254"
			serverSpec, err := ctrl.buildVpnGatewayServerSpec(api.VpnGateway{
				ApiVersion: "v1",
				Kind:       "VpnGateway",
				Metadata:   api.Metadata{Name: "vpn-gw"},
				Spec: api.VpnGatewaySpec{
					BindPublicIpAddress:    "10.10.0.40",
					InternalVirtualNetwork: "app-net",
					Routes:                 &[]api.Route{{To: &to, Via: &via}},
				},
			}, "vgw-vpn-gw")
			Expect(err).NotTo(HaveOccurred())

			publicNIC := (*serverSpec.Spec.NetworkInterface)[0]
			Expect(publicNIC.Routes).NotTo(BeNil())
			Expect(*publicNIC.Routes).To(HaveLen(1))
			Expect(strings.TrimSpace(util.OrDefault((*publicNIC.Routes)[0].Via, ""))).To(Equal(via))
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

	Context("SSH の到達性を待つとき", func() {
		// SSH 未応答の間は ansibleRetries を消費せず CONFIGURING で待機し、
		// 待機時間の超過後は通常のリトライ経路へ移ることを確認する。
		It("SSH 未応答の間は CONFIGURING で待機し、タイムアウト後にリトライを数え、到達すると ACTIVE になる", func() {
			// ansible の実行、プレイブックの出力先、秘密鍵、SSH 到達性の確認を差し替え、テスト終了時に元へ戻す
			tempDir := GinkgoT().TempDir()
			keyPath := filepath.Join(tempDir, "private.key")
			Expect(os.WriteFile(keyPath, []byte("dummy-private-key"), 0o600)).To(Succeed())

			oldRunner := runVpnGatewayPlaybook
			oldDir := vpnGatewayPlaybookDir
			oldKey := vpnGatewayPrivateKeyPath
			oldProbe := isVpnGatewaySSHReachable
			DeferCleanup(func() {
				runVpnGatewayPlaybook = oldRunner
				vpnGatewayPlaybookDir = oldDir
				vpnGatewayPrivateKeyPath = oldKey
				isVpnGatewaySSHReachable = oldProbe
			})

			playbookCalls := 0
			runVpnGatewayPlaybook = func(playbookPath, gatewayAddress, privateKeyPath string) error {
				playbookCalls++
				return nil
			}
			vpnGatewayPlaybookDir = filepath.Join(tempDir, "playbooks")
			vpnGatewayPrivateKeyPath = keyPath

			reachable := false
			isVpnGatewaySSHReachable = func(address string) bool { return reachable }

			createNetworks()

			createdVpnGateway, err := database.CreateVpnGateway(api.VpnGateway{
				ApiVersion: "v1",
				Kind:       "VpnGateway",
				Metadata:   api.Metadata{Name: "vpn-gw-readiness"},
				Spec: api.VpnGatewaySpec{
					BindPublicIpAddress:    "10.10.0.50",
					InternalVirtualNetwork: "app-net",
				},
			})
			Expect(err).NotTo(HaveOccurred())
			vpnGatewayID := api.VpnGatewayID(createdVpnGateway)

			ctrl.reconcileVpnGatewayPending(createdVpnGateway)
			afterPending := getVpnGateway(vpnGatewayID)
			Expect(afterPending.Status).NotTo(BeNil())
			Expect(afterPending.Status.StatusCode).To(Equal(db.VPN_GATEWAY_PROVISIONING))

			serverID := vpnGatewayManagedServerID(afterPending)
			Expect(strings.TrimSpace(serverID)).NotTo(BeEmpty(), "管理サーバー ID が空")
			Expect(database.UpdateServerStatus(serverID, db.SERVER_RUNNING, "")).To(Succeed())

			ctrl.reconcileVpnGatewayProvisioning(afterPending)
			afterProvisioning := getVpnGateway(vpnGatewayID)
			Expect(afterProvisioning.Status).NotTo(BeNil())
			Expect(afterProvisioning.Status.StatusCode).To(Equal(db.VPN_GATEWAY_CONFIGURING))

			// SSH が未応答の間は、ansible を実行せず、リトライも消費せずに CONFIGURING のまま待つ
			ctrl.reconcileVpnGatewayConfiguring(afterProvisioning)
			afterFirstWait := getVpnGateway(vpnGatewayID)
			Expect(afterFirstWait.Status).NotTo(BeNil())
			Expect(afterFirstWait.Status.StatusCode).To(Equal(db.VPN_GATEWAY_CONFIGURING))
			Expect(playbookCalls).To(BeZero(), "SSH 未応答の間は ansible を実行しない")
			Expect(afterFirstWait.Metadata.Labels).NotTo(BeNil(), "最初の待機後にラベルがない")
			Expect(db.GetVpnGatewayAnsibleRetries(*afterFirstWait.Metadata.Labels)).To(BeZero(), "SSH 待機中はリトライを消費しない")
			_, hasSince := db.GetVpnGatewayConfiguringSince(*afterFirstWait.Metadata.Labels)
			Expect(hasSince).To(BeTrue(), "configuringSince ラベルが記録されていない")

			// 待機の猶予時間が経過した状態にする。以降の待機は、通常のリトライとして数える
			Expect(ctrl.updateVpnGatewayLabels(vpnGatewayID, func(labels map[string]interface{}) {
				db.SetVpnGatewayConfiguringSince(labels, time.Now().Add(-2*vpnGatewaySSHReadinessTimeout))
			})).To(Succeed())
			ctrl.reconcileVpnGatewayConfiguring(getVpnGateway(vpnGatewayID))
			afterTimeout := getVpnGateway(vpnGatewayID)
			Expect(playbookCalls).To(BeZero(), "タイムアウト後も ansible は実行しない")
			Expect(db.GetVpnGatewayAnsibleRetries(*afterTimeout.Metadata.Labels)).To(Equal(1), "タイムアウト後は通常のリトライとして数える")
			Expect(afterTimeout.Status).NotTo(BeNil())
			Expect(afterTimeout.Status.StatusCode).To(Equal(db.VPN_GATEWAY_CONFIGURING))

			// SSH に到達できるようになったら、ansible を実行して ACTIVE になる
			reachable = true
			ctrl.reconcileVpnGatewayConfiguring(afterTimeout)
			afterActive := getVpnGateway(vpnGatewayID)
			Expect(afterActive.Status).NotTo(BeNil())
			Expect(afterActive.Status.StatusCode).To(Equal(db.VPN_GATEWAY_ACTIVE))
			Expect(playbookCalls).To(Equal(1))
			if afterActive.Metadata.Labels != nil {
				_, hasSince := db.GetVpnGatewayConfiguringSince(*afterActive.Metadata.Labels)
				Expect(hasSince).To(BeFalse(), "ACTIVE になったら configuringSince ラベルは消える")
			}
		})
	})
})
