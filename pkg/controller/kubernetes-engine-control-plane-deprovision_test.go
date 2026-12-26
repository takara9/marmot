package controller

import (
	"errors"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("DeprovisionKubernetesEngineControlPlane", func() {
	var (
		database *db.Database
		ctrl     *kubernetesEngineController
	)

	// controlPlaneFixture は、解体対象のコントロールプレーンの準備結果をまとめたもの。
	type controlPlaneFixture struct {
		ke             api.KubernetesEngine
		vnetID         string
		ipNetID        string
		controlPlaneIP string
		hostIP         string
	}

	BeforeEach(func() {
		database = newGatewayTestDatabase(GinkgoT())
		ctrl = &kubernetesEngineController{db: database, node: "node-a"}

		// namespace / OVS ポートの操作は実環境（root 権限・OVS ブリッジ）に依存するためフェイクに差し替える
		origDeleteNamespace := controlPlaneDeleteNamespace
		origDeleteOVSPort := controlPlaneDeleteOVSPort
		controlPlaneDeleteNamespace = func(string) error { return nil }
		controlPlaneDeleteOVSPort = func(string, string) error { return nil }
		DeferCleanup(func() {
			controlPlaneDeleteNamespace = origDeleteNamespace
			controlPlaneDeleteOVSPort = origDeleteOVSPort
		})
	})

	// prepareControlPlane は、KubernetesEngine を作成して Pending を reconcile し、
	// Deprovision の対象として必要な最小限の状態（IP ネットワーク、IP 割当、コントロールプレーンの状態）を作る。
	prepareControlPlane := func(name, cidr, bridgeName string, apiPort int) controlPlaneFixture {
		GinkgoHelper()
		ke, err := database.CreateKubernetesEngine(api.KubernetesEngine{
			ApiVersion: "v1",
			Kind:       "KubernetesEngine",
			Metadata:   api.Metadata{Name: name},
		})
		Expect(err).NotTo(HaveOccurred())
		id := api.KubernetesEngineID(ke)
		networkName := kubernetesEngineNetworkName(ke)

		ctrl.reconcileKubernetesEnginePending(ke)
		network, err := database.GetVirtualNetworkByName(networkName)
		Expect(err).NotTo(HaveOccurred(), "GetVirtualNetworkByName(%q)", networkName)
		vnetID := api.VirtualNetworkID(network)

		// reconcileKubernetesEnginePending() はネットワークの DB エントリを作るだけで、
		// ブリッジ / IP ネットワークの実プロビジョニングはネットワークコントローラーの
		// 役目のため、ここでは Deprovision 対象として必要な最小限を手動で補う。
		ipNetID, err := database.CreateIpNetwork(vnetID, &api.IPNetwork{AddressMaskLen: util.StringPtr(cidr)})
		Expect(err).NotTo(HaveOccurred())
		network.Spec.BridgeName = util.StringPtr(bridgeName)
		network.Spec.IpNetworkId = util.StringPtr(ipNetID)
		Expect(database.UpdateVirtualNetworkById(vnetID, network)).To(Succeed())

		controlPlaneIP, _, err := database.AllocateIP(vnetID, ipNetID, "mke-control-plane-"+id)
		Expect(err).NotTo(HaveOccurred())
		hostIP, _, err := database.AllocateIP(vnetID, ipNetID, "mke-control-plane-host-"+id)
		Expect(err).NotTo(HaveOccurred())
		Expect(database.UpdateKubernetesEngineControlPlaneStatus(id, controlPlaneIP, hostIP, apiPort, "1.30.0")).To(Succeed())

		ke, err = database.GetKubernetesEngineById(id)
		Expect(err).NotTo(HaveOccurred())

		return controlPlaneFixture{ke: ke, vnetID: vnetID, ipNetID: ipNetID, controlPlaneIP: controlPlaneIP, hostIP: hostIP}
	}

	// systemd ユニットの削除などの一部の解体ステップが失敗しても、IPAM 上のコントロールプレーン IP を
	// 必ず解放することを確認する。解放されないと CheckIPnetInUse() が恒久的に true を返し、
	// 専用ネットワークの削除がブロックされ続けてしまう。
	It("一部の解体ステップが失敗しても、コントロールプレーンの IP を解放する", func() {
		f := prepareControlPlane("deprov-test", "172.16.200.0/24", "br-test-deprov", 26443)

		inUse, err := database.CheckIPnetInUse(f.vnetID, f.ipNetID)
		Expect(err).NotTo(HaveOccurred())
		Expect(inUse).To(BeTrue(), "解体前は IP ネットワークが使用中")

		// systemd ユニットの停止を失敗させ、コントロールプレーン解体の先頭ステップで
		// エラーが発生する状況を再現する。
		origStopUnit := systemdStopUnit
		systemdStopUnit = func(unit string) error { return errors.New("simulated systemctl stop failure") }
		DeferCleanup(func() { systemdStopUnit = origStopUnit })

		deprovErr := DeprovisionKubernetesEngineControlPlane(database, &marmotd.MKEConfig{}, f.ke)
		Expect(deprovErr).To(HaveOccurred(), "systemd の停止失敗がエラーとして返る")

		inUse, err = database.CheckIPnetInUse(f.vnetID, f.ipNetID)
		Expect(err).NotTo(HaveOccurred())
		Expect(inUse).To(BeFalse(), "一部が失敗しても IP は解放される")

		inUseAddr, err := database.CheckIPaddrInUse(f.vnetID, f.ipNetID, f.controlPlaneIP)
		Expect(err).NotTo(HaveOccurred())
		Expect(inUseAddr).To(BeFalse(), "コントロールプレーンの IP %s が使用中のまま", f.controlPlaneIP)

		inUseAddr, err = database.CheckIPaddrInUse(f.vnetID, f.ipNetID, f.hostIP)
		Expect(err).NotTo(HaveOccurred())
		Expect(inUseAddr).To(BeFalse(), "コントロールプレーンのホスト IP %s が使用中のまま", f.hostIP)
	})

	// CCM（cloud-controller-manager）用 systemd ユニットの停止・無効化もベストエフォートで試行することを確認する。
	// CCM は項目3時点では任意導入（未作成でも冪等に成功する）だが、削除フローに組み込まれていることを
	// 呼び出しの記録で検証する。
	It("cloud-controller-manager の systemd ユニットも停止して無効化する", func() {
		f := prepareControlPlane("deprov-ccm-test", "172.16.201.0/24", "br-test-deprov-ccm", 26444)

		// systemd の操作を記録用の関数に差し替え、unit の出力先を一時ディレクトリにする
		var recordedCalls []string
		origStop := systemdStopUnit
		origDisable := systemdDisableUnit
		origReload := systemdDaemonReload
		systemdStopUnit = func(unit string) error {
			recordedCalls = append(recordedCalls, "stop:"+unit)
			return nil
		}
		systemdDisableUnit = func(unit string) error {
			recordedCalls = append(recordedCalls, "disable:"+unit)
			return nil
		}
		systemdDaemonReload = func() error { return nil }
		origUnitDir := controlPlaneSystemdUnitDir
		controlPlaneSystemdUnitDir = GinkgoT().TempDir()
		DeferCleanup(func() {
			systemdStopUnit = origStop
			systemdDisableUnit = origDisable
			systemdDaemonReload = origReload
			controlPlaneSystemdUnitDir = origUnitDir
		})

		Expect(DeprovisionKubernetesEngineControlPlane(database, &marmotd.MKEConfig{}, f.ke)).To(Succeed())

		ccmUnit := KubernetesEngineCloudControllerManagerUnitName("deprov-ccm-test")
		Expect(recordedCalls).To(ContainElement("stop:"+ccmUnit), "解体中に CCM の unit が停止されていない")
		Expect(recordedCalls).To(ContainElement("disable:"+ccmUnit), "解体中に CCM の unit が無効化されていない")
	})
})
