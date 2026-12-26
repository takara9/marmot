package controller

import (
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Ansible プレイブックのログ", func() {
	Describe("resourceIDFromPlaybookPath", func() {
		It("プレイブックのパスからプレフィックスと拡張子を除いたリソース ID を返す", func() {
			got := resourceIDFromPlaybookPath("/var/lib/marmot/ansible-playbooks/gateway-gw-123.yaml", "gateway-")
			Expect(got).To(Equal("gw-123"))
		})
	})

	Describe("ansiblePlaybookLogPath", func() {
		BeforeEach(func() {
			// ログの出力先を一時ディレクトリに差し替え、テスト終了時に元へ戻す
			oldDir := ansiblePlaybookLogDirPath
			ansiblePlaybookLogDirPath = GinkgoT().TempDir()
			DeferCleanup(func() {
				ansiblePlaybookLogDirPath = oldDir
			})
		})

		It("リソース名と ID からログファイル名を組み立てる", func() {
			path, err := ansiblePlaybookLogPath("gateway", "gw-123")
			Expect(err).NotTo(HaveOccurred())
			Expect(path).To(Equal(filepath.Join(ansiblePlaybookLogDirPath, "gateway-gw-123.log")))
		})
	})
})
