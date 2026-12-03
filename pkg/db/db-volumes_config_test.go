package db

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/api"
)

var _ = Describe("VolumeGroupConfig", func() {
	BeforeEach(func() {
		SetDefaultVolumeGroups("sysvg", "datavg")
	})

	AfterEach(func() {
		SetDefaultVolumeGroups(DefaultOSVolumeGroup, DefaultDataVolumeGroup)
	})

	It("OS ボリュームは設定された volume group を使う", func() {
		spec := &api.VolSpec{Kind: strPtr("os")}
		configureLVMVolumeSpec(spec, "abcde")

		Expect(spec.VolumeGroup).NotTo(BeNil())
		Expect(*spec.VolumeGroup).To(Equal("sysvg"))
		Expect(spec.Path).NotTo(BeNil())
		Expect(*spec.Path).To(Equal("/dev/sysvg/oslv-abcde"))
		Expect(spec.LogicalVolume).NotTo(BeNil())
		Expect(*spec.LogicalVolume).To(Equal("oslv-abcde"))
	})

	It("DATA ボリュームは設定された volume group を使う", func() {
		spec := &api.VolSpec{Kind: strPtr("data")}
		configureLVMVolumeSpec(spec, "vwxyz")

		Expect(spec.VolumeGroup).NotTo(BeNil())
		Expect(*spec.VolumeGroup).To(Equal("datavg"))
		Expect(spec.Path).NotTo(BeNil())
		Expect(*spec.Path).To(Equal("/dev/datavg/datalv-vwxyz"))
		Expect(spec.LogicalVolume).NotTo(BeNil())
		Expect(*spec.LogicalVolume).To(Equal("datalv-vwxyz"))
	})
})

var _ = Describe("StorageClass", func() {
	BeforeEach(func() {
		SetDefaultVolumeGroups("sysvg", "datavg")
		SetStorageClassesEnabled(true)
		SetStorageClassVolumeGroups(map[string]string{"fast": "vg-fast"})
	})

	AfterEach(func() {
		SetDefaultVolumeGroups(DefaultOSVolumeGroup, DefaultDataVolumeGroup)
		SetStorageClassesEnabled(false)
		SetStorageClassVolumeGroups(nil)
	})

	DescribeTable("storage_classes_enabled=false では ceph 以外の storageClass 指定を拒否する",
		func(spec api.VolSpec) {
			SetStorageClassesEnabled(false)
			Expect(applyStorageClassToVolumeSpec(&spec)).To(MatchError(ErrInvalidStorageClass))
			Expect(CheckStorageClassAllowed(&spec)).To(MatchError(ErrInvalidStorageClass))
		},
		Entry("type 省略", api.VolSpec{StorageClass: strPtr("fast"), Kind: strPtr("data")}),
		Entry("type=lvm", api.VolSpec{Type: strPtr("lvm"), StorageClass: strPtr("fast"), Kind: strPtr("data")}),
		Entry("type=qcow2", api.VolSpec{Type: strPtr("qcow2"), StorageClass: strPtr("fast"), Kind: strPtr("data")}),
	)

	It("storage_classes_enabled=false でも、storageClass なしの要求と type=ceph の storageClass は許可する", func() {
		SetStorageClassesEnabled(false)
		Expect(CheckStorageClassAllowed(&api.VolSpec{Type: strPtr("lvm"), Kind: strPtr("data")})).To(Succeed())
		Expect(CheckStorageClassAllowed(&api.VolSpec{Type: strPtr("ceph"), StorageClass: strPtr("ssd")})).To(Succeed())

		spec := &api.VolSpec{Type: strPtr("ceph"), StorageClass: strPtr("ssd")}
		Expect(applyStorageClassToVolumeSpec(spec)).To(Succeed())
	})

	It("type 未指定の storageClass は lvm になり、クラスの Volume Group を使う", func() {
		spec := &api.VolSpec{StorageClass: strPtr(" fast "), Kind: strPtr("data")}
		Expect(applyStorageClassToVolumeSpec(spec)).To(Succeed())
		Expect(*spec.Type).To(Equal("lvm"))
		Expect(*spec.StorageClass).To(Equal("fast"))

		configureLVMVolumeSpec(spec, "abcde")
		Expect(*spec.VolumeGroup).To(Equal("vg-fast"))
		Expect(*spec.Path).To(Equal("/dev/vg-fast/datalv-abcde"))
	})

	It("storageClass がない lvm ボリュームは従来どおりデフォルトの Volume Group を使う", func() {
		spec := &api.VolSpec{Type: strPtr("lvm"), Kind: strPtr("data")}
		Expect(applyStorageClassToVolumeSpec(spec)).To(Succeed())

		configureLVMVolumeSpec(spec, "abcde")
		Expect(*spec.VolumeGroup).To(Equal("datavg"))
	})

	It("type=ceph の storageClass は変更しない", func() {
		spec := &api.VolSpec{Type: strPtr("ceph"), StorageClass: strPtr("ssd")}
		Expect(applyStorageClassToVolumeSpec(spec)).To(Succeed())
		Expect(*spec.Type).To(Equal("ceph"))
		Expect(*spec.StorageClass).To(Equal("ssd"))
	})

	DescribeTable("不正な指定は ErrInvalidStorageClass になる",
		func(spec api.VolSpec) {
			err := applyStorageClassToVolumeSpec(&spec)
			Expect(err).To(MatchError(ErrInvalidStorageClass))
		},
		Entry("未定義のクラス名", api.VolSpec{StorageClass: strPtr("unknown"), Kind: strPtr("data")}),
		Entry("qcow2 との組み合わせ", api.VolSpec{Type: strPtr("qcow2"), StorageClass: strPtr("fast"), Kind: strPtr("data")}),
		Entry("os ボリューム", api.VolSpec{Type: strPtr("lvm"), StorageClass: strPtr("fast"), Kind: strPtr("os")}),
	)
})

func strPtr(value string) *string {
	return &value
}
