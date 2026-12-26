package controller

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("KubernetesEngineCloudControllerManagerUnit", func() {
	It("クラスター名から systemd の unit 名を決める", func() {
		Expect(KubernetesEngineCloudControllerManagerUnitName("demo")).To(Equal("mke-cloud-controller-manager-demo.service"))
	})

	It("kubeconfig のパスと追加の引数を unit ファイルに出力する", func() {
		content := renderKubernetesEngineCloudControllerManagerUnit(KubernetesEngineCloudControllerManagerUnitConfig{
			ClusterName:    "demo",
			BinaryPath:     "/bin/mke-node-controller",
			KubeconfigPath: "/config/cloud-controller-manager.kubeconfig",
			ExtraArgs:      []string{"--v=2"},
		})
		for _, want := range []string{
			"Requires=mke-kube-apiserver-demo.service",
			"--kubeconfig=/config/cloud-controller-manager.kubeconfig",
			"--v=2",
		} {
			Expect(content).To(ContainSubstring(want))
		}
		Expect(content).NotTo(ContainSubstring("NetworkNamespacePath"))
	})

	It("cloud-controller-manager の unit を作成して削除する", func() {
		// systemd の操作を記録用の関数に差し替え、unit の出力先を一時ディレクトリにする
		recorder := installFakeSystemd()
		origUnitDir := controlPlaneSystemdUnitDir
		controlPlaneSystemdUnitDir = GinkgoT().TempDir()
		DeferCleanup(func() { controlPlaneSystemdUnitDir = origUnitDir })

		cfg := KubernetesEngineCloudControllerManagerUnitConfig{
			ClusterName:    "demo",
			BinaryPath:     "/bin/cloud-controller-manager",
			KubeconfigPath: "/config/cloud-controller-manager.kubeconfig",
		}
		Expect(CreateKubernetesEngineCloudControllerManagerUnit(cfg)).To(Succeed())
		Expect(recorder.calls).To(Equal([]string{
			"daemon-reload",
			"enable:mke-cloud-controller-manager-demo.service",
			"start:mke-cloud-controller-manager-demo.service",
		}))

		unitPath := filepath.Join(controlPlaneSystemdUnitDir, "mke-cloud-controller-manager-demo.service")
		_, err := os.ReadFile(unitPath)
		Expect(err).NotTo(HaveOccurred())

		recorder.calls = nil
		Expect(DeleteKubernetesEngineCloudControllerManagerUnit("demo")).To(Succeed())
		Expect(recorder.calls).To(Equal([]string{
			"stop:mke-cloud-controller-manager-demo.service",
			"disable:mke-cloud-controller-manager-demo.service",
			"daemon-reload",
		}))
		_, err = os.ReadFile(unitPath)
		Expect(os.IsNotExist(err)).To(BeTrue())
	})

	It("作成されていない unit の削除は成功として扱う", func() {
		installFakeSystemd()
		origUnitDir := controlPlaneSystemdUnitDir
		controlPlaneSystemdUnitDir = GinkgoT().TempDir()
		DeferCleanup(func() { controlPlaneSystemdUnitDir = origUnitDir })

		Expect(DeleteKubernetesEngineCloudControllerManagerUnit("demo")).To(Succeed())
	})
})
