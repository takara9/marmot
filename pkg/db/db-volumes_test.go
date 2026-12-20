package db_test

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

var _ = Describe("Volumes", Ordered, func() {
	var port string = "17379"
	var url string = fmt.Sprintf("http://127.0.0.1:%s", port)
	var containerID string

	BeforeAll(func(ctx SpecContext) {
		// Dockerコンテナを起動
		cmd := exec.Command("docker", "run", "-d", "--rm", "-p", fmt.Sprintf("%s:2379", port), "ghcr.io/takara9/etcd:3.6.5")
		output, err := cmd.CombinedOutput()
		if err != nil {
			Fail(fmt.Sprintf("Failed to start container: %s, %v", string(output), err))
		}
		containerID = string(output[:12]) // 最初の12文字をIDとして取得
		fmt.Printf("Container started with ID: %s\n", containerID)

		time.Sleep(10 * time.Second) // コンテナが起動するまで待機
	}, NodeTimeout(20*time.Second))

	AfterAll(func(ctx SpecContext) {
		// Dockerコンテナを停止・削除
		fmt.Println("STOPPING CONTAINER:", containerID)
		cmd := exec.Command("docker", "stop", containerID)
		_, err := cmd.CombinedOutput()
		if err != nil {
			fmt.Printf("Failed to stop container: %v\n", err)
		}
	}, NodeTimeout(20*time.Second))

	Describe("ボリューム管理テスト", func() {
		var v *db.Database
		var volSpec *api.Volume
		Context("基本アクセス", func() {
			var err error
			It("データボリュームコントローラの生成", func() {
				v, err = db.NewDatabase(url)
				Expect(err).NotTo(HaveOccurred())
			})

			It("ボリューム未作成時の名前検索", func() {
				if v == nil {
					v, err = db.NewDatabase(url)
					Expect(err).NotTo(HaveOccurred())
				}
				vols, err := v.FindVolumeByName("missing-volume", "data")
				Expect(err).NotTo(HaveOccurred())
				Expect(vols).To(BeEmpty())
			})

			It("ボリュームの作成 #1", func() {
				vol := &api.Volume{
					Metadata: api.Metadata{
						Name: "data01",
					},
					Spec: api.VolSpec{
						Path: util.StringPtr("/var/lib/marmot/volumes/data01.qcow2"),
						Type: util.StringPtr("qcow2"),
						Kind: util.StringPtr("data"),
						Size: util.IntPtrInt(1),
					},
				}
				volSpec, err = v.CreateVolumeOnDB2(*vol)
				Expect(err).NotTo(HaveOccurred())
				fmt.Println("Created data volume with ID:", api.VolumeID(*volSpec))
			})

			It("Keyからボリューム情報を取得", func() {
				vol, err := v.GetVolumeById(api.VolumeID(*volSpec))
				Expect(err).NotTo(HaveOccurred())
				fmt.Printf("Retrieved volume: Id=%s Key=%s Name=%s Path=%s Size=%d Status=%v\n", api.VolumeID(vol), *vol.Metadata.Key, vol.Metadata.Name, *vol.Spec.Path, *vol.Spec.Size, db.VolStatus[vol.Status.StatusCode])
			})

			It("ボリュームの状態更新 #1", func() {
				vol := api.Volume{
					Status: &api.Status{
						StatusCode: db.VOLUME_AVAILABLE,
						Status:     util.StringPtr(db.VolStatus[db.VOLUME_AVAILABLE]),
					},
				}
				err = v.UpdateVolume(api.VolumeID(*volSpec), vol)
				Expect(err).NotTo(HaveOccurred())
			})

			It("Keyからボリューム情報を取得", func() {
				vol, err := v.GetVolumeById(api.VolumeID(*volSpec))
				Expect(err).NotTo(HaveOccurred())
				jsonData, err := json.MarshalIndent(vol, "", "  ")
				Expect(err).NotTo(HaveOccurred())
				fmt.Println(string(jsonData))
			})

			It("ボリュームの作成 #2", func() {
				vol := &api.Volume{
					Metadata: api.Metadata{
						Name: "data02",
					},
					Spec: api.VolSpec{
						Path: util.StringPtr("/var/lib/marmot/volumes/data02.qcow2"),
						Type: util.StringPtr("qcow2"),
						Kind: util.StringPtr("data"),
						Size: util.IntPtrInt(2),
					},
				}
				volSpec, err := v.CreateVolumeOnDB2(*vol)
				Expect(err).NotTo(HaveOccurred())
				fmt.Println("Created data volume with ID:", api.VolumeID(*volSpec))
			})

			It("ボリュームの作成 #3", func() {
				vol := &api.Volume{
					Metadata: api.Metadata{
						Name: "data03",
					},
					Spec: api.VolSpec{
						Path: util.StringPtr("/var/lib/marmot/volumes/data03.qcow2"),
						Type: util.StringPtr("qcow2"),
						Kind: util.StringPtr("data"),
						Size: util.IntPtrInt(3),
					},
				}
				volSpec, err := v.CreateVolumeOnDB2(*vol)
				Expect(err).NotTo(HaveOccurred())
				fmt.Println("Created data volume with ID:", api.VolumeID(*volSpec))
			})

			It("ボリュームの一覧取得", func() {
				vols, err := v.ListVolumes("data")
				Expect(err).NotTo(HaveOccurred())
				Expect(len(vols)).To(Equal(3))
				fmt.Println("データボリューム一覧:")
				for _, vol := range vols {
					jsonData, err := json.MarshalIndent(vol, "", "  ")
					Expect(err).NotTo(HaveOccurred())
					fmt.Println(string(jsonData))
				}
			})

			It("ボリュームの削除", func() {
				vols, err := v.FindVolumeByName("data01", "data")
				Expect(err).NotTo(HaveOccurred())
				Expect(len(vols)).To(Equal(1))
				err = v.DeleteVolume(api.VolumeID(vols[0]))
				Expect(err).NotTo(HaveOccurred())
			})

			It("ボリュームの一覧取得", func() {
				vols, err := v.ListVolumes("data")
				Expect(err).NotTo(HaveOccurred())
				Expect(len(vols)).To(Equal(2))
				fmt.Println("データボリューム一覧:")
				for _, vol := range vols {
					jsonData, err := json.MarshalIndent(vol, "", "  ")
					Expect(err).NotTo(HaveOccurred())
					fmt.Println(string(jsonData))
				}
			})

			It("PROVISIONING 初期状態でボリュームを作成", func() {
				vol := api.Volume{
					Metadata: api.Metadata{Name: "prov01"},
					Spec: api.VolSpec{
						Type: util.StringPtr("qcow2"),
						Kind: util.StringPtr("data"),
						Size: util.IntPtrInt(1),
					},
				}
				created, err := v.CreateVolumeOnDB2Provisioning(vol)
				Expect(err).NotTo(HaveOccurred())
				Expect(created.Status.StatusCode).To(Equal(db.VOLUME_PROVISIONING))

				got, err := v.GetVolumeById(api.VolumeID(*created))
				Expect(err).NotTo(HaveOccurred())
				Expect(got.Status.StatusCode).To(Equal(db.VOLUME_PROVISIONING))
			})

			It("通常の作成は PENDING のまま", func() {
				vol := api.Volume{
					Metadata: api.Metadata{Name: "pend01"},
					Spec: api.VolSpec{
						Type: util.StringPtr("qcow2"),
						Kind: util.StringPtr("data"),
						Size: util.IntPtrInt(1),
					},
				}
				created, err := v.CreateVolumeOnDB2(vol)
				Expect(err).NotTo(HaveOccurred())
				Expect(created.Status.StatusCode).To(Equal(db.VOLUME_PENDING))
			})

			It("UpdateVolumeStatusIfCode は、期待する状態のときだけ更新する", func() {
				created, err := v.CreateVolumeOnDB2(api.Volume{
					Metadata: api.Metadata{Name: "ifcode01"},
					Spec:     api.VolSpec{Type: util.StringPtr("qcow2"), Kind: util.StringPtr("data"), Size: util.IntPtrInt(1)},
				})
				Expect(err).NotTo(HaveOccurred())
				id := api.VolumeID(*created)
				Expect(v.UpdateVolumeStatus(id, db.VOLUME_AVAILABLE)).NotTo(HaveOccurred())

				applied, err := v.UpdateVolumeStatusIfCode(id, db.VOLUME_AVAILABLE, db.VOLUME_UNKNOWN, "no contact")
				Expect(err).NotTo(HaveOccurred())
				Expect(applied).To(BeTrue())
				got, err := v.GetVolumeById(id)
				Expect(err).NotTo(HaveOccurred())
				Expect(got.Status.StatusCode).To(Equal(db.VOLUME_UNKNOWN))
				Expect(*got.Status.Status).To(Equal("UNKNOWN"))
				Expect(*got.Status.Message).To(Equal("no contact"))

				applied, err = v.UpdateVolumeStatusIfCode(id, db.VOLUME_AVAILABLE, db.VOLUME_ERROR, "must not apply")
				Expect(err).NotTo(HaveOccurred())
				Expect(applied).To(BeFalse())
				got, err = v.GetVolumeById(id)
				Expect(err).NotTo(HaveOccurred())
				Expect(got.Status.StatusCode).To(Equal(db.VOLUME_UNKNOWN))
				Expect(*got.Status.Message).To(Equal("no contact"))
			})

			It("UpdateVolumeUnless は、拒否された場合に更新しない", func() {
				created, err := v.CreateVolumeOnDB2(api.Volume{
					Metadata: api.Metadata{Name: "unless01"},
					Spec:     api.VolSpec{Type: util.StringPtr("qcow2"), Kind: util.StringPtr("data"), Size: util.IntPtrInt(1)},
				})
				Expect(err).NotTo(HaveOccurred())
				id := api.VolumeID(*created)
				deleting := api.Volume{Status: &api.Status{
					StatusCode: db.VOLUME_DELETING,
					Status:     util.StringPtr(db.VolStatus[db.VOLUME_DELETING]),
				}}
				rejectUnknown := func(vol api.Volume) (bool, error) {
					return vol.Status != nil && vol.Status.StatusCode == db.VOLUME_UNKNOWN, nil
				}

				By("UNKNOWN のときは、更新を拒否する")
				Expect(v.UpdateVolumeStatus(id, db.VOLUME_UNKNOWN)).NotTo(HaveOccurred())
				applied, err := v.UpdateVolumeUnless(id, deleting, rejectUnknown)
				Expect(err).NotTo(HaveOccurred())
				Expect(applied).To(BeFalse())
				got, err := v.GetVolumeById(id)
				Expect(err).NotTo(HaveOccurred())
				Expect(got.Status.StatusCode).To(Equal(db.VOLUME_UNKNOWN))

				By("UNKNOWN 以外のときは、更新する")
				Expect(v.UpdateVolumeStatus(id, db.VOLUME_AVAILABLE)).NotTo(HaveOccurred())
				applied, err = v.UpdateVolumeUnless(id, deleting, rejectUnknown)
				Expect(err).NotTo(HaveOccurred())
				Expect(applied).To(BeTrue())
				got, err = v.GetVolumeById(id)
				Expect(err).NotTo(HaveOccurred())
				Expect(got.Status.StatusCode).To(Equal(db.VOLUME_DELETING))
			})
		})
	})
})
