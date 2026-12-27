package controller

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("KubernetesEngine クラウドプロバイダー provision", func() {
	Describe("EnsureKubernetesEngineCloudControllerManagerKubeconfig", func() {
		It("API サーバーの URL とユーザー ID を含む kubeconfig を生成する", func() {
			pkiDir := GinkgoT().TempDir()
			configDir := GinkgoT().TempDir()

			kubeconfigPath, err := EnsureKubernetesEngineCloudControllerManagerKubeconfig(pkiDir, configDir, "demo", "172.16.90.100", 6443)
			Expect(err).NotTo(HaveOccurred())

			data, err := os.ReadFile(kubeconfigPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(ContainSubstring("https://172.16.90.100:6443"))
			Expect(string(data)).To(ContainSubstring("system:cloud-controller-manager"))
		})
	})

	Context("etcd を使うとき", func() {
		var database *db.Database

		BeforeEach(func() {
			database = newGatewayTestDatabase(GinkgoT())
		})

		// createEngine は、テスト用の KubernetesEngine を作成する。
		createEngine := func(name string) api.KubernetesEngine {
			GinkgoHelper()
			ke, err := database.CreateKubernetesEngine(api.KubernetesEngine{
				Metadata: api.Metadata{Name: name},
				Spec:     api.KubernetesEngineSpec{Nodes: 1, Version: "1.30"},
			})
			Expect(err).NotTo(HaveOccurred())
			return ke
		}

		Describe("API キーの発行と失効", func() {
			BeforeEach(func() {
				Expect(database.EnsureBootstrapAdmin()).To(Succeed())
			})

			It("API キーを発行して失効でき、二重の失効もエラーにならない", func() {
				keyID, rawToken, err := issueKubernetesEngineCloudProviderApiKey(database, "cloud-controller-manager for test-cluster")
				Expect(err).NotTo(HaveOccurred())
				Expect(strings.TrimSpace(keyID)).NotTo(BeEmpty(), "キー ID が空")
				Expect(strings.TrimSpace(rawToken)).NotTo(BeEmpty(), "トークンが空")

				Expect(revokeKubernetesEngineCloudProviderApiKey(database, keyID)).To(Succeed())

				// 二重失効は ErrNotFound として吸収され、エラーにならないこと
				Expect(revokeKubernetesEngineCloudProviderApiKey(database, keyID)).To(Succeed())
			})
		})

		Describe("ProvisionKubernetesEngineCloudControllerManager", func() {
			var recorder *fakeSystemdRecorder

			BeforeEach(func() {
				Expect(database.EnsureBootstrapAdmin()).To(Succeed())

				// ランタイム設定を差し替え、テスト終了時に元へ戻す
				origConfig := marmotd.CurrentConfig()
				runtimeConfig := &marmotd.MarmotdConfig{}
				runtimeConfig.APIListenAddr = "0.0.0.0:8750"
				runtimeConfig.APIAdvertiseHostBridgeAddress = "192.168.1.10"
				marmotd.SetRuntimeConfig(runtimeConfig)
				DeferCleanup(func() { marmotd.SetRuntimeConfig(origConfig) })

				// systemd の操作を記録用の関数に差し替え、テスト終了時に元へ戻す
				recorder = &fakeSystemdRecorder{}
				origReload := systemdDaemonReload
				origEnable := systemdEnableUnit
				origDisable := systemdDisableUnit
				origStart := systemdStartUnit
				origStop := systemdStopUnit
				origUnitDir := controlPlaneSystemdUnitDir
				systemdDaemonReload = func() error { return recorder.record("daemon-reload") }
				systemdEnableUnit = func(unit string) error { return recorder.record("enable:" + unit) }
				systemdDisableUnit = func(unit string) error { return recorder.record("disable:" + unit) }
				systemdStartUnit = func(unit string) error { return recorder.record("start:" + unit) }
				systemdStopUnit = func(unit string) error { return recorder.record("stop:" + unit) }
				controlPlaneSystemdUnitDir = GinkgoT().TempDir()
				DeferCleanup(func() {
					systemdDaemonReload = origReload
					systemdEnableUnit = origEnable
					systemdDisableUnit = origDisable
					systemdStartUnit = origStart
					systemdStopUnit = origStop
					controlPlaneSystemdUnitDir = origUnitDir
				})
			})

			It("unit ファイルと API キーを生成し、unit を起動する", func() {
				ke := createEngine("demo-ccm")
				pkiDir := GinkgoT().TempDir()
				configDir := GinkgoT().TempDir()

				Expect(ProvisionKubernetesEngineCloudControllerManager(database, configDir, pkiDir, &marmotd.MKEConfig{}, ke, "172.16.90.100", 6443)).To(Succeed())

				unitName := KubernetesEngineCloudControllerManagerUnitName(ke.Metadata.Name)
				Expect(recorder.calls).To(ContainElement("start:"+unitName), "systemd の start が呼ばれていない")

				unitContent, err := os.ReadFile(filepath.Join(controlPlaneSystemdUnitDir, unitName))
				Expect(err).NotTo(HaveOccurred())
				for _, want := range []string{
					"--kubernetes-engine-id=" + api.KubernetesEngineID(ke),
					"--internal-network=" + kubernetesEngineNetworkName(ke),
					"--external-network=",
				} {
					Expect(string(unitContent)).To(ContainSubstring(want))
				}
				// リージョンとゾーンが未設定なら、引数に含めない
				for _, notWant := range []string{"--region=", "--zone="} {
					Expect(string(unitContent)).NotTo(ContainSubstring(notWant))
				}

				updated, err := database.GetKubernetesEngineById(api.KubernetesEngineID(ke))
				Expect(err).NotTo(HaveOccurred())
				Expect(updated.Metadata.Labels).NotTo(BeNil())
				keyID, ok := (*updated.Metadata.Labels)[db.KubernetesEngineCloudProviderLabelApiKeyID].(string)
				Expect(ok).To(BeTrue())
				Expect(strings.TrimSpace(keyID)).NotTo(BeEmpty(), "API キー ID のラベルが空")

				apiKeyPath := filepath.Join(configDir, ke.Metadata.Name, kubernetesEngineCloudProviderApiKeyFileName)
				apiKeyData, err := os.ReadFile(apiKeyPath)
				Expect(err).NotTo(HaveOccurred())
				Expect(strings.TrimSpace(string(apiKeyData))).NotTo(BeEmpty(), "API キーファイルが空")

				Expect(revokeKubernetesEngineCloudProviderApiKeyForEngine(database, updated)).To(Succeed())
			})

			It("リージョンとゾーンが設定されていれば、unit ファイルの引数に含める", func() {
				ke := createEngine("demo-ccm-zone")
				pkiDir := GinkgoT().TempDir()
				configDir := GinkgoT().TempDir()

				mkeConf := &marmotd.MKEConfig{CloudProviderRegion: "region-a", CloudProviderZone: "zone-a"}
				Expect(ProvisionKubernetesEngineCloudControllerManager(database, configDir, pkiDir, mkeConf, ke, "172.16.90.100", 6443)).To(Succeed())

				unitName := KubernetesEngineCloudControllerManagerUnitName(ke.Metadata.Name)
				unitContent, err := os.ReadFile(filepath.Join(controlPlaneSystemdUnitDir, unitName))
				Expect(err).NotTo(HaveOccurred())
				for _, want := range []string{"--region=region-a", "--zone=zone-a"} {
					Expect(string(unitContent)).To(ContainSubstring(want))
				}
			})
		})

		Describe("UpdateKubernetesEngineCloudProviderApiKeyID", func() {
			It("API キー ID のラベルを更新でき、再更新もできる", func() {
				ke := createEngine("demo-ccm-label")
				id := api.KubernetesEngineID(ke)

				Expect(database.UpdateKubernetesEngineCloudProviderApiKeyID(id, "key-1")).To(Succeed())
				got, err := database.GetKubernetesEngineById(id)
				Expect(err).NotTo(HaveOccurred())
				Expect(got.Metadata.Labels).NotTo(BeNil())
				v, _ := (*got.Metadata.Labels)[db.KubernetesEngineCloudProviderLabelApiKeyID].(string)
				Expect(v).To(Equal("key-1"))

				// 既存ラベルを保持したまま更新できること（他ラベルの上書き消失がないこと）
				Expect(database.UpdateKubernetesEngineCloudProviderApiKeyID(id, "key-2")).To(Succeed())
				got, err = database.GetKubernetesEngineById(id)
				Expect(err).NotTo(HaveOccurred())
				v, _ = (*got.Metadata.Labels)[db.KubernetesEngineCloudProviderLabelApiKeyID].(string)
				Expect(v).To(Equal("key-2"))
			})
		})

		Describe("revokeKubernetesEngineCloudProviderApiKeyForEngine", func() {
			It("Metadata.Labels が未設定のクラスターに対しては、何もせずエラーにならない", func() {
				ke := createEngine("demo-ccm-nolabel")

				Expect(revokeKubernetesEngineCloudProviderApiKeyForEngine(database, ke)).To(Succeed())
			})
		})
	})
})
