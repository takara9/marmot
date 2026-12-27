package controller

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("kubernetesEngineCiliumManifestFiles", func() {
	It("yaml/yml ファイルをファイル名順に返し、ドットファイルとサブディレクトリは無視する", func() {
		dir := GinkgoT().TempDir()
		// 対象の yaml/yml に加えて、無視されるべきファイルとサブディレクトリを用意する
		Expect(os.WriteFile(filepath.Join(dir, "cilium.yaml"), []byte("kind: Namespace\n"), 0o644)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "extra.yml"), []byte("kind: ConfigMap\n"), 0o644)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, ".cilium.yaml.swp"), []byte("junk"), 0o644)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "README.md"), []byte("ignore me"), 0o644)).To(Succeed())
		Expect(os.MkdirAll(filepath.Join(dir, "subdir.yaml"), 0o755)).To(Succeed())

		files, err := kubernetesEngineCiliumManifestFiles(dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(files).To(Equal([]string{"cilium.yaml", "extra.yml"}))
	})

	It("ディレクトリにマニフェストファイルがなければエラーを返す", func() {
		dir := GinkgoT().TempDir()
		_, err := kubernetesEngineCiliumManifestFiles(dir)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("no Cilium manifest files found"))
	})

	It("ディレクトリが存在しなければエラーを返す", func() {
		_, err := kubernetesEngineCiliumManifestFiles(filepath.Join(GinkgoT().TempDir(), "does-not-exist"))
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("splitKubernetesEngineYAMLDocuments", func() {
	It("--- で区切られた複数のドキュメントに分割する", func() {
		input := []byte("apiVersion: v1\nkind: Namespace\n---\napiVersion: v1\nkind: ServiceAccount\n")
		docs := splitKubernetesEngineYAMLDocuments(input)
		Expect(docs).To(HaveLen(2))
		Expect(string(docs[0])).To(ContainSubstring("Namespace"))
		Expect(string(docs[1])).To(ContainSubstring("ServiceAccount"))
	})

	It("--- の区切りがなければ、1つのドキュメントを返す", func() {
		input := []byte("apiVersion: v1\nkind: ConfigMap\n")
		docs := splitKubernetesEngineYAMLDocuments(input)
		Expect(docs).To(HaveLen(1))
		Expect(string(docs[0])).To(ContainSubstring("ConfigMap"))
	})

	It("空のドキュメントを読み飛ばす", func() {
		input := []byte("---\napiVersion: v1\nkind: Secret\n---\n---\n")
		docs := splitKubernetesEngineYAMLDocuments(input)
		Expect(docs).To(HaveLen(1))
		Expect(string(docs[0])).To(ContainSubstring("Secret"))
	})

	It("空の入力に対しては、空のスライスを返す", func() {
		docs := splitKubernetesEngineYAMLDocuments([]byte(""))
		Expect(docs).To(BeEmpty())
	})
})

var _ = Describe("applyKubernetesEngineManifestObject", func() {
	It("対応していないリソースの種類（kind）はエラーを返す", func() {
		doc := []byte("apiVersion: v1\nkind: Pod\nmetadata:\n  name: test\n")
		err := applyKubernetesEngineManifestObject("ns", "/ca", "/cert", "/key", "https://127.0.0.1:6443", doc)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("unsupported manifest resource"))
	})

	It("空行やコメントだけのドキュメントは、何もせず nil を返す", func() {
		doc := []byte("# comment only\n")
		err := applyKubernetesEngineManifestObject("ns", "/ca", "/cert", "/key", "https://127.0.0.1:6443", doc)
		Expect(err).NotTo(HaveOccurred())
	})

	It("metadata.name がないリソースはエラーを返す", func() {
		doc := []byte("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: \"\"\n")
		err := applyKubernetesEngineManifestObject("ns", "/ca", "/cert", "/key", "https://127.0.0.1:6443", doc)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("missing metadata.name"))
	})
})
