package cmd

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/util"
)

var _ = Describe("manifest", func() {
	Describe("normalizeResourceName", func() {
		It("converts plural form to singular", func() {
			Expect(normalizeResourceName("servers")).To(Equal("server"))
			Expect(normalizeResourceName("networks")).To(Equal("network"))
			Expect(normalizeResourceName("volumes")).To(Equal("volume"))
			Expect(normalizeResourceName("images")).To(Equal("image"))
			Expect(normalizeResourceName("gateways")).To(Equal("gateway"))
			Expect(normalizeResourceName("vpngateways")).To(Equal("vpngateway"))
		})

		It("keeps singular form unchanged", func() {
			Expect(normalizeResourceName("server")).To(Equal("server"))
			Expect(normalizeResourceName("network")).To(Equal("network"))
			Expect(normalizeResourceName("volume")).To(Equal("volume"))
			Expect(normalizeResourceName("image")).To(Equal("image"))
			Expect(normalizeResourceName("gateway")).To(Equal("gateway"))
		})

		It("handles aliases", func() {
			Expect(normalizeResourceName("srv")).To(Equal("server"))
			Expect(normalizeResourceName("img")).To(Equal("image"))
			Expect(normalizeResourceName("vol")).To(Equal("volume"))
			Expect(normalizeResourceName("net")).To(Equal("network"))
			Expect(normalizeResourceName("gw")).To(Equal("gateway"))
			Expect(normalizeResourceName("vpngw")).To(Equal("vpngateway"))
			Expect(normalizeResourceName("alb")).To(Equal("applicationloadbalancer"))
			Expect(normalizeResourceName("nlb")).To(Equal("networkloadbalancer"))
			Expect(normalizeResourceName("mke")).To(Equal("kubernetesengine"))
		})

		It("returns lowercase for unknown names", func() {
			Expect(normalizeResourceName("UNKNOWN")).To(Equal("unknown"))
			Expect(normalizeResourceName("Pod")).To(Equal("pod"))
		})
	})

	Describe("GetManifestType", func() {
		It("detects server kind", func() {
			result := GetManifestType("Server")
			Expect(result).To(Equal(ManifestTypeServer))
		})

		It("detects network kind", func() {
			result := GetManifestType("VirtualNetwork")
			Expect(result).To(Equal(ManifestTypeNetwork))
		})

		It("detects volume kind", func() {
			result := GetManifestType("Volume")
			Expect(result).To(Equal(ManifestTypeVolume))
		})

		It("detects image kind", func() {
			result := GetManifestType("Image")
			Expect(result).To(Equal(ManifestTypeImage))
		})

		It("detects gateway kind", func() {
			result := GetManifestType("Gateway")
			Expect(result).To(Equal(ManifestTypeGateway))
		})

		It("detects vpn gateway kind", func() {
			result := GetManifestType("VpnGateway")
			Expect(result).To(Equal(ManifestTypeVpnGateway))
		})

		It("detects application load balancer kind", func() {
			result := GetManifestType("ApplicationLoadBalancer")
			Expect(result).To(Equal(ManifestTypeLoadBalancer))
		})

		It("detects network load balancer kind", func() {
			result := GetManifestType("NetworkLoadBalancer")
			Expect(result).To(Equal(ManifestTypeNetworkLoadBalancer))
		})

		It("detects kubernetes engine kind", func() {
			result := GetManifestType("KubernetesEngine")
			Expect(result).To(Equal(ManifestTypeKubernetesEngine))
		})

		It("returns Unknown for missing kind", func() {
			result := GetManifestType("UnknownKind")
			Expect(result).To(Equal(ManifestTypeUnknown))
		})

		It("is case-insensitive", func() {
			Expect(GetManifestType("server")).To(Equal(ManifestTypeServer))
			Expect(GetManifestType("SERVER")).To(Equal(ManifestTypeServer))
		})
	})

	Describe("LoadManifest", func() {
		var tmpDir string

		BeforeEach(func() {
			var err error
			tmpDir, err = os.MkdirTemp("", "manifest-test-*")
			Expect(err).NotTo(HaveOccurred())
		})

		AfterEach(func() {
			_ = os.RemoveAll(tmpDir)
		})

		It("loads YAML manifest from file", func() {
			yamlFile := filepath.Join(tmpDir, "test.yaml")
			content := `apiVersion: v1
kind: Server
metadata:
  name: test-server
spec:
  nodeName: node1
  cpu: 2
  memory: 4096
`
			err := os.WriteFile(yamlFile, []byte(content), 0644)
			Expect(err).NotTo(HaveOccurred())

			manifest, err := LoadManifest(yamlFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(manifest["kind"]).To(Equal("Server"))
			Expect(manifest["apiVersion"]).To(Equal("v1"))
		})

		It("loads multiple YAML manifests from a single file", func() {
			yamlFile := filepath.Join(tmpDir, "multi.yaml")
			content := `apiVersion: v1
kind: Server
metadata:
  name: test-server-1
---
apiVersion: v1
kind: Volume
metadata:
  name: test-volume-1
spec:
  type: qcow2
  kind: data
`
			err := os.WriteFile(yamlFile, []byte(content), 0644)
			Expect(err).NotTo(HaveOccurred())

			manifests, err := LoadManifests(yamlFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(manifests).To(HaveLen(2))
			Expect(manifests[0]["kind"]).To(Equal("Server"))
			Expect(manifests[1]["kind"]).To(Equal("Volume"))
		})

		It("loads JSON manifest from file", func() {
			jsonFile := filepath.Join(tmpDir, "test.json")
			content := `{
  "apiVersion": "v1",
  "kind": "Server",
  "metadata": {
    "name": "test-server"
  },
  "spec": {
    "nodeName": "node1"
  }
}`
			err := os.WriteFile(jsonFile, []byte(content), 0644)
			Expect(err).NotTo(HaveOccurred())

			manifest, err := LoadManifest(jsonFile)
			Expect(err).NotTo(HaveOccurred())
			Expect(manifest["kind"]).To(Equal("Server"))
		})

		It("returns error for invalid YAML", func() {
			yamlFile := filepath.Join(tmpDir, "invalid.yaml")
			content := `invalid: yaml: content: [[[`
			err := os.WriteFile(yamlFile, []byte(content), 0644)
			Expect(err).NotTo(HaveOccurred())

			_, err = LoadManifest(yamlFile)
			Expect(err).To(HaveOccurred())
		})

		It("returns error for non-existent file", func() {
			_, err := LoadManifest(filepath.Join(tmpDir, "nonexistent.yaml"))
			Expect(err).To(HaveOccurred())
		})
	})

	Describe("ApplyServerDefaults", func() {
		It("works without panicking", func() {
			server := &api.Server{}

			Expect(func() {
				ApplyServerDefaults(server)
			}).NotTo(Panic())
		})

		It("handles nil spec gracefully", func() {
			server := &api.Server{}

			Expect(func() {
				ApplyServerDefaults(server)
			}).NotTo(Panic())
		})

		It("defaults storage type to lvm only when storageClass is set", func() {
			server := &api.Server{
				Spec: api.ServerSpec{
					Storage: &[]api.Volume{
						{Spec: api.VolSpec{StorageClass: util.StringPtr("fast")}},
						{Spec: api.VolSpec{}},
					},
				},
			}

			ApplyServerDefaults(server)

			Expect(*(*server.Spec.Storage)[0].Spec.Type).To(Equal("lvm"))
			Expect(*(*server.Spec.Storage)[1].Spec.Type).To(Equal("qcow2"))
		})

		It("copies spec.mmImage into spec.osVariant", func() {
			server := &api.Server{
				Spec: api.ServerSpec{
					MmImage: util.StringPtr("ubuntu24.04"),
				},
			}

			ApplyServerDefaults(server)

			Expect(server.Spec.OsVariant).NotTo(BeNil())            //nolint:staticcheck // compatibility: verify legacy spec.osVariant is still populated from spec.mmImage
			Expect(*server.Spec.OsVariant).To(Equal("ubuntu24.04")) //nolint:staticcheck // compatibility: verify legacy spec.osVariant value is preserved for old clients
		})

		It("keeps spec.mmImage in sync when only spec.osVariant is set", func() {
			server := &api.Server{
				Spec: api.ServerSpec{
					OsVariant: util.StringPtr("ubuntu24.04"),
				},
			}

			ApplyServerDefaults(server)

			Expect(server.Spec.MmImage).NotTo(BeNil())
			Expect(*server.Spec.MmImage).To(Equal("ubuntu24.04"))
		})

		Describe("ManifestToImage", func() {
			It("maps spec.osName and spec.osVersion", func() {
				manifest := map[string]interface{}{
					"apiVersion": "v1",
					"kind":       "Image",
					"metadata": map[string]interface{}{
						"name": "ubuntu26.04",
					},
					"spec": map[string]interface{}{
						"sourceUrl": "https://cloud-images.ubuntu.com/releases/noble/release/ubuntu-24.04-server-cloudimg-amd64.img",
						"osName":    "ubuntu",
						"osVersion": "24.04",
					},
				}

				image, err := ManifestToImage(manifest)
				Expect(err).NotTo(HaveOccurred())
				Expect(image.Spec.SourceUrl).NotTo(BeNil())
				Expect(*image.Spec.SourceUrl).To(Equal("https://cloud-images.ubuntu.com/releases/noble/release/ubuntu-24.04-server-cloudimg-amd64.img"))
				Expect(image.Spec.OsName).NotTo(BeNil())
				Expect(*image.Spec.OsName).To(Equal("ubuntu"))
				Expect(image.Spec.OsVersion).NotTo(BeNil())
				Expect(*image.Spec.OsVersion).To(Equal("24.04"))
			})
		})
	})
})
