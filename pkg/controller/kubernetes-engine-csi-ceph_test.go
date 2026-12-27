package controller

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("kubernetesEngineRenderCephCSIConfigMap", func() {
	It("clusterID と monitors を置き換え、それ以外の内容は変更しない", func() {
		content := `---
apiVersion: v1
kind: ConfigMap
data:
  config.json: |-
    [
      {
        "clusterID": "070aabed-a12a-11f1-8a75-921da53eb49a",
        "rbd": {
           "nodePublishSecretRef": {
             "name": "csi-rbd-secret",
             "namespace": "kube-system"
           }
        },
        "monitors": [
          "192.168.1.170:6789"
        ]
      }
    ]
metadata:
  name: ceph-csi-config
`
		got := kubernetesEngineRenderCephCSIConfigMap(content, "my-cluster", []string{"10.0.0.1:6789", "10.0.0.2:6789"})
		Expect(got).To(ContainSubstring(`"clusterID": "my-cluster"`), "clusterID が置き換わっていない")
		Expect(got).To(ContainSubstring(`"monitors": ["10.0.0.1:6789", "10.0.0.2:6789"]`), "monitors が置き換わっていない")
		Expect(got).To(ContainSubstring(`"name": "csi-rbd-secret"`), "無関係な内容が変更されている")
	})
})

var _ = Describe("kubernetesEngineSetYAMLScalar", func() {
	content := "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nparameters:\n  clusterID: 070aabed-a12a-11f1-8a75-921da53eb49a\n  pool: rbdpool\n"

	It("指定したキーの値だけを置き換える", func() {
		got, err := kubernetesEngineSetYAMLScalar(content, "clusterID", "my-cluster")
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(ContainSubstring("clusterID: my-cluster"), "clusterID が置き換わっていない")
		Expect(got).To(ContainSubstring("pool: rbdpool"), "無関係なフィールドが変更されている")
	})

	It("存在しないキーを指定するとエラーを返す", func() {
		_, err := kubernetesEngineSetYAMLScalar(content, "doesNotExist", "x")
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("kubernetesEngineSetYAMLSecretValues", func() {
	It("Secret の userID と userKey を置き換える", func() {
		content := "apiVersion: v1\nkind: Secret\nstringData:\n  userID: rbduser1\n  userKey: AQDGp45qMcwsBhAAGurQXn8l7hf3wU4gOiUNnA==\n"
		got, err := kubernetesEngineSetYAMLSecretValues(content, "admin", "s3cr3tKey==")
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(ContainSubstring("userID: admin"), "userID が置き換わっていない")
		Expect(got).To(ContainSubstring("userKey: s3cr3tKey=="), "userKey が置き換わっていない")
	})
})

var _ = Describe("prepareKubernetesEngineCephCSIManifests", func() {
	It("置換対象のマニフェストだけを描画し、それ以外はそのままコピーする。2回目の実行では上書きしない", func() {
		baseDir := GinkgoT().TempDir()
		mustWriteFile(filepath.Join(baseDir, "ceph-conf.yaml"), "kind: ConfigMap\nmetadata:\n  name: ceph-config\n")
		mustWriteFile(filepath.Join(baseDir, "csi-config-map.yaml"), `data:
  config.json: |-
    [
      {
        "clusterID": "070aabed-a12a-11f1-8a75-921da53eb49a",
        "monitors": [
          "192.168.1.170:6789"
        ]
      }
    ]
`)
		mustWriteFile(filepath.Join(baseDir, "ceph-rbd", "csi-rbd-secret.yaml"), "stringData:\n  userID: rbduser1\n  userKey: AAAA\n")
		mustWriteFile(filepath.Join(baseDir, "ceph-rbd", "rbd-storageclass.yaml"), "parameters:\n  clusterID: 070aabed-a12a-11f1-8a75-921da53eb49a\n  pool: rbdpool\n")
		mustWriteFile(filepath.Join(baseDir, "ceph-rbd", "snapshotclass.yaml"), "parameters:\n  clusterID: 070aabed-a12a-11f1-8a75-921da53eb49a\n")
		mustWriteFile(filepath.Join(baseDir, "ceph-rbd", "csidriver.yaml"), "kind: CSIDriver\n")
		mustWriteFile(filepath.Join(baseDir, "ceph-fs", "csi-cephfs-secret.yaml"), "stringData:\n  userID: fsuser1\n  userKey: BBBB\n")
		mustWriteFile(filepath.Join(baseDir, "ceph-fs", "cephfs-storageclass.yaml"), "parameters:\n  clusterID: 070aabed-a12a-11f1-8a75-921da53eb49a\n  fsName: cephfs\n")
		mustWriteFile(filepath.Join(baseDir, "snapshot-crds", "snapshot.storage.k8s.io_volumesnapshotclasses.yaml"), "kind: CustomResourceDefinition\n")
		mustWriteFile(filepath.Join(baseDir, "snapshot-crds", "snapshot.storage.k8s.io_volumesnapshotcontents.yaml"), "kind: CustomResourceDefinition\n")
		mustWriteFile(filepath.Join(baseDir, "snapshot-crds", "snapshot.storage.k8s.io_volumesnapshots.yaml"), "kind: CustomResourceDefinition\n")
		mustWriteFile(filepath.Join(baseDir, "snapshot-controller", "snapshot-controller-rbac.yaml"), "kind: ServiceAccount\n")
		mustWriteFile(filepath.Join(baseDir, "snapshot-controller", "snapshot-controller.yaml"), "kind: Deployment\n")
		mustWriteFile(filepath.Join(baseDir, "kms", "vault.yaml"), "kind: Deployment\n")

		clusterDir := filepath.Join(baseDir, "clusters", "test-cluster")
		values := kubernetesEngineCephCSIValues{
			ClusterID:     "my-cluster",
			Monitors:      []string{"10.0.0.1:6789"},
			RBDUserID:     "rbdadmin",
			RBDUserKey:    "rbdkey==",
			CephFSUserID:  "fsadmin",
			CephFSUserKey: "fskey==",
		}
		Expect(prepareKubernetesEngineCephCSIManifests(baseDir, clusterDir, values)).To(Succeed())

		configMap := mustReadFile(filepath.Join(clusterDir, "csi-config-map.yaml"))
		Expect(configMap).To(ContainSubstring(`"clusterID": "my-cluster"`))
		Expect(configMap).To(ContainSubstring(`"monitors": ["10.0.0.1:6789"]`))

		rbdSecret := mustReadFile(filepath.Join(clusterDir, "ceph-rbd", "csi-rbd-secret.yaml"))
		Expect(rbdSecret).To(ContainSubstring("userID: rbdadmin"))
		Expect(rbdSecret).To(ContainSubstring("userKey: rbdkey=="))

		rbdStorageClass := mustReadFile(filepath.Join(clusterDir, "ceph-rbd", "rbd-storageclass.yaml"))
		Expect(rbdStorageClass).To(ContainSubstring("clusterID: my-cluster"))
		Expect(rbdStorageClass).To(ContainSubstring("pool: rbdpool"))

		snapshotClass := mustReadFile(filepath.Join(clusterDir, "ceph-rbd", "snapshotclass.yaml"))
		Expect(snapshotClass).To(ContainSubstring("clusterID: my-cluster"))

		cephfsSecret := mustReadFile(filepath.Join(clusterDir, "ceph-fs", "csi-cephfs-secret.yaml"))
		Expect(cephfsSecret).To(ContainSubstring("userID: fsadmin"))
		Expect(cephfsSecret).To(ContainSubstring("userKey: fskey=="))

		cephfsStorageClass := mustReadFile(filepath.Join(clusterDir, "ceph-fs", "cephfs-storageclass.yaml"))
		Expect(cephfsStorageClass).To(ContainSubstring("clusterID: my-cluster"))

		// 置換対象に含まれないファイルは、そのままコピーされる
		Expect(mustReadFile(filepath.Join(clusterDir, "ceph-rbd", "csidriver.yaml"))).To(Equal("kind: CSIDriver\n"))
		Expect(mustReadFile(filepath.Join(clusterDir, "kms", "vault.yaml"))).To(Equal("kind: Deployment\n"))
		Expect(mustReadFile(filepath.Join(clusterDir, "snapshot-crds", "snapshot.storage.k8s.io_volumesnapshotclasses.yaml"))).To(Equal("kind: CustomResourceDefinition\n"))
		Expect(mustReadFile(filepath.Join(clusterDir, "snapshot-controller", "snapshot-controller.yaml"))).To(Equal("kind: Deployment\n"))

		// 冪等性: 異なる値で再実行しても、コピー済みのディレクトリを上書きしない
		Expect(prepareKubernetesEngineCephCSIManifests(baseDir, clusterDir, kubernetesEngineCephCSIValues{
			ClusterID: "changed", Monitors: []string{"x"}, RBDUserID: "x", RBDUserKey: "x", CephFSUserID: "x", CephFSUserKey: "x",
		})).To(Succeed(), "2回目の呼び出しは何もしない")
		Expect(mustReadFile(filepath.Join(clusterDir, "ceph-rbd", "rbd-storageclass.yaml"))).To(ContainSubstring("clusterID: my-cluster"), "既存のクラスターのディレクトリは再描画しない")
	})
})

var _ = Describe("removeKubernetesEngineCephCSIManifests", func() {
	It("クラスターのディレクトリを削除し、すでに存在しなくてもエラーにならない", func() {
		baseDir := GinkgoT().TempDir()
		clusterDir, err := kubernetesEngineCephCSIClusterManifestsDir(baseDir, "test-cluster")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.MkdirAll(clusterDir, 0o700)).To(Succeed())

		Expect(removeKubernetesEngineCephCSIManifests(baseDir, "test-cluster")).To(Succeed())
		_, err = os.Stat(clusterDir)
		Expect(os.IsNotExist(err)).To(BeTrue(), "クラスターのディレクトリが削除されていない")

		// すでに存在しないディレクトリの削除は、エラーではなく何もしない
		Expect(removeKubernetesEngineCephCSIManifests(baseDir, "test-cluster")).To(Succeed())
	})
})

var _ = Describe("kubernetesEngineCephCSIClusterManifestsDir", func() {
	It("パストラバーサルを含むクラスター名を拒否する", func() {
		_, err := kubernetesEngineCephCSIClusterManifestsDir("/var/lib/marmot/mke-manifests", "../escape")
		Expect(err).To(HaveOccurred())
	})
})

// mustWriteFile は、親ディレクトリを作成してファイルを書き込む。
func mustWriteFile(path, content string) {
	GinkgoHelper()
	Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
	Expect(os.WriteFile(path, []byte(content), 0o644)).To(Succeed())
}

// mustReadFile は、ファイルの内容を文字列で返す。
func mustReadFile(path string) string {
	GinkgoHelper()
	data, err := os.ReadFile(path)
	Expect(err).NotTo(HaveOccurred(), "ReadFile %s", path)
	return string(data)
}
