package controller

import (
	"bytes"
	"errors"
	"log/slog"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// デフォルトロガーの出力を取得し、テスト終了時に元へ戻す。
func captureNetworkLoadBalancerLogs() *bytes.Buffer {
	GinkgoHelper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	DeferCleanup(func() { slog.SetDefault(old) })
	return &buf
}

// 再試行設定のグローバル変数をテスト終了時に元へ戻す。
func restoreNetworkLoadBalancerSettings() {
	GinkgoHelper()
	retryMax := networkLoadBalancerApplyRetryMax
	backoff := networkLoadBalancerApplyRetryBackoffSeconds
	DeferCleanup(func() {
		networkLoadBalancerApplyRetryMax = retryMax
		networkLoadBalancerApplyRetryBackoffSeconds = backoff
	})
}

var _ = Describe("NetworkLoadBalancer コントローラー", func() {
	Describe("環境変数による設定", func() {
		BeforeEach(func() {
			restoreNetworkLoadBalancerSettings()
			GinkgoT().Setenv("MARMOT_NLB_APPLY_RETRY_MAX", "")
			GinkgoT().Setenv("MARMOT_NLB_APPLY_RETRY_BACKOFF_SECONDS", "")
		})

		It("有効な値を適用し、ログを出力しない", func() {
			logs := captureNetworkLoadBalancerLogs()
			GinkgoT().Setenv("MARMOT_NLB_APPLY_RETRY_MAX", "7")
			GinkgoT().Setenv("MARMOT_NLB_APPLY_RETRY_BACKOFF_SECONDS", "0")

			networkLoadBalancerControllerSettingsFromEnv()

			Expect(networkLoadBalancerApplyRetryMax).To(Equal(7))
			Expect(networkLoadBalancerApplyRetryBackoffSeconds).To(Equal(0))
			Expect(logs.String()).To(BeEmpty())
		})

		It("未設定の場合はログを出力しない", func() {
			logs := captureNetworkLoadBalancerLogs()

			networkLoadBalancerControllerSettingsFromEnv()

			Expect(logs.String()).To(BeEmpty())
		})

		DescribeTable("MARMOT_NLB_APPLY_RETRY_MAX が不正な場合は警告を出して既定値を維持する",
			func(value string) {
				logs := captureNetworkLoadBalancerLogs()
				GinkgoT().Setenv("MARMOT_NLB_APPLY_RETRY_MAX", value)
				before := networkLoadBalancerApplyRetryMax

				networkLoadBalancerControllerSettingsFromEnv()

				Expect(networkLoadBalancerApplyRetryMax).To(Equal(before))
				Expect(logs.String()).To(And(
					ContainSubstring("level=WARN"),
					ContainSubstring("MARMOT_NLB_APPLY_RETRY_MAX"),
					ContainSubstring("value="+value),
				))
			},
			Entry("数値でない", "abc"),
			Entry("ゼロ", "0"),
			Entry("負数", "-3"),
		)

		DescribeTable("MARMOT_NLB_APPLY_RETRY_BACKOFF_SECONDS が不正な場合は警告を出して既定値を維持する",
			func(value string) {
				logs := captureNetworkLoadBalancerLogs()
				GinkgoT().Setenv("MARMOT_NLB_APPLY_RETRY_BACKOFF_SECONDS", value)
				before := networkLoadBalancerApplyRetryBackoffSeconds

				networkLoadBalancerControllerSettingsFromEnv()

				Expect(networkLoadBalancerApplyRetryBackoffSeconds).To(Equal(before))
				Expect(logs.String()).To(And(
					ContainSubstring("level=WARN"),
					ContainSubstring("MARMOT_NLB_APPLY_RETRY_BACKOFF_SECONDS"),
					ContainSubstring("value="+value),
				))
			},
			Entry("数値でない", "abc"),
			Entry("負数", "-1"),
		)
	})

	Describe("ヘルパー関数", func() {
		Describe("networkLoadBalancerServerName", func() {
			It("名前から nlb- プレフィックス付きのサーバー名を作る", func() {
				nlb := api.NetworkLoadBalancer{Metadata: api.Metadata{Name: " web "}}
				Expect(networkLoadBalancerServerName(nlb)).To(Equal("nlb-web"))
			})

			It("名前も ID もない場合は既定名を返す", func() {
				Expect(networkLoadBalancerServerName(api.NetworkLoadBalancer{})).To(Equal("network-load-balancer"))
			})
		})

		DescribeTable("isRetryableNetworkLoadBalancerPendingError",
			func(err error, want bool) {
				Expect(isRetryableNetworkLoadBalancerPendingError(err)).To(Equal(want))
			},
			Entry("nil", nil, false),
			Entry("内部ネットワークが見つからない", errors.New("internalVirtualNetwork \"x\" not found"), true),
			Entry("内部ネットワークが空", errors.New("internalVirtualNetwork is empty"), false),
			Entry("その他のエラー", errors.New("etcd unavailable"), false),
		)

		Describe("shouldRetryNetworkLoadBalancerApply", func() {
			c := &nlbController{}
			withStagedAt := func(at time.Time) api.NetworkLoadBalancer {
				labels := map[string]interface{}{}
				db.SetNetworkLoadBalancerStagedConfigAt(labels, at)
				return api.NetworkLoadBalancer{Metadata: api.Metadata{Labels: &labels}}
			}

			BeforeEach(func() {
				restoreNetworkLoadBalancerSettings()
				networkLoadBalancerApplyRetryBackoffSeconds = 60
			})

			It("ステージ済みの構成がなければ再試行する", func() {
				Expect(c.shouldRetryNetworkLoadBalancerApply(api.NetworkLoadBalancer{})).To(BeTrue())
			})

			It("バックオフ期間内は再試行しない", func() {
				Expect(c.shouldRetryNetworkLoadBalancerApply(withStagedAt(time.Now()))).To(BeFalse())
			})

			It("バックオフ期間を過ぎたら再試行する", func() {
				Expect(c.shouldRetryNetworkLoadBalancerApply(withStagedAt(time.Now().Add(-2 * time.Minute)))).To(BeTrue())
			})

			It("バックオフが無効なら常に再試行する", func() {
				networkLoadBalancerApplyRetryBackoffSeconds = 0
				Expect(c.shouldRetryNetworkLoadBalancerApply(withStagedAt(time.Now()))).To(BeTrue())
			})
		})
	})

	Describe("データベースを使う処理", func() {
		var (
			database *db.Database
			ctrl     *nlbController
		)

		BeforeEach(func() {
			database = newGatewayTestDatabase(GinkgoT())
			ctrl = &nlbController{
				db:            database,
				marmot:        &marmotd.Marmot{NodeName: "hvc", Db: database},
				deletionDelay: 15 * time.Second,
			}
		})

		createNetworkLoadBalancer := func(name, internalNetwork, publicIP string) api.NetworkLoadBalancer {
			GinkgoHelper()
			nlb, err := database.CreateNetworkLoadBalancer(api.NetworkLoadBalancer{
				ApiVersion: "v1",
				Kind:       "NetworkLoadBalancer",
				Metadata:   api.Metadata{Name: name, NodeName: util.StringPtr("hvc")},
				Spec: api.NetworkLoadBalancerSpec{
					BindPublicIpAddress:    publicIP,
					InternalVirtualNetwork: internalNetwork,
				},
			})
			Expect(err).NotTo(HaveOccurred())
			return nlb
		}

		getNetworkLoadBalancer := func(id string) api.NetworkLoadBalancer {
			GinkgoHelper()
			nlb, err := database.GetNetworkLoadBalancerById(id)
			Expect(err).NotTo(HaveOccurred())
			return nlb
		}

		Describe("buildNetworkLoadBalancerServerSpec", func() {
			It("bindPublicIpAddress が空の場合はエラーを返す", func() {
				_, err := ctrl.buildNetworkLoadBalancerServerSpec(api.NetworkLoadBalancer{
					Spec: api.NetworkLoadBalancerSpec{InternalVirtualNetwork: "web"},
				}, "nlb-x")
				Expect(err).To(MatchError(ContainSubstring("bindPublicIpAddress")))
			})

			It("internalVirtualNetwork が空の場合はエラーを返す", func() {
				_, err := ctrl.buildNetworkLoadBalancerServerSpec(api.NetworkLoadBalancer{
					Spec: api.NetworkLoadBalancerSpec{BindPublicIpAddress: "192.168.1.10"},
				}, "nlb-x")
				Expect(err).To(MatchError(ContainSubstring("internalVirtualNetwork")))
			})

			It("リソースの nodeName を VM にコピーせず、スケジューラーに配置を任せる", func() {
				server, err := ctrl.buildNetworkLoadBalancerServerSpec(api.NetworkLoadBalancer{
					Metadata: api.Metadata{Name: "web", NodeName: util.StringPtr("hvc")},
					Spec: api.NetworkLoadBalancerSpec{
						BindPublicIpAddress:    "192.168.1.10",
						InternalVirtualNetwork: "missing-net",
					},
				}, "nlb-web")
				Expect(err).NotTo(HaveOccurred())
				Expect(server.Metadata.NodeName).To(BeNil())
			})

			It("ネットワーク参照に失敗した場合は警告を出し、アドレスを未設定のままにする", func() {
				logs := captureNetworkLoadBalancerLogs()

				server, err := ctrl.buildNetworkLoadBalancerServerSpec(api.NetworkLoadBalancer{
					Metadata: api.Metadata{Name: "web"},
					Spec: api.NetworkLoadBalancerSpec{
						BindPublicIpAddress:    "192.168.1.10",
						InternalVirtualNetwork: "missing-net",
					},
				}, "nlb-web")
				Expect(err).NotTo(HaveOccurred())

				nics := *server.Spec.NetworkInterface
				Expect(nics).To(HaveLen(2))
				Expect(nics[0].Netmasklen).To(BeNil())
				Expect(nics[1].Address).To(BeNil())
				Expect(logs.String()).To(And(
					ContainSubstring("level=WARN"),
					ContainSubstring("lookupNetworkMaskLen() failed"),
					ContainSubstring("network=host-bridge"),
					ContainSubstring("deriveGatewayInternalInterfaceAddress() failed"),
					ContainSubstring("network=missing-net"),
				))
			})
		})

		Describe("ensureNetworkLoadBalancerServerEntry", func() {
			It("管理サーバーが存在しない場合は警告を出して新規作成し、同名サーバーは再利用する", func() {
				nlb := createNetworkLoadBalancer("ensure", "web-net", "192.168.1.11")
				nlbID := api.NetworkLoadBalancerID(nlb)
				Expect(ctrl.ensureNetworkLoadBalancerManagedServerLabel(nlbID, "stale1")).To(Succeed())
				nlb = getNetworkLoadBalancer(nlbID)
				logs := captureNetworkLoadBalancerLogs()

				serverID, err := ctrl.ensureNetworkLoadBalancerServerEntry(nlb)
				Expect(err).NotTo(HaveOccurred())
				Expect(serverID).NotTo(BeEmpty())
				Expect(serverID).NotTo(Equal("stale1"))
				Expect(logs.String()).To(And(
					ContainSubstring("level=WARN"),
					ContainSubstring("GetServerById() failed for managed server"),
					ContainSubstring("serverId=stale1"),
				))
				// ErrNotFound は通常の流れなのでログに出さない。
				Expect(logs.String()).NotTo(ContainSubstring("findServerByName() failed"))

				again, err := ctrl.ensureNetworkLoadBalancerServerEntry(nlb)
				Expect(err).NotTo(HaveOccurred())
				Expect(again).To(Equal(serverID))
			})
		})

		Describe("handleNetworkLoadBalancerConfigFailure", func() {
			BeforeEach(func() {
				restoreNetworkLoadBalancerSettings()
				networkLoadBalancerApplyRetryMax = 2
			})

			It("上限に達するまで Configuring に留め、上限到達で Failed にする", func() {
				nlb := createNetworkLoadBalancer("retry", "web-net", "192.168.1.12")
				nlbID := api.NetworkLoadBalancerID(nlb)
				applyErr := errors.New("ansible exited 2")

				ctrl.handleNetworkLoadBalancerConfigFailure(nlbID, nlb, "hash-1", applyErr)
				afterFirst := getNetworkLoadBalancer(nlbID)
				Expect(afterFirst.Status.StatusCode).To(Equal(db.NETWORK_LOAD_BALANCER_CONFIGURING))
				Expect(networkLoadBalancerStagedConfigHash(afterFirst)).To(Equal("hash-1"))
				Expect(afterFirst.Status.Message).NotTo(BeNil())
				Expect(*afterFirst.Status.Message).To(ContainSubstring("(1/2)"))

				ctrl.handleNetworkLoadBalancerConfigFailure(nlbID, afterFirst, "hash-1", applyErr)
				Expect(getNetworkLoadBalancer(nlbID).Status.StatusCode).To(Equal(db.NETWORK_LOAD_BALANCER_FAILED))
			})

			It("エラーが nil の場合は何もしない", func() {
				nlb := createNetworkLoadBalancer("noop", "web-net", "192.168.1.13")
				nlbID := api.NetworkLoadBalancerID(nlb)

				ctrl.handleNetworkLoadBalancerConfigFailure(nlbID, nlb, "hash-1", nil)

				Expect(getNetworkLoadBalancer(nlbID).Status.StatusCode).To(Equal(db.NETWORK_LOAD_BALANCER_PENDING))
			})

			It("対象のロードバランサーが存在しない場合は ERROR ログを出力する", func() {
				logs := captureNetworkLoadBalancerLogs()

				ctrl.handleNetworkLoadBalancerConfigFailure("nope1", api.NetworkLoadBalancer{}, "hash-1", errors.New("boom"))

				Expect(logs.String()).To(And(
					ContainSubstring("level=ERROR"),
					ContainSubstring("status update failed"),
					ContainSubstring("resource=network-load-balancer"),
					ContainSubstring("id=nope1"),
				))
			})
		})
	})
})
