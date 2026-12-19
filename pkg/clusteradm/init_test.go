package clusteradm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

// ファイルが存在しないことを確認する。
func expectNotExist(path string, description string) {
	GinkgoHelper()
	_, err := os.Stat(path)
	Expect(os.IsNotExist(err)).To(BeTrue(), description)
}

// 証明書と鍵のファイルを作り、それらのパスを tls_cert_file / tls_key_file に持つ marmotd.json を書く。
func writeConfigWithTLS(f *fixture) (certPath, keyPath, config string) {
	GinkgoHelper()
	certPath, keyPath = filepath.Join(f.dir, "marmot.crt"), filepath.Join(f.dir, "marmot.key")
	Expect(os.WriteFile(certPath, []byte(syncCert), 0o600)).To(Succeed())
	Expect(os.WriteFile(keyPath, []byte(syncKey), 0o600)).To(Succeed())
	config = strings.Replace(initTestConfig, `"domain"`, `"tls_cert_file": "`+certPath+`", "tls_key_file": "`+keyPath+`", "domain"`, 1)
	Expect(os.WriteFile(f.env.ConfigPath, []byte(config), 0o600)).To(Succeed())
	return certPath, keyPath, config
}

var _ = Describe("maadm cluster init", func() {
	var (
		f   *fixture
		out *bytes.Buffer
	)

	// run は、Init を実行する。opts を省略すると、既定のオプションで実行する。
	run := func(opts ...InitOptions) error {
		o := InitOptions{}
		if len(opts) > 0 {
			o = opts[0]
		}
		return Init(context.Background(), f.env, o, out)
	}

	BeforeEach(func() {
		f = newInitFixture(GinkgoT())
		out = &bytes.Buffer{}
	})

	Describe("成功したとき", func() {
		It("クラスタ情報を保存し、etcd の公開設定と marmotd.json を更新して、join のコマンドを表示する", func() {
			Expect(run()).To(Succeed(), out.String())

			Expect(f.store.info).NotTo(BeNil())
			Expect(f.store.info.ClusterId).To(Equal("6f1c0c0e-test"))
			Expect(f.store.info.MasterNode).To(Equal("hv3"))

			dropIn, err := os.ReadFile(f.env.DropInPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(dropIn)).To(ContainSubstring("--listen-client-urls http://10.1.0.13:2379 --advertise-client-urls http://10.1.0.13:2379"))
			Expect(string(dropIn)).To(ContainSubstring("After=network-online.target"), "IP が割り当てられる前に etcd を起動しないこと")
			Expect(string(dropIn)).To(ContainSubstring(`grep -qF "inet 10.1.0.13/"`), "待ち受け IP の割り当てを待つこと")
			Expect(string(dropIn)).To(ContainSubstring("$$(seq 1 60)"), "systemd が $ を展開しないよう $$ と書くこと")

			var cfg map[string]json.RawMessage
			Expect(json.Unmarshal([]byte(f.config(GinkgoT())), &cfg)).To(Succeed())
			Expect(string(cfg["etcd_url"])).To(Equal(`"http://10.1.0.13:2379"`))
			Expect(string(cfg["default_underlay_interface"])).To(Equal(`"br0"`))

			bak, err := os.ReadFile(f.env.ConfigPath + ".bak")
			Expect(err).NotTo(HaveOccurred(), "marmotd.json.bak が作られていること")
			Expect(string(bak)).To(Equal(initTestConfig), ".bak は元のファイルと同じであること")

			Expect(f.calls).To(Equal([]string{"daemon-reload", "restart etcd.service", "restart marmot.service"}))
			Expect(out.String()).To(ContainSubstring("CLUSTER-ID: 6f1c0c0e-test"))
			Expect(out.String()).To(ContainSubstring("maadm cluster join 6f1c0c0e-test --master-node 10.1.0.13 --underlay-interface br0"))
		})

		It("--etcd-ip と --underlay-interface の指定を使う", func() {
			f.env.InterfaceIPv4 = func(name string) (string, error) {
				if name == "enp2s0" {
					return "172.16.0.201", nil
				}
				return "", errors.New("no such interface")
			}
			Expect(run(InitOptions{EtcdIP: "192.168.1.5", UnderlayInterface: "enp2s0"})).To(Succeed())

			Expect(f.config(GinkgoT())).To(ContainSubstring(`"etcd_url": "http://192.168.1.5:2379"`))
			Expect(f.config(GinkgoT())).To(ContainSubstring(`"default_underlay_interface": "enp2s0"`))
		})

		It("marmotd を、ちょうど 1 回だけ再起動する（共有設定が etcd に入った後）", func() {
			Expect(run()).To(Succeed())

			restarts := 0
			for _, c := range f.calls {
				if c == "restart marmot.service" {
					restarts++
				}
			}
			Expect(restarts).To(Equal(1), "calls = %v", f.calls)
		})

		It("ノード固有の項目（値とキーの順序）を保ち、共有項目だけを marmotd.json から取り除く", func() {
			Expect(run()).To(Succeed())

			var got, orig map[string]json.RawMessage
			Expect(json.Unmarshal([]byte(f.config(GinkgoT())), &got)).To(Succeed())
			Expect(json.Unmarshal([]byte(initTestConfig), &orig)).To(Succeed())

			keptKeys := []string{"node_name", "dns_listen_addr", "os_volume_group", "data_volume_group", "iscsi_server", "storage_classes"}
			for _, k := range keptKeys {
				gotValue, _ := json.Marshal(got[k])
				origValue, _ := json.Marshal(orig[k])
				Expect(string(gotValue)).To(Equal(string(origValue)), "ノード固有のキー %q が変わっている", k)
			}

			var classes []map[string]string
			Expect(json.Unmarshal(got["storage_classes"], &classes)).To(Succeed())
			Expect(classes).To(Equal([]map[string]string{{"name": "fast", "volume_group": "vg-fast"}}),
				"storage_classes は、ノード側に volume_group を保つこと")

			removedKeys := []string{"domain", "os_images", "storage_classes_enabled",
				"host-bridge-ip-net-addr", "host-bridge-ip-addr-start", "host-bridge-ip-addr-end", "host-bridge-default"}
			for _, k := range removedKeys {
				Expect(got).NotTo(HaveKey(k), "共有のキー %q は、marmotd.json から取り除かれること", k)
			}
			Expect(got).To(HaveLen(len(keptKeys)+2), "etcd_url と default_underlay_interface を加えた数であること。 marmotd.json:\n%s", f.config(GinkgoT()))
			Expect(strings.TrimSpace(f.config(GinkgoT()))).To(HavePrefix("{\n  \"node_name\""), "キーの順序が保たれること")
		})

		It("既存の etcd の drop-in を、ロールバックで復元できるよう、退避する", func() {
			Expect(os.MkdirAll(filepath.Dir(f.env.DropInPath), 0o755)).To(Succeed())
			const orig = "[Service]\nEnvironment=\"DAEMON_ARGS=--name old\"\n"
			Expect(os.WriteFile(f.env.DropInPath, []byte(orig), 0o644)).To(Succeed())
			f.store.putErr = errors.New("put failed")

			Expect(run()).NotTo(Succeed())

			got, err := os.ReadFile(f.env.DropInPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(got)).To(Equal(orig), "drop-in が、元の内容に戻ること")
		})
	})

	Describe("共有設定の投入", func() {
		It("共有設定（公開 URL の etcd_url、名前だけの storage_classes）を etcd に入れ、cluster-config.json を書き出す", func() {
			Expect(run()).To(Succeed(), out.String())

			shared := f.storedSharedConfig(GinkgoT())
			Expect(string(shared["domain"])).To(Equal(`"labo.local"`))
			Expect(string(shared["host-bridge-ip-addr-start"])).To(Equal(`"192.168.1.170"`))
			Expect(string(shared["etcd_url"])).To(Equal(`"http://10.1.0.13:2379"`), "共有設定の etcd_url は、公開 URL であること")

			var classes []map[string]any
			Expect(json.Unmarshal(shared["storage_classes"], &classes)).To(Succeed())
			Expect(classes).To(HaveLen(1))
			Expect(classes[0]).To(HaveKeyWithValue("name", "fast"))
			Expect(classes[0]).NotTo(HaveKey("volume_group"), "共有側の storage_classes は、名前だけであること")

			for _, nodeKey := range []string{"node_name", "os_volume_group", "data_volume_group", "iscsi_server", "default_underlay_interface"} {
				Expect(shared).NotTo(HaveKey(nodeKey), "ノード固有のキー %q は、共有設定に入らないこと", nodeKey)
			}
			record, _, err := f.store.GetClusterConfig()
			Expect(err).NotTo(HaveOccurred())
			Expect(record.UpdatedBy).To(Equal("hv3"), "更新者は、ノード名であること")

			info, err := os.Stat(f.clusterConfigFile())
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
			file, err := ReadClusterConfigFile(f.clusterConfigFile())
			Expect(err).NotTo(HaveOccurred())
			Expect(file.Validate()).To(Succeed(), "書き出した cluster-config.json は、push の検証を通ること")
			Expect(string(file.Shared["domain"])).To(Equal(`"labo.local"`))
			Expect(file.NodeOverrides).To(BeEmpty())
			Expect(f.store.clusterTLS).To(BeNil(), "marmotd.json に tls_* が無ければ、TLS は保存しないこと")
		})

		It("書き出した cluster-config.json は、etcd との差分が無い", func() {
			Expect(run()).To(Succeed())

			var diff bytes.Buffer
			Expect(ClusterConfigDiff(context.Background(), f.env, ClusterConfigDiffOptions{File: f.clusterConfigFile()}, &diff)).To(Succeed())
			Expect(diff.String()).To(ContainSubstring("差分はありません"))
		})

		It("元のパスの TLS の証明書と鍵を etcd に保存し、etcd 上のパスは書き出し先にする", func() {
			certPath, keyPath, _ := writeConfigWithTLS(f)

			Expect(run()).To(Succeed(), out.String())

			Expect(f.store.clusterTLS).NotTo(BeNil())
			Expect(f.store.clusterTLS.CertPEM).To(Equal(syncCert))
			Expect(f.store.clusterTLS.KeyPEM).To(Equal(syncKey))
			shared := f.storedSharedConfig(GinkgoT())
			Expect(string(shared["tls_cert_file"])).To(Equal(`"/etc/marmot/tls/cluster.crt"`))
			Expect(string(shared["tls_key_file"])).To(Equal(`"/etc/marmot/tls/cluster.key"`))
			Expect(f.config(GinkgoT())).NotTo(ContainSubstring("tls_"), "marmotd.json に tls_* が残らないこと")

			Expect(out.String()).NotTo(ContainSubstring("PRIVATE KEY"), "出力に鍵が漏れないこと")
			Expect(out.String()).NotTo(ContainSubstring(keyPath), "出力に鍵のパスが漏れないこと")
			Expect(len(f.store.configWrites)).To(BeNumerically(">=", 2))
			Expect(f.store.configWrites[0]).To(Equal("put-tls"), "TLS は、共有設定より先に保存すること")

			file, err := ReadClusterConfigFile(f.clusterConfigFile())
			Expect(err).NotTo(HaveOccurred())
			Expect(string(file.Shared["tls_cert_file"])).To(Equal(`"`+certPath+`"`), "以降の push のため、cluster-config.json は元のパスを保つこと")
		})

		It("既存の cluster-config.json は、タイムスタンプ付きの .bak へ退避してから作る", func() {
			Expect(os.WriteFile(f.clusterConfigFile(), []byte(`{"domain":"previous-cluster"}`), 0o600)).To(Succeed())

			Expect(run()).To(Succeed(), out.String())

			backups, err := filepath.Glob(f.clusterConfigFile() + ".*.bak")
			Expect(err).NotTo(HaveOccurred())
			Expect(backups).To(HaveLen(1))
			Expect(backups[0]).To(HaveSuffix(".20261106000000.bak"))
			data, err := os.ReadFile(backups[0])
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(Equal(`{"domain":"previous-cluster"}`), "退避したファイルは、前の内容を保つこと")

			file, err := ReadClusterConfigFile(f.clusterConfigFile())
			Expect(err).NotTo(HaveOccurred())
			Expect(string(file.Shared["domain"])).To(Equal(`"labo.local"`), "新しい cluster-config.json に置き換わること")
			Expect(out.String()).To(ContainSubstring(backups[0]), "退避先を表示すること")
		})
	})

	Describe("既にクラスタが有効なとき", func() {
		BeforeEach(func() {
			f.store.info = &api.ClusterInfo{ClusterId: "existing-id", MasterNode: "hv3"}
		})

		It("何も変更せず、既存の CLUSTER-ID を表示して正常終了する（冪等）", func() {
			Expect(run()).To(Succeed())

			Expect(out.String()).To(ContainSubstring("existing-id"))
			Expect(f.config(GinkgoT())).To(Equal(initTestConfig))
			Expect(f.calls).To(BeEmpty())
			expectNotExist(f.env.DropInPath, "drop-in を作らないこと")
		})

		It("cluster-config.json も etcd の共有設定も、変更しない", func() {
			Expect(run()).To(Succeed())

			expectNotExist(f.clusterConfigFile(), "cluster-config.json を作らないこと")
			Expect(f.store.clusterConfig).To(BeNil())
			Expect(f.store.configWrites).To(BeEmpty())
			Expect(f.config(GinkgoT())).To(Equal(initTestConfig), "marmotd.json を変更しないこと")
		})
	})

	Describe("--dry-run", func() {
		It("何も変更しない", func() {
			Expect(run(InitOptions{DryRun: true})).To(Succeed())

			Expect(f.config(GinkgoT())).To(Equal(initTestConfig))
			Expect(f.calls).To(BeEmpty())
			Expect(f.store.info).To(BeNil())
			expectNotExist(f.env.DropInPath, "drop-in を作らないこと")
		})

		It("共有設定の計画を表示し、cluster-config.json も etcd も書かない", func() {
			Expect(run(InitOptions{DryRun: true})).To(Succeed())

			for _, want := range []string{"共有項目", "cluster-config.json", "共有設定"} {
				Expect(out.String()).To(ContainSubstring(want), "計画に %q が含まれること", want)
			}
			expectNotExist(f.clusterConfigFile(), "cluster-config.json を書かないこと")
			Expect(f.store.clusterConfig).To(BeNil())
			Expect(f.store.configWrites).To(BeEmpty())
		})
	})

	Describe("確認プロンプトを拒否したとき", func() {
		It("エラーで終了し、何も変更しない", func() {
			Expect(run(InitOptions{Confirm: func(string) bool { return false }})).NotTo(Succeed())

			Expect(f.config(GinkgoT())).To(Equal(initTestConfig))
			Expect(f.calls).To(BeEmpty())
		})
	})

	DescribeTable("事前チェックのエラーでは、何も変更しない",
		func(mod func(f *fixture), opts InitOptions) {
			mod(f)

			Expect(run(opts)).NotTo(Succeed())

			Expect(f.config(GinkgoT())).To(Equal(initTestConfig))
			Expect(f.calls).To(BeEmpty())
			expectNotExist(f.env.DropInPath, "drop-in を作らないこと")
		},
		Entry("root でない", func(f *fixture) { f.root = false }, InitOptions{}),
		Entry("etcd が停止している", func(f *fixture) { f.active[EtcdUnit] = false }, InitOptions{}),
		Entry("marmot が停止している", func(f *fixture) { f.active[MarmotUnit] = false }, InitOptions{}),
		Entry("存在しないインターフェース", func(f *fixture) {}, InitOptions{UnderlayInterface: "nope0"}),
		Entry("IP アドレスでない etcd IP", func(f *fixture) {}, InitOptions{EtcdIP: "not-an-ip"}),
		Entry("IPv6 の etcd IP", func(f *fixture) {}, InitOptions{EtcdIP: "fe80::1"}),
		Entry("etcd に接続できない", func(f *fixture) {
			f.env.OpenStore = func(string) (ClusterStore, error) { return nil, errors.New("refused") }
		}, InitOptions{}),
	)

	DescribeTable("共有設定の検証は、変更を始める前に失敗する",
		func(config func(f *fixture) string, wantErr string) {
			cfg := config(f)
			Expect(os.WriteFile(f.env.ConfigPath, []byte(cfg), 0o600)).To(Succeed())

			err := run()

			Expect(err).To(MatchError(ContainSubstring(wantErr)))
			Expect(f.config(GinkgoT())).To(Equal(cfg), "marmotd.json を変更しないこと")
			Expect(f.calls).To(BeEmpty(), "etcd の再起動などを、始める前に失敗すること")
			Expect(f.store.info).To(BeNil())
			Expect(f.store.clusterConfig).To(BeNil())
			expectNotExist(f.env.DropInPath, "drop-in を作らないこと")
			expectNotExist(f.clusterConfigFile(), "cluster-config.json を作らないこと")
		},
		Entry("host-bridge-ip-* が無い", func(*fixture) string { return testConfig }, "host-bridge-ip-net-addr"),
		Entry("認識できないキー", func(*fixture) string {
			return strings.Replace(initTestConfig, `"domain"`, `"typo_key": 1, "domain"`, 1)
		}, "typo_key"),
		Entry("TLS のファイルを読めない", func(f *fixture) string {
			return strings.Replace(initTestConfig, `"domain"`, `"tls_cert_file": "`+filepath.Join(f.dir, "none.crt")+`", "tls_key_file": "`+filepath.Join(f.dir, "none.key")+`", "domain"`, 1)
		}, "TLS"),
		Entry("tls_* が片方だけ", func(f *fixture) string {
			return strings.Replace(initTestConfig, `"domain"`, `"tls_cert_file": "/x.crt", "domain"`, 1)
		}, "tls_"),
	)

	Describe("etcd の再起動の環境変数", func() {
		It("競合する環境変数を、drop-in の UnsetEnvironment で無効化する", func() {
			Expect(run()).To(Succeed())

			dropIn, err := os.ReadFile(f.env.DropInPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(dropIn)).To(ContainSubstring("UnsetEnvironment=ETCD_LISTEN_CLIENT_URLS ETCD_ADVERTISE_CLIENT_URLS"))
		})

		It("競合する環境変数があれば、警告に表示する（関係の無い変数は表示しない）", func() {
			f.env.EtcdEnvironment = func() (string, error) {
				return "DAEMON_ARGS= ETCD_NAME=hv1 ETCD_LISTEN_CLIENT_URLS=http://0.0.0.0:2379 ETCD_ADVERTISE_CLIENT_URLS=http://0.0.0.0:2379", nil
			}
			Expect(run(InitOptions{DryRun: true})).To(Succeed())

			for _, want := range []string{"ETCD_LISTEN_CLIENT_URLS=http://0.0.0.0:2379", "ETCD_ADVERTISE_CLIENT_URLS=http://0.0.0.0:2379", "UnsetEnvironment"} {
				Expect(out.String()).To(ContainSubstring(want))
			}
			Expect(out.String()).NotTo(ContainSubstring("ETCD_NAME"), "関係の無い変数を表示しないこと")
		})

		It("競合する環境変数が無ければ、警告を表示しない", func() {
			f.env.EtcdEnvironment = func() (string, error) { return "DAEMON_ARGS= ETCD_NAME=hv1", nil }
			Expect(run(InitOptions{DryRun: true})).To(Succeed())

			Expect(out.String()).NotTo(ContainSubstring("注意"))
		})

		It("環境変数の取得に失敗しても、init を続ける", func() {
			f.env.EtcdEnvironment = func() (string, error) { return "", errors.New("systemctl failed") }

			Expect(run()).To(Succeed())
		})
	})

	Describe("途中で失敗したとき（ロールバック）", func() {
		It("etcd のヘルスチェックに失敗したら、marmotd.json を変えず、drop-in を戻し、marmot に触れない", func() {
			f.healthErr = errors.New("unhealthy")

			Expect(run()).NotTo(Succeed())

			Expect(f.config(GinkgoT())).To(Equal(initTestConfig))
			expectNotExist(f.env.DropInPath, "drop-in がロールバックで消えること")
			Expect(f.store.info).To(BeNil(), "クラスタ情報を保存しないこと")
			Expect(strings.Join(f.calls, ",")).NotTo(ContainSubstring(MarmotUnit), "etcd のみ再起動し、marmot には触れないこと")
		})

		It("クラスタ情報を保存できなければ、marmotd.json と drop-in を戻し、etcd と marmot を再起動する", func() {
			f.store.putErr = errors.New("put failed")

			Expect(run()).NotTo(Succeed())

			Expect(f.config(GinkgoT())).To(Equal(initTestConfig), "marmotd.json が復元されること")
			expectNotExist(f.env.DropInPath, "drop-in がロールバックで消えること")
			Expect(strings.Join(f.calls, ",")).To(HaveSuffix("restart etcd.service,restart marmot.service"))
		})

		It("marmot の起動に失敗したら、保存したクラスタ情報を削除し、marmotd.json を戻す", func() {
			f.env.Systemctl = func(args ...string) error {
				f.calls = append(f.calls, strings.Join(args, " "))
				if len(f.calls) == 3 && args[1] == MarmotUnit {
					return errors.New("start failed")
				}
				return nil
			}

			Expect(run()).NotTo(Succeed())

			Expect(f.config(GinkgoT())).To(Equal(initTestConfig))
			Expect(f.store.deleted).To(BeTrue())
			Expect(f.store.info).To(BeNil(), "クラスタ情報がロールバックで削除されること")
		})

		DescribeTable("投入した共有設定、TLS、cluster-config.json、marmotd.json を、すべて元に戻す",
			func(fail func(f *fixture)) {
				_, _, cfg := writeConfigWithTLS(f)
				previous := `{"domain":"previous-cluster"}`
				Expect(os.WriteFile(f.clusterConfigFile(), []byte(previous), 0o600)).To(Succeed())
				fail(f)

				Expect(run()).NotTo(Succeed())

				Expect(f.config(GinkgoT())).To(Equal(cfg), "marmotd.json が復元されること")
				Expect(f.store.clusterConfig).To(BeNil(), "etcd の共有設定が削除されること")
				Expect(f.store.clusterTLS).To(BeNil(), "etcd の TLS が削除されること")
				Expect(f.store.info).To(BeNil(), "etcd のクラスタ情報が削除されること")
				data, err := os.ReadFile(f.clusterConfigFile())
				Expect(err).NotTo(HaveOccurred())
				Expect(string(data)).To(Equal(previous), "前の cluster-config.json が復元されること")
				backups, _ := filepath.Glob(f.clusterConfigFile() + ".*.bak")
				Expect(backups).To(BeEmpty(), "タイムスタンプ付きの退避ファイルが、残らず、元の場所へ戻ること")
			},
			Entry("クラスタ情報を保存できない", func(f *fixture) { f.store.putErr = errors.New("put failed") }),
			Entry("marmot が起動しない", func(f *fixture) { f.active[MarmotUnit] = false }),
		)

		It("前の cluster-config.json が無ければ、ロールバックで cluster-config.json を残さない", func() {
			f.store.putErr = errors.New("put failed")

			Expect(run()).NotTo(Succeed())

			expectNotExist(f.clusterConfigFile(), "cluster-config.json がロールバックで消えること")
		})

		It("共有設定を etcd に書けなければ、marmotd.json、cluster-config.json、drop-in を戻す", func() {
			f.store.clusterConfigErr = errors.New("etcd write failed")

			Expect(run()).NotTo(Succeed())

			Expect(f.config(GinkgoT())).To(Equal(initTestConfig), "marmotd.json が復元されること")
			expectNotExist(f.clusterConfigFile(), "cluster-config.json が消えること")
			expectNotExist(f.env.DropInPath, "etcd の drop-in がロールバックされること")
		})

		DescribeTable("etcd が保存した後に応答を返せずエラーとなっても、保存した内容を取り消す",
			func(fail func(f *fixture)) {
				writeConfigWithTLS(f)
				fail(f)

				Expect(run()).NotTo(Succeed())

				Expect(f.store.clusterConfig).To(BeNil(), "etcd の共有設定が取り消されること")
				Expect(f.store.clusterTLS).To(BeNil(), "etcd の TLS が取り消されること")
			},
			Entry("共有設定", func(f *fixture) { f.store.configPutAckErr = errors.New("timeout") }),
			Entry("TLS", func(f *fixture) { f.store.tlsPutAckErr = errors.New("timeout") }),
		)
	})

	Describe("etcd に、すでに共有設定があるとき", func() {
		BeforeEach(func() {
			f.store.clusterConfig = &db.ClusterConfigRecord{Config: json.RawMessage(`{"domain":"other"}`)}
			f.store.clusterConfigRev = 1
		})

		It("エラーで終了し、既存の共有設定を削除しない", func() {
			Expect(run()).NotTo(Succeed())

			Expect(f.store.clusterConfig).NotTo(BeNil(), "既存の共有設定を削除しないこと")
		})

		It("既存の共有設定と TLS を、変更も削除もしない", func() {
			writeConfigWithTLS(f)
			f.store.clusterTLS = &db.ClusterTLS{CertPEM: "orig-cert", KeyPEM: "orig-key"}

			Expect(run()).NotTo(Succeed())

			Expect(f.store.clusterConfig).NotTo(BeNil(), "既存の共有設定を削除しないこと")
			Expect(f.store.clusterTLS).NotTo(BeNil())
			Expect(f.store.clusterTLS.CertPEM).To(Equal("orig-cert"), "既存の TLS を保つこと")
			Expect(f.store.clusterTLS.KeyPEM).To(Equal("orig-key"), "既存の TLS を保つこと")
		})
	})

	Describe("etcd の共有設定を読めないとき", func() {
		It("TLS を書く前に中止し、既存の TLS を保つ", func() {
			writeConfigWithTLS(f)
			f.store.clusterConfigErr = errors.New("decode failure")
			f.store.clusterTLS = &db.ClusterTLS{CertPEM: "orig-cert", KeyPEM: "orig-key"}

			Expect(run()).NotTo(Succeed())

			Expect(f.store.clusterTLS).NotTo(BeNil())
			Expect(f.store.clusterTLS.CertPEM).To(Equal("orig-cert"), "既存の TLS を保つこと")
			Expect(f.store.clusterTLS.KeyPEM).To(Equal("orig-key"), "既存の TLS を保つこと")
		})
	})
})

// updateJSONStrings は、init のための関数ではなく、maadm の設定ファイル更新の部品。標準の testing のまま残す。
func TestUpdateJSONStringsAddsMissingKey(t *testing.T) {
	out, err := updateJSONStrings([]byte(`{"a":1}`), map[string]string{"b": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"a": 1`) || !strings.Contains(string(out), `"b": "x"`) {
		t.Fatalf("out = %s", out)
	}
}
