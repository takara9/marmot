package controller

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"
	etcd "go.etcd.io/etcd/client/v3"
)

var _ = Describe("サーバーコントローラーの watch", func() {
	Describe("runServerController", func() {
		It("watch の通知をまとめ、reconcile の実行頻度を制限する", func() {
			stop := make(chan struct{})
			notifications := make(chan struct{}, 1)
			started := make(chan struct{}, 10)
			release := make(chan struct{})
			done := make(chan struct{})
			var releaseOnce sync.Once
			var calls atomic.Int32
			go func() {
				defer close(done)
				runServerController(stop, notifications, 500*time.Millisecond, 150*time.Millisecond, func() {
					started <- struct{}{}
					if calls.Add(1) == 1 {
						<-release
					}
				})
			}()
			DeferCleanup(func() {
				releaseOnce.Do(func() { close(release) })
				close(stop)
				Eventually(done).WithTimeout(time.Second).Should(BeClosed())
			})

			notifications <- struct{}{}
			Eventually(started).WithTimeout(400 * time.Millisecond).Should(Receive())
			notifications <- struct{}{}
			select {
			case notifications <- struct{}{}:
			default:
			}
			releaseOnce.Do(func() { close(release) })

			By("通知による reconcile の実行頻度を制限する")
			Consistently(started).WithTimeout(75 * time.Millisecond).WithPolling(5 * time.Millisecond).ShouldNot(Receive())
			Eventually(started).WithTimeout(400 * time.Millisecond).Should(Receive())

			By("重複した通知では、reconcile を重ねて実行しない")
			Consistently(started).WithTimeout(200 * time.Millisecond).WithPolling(5 * time.Millisecond).ShouldNot(Receive())

			By("定期的な reconcile は維持する")
			Eventually(started).WithTimeout(400 * time.Millisecond).Should(Receive())
		})
	})

	Describe("watchServerChanges", func() {
		It("コンパクション後に watch を再開し、通知する", func() {
			ctx, cancel := context.WithCancel(context.Background())
			notifications := make(chan struct{}, 1)
			attempts := make(chan int, 3)
			count := 0
			// 1回目の watch はコンパクションで取り消され、2回目で確立される
			watch := func(ctx context.Context, key string, opts ...etcd.OpOption) etcd.WatchChan {
				count++
				attempts <- count
				ch := make(chan etcd.WatchResponse, 1)
				if count == 1 {
					ch <- etcd.WatchResponse{Canceled: true, CompactRevision: 10}
					close(ch)
				} else {
					ch <- etcd.WatchResponse{Created: true}
					go func() {
						<-ctx.Done()
						close(ch)
					}()
				}
				return ch
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				watchServerChanges(ctx, watch, notifications, 10*time.Millisecond)
			}()
			DeferCleanup(func() {
				cancel()
				Eventually(done).WithTimeout(time.Second).Should(BeClosed())
			})

			Eventually(attempts).WithTimeout(time.Second).Should(Receive(Equal(1)))
			Eventually(attempts).WithTimeout(time.Second).Should(Receive(Equal(2)))
			Eventually(notifications).WithTimeout(time.Second).Should(Receive())
		})

		It("etcd の更新時と、etcd の再起動後に reconcile を実行する", func() {
			binary, err := exec.LookPath("etcd")
			if err != nil {
				Skip("etcd バイナリが見つからないためスキップ")
			}
			// 空きポートを取得して、テスト用の etcd の URL を作る
			freeAddress := func() string {
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				Expect(err).NotTo(HaveOccurred())
				address := listener.Addr().String()
				Expect(listener.Close()).To(Succeed())
				return "http://" + address
			}
			clientURL, peerURL := freeAddress(), freeAddress()
			dataDir := GinkgoT().TempDir()
			startEtcd := func() (context.CancelFunc, *exec.Cmd) {
				processCtx, stop := context.WithCancel(context.Background())
				cmd := exec.CommandContext(processCtx, binary,
					"--name", "server-watch-test",
					"--data-dir", dataDir,
					"--listen-client-urls", clientURL,
					"--advertise-client-urls", clientURL,
					"--listen-peer-urls", peerURL,
					"--initial-advertise-peer-urls", peerURL,
					"--initial-cluster", "server-watch-test="+peerURL,
					"--logger", "zap", "--log-level", "error")
				if err := cmd.Start(); err != nil {
					stop()
					Fail("etcd の起動に失敗: " + err.Error())
				}
				return stop, cmd
			}
			stopProcess, cmd := startEtcd()
			DeferCleanup(func() {
				stopProcess()
				_ = cmd.Wait()
			})
			cli, err := etcd.New(etcd.Config{Endpoints: []string{clientURL}, DialTimeout: time.Second})
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() { _ = cli.Close() })
			waitReady := func() {
				Eventually(func() error {
					ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
					defer cancel()
					_, err := cli.Get(ctx, "ready")
					return err
				}).WithTimeout(10 * time.Second).WithPolling(50 * time.Millisecond).Should(Succeed())
			}
			put := func(value string) {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				_, err := cli.Put(ctx, db.ServerPrefix+"/watch-test", value)
				Expect(err).NotTo(HaveOccurred())
			}
			waitReady()

			watchCtx, stopWatch := context.WithCancel(context.Background())
			notifications := make(chan struct{}, 1)
			done := make(chan struct{})
			controllerStop := make(chan struct{})
			controllerDone := make(chan struct{})
			reconciled := make(chan struct{}, 2)
			go func() {
				defer close(done)
				watchServerChanges(watchCtx, cli.Watch, notifications, 10*time.Millisecond)
			}()
			go func() {
				defer close(controllerDone)
				runServerController(controllerStop, notifications, 5*time.Second, 100*time.Millisecond, func() {
					reconciled <- struct{}{}
				})
			}()
			DeferCleanup(func() {
				close(controllerStop)
				stopWatch()
				Eventually(done).WithTimeout(time.Second).Should(BeClosed())
				Eventually(controllerDone).WithTimeout(time.Second).Should(BeClosed())
			})

			By("watch が確立されたときに reconcile する")
			Eventually(reconciled).WithTimeout(3 * time.Second).Should(Receive())

			By("etcd の更新時に reconcile する")
			put("before-restart")
			Eventually(reconciled).WithTimeout(2 * time.Second).Should(Receive())

			By("etcd の再起動後に watch が復帰する")
			stopProcess()
			_ = cmd.Wait()
			stopProcess, cmd = startEtcd()
			waitReady()
			select {
			case <-reconciled:
			default:
			}
			put("after-restart")
			Eventually(reconciled).WithTimeout(2 * time.Second).Should(Receive())
		})
	})
})

var _ = Describe("サーバーコントローラーのヘルパー関数", func() {
	Describe("clusterHasAnyNode", func() {
		DescribeTable("クラスターに利用できるノードがあるかを判定する",
			func(statuses []api.HostStatus, want bool) {
				Expect(clusterHasAnyNode(statuses)).To(Equal(want))
			},
			Entry("有効なノードがある", []api.HostStatus{{NodeName: util.StringPtr("hvc")}}, true),
			Entry("ノード名が空白だけ", []api.HostStatus{{NodeName: util.StringPtr("   ")}, {}}, false),
			Entry("HostStatus が空", []api.HostStatus{}, false),
		)
	})

	Describe("shouldBypassNodeGateForDeletingServer", func() {
		deletingStatus := &api.Status{StatusCode: db.SERVER_DELETING}
		runningStatus := &api.Status{StatusCode: db.SERVER_RUNNING}
		statusesWithNode := []api.HostStatus{{NodeName: util.StringPtr("hvc")}}
		emptyStatuses := []api.HostStatus{}

		DescribeTable("ステータスと割り当て状況に応じて、ノードの確認を省略するかを判定する",
			func(spec api.Server, statuses []api.HostStatus, wantBypass bool, wantReason string) {
				gotBypass, gotReason := shouldBypassNodeGateForDeletingServer(spec, statuses)
				Expect(gotBypass).To(Equal(wantBypass))
				Expect(gotReason).To(Equal(wantReason))
			},
			Entry("削除中ではない", api.Server{Status: runningStatus}, statusesWithNode, false, ""),
			Entry("クラスターにノードがない", api.Server{Status: deletingStatus}, emptyStatuses, true, "cluster_nodes_empty"),
			Entry("割り当てられたノードが見つからない", api.Server{
				Status: deletingStatus,
				Metadata: api.Metadata{
					NodeName: util.StringPtr("ws1"),
				},
			}, statusesWithNode, true, "assigned_node_not_found"),
			Entry("割り当てられたノードが見つかる", api.Server{
				Status: deletingStatus,
				Metadata: api.Metadata{
					NodeName: util.StringPtr("hvc"),
				},
			}, statusesWithNode, false, ""),
		)
	})

	Describe("isRetryableServerProvisionError", func() {
		DescribeTable("エラーが再試行できるかを分類する",
			func(err error, want bool) {
				Expect(isRetryableServerProvisionError(err)).To(Equal(want))
			},
			Entry("ネットワークが見つからないエラーは再試行できる", errors.New("network 'webservers-net' is not found"), true),
			Entry("ネットワークの IPAM が未準備のエラーは再試行できる", errors.New("network 'private-net' is not ready for IP allocation"), true),
			Entry("SSH 鍵の取得で通信エラーなら再試行できる", errors.New("failed to fetch keys from https://github.com/foo.keys: Get \"https://github.com/foo.keys\": dial tcp: i/o timeout"), true),
			Entry("SSH 鍵の取得で HTTP ステータスのエラーなら再試行できる", errors.New("unexpected HTTP status 503 from https://github.com/foo.keys"), true),
			Entry("SSH 鍵の応答が空なら再試行できる", errors.New("no public keys found at https://github.com/foo.keys"), true),
			Entry("QCOW2 のコピー元ファイルがなければ再試行できる", errors.New("failed to copy QCOW2 volume from /var/lib/marmot/images/x/osimage-x.qcow2 to /var/lib/marmot/volumes/boot-y.qcow2: exit status 1 (output: cp: cannot stat '/var/lib/marmot/images/x/osimage-x.qcow2': No such file or directory)"), true),
			Entry("その他のプロビジョニングエラーは再試行しない", errors.New("boot volume path is required for qcow2"), false),
			Entry("ストレージボリュームが未準備なら再試行できる", fmt.Errorf("%w: storage[0] volume \"lvm-vol1\" (id=6ba7e) status=PENDING", marmotd.ErrStorageVolumeNotReady), true),
			Entry("ストレージボリュームが ERROR 状態なら再試行しない", errors.New("storage[0] volume \"lvm-vol1\" (id=6ba7e) cannot be attached: status=ERROR"), false),
			Entry("エラーなし（nil）は再試行しない", nil, false),
		)
	})
})
