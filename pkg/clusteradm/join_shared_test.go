package clusteradm

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/pkg/marmotd"
)

// マスターの etcd に登録された、共有設定の例。
const joinSharedConfig = `{
  "domain": "labo.local",
  "etcd_url": "http://10.1.0.13:2379",
  "dns_listen_addr": "192.168.1.8:53",
  "overlay_mtu": 1442,
  "host-bridge-ip-net-addr": "192.168.1.0/24",
  "host-bridge-ip-addr-start": "192.168.1.170",
  "host-bridge-ip-addr-end": "192.168.1.189",
  "host-bridge-default": {"netmasklen": 24, "routes": [{"to": "default", "via": "192.168.1.1"}]},
  "storage_classes_enabled": true,
  "storage_classes": [{"name": "fast"}],
  "ceph_enabled": true
}`

func storeWithSharedConfig(shared string, overrides map[string]string) *fakeStore {
	s := &fakeStore{}
	if shared != "" {
		Expect(s.PutClusterConfig(json.RawMessage(shared), "hv1", 0)).To(Succeed())
	}
	for node, o := range overrides {
		Expect(s.PutNodeOverrides(node, json.RawMessage(o))).To(Succeed())
	}
	return s
}

var _ = Describe("join が使う共有設定の部品", func() {
	Describe("ReadClusterSharedConfig", func() {
		It("共有設定が登録されていなければ nil を返す（共有設定の導入前に作られたクラスタ）", func() {
			cluster, err := ReadClusterSharedConfig(&fakeStore{}, "hv2")

			Expect(err).NotTo(HaveOccurred())
			Expect(cluster).To(BeNil())
		})

		It("共有設定と、このノードの node_overrides を読み、実効値を作る", func() {
			store := storeWithSharedConfig(joinSharedConfig, map[string]string{
				"hv2": `{"dns_listen_addr":"0.0.0.0:53","overlay_mtu":1400}`,
				"hv9": `{"dns_listen_addr":"10.9.9.9:53"}`,
			})

			cluster, err := ReadClusterSharedConfig(store, "hv2")

			Expect(err).NotTo(HaveOccurred())
			Expect(cluster).NotTo(BeNil())
			Expect(string(cluster.Overrides)).To(Equal(`{"dns_listen_addr":"0.0.0.0:53","overlay_mtu":1400}`), "他のノードの node_overrides を読まないこと")
			Expect(string(cluster.Effective["dns_listen_addr"])).To(Equal(`"0.0.0.0:53"`), "node_overrides が、共有値を上書きすること")
			Expect(string(cluster.Effective["overlay_mtu"])).To(Equal("1400"))
			Expect(string(cluster.Effective["domain"])).To(Equal(`"labo.local"`), "上書きの無い項目は、共有値のままであること")
			var shared map[string]json.RawMessage
			Expect(json.Unmarshal(cluster.Shared, &shared)).To(Succeed())
			Expect(string(shared["dns_listen_addr"])).To(Equal(`"192.168.1.8:53"`), "Shared は、node_overrides の適用前の値であること")
		})

		It("このノードの node_overrides が無ければ、Overrides は空", func() {
			store := storeWithSharedConfig(joinSharedConfig, map[string]string{"hv9": `{"overlay_mtu":1000}`})

			cluster, err := ReadClusterSharedConfig(store, "hv2")

			Expect(err).NotTo(HaveOccurred())
			Expect(cluster.Overrides).To(BeEmpty())
			Expect(string(cluster.Effective["overlay_mtu"])).To(Equal("1442"))
		})

		It("ceph_enabled が true でも、このノードの /etc/ceph の有無に左右されない", func() {
			// ApplyClusterConfig は ceph_enabled=true のとき、実行したノードの /etc/ceph を検査する。join を実行する
			// ノードは、Ceph を使うノードとは限らないため、検証では ceph_enabled を除く
			cluster, err := ReadClusterSharedConfig(storeWithSharedConfig(joinSharedConfig, nil), "hv2")

			Expect(err).NotTo(HaveOccurred())
			Expect(string(cluster.Effective["ceph_enabled"])).To(Equal("true"), "実効値には、元の値を残すこと")
		})

		DescribeTable("marmotd を起動できない共有設定は、join の時点でエラーにする",
			func(shared string, overrides map[string]string, wantErr string) {
				cluster, err := ReadClusterSharedConfig(storeWithSharedConfig(shared, overrides), "hv2")

				Expect(err).To(MatchError(ContainSubstring(wantErr)))
				Expect(cluster).To(BeNil())
			},
			Entry("共有設定がオブジェクトでない", `[]`, nil, "共有設定"),
			Entry("ノード固有のキーを含む共有設定", `{"node_name":"hv9","host-bridge-ip-net-addr":"192.168.1.0/24"}`, nil, "node_name"),
			Entry("session_idle_timeout が不正", `{"session_idle_timeout":"forever"}`, nil, "session_idle_timeout"),
			Entry("node_overrides が host-bridge を上書きする", `{"domain":"d"}`, map[string]string{"hv2": `{"host-bridge-ip-addr-start":"192.168.1.200"}`}, "host-bridge-ip-addr-start"),
			Entry("node_overrides にノード固有のキー", `{"domain":"d"}`, map[string]string{"hv2": `{"default_underlay_interface":"br1"}`}, "default_underlay_interface"),
			Entry("ceph_enabled が真偽値でない", `{"ceph_enabled":"yes"}`, nil, "ceph_enabled"),
		)

		It("etcd の読み取りに失敗したら、エラーにする（共有設定が無いものとして扱わない）", func() {
			store := &fakeStore{clusterConfigErr: errors.New("timeout")}

			cluster, err := ReadClusterSharedConfig(store, "hv2")

			Expect(err).To(MatchError(ContainSubstring("共有設定を取得できません")))
			Expect(cluster).To(BeNil(), "読み取りの失敗を、共有設定が無いことと取り違えると、既定値で参加してしまう")
		})
	})

	Describe("HostBridgeDifferences", func() {
		var cluster *ClusterSharedConfig

		BeforeEach(func() {
			var err error
			cluster, err = ReadClusterSharedConfig(storeWithSharedConfig(joinSharedConfig, nil), "hv2")
			Expect(err).NotTo(HaveOccurred())
		})

		const sameHostBridge = `{"node_name":"hv2",
  "host-bridge-ip-net-addr": "192.168.1.0/24",
  "host-bridge-ip-addr-start": "192.168.1.170",
  "host-bridge-ip-addr-end": "192.168.1.189",
  "host-bridge-default": {"routes": [{"via": "192.168.1.1", "to": "default"}], "netmasklen": 24}}`

		It("クラスタの共有値と同じなら、差異は無い（キーの順序と空白は無視する）", func() {
			diffs, err := HostBridgeDifferences([]byte(sameHostBridge), cluster)

			Expect(err).NotTo(HaveOccurred())
			Expect(diffs).To(BeEmpty())
		})

		It("ローカルに host-bridge-* が無ければ、差異は無い", func() {
			diffs, err := HostBridgeDifferences([]byte(`{"node_name":"hv2"}`), cluster)

			Expect(err).NotTo(HaveOccurred())
			Expect(diffs).To(BeEmpty())
		})

		It("値が異なる項目だけを、ローカルとクラスタの値とともに返す", func() {
			local := `{"node_name":"hv2","host-bridge-ip-net-addr":"10.0.0.0/24","host-bridge-ip-addr-start":"192.168.1.170","host-bridge-default":{"netmasklen":16}}`

			diffs, err := HostBridgeDifferences([]byte(local), cluster)

			Expect(err).NotTo(HaveOccurred())
			Expect(diffs).To(HaveLen(2))
			Expect(diffs[0].Key).To(Equal("host-bridge-ip-net-addr"))
			Expect(diffs[0].Local).To(Equal(`"10.0.0.0/24"`))
			Expect(diffs[0].Shared).To(Equal(`"192.168.1.0/24"`))
			Expect(diffs[1].Key).To(Equal("host-bridge-default"))
			Expect(diffs[1].Local).To(Equal(`{"netmasklen":16}`))
			Expect(diffs[1].String()).To(And(ContainSubstring("host-bridge-default"), ContainSubstring("ローカル"), ContainSubstring("クラスタ")))
		})

		It("共有設定に無く、ローカルにだけある項目は、差異として返す（join すると、ローカルの値が捨てられる）", func() {
			noBridge, err := ReadClusterSharedConfig(storeWithSharedConfig(`{"domain":"d"}`, nil), "hv2")
			Expect(err).NotTo(HaveOccurred())

			diffs, err := HostBridgeDifferences([]byte(`{"host-bridge-ip-net-addr":"10.0.0.0/24"}`), noBridge)

			Expect(err).NotTo(HaveOccurred())
			Expect(diffs).To(HaveLen(1))
			Expect(diffs[0].Shared).To(Equal("（未設定）"))
		})

		It("host-bridge 以外の共有項目の差異は、返さない（node_overrides で維持できるため）", func() {
			local := `{"node_name":"hv2","domain":"other.example","dns_listen_addr":"1.1.1.1:53","overlay_mtu":1000}`

			diffs, err := HostBridgeDifferences([]byte(local), cluster)

			Expect(err).NotTo(HaveOccurred())
			Expect(diffs).To(BeEmpty())
		})

		It("クラスタに共有設定が無ければ（nil）、差異は無い", func() {
			diffs, err := HostBridgeDifferences([]byte(`{"host-bridge-ip-net-addr":"10.0.0.0/24"}`), nil)

			Expect(err).NotTo(HaveOccurred())
			Expect(diffs).To(BeEmpty())
		})

		It("marmotd.json が JSON オブジェクトでなければ、エラーにする", func() {
			_, err := HostBridgeDifferences([]byte(`[]`), cluster)

			Expect(err).To(HaveOccurred())
		})
	})

	Describe("CheckOverlayMTU", func() {
		cluster := func(overlayMTU string) *ClusterSharedConfig {
			shared := joinSharedConfig
			if overlayMTU != "" {
				return mustCluster(`{"host-bridge-ip-net-addr":"192.168.1.0/24","host-bridge-ip-addr-start":"192.168.1.170","host-bridge-ip-addr-end":"192.168.1.189","overlay_mtu":` + overlayMTU + `}`)
			}
			return mustCluster(shared)
		}

		DescribeTable("このノードが、クラスタの overlay_mtu のパケットを運べるか",
			func(nodeMTU int, clusterMTU string, tooSmall bool) {
				check, err := CheckOverlayMTU(nodeMTU, cluster(clusterMTU))

				Expect(err).NotTo(HaveOccurred())
				Expect(check.TooSmall()).To(Equal(tooSmall))
			},
			Entry("ノードの方が大きい", 8942, "1442", false),
			Entry("同じ", 1442, "1442", false),
			Entry("ノードの方が小さい（運べない）", 1400, "1442", true),
			Entry("1 だけ小さい", 1441, "1442", true),
		)

		It("クラスタに overlay_mtu が無ければ、小さいとは言わない", func() {
			c := mustCluster(`{"host-bridge-ip-net-addr":"192.168.1.0/24","host-bridge-ip-addr-start":"192.168.1.170","host-bridge-ip-addr-end":"192.168.1.189"}`)

			check, err := CheckOverlayMTU(1000, c)

			Expect(err).NotTo(HaveOccurred())
			Expect(check.ClusterOverlayMTU).To(BeZero())
			Expect(check.TooSmall()).To(BeFalse())
		})

		It("クラスタに共有設定が無ければ（nil）、小さいとは言わない", func() {
			check, err := CheckOverlayMTU(1000, nil)

			Expect(err).NotTo(HaveOccurred())
			Expect(check.TooSmall()).To(BeFalse())
		})

		It("このノードの node_overrides の overlay_mtu を、クラスタの値として使う", func() {
			store := storeWithSharedConfig(joinSharedConfig, map[string]string{"hv2": `{"overlay_mtu":1300}`})
			c, err := ReadClusterSharedConfig(store, "hv2")
			Expect(err).NotTo(HaveOccurred())

			check, err := CheckOverlayMTU(1350, c)

			Expect(err).NotTo(HaveOccurred())
			Expect(check.ClusterOverlayMTU).To(Equal(1300), "共有値の 1442 ではなく、このノードの上書き値であること")
			Expect(check.TooSmall()).To(BeFalse())
		})

		It("overlay_mtu が整数でなければ、エラーにする", func() {
			c := &ClusterSharedConfig{Effective: map[string]json.RawMessage{"overlay_mtu": json.RawMessage(`"big"`)}}

			_, err := CheckOverlayMTU(1500, c)

			Expect(err).To(MatchError(ContainSubstring("overlay_mtu")))
		})

		It("クラスタの overlay_mtu が未設定（0）のときは、ノード側の値に関わらず、小さいとは言わない", func() {
			// join が渡す値は、常に 576 以上だが、MTUCheck は公開型なので、範囲外の値でも、未設定を「小さい」としない
			for _, nodeMTU := range []int{-1, 0, 1, 576} {
				Expect(MTUCheck{NodeOverlayMTU: nodeMTU, ClusterOverlayMTU: 0}.TooSmall()).To(BeFalse(), "NodeOverlayMTU=%d", nodeMTU)
			}
			Expect(MTUCheck{NodeOverlayMTU: 0, ClusterOverlayMTU: 1}.TooSmall()).To(BeTrue(), "未設定でなければ、比較すること")
		})

		It("警告の文に、両方の値を含める", func() {
			check := MTUCheck{NodeOverlayMTU: 1400, ClusterOverlayMTU: 1442}

			Expect(check.String()).To(And(ContainSubstring("1400"), ContainSubstring("1442")))
		})
	})

	Describe("NodeSideConfig", func() {
		const full = `{
  "node_name": "hv2",
  "etcd_url": "http://127.0.0.1:2379",
  "default_underlay_interface": "eth0",
  "os_volume_group": "vg-os",
  "iscsi_server": true,
  "domain": "labo.local",
  "overlay_mtu": 1000,
  "host-bridge-ip-net-addr": "10.0.0.0/24",
  "storage_classes_enabled": true,
  "storage_classes": [{"name": "fast", "volume_group": "vg-fast"}]
}`

		It("ノード固有の項目だけを残し、etcd_url と default_underlay_interface を、指定した値にする", func() {
			config, removed, unclassified, err := NodeSideConfig([]byte(full), "http://10.1.0.13:2379", "br0")

			Expect(err).NotTo(HaveOccurred())
			Expect(unclassified).To(BeEmpty())
			Expect(removed).To(ConsistOf("domain", "overlay_mtu", "host-bridge-ip-net-addr", "storage_classes_enabled"),
				"storage_classes は、ノード側（volume_group 付き）に残るため、取り除いたキーに含めない")
			keys, values, err := parseJSONObject(config)
			Expect(err).NotTo(HaveOccurred())
			Expect(keys).To(Equal([]string{"node_name", "etcd_url", "default_underlay_interface", "os_volume_group", "iscsi_server", "storage_classes"}), "キーの順序を保つこと")
			Expect(string(values["etcd_url"])).To(Equal(`"http://10.1.0.13:2379"`))
			Expect(string(values["default_underlay_interface"])).To(Equal(`"br0"`))
			Expect(string(values["os_volume_group"])).To(Equal(`"vg-os"`))
			Expect(string(values["node_name"])).To(Equal(`"hv2"`))
		})

		It("storage_classes は、ノード側に volume_group を残す", func() {
			config, _, _, err := NodeSideConfig([]byte(full), "http://10.1.0.13:2379", "br0")
			Expect(err).NotTo(HaveOccurred())

			_, values, _ := parseJSONObject(config)
			var classes []map[string]string
			Expect(json.Unmarshal(values["storage_classes"], &classes)).To(Succeed())
			Expect(classes).To(Equal([]map[string]string{{"name": "fast", "volume_group": "vg-fast"}}))
		})

		It("認識できないキーは、ノード側に残し、報告する", func() {
			config, _, unclassified, err := NodeSideConfig([]byte(`{"node_name":"hv2","typo_key":1}`), "http://x:2379", "br0")

			Expect(err).NotTo(HaveOccurred())
			Expect(unclassified).To(Equal([]string{"typo_key"}))
			keys, _, _ := parseJSONObject(config)
			Expect(keys).To(ContainElement("typo_key"), "取りこぼさないこと")
		})

		It("marmotd.json が JSON オブジェクトでなければ、エラーにする", func() {
			_, _, _, err := NodeSideConfig([]byte(`[]`), "http://x:2379", "br0")

			Expect(err).To(HaveOccurred())
		})

		It("結果は、marmotd が、ノード固有の設定として読める（共有項目の警告が出ない）", func() {
			config, _, _, err := NodeSideConfig([]byte(full), "http://10.1.0.13:2379", "br0")
			Expect(err).NotTo(HaveOccurred())
			path := filepath.Join(GinkgoT().TempDir(), "marmotd.json")
			Expect(os.WriteFile(path, config, 0o600)).To(Succeed())

			ignored := marmotd.IgnoredLocalSharedKeys(config)

			Expect(ignored).To(BeEmpty(), "共有項目が残っていると、marmotd は、起動のたびに警告を出す")
		})
	})

	Describe("ClusterConfigCacheFor", func() {
		It("共有設定と node_overrides から、初回のキャッシュの内容を作る", func() {
			store := storeWithSharedConfig(joinSharedConfig, map[string]string{"hv2": `{"overlay_mtu":1400}`})
			cluster, err := ReadClusterSharedConfig(store, "hv2")
			Expect(err).NotTo(HaveOccurred())

			cache := ClusterConfigCacheFor("hv2", cluster)

			Expect(cache).NotTo(BeNil())
			Expect(cache.NodeName).To(Equal("hv2"))
			Expect(string(cache.Overrides)).To(Equal(`{"overlay_mtu":1400}`))
			path := filepath.Join(GinkgoT().TempDir(), "cache.json")
			Expect(marmotd.WriteClusterConfigCache(path, *cache)).To(Succeed())
			read, err := marmotd.ReadClusterConfigCache(path, "hv2")
			Expect(err).NotTo(HaveOccurred(), "marmotd が、読めるキャッシュであること")
			Expect(string(read.Overrides)).To(Equal(`{"overlay_mtu":1400}`))
			_, err = marmotd.ReadClusterConfigCache(path, "hv9")
			Expect(err).To(HaveOccurred(), "別のノード名では、使えないこと")
		})

		It("キャッシュに、TLS の中身を含めない", func() {
			store := storeWithSharedConfig(joinSharedConfig, nil)
			Expect(store.PutClusterTLS([]byte("CERT"), []byte("PRIVATE KEY MATERIAL"), "hv1")).To(Succeed())
			cluster, err := ReadClusterSharedConfig(store, "hv2")
			Expect(err).NotTo(HaveOccurred())

			cache := ClusterConfigCacheFor("hv2", cluster)

			data, err := json.Marshal(cache)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).NotTo(ContainSubstring("PRIVATE KEY MATERIAL"))
			Expect(string(data)).NotTo(ContainSubstring("cert_pem"))
		})

		It("共有設定が無ければ（nil）、キャッシュを作らない", func() {
			Expect(ClusterConfigCacheFor("hv2", nil)).To(BeNil())
		})
	})
})

// mustCluster は、共有設定の JSON から、ClusterSharedConfig を作る（検証を通す）。
func mustCluster(shared string) *ClusterSharedConfig {
	GinkgoHelper()
	store := &fakeStore{}
	Expect(store.PutClusterConfig(json.RawMessage(shared), "hv1", 0)).To(Succeed())
	cluster, err := ReadClusterSharedConfig(store, "hv2")
	Expect(err).NotTo(HaveOccurred())
	return cluster
}
