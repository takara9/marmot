package controller

import (
	"crypto/x509"
	"encoding/pem"
	"net"
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("EnsureKubernetesEngineControlPlaneAssets", func() {
	It("API サーバーの証明書と、scheduler / controller-manager の kubeconfig を発行する", func() {
		assets, err := EnsureKubernetesEngineControlPlaneAssets(GinkgoT().TempDir(), GinkgoT().TempDir(), "demo", "172.16.90.100", 6443, "203.0.113.10")
		Expect(err).NotTo(HaveOccurred())

		// API サーバーの証明書に、必要な IP アドレスと DNS 名が含まれること
		certPEM, err := os.ReadFile(assets.APIServerCertPath)
		Expect(err).NotTo(HaveOccurred())
		block, _ := pem.Decode(certPEM)
		Expect(block).NotTo(BeNil())
		cert, err := x509.ParseCertificate(block.Bytes)
		Expect(err).NotTo(HaveOccurred())
		Expect(containsIP(cert.IPAddresses, "172.16.90.100")).To(BeTrue())
		Expect(containsIP(cert.IPAddresses, "127.0.0.1")).To(BeTrue())
		Expect(containsIP(cert.IPAddresses, "203.0.113.10")).To(BeTrue())
		Expect(containsIP(cert.IPAddresses, "10.96.0.1")).To(BeTrue())
		Expect(containsString(cert.DNSNames, "kubernetes.default.svc")).To(BeTrue())

		// scheduler と controller-manager の kubeconfig が API サーバーの URL を指し、
		// ServiceAccount の鍵ペアが生成されていること
		for _, path := range []string{assets.SchedulerKubeconfigPath, assets.ControllerManagerConfigPath} {
			data, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(ContainSubstring("https://172.16.90.100:6443"))
		}
		Expect(certFileExists(assets.ServiceAccountPublicKeyPath)).To(BeTrue())
		Expect(certFileExists(assets.ServiceAccountPrivateKeyPath)).To(BeTrue())

		// kubelet のクライアント証明書は system:masters グループを持つこと
		kubeletClientCertPEM, err := os.ReadFile(assets.KubeletClientCertPath)
		Expect(err).NotTo(HaveOccurred())
		block, _ = pem.Decode(kubeletClientCertPEM)
		Expect(block).NotTo(BeNil())
		kubeletClientCert, err := x509.ParseCertificate(block.Bytes)
		Expect(err).NotTo(HaveOccurred())
		Expect(kubeletClientCert.Subject.Organization).To(ContainElement("system:masters"))
		Expect(certFileExists(assets.KubeletClientKeyPath)).To(BeTrue())

		// front-proxy 用の CA とクライアント証明書が生成されていること
		Expect(certFileExists(assets.FrontProxyCACertPath)).To(BeTrue())
		proxyClientCertPEM, err := os.ReadFile(assets.ProxyClientCertPath)
		Expect(err).NotTo(HaveOccurred())
		block, _ = pem.Decode(proxyClientCertPEM)
		Expect(block).NotTo(BeNil())
		proxyClientCert, err := x509.ParseCertificate(block.Bytes)
		Expect(err).NotTo(HaveOccurred())
		Expect(proxyClientCert.Subject.CommonName).To(Equal("front-proxy-client"))
		Expect(certFileExists(assets.ProxyClientKeyPath)).To(BeTrue())

		// front-proxy-client はクラスタ CA ではなく front-proxy CA で署名されている必要がある。
		frontProxyCACertPEM, err := os.ReadFile(assets.FrontProxyCACertPath)
		Expect(err).NotTo(HaveOccurred())
		block, _ = pem.Decode(frontProxyCACertPEM)
		Expect(block).NotTo(BeNil())
		frontProxyCACert, err := x509.ParseCertificate(block.Bytes)
		Expect(err).NotTo(HaveOccurred())
		Expect(proxyClientCert.CheckSignatureFrom(frontProxyCACert)).To(Succeed())
	})
})

func containsIP(values []net.IP, want string) bool {
	for _, value := range values {
		if value.String() == want {
			return true
		}
	}
	return false
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
