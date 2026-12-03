package ceph_test

import (
	"context"
	"fmt"
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/ceph"
)

const testKeyringPath = "testdata/ceph.client.ubuntu.keyring"

type stubRunner struct {
	commands []string
	outputs  map[string][]byte
	errors   map[string]error
}

func (s *stubRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	command := name
	for _, arg := range args {
		command += " " + arg
	}
	s.commands = append(s.commands, command)
	if err, ok := s.errors[command]; ok {
		return s.outputs[command], ceph.CommandError{Command: command, Output: string(s.outputs[command]), Err: err}
	}
	if output, ok := s.outputs[command]; ok {
		return output, nil
	}
	return nil, nil
}

var _ = Describe("Ceph", func() {
	Describe("DefaultConfig", func() {
		It("uses ceph conf and keyring files by default", func() {
			cfg := defaultConfigWithCleanup()
			Expect(cfg.ConfFile).To(Equal(ceph.DefaultCephConfFile))
			Expect(cfg.KeyringFile).To(Equal(ceph.DefaultCephKeyringFile))
		})

		It("cleanup is a no-op", func() {
			cfg := ceph.DefaultConfig()
			Expect(cfg.Cleanup()).To(Succeed())
			Expect(cfg.Cleanup()).To(Succeed())
		})
	})

	Describe("MapVolumeToRequest", func() {
		It("maps a ceph volume into an RBD create request", func() {
			cfg := defaultConfigWithCleanup()
			volume := api.Volume{
				Spec: api.VolSpec{
					Type:         ptr("ceph"),
					Kind:         ptr("data"),
					Size:         intPtr(20),
					StorageClass: ptr(" ssd "),
				},
			}
			api.SetVolumeID(&volume, "abcde")

			req, err := ceph.MapVolumeToRequest(volume, cfg)

			Expect(err).NotTo(HaveOccurred())
			Expect(req.Pool).To(Equal("marmot-ssd"))
			Expect(req.Image).To(Equal("vol-abcde"))
			Expect(req.SizeGB).To(Equal(20))
			Expect(req.ProviderVolumeID()).To(Equal("marmot-ssd/vol-abcde"))
		})

		It("defaults ceph size when omitted", func() {
			cfg := defaultConfigWithCleanup()
			volume := api.Volume{Spec: api.VolSpec{Type: ptr("ceph"), StorageClass: ptr("ssd")}}
			api.SetVolumeID(&volume, "abcde")

			req, err := ceph.MapVolumeToRequest(volume, cfg)

			Expect(err).NotTo(HaveOccurred())
			Expect(req.Pool).To(Equal("marmot-ssd"))
			Expect(req.SizeGB).To(Equal(1))
			Expect(req.StorageClass).To(Equal("ssd"))
		})

		It("requires storageClass for ceph volumes", func() {
			cfg := defaultConfigWithCleanup()
			volume := api.Volume{Spec: api.VolSpec{Type: ptr("ceph"), Size: intPtr(1)}}
			api.SetVolumeID(&volume, "abcde")

			_, err := ceph.MapVolumeToRequest(volume, cfg)

			Expect(err).To(MatchError("storageClass is required for ceph volumes"))
		})

		It("rejects unsupported storage classes", func() {
			cfg := defaultConfigWithCleanup()
			volume := api.Volume{Spec: api.VolSpec{Type: ptr("ceph"), Size: intPtr(1), StorageClass: ptr("sas")}}
			api.SetVolumeID(&volume, "abcde")

			_, err := ceph.MapVolumeToRequest(volume, cfg)

			Expect(err).To(MatchError("storageClass must be one of hdd, ssd, nvme"))
		})
	})

	Describe("EffectivePoolByClass", func() {
		It("fills defaults for an empty map", func() {
			Expect(ceph.EffectivePoolByClass(nil)).To(HaveLen(3))
		})

		It("excludes unsupported and non-lowercase class keys", func() {
			got := ceph.EffectivePoolByClass(map[string]string{"sas": "p1", "SSD": "fast", "hdd": "p2"})
			Expect(got).To(Equal(map[string]string{"hdd": "p2"}))
		})

		It("is not affected by case-colliding keys", func() {
			got := ceph.EffectivePoolByClass(map[string]string{"ssd": "actual", "SSD": "other"})
			Expect(got).To(Equal(map[string]string{"ssd": "actual"}))
		})
	})

	Describe("Keyring", func() {
		It("loads the moved keyring from testdata", func() {
			if _, err := os.Stat(testKeyringPath); os.IsNotExist(err) {
				Skip("keyring fixture not present (CI uses CEPH_POOL_KEY secret directly)")
			}
			data, err := os.ReadFile(testKeyringPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(data).NotTo(BeEmpty())
		})
	})

	Describe("Client", func() {
		var runner *stubRunner
		var client *ceph.Client
		var cfg ceph.Config

		BeforeEach(func() {
			runner = &stubRunner{outputs: map[string][]byte{}, errors: map[string]error{}}
			cfg = defaultConfigWithCleanup()
			var err error
			client, err = ceph.NewClient(cfg, runner)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				Expect(client.Cleanup()).To(Succeed())
			})
		})

		It("issues an rbd create command", func() {
			err := client.CreateVolume(context.Background(), ceph.VolumeRequest{Pool: "marmot-ssd", Image: "vol-abcde", SizeGB: 20})

			Expect(err).NotTo(HaveOccurred())
			Expect(runner.commands).To(ContainElement(expectedRBDCommand("create", "marmot-ssd/vol-abcde", "--size", "20G")))
		})

		It("treats an already-existing rbd image as success (idempotent retry)", func() {
			command := expectedRBDCommand("create", "marmot-ssd/vol-abcde", "--size", "20G")
			runner.errors[command] = fmt.Errorf("exit status 17")
			runner.outputs[command] = []byte("rbd: create error: (17) File exists\nrbd image vol-abcde already exists")

			err := client.CreateVolume(context.Background(), ceph.VolumeRequest{Pool: "marmot-ssd", Image: "vol-abcde", SizeGB: 20})

			Expect(err).NotTo(HaveOccurred())
		})

		It("still reports non-'already exists' rbd create failures", func() {
			command := expectedRBDCommand("create", "marmot-ssd/vol-abcde", "--size", "20G")
			runner.errors[command] = fmt.Errorf("exit status 1")
			runner.outputs[command] = []byte("rbd: error connecting to the cluster")

			err := client.CreateVolume(context.Background(), ceph.VolumeRequest{Pool: "marmot-ssd", Image: "vol-abcde", SizeGB: 20})

			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("error connecting to the cluster"))
		})

		It("parses rbd info JSON", func() {
			command := expectedRBDCommand("info", "marmot-ssd/vol-abcde", "--format", "json")
			runner.outputs[command] = []byte(`{"name":"vol-abcde","size":21474836480,"pool":"marmot-ssd"}`)

			info, err := client.StatVolume(context.Background(), "marmot-ssd", "vol-abcde")

			Expect(err).NotTo(HaveOccurred())
			Expect(info.ProviderVolumeID).To(Equal("marmot-ssd/vol-abcde"))
			Expect(info.SizeBytes).To(Equal(uint64(21474836480)))
		})

		It("lists images from json output", func() {
			command := expectedRBDCommand("ls", "marmot-ssd", "--format", "json")
			runner.outputs[command] = []byte(`["vol-1","vol-2"]`)

			images, err := client.ListVolumes(context.Background(), "marmot-ssd")

			Expect(err).NotTo(HaveOccurred())
			Expect(images).To(Equal([]string{"vol-1", "vol-2"}))
		})

		It("propagates command errors with context", func() {
			command := expectedRBDCommand("rm", "marmot-ssd/vol-abcde")
			runner.errors[command] = fmt.Errorf("exit status 1")
			runner.outputs[command] = []byte("permission denied")

			err := client.DeleteVolume(context.Background(), "marmot-ssd", "vol-abcde")

			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("permission denied"))
		})
	})

	Describe("FakeClient", func() {
		It("records operations for higher-level tests", func() {
			fake := &ceph.FakeClient{}

			Expect(fake.CreateVolume(context.Background(), ceph.VolumeRequest{Pool: "marmot-ssd", Image: "vol-abcde", SizeGB: 1})).To(Succeed())
			_, err := fake.StatVolume(context.Background(), "marmot-ssd", "vol-abcde")
			Expect(err).NotTo(HaveOccurred())

			Expect(fake.Created).To(HaveLen(1))
			Expect(fake.Stated).To(Equal([]string{"marmot-ssd/vol-abcde"}))
		})
	})
})

func ptr(value string) *string {
	return &value
}

func intPtr(value int) *int {
	return &value
}

func defaultConfigWithCleanup() ceph.Config {
	cfg := ceph.DefaultConfig()
	DeferCleanup(func() {
		Expect(cfg.Cleanup()).To(Succeed())
	})
	return cfg
}

func expectedRBDCommand(args ...string) string {
	command := "rbd"
	for _, arg := range args {
		command += " " + arg
	}
	return command
}
