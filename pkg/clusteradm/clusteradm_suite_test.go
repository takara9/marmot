package clusteradm

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// このパッケージのテストは、標準の testing と Ginkgo が混在する。
// init と ClusterStore の契約テストは Ginkgo で書かれており、このスイートから実行される。
func TestClusteradm(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Clusteradm Suite")
}
