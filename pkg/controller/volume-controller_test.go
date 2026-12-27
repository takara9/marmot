package controller

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
	etcd "go.etcd.io/etcd/client/v3"
)

var _ = Describe("ボリュームコントローラーの watch", func() {
	It("コンパクションされたボリュームのプレフィックスの watch を再開し、通知する", func() {
		ctx, cancel := context.WithCancel(context.Background())
		notifications := make(chan struct{}, 1)
		keys := make(chan string, 2)
		attempts := 0
		// 1回目の watch はコンパクションで取り消され、2回目で確立される
		watch := func(ctx context.Context, key string, _ ...etcd.OpOption) etcd.WatchChan {
			keys <- key
			attempts++
			ch := make(chan etcd.WatchResponse, 1)
			if attempts == 1 {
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
			watchResourceChanges(ctx, watch, db.VolumePrefix, "Volume", notifications, 10*time.Millisecond)
		}()
		DeferCleanup(func() {
			cancel()
			Eventually(done).WithTimeout(time.Second).Should(BeClosed())
		})

		Eventually(keys).WithTimeout(time.Second).Should(Receive(Equal(db.VolumePrefix + "/")))
		Eventually(keys).WithTimeout(time.Second).Should(Receive(Equal(db.VolumePrefix + "/")))
		Eventually(notifications).WithTimeout(time.Second).Should(Receive())
	})

	It("定期実行を待たずにボリュームの変更を reconcile し、etcd の再起動後も復帰する", func() {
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
				"--name", "volume-watch-test", "--data-dir", dataDir,
				"--listen-client-urls", clientURL, "--advertise-client-urls", clientURL,
				"--listen-peer-urls", peerURL, "--initial-advertise-peer-urls", peerURL,
				"--initial-cluster", "volume-watch-test="+peerURL,
				"--logger", "zap", "--log-level", "error")
			Expect(cmd.Start()).To(Succeed())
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
		put := func(key, value string) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, err := cli.Put(ctx, key, value)
			Expect(err).NotTo(HaveOccurred())
		}
		waitReady()

		watchCtx, stopWatch := context.WithCancel(context.Background())
		notifications := make(chan struct{}, 1)
		watchDone := make(chan struct{})
		stop := make(chan struct{})
		done := make(chan struct{})
		reconciled := make(chan string, 8)
		go func() {
			defer close(watchDone)
			watchResourceChanges(watchCtx, cli.Watch, db.VolumePrefix, "Volume", notifications, 10*time.Millisecond)
		}()
		go func() {
			defer close(done)
			runServerController(stop, notifications, 30*time.Second, volumeWatchMinInterval, func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				resp, err := cli.Get(ctx, db.VolumePrefix+"/watch-test")
				if err != nil {
					reconciled <- "read error: " + err.Error()
				} else if len(resp.Kvs) == 0 {
					reconciled <- ""
				} else {
					reconciled <- string(resp.Kvs[0].Value)
				}
			})
		}()
		DeferCleanup(func() {
			close(stop)
			stopWatch()
			Eventually(watchDone).WithTimeout(time.Second).Should(BeClosed())
			Eventually(done).WithTimeout(time.Second).Should(BeClosed())
		})

		By("watch の開始時に reconcile する")
		Eventually(reconciled).WithTimeout(3 * time.Second).Should(Receive(Equal("")))
		By("ボリュームのプレフィックス以外の変更は無視する")
		put(db.ServerPrefix+"/watch-test", "unrelated")
		Consistently(reconciled).WithTimeout(250 * time.Millisecond).ShouldNot(Receive())
		By("5秒の定期実行を待たずに、ボリュームの更新を reconcile する")
		put(db.VolumePrefix+"/watch-test", "before-restart")
		Eventually(reconciled).WithTimeout(2 * time.Second).Should(Receive(Equal("before-restart")))
		By("本番と同じ間隔で、続けての更新の実行頻度を制限する")
		put(db.VolumePrefix+"/watch-test", "second-update")
		Consistently(reconciled).WithTimeout(700 * time.Millisecond).ShouldNot(Receive())
		Eventually(reconciled).WithTimeout(2 * time.Second).Should(Receive(Equal("second-update")))
		By("etcd の再起動後に復帰する")
		stopProcess()
		_ = cmd.Wait()
		stopProcess, cmd = startEtcd()
		waitReady()
		select {
		case <-reconciled:
		default:
		}
		put(db.VolumePrefix+"/watch-test", "after-restart")
		Eventually(reconciled).WithTimeout(2 * time.Second).Should(Receive(Equal("after-restart")))
	})
})

var _ = Describe("ボリュームコントローラーの割り当てノード確認", func() {
	hvc := util.StringPtr("hvc")
	ws1 := util.StringPtr("ws1")
	statuses := []api.HostStatus{{NodeName: hvc}}

	Describe("shouldDeleteVolumeForMissingAssignedNode", func() {
		DescribeTable("割り当てられたノードが存在しないボリュームを、削除するかを判定する",
			func(vol api.Volume, hostStatuses []api.HostStatus, wantDelete bool, wantReason string) {
				gotDelete, gotReason := shouldDeleteVolumeForMissingAssignedNode(vol, hostStatuses)
				Expect(gotDelete).To(Equal(wantDelete))
				Expect(gotReason).To(Equal(wantReason))
			},
			Entry("PENDING のボリュームは、割り当てノードがなくても削除しない",
				api.Volume{
					Metadata: api.Metadata{NodeName: ws1},
					Status:   &api.Status{StatusCode: db.VOLUME_PENDING},
				}, statuses, false, ""),
			Entry("DELETING のボリュームは、割り当てノードが存在すれば削除しない",
				api.Volume{
					Metadata: api.Metadata{NodeName: hvc},
					Status:   &api.Status{StatusCode: db.VOLUME_DELETING},
				}, statuses, false, ""),
			Entry("DELETING のボリュームは、割り当てノードが存在しなければ削除する",
				api.Volume{
					Metadata: api.Metadata{NodeName: ws1},
					Status:   &api.Status{StatusCode: db.VOLUME_DELETING},
				}, statuses, true, "assigned_node_not_found"),
			Entry("クラスターのステータスが空なら、誤判定を避けるため削除しない",
				api.Volume{
					Metadata: api.Metadata{NodeName: ws1},
					Status:   &api.Status{StatusCode: db.VOLUME_DELETING},
				}, []api.HostStatus{}, false, ""),
			Entry("nodeName が未設定なら削除しない",
				api.Volume{
					Metadata: api.Metadata{},
					Status:   &api.Status{StatusCode: db.VOLUME_DELETING},
				}, statuses, false, ""),
		)
	})

	Describe("shouldFailVolumeForMissingAssignedNode", func() {
		const missingNodeMessage = "metadata.nodeName \"ws1\" is not found in cluster"

		DescribeTable("割り当てられたノードが存在しないボリュームを、失敗にするかを判定する",
			func(vol api.Volume, hostStatuses []api.HostStatus, wantFail bool, wantMessage string) {
				gotFail, gotMessage := shouldFailVolumeForMissingAssignedNode(vol, hostStatuses)
				Expect(gotFail).To(Equal(wantFail))
				Expect(gotMessage).To(Equal(wantMessage))
			},
			Entry("PENDING のボリュームは、割り当てノードが存在しなければ失敗にする",
				api.Volume{
					Metadata: api.Metadata{NodeName: ws1},
					Status:   &api.Status{StatusCode: db.VOLUME_PENDING},
				}, statuses, true, missingNodeMessage),
			Entry("PROVISIONING のボリュームは、割り当てノードが存在しなければ失敗にする",
				api.Volume{
					Metadata: api.Metadata{NodeName: ws1},
					Status:   &api.Status{StatusCode: db.VOLUME_PROVISIONING},
				}, statuses, true, missingNodeMessage),
			Entry("DELETING のボリュームは、割り当てノードが存在しなくても失敗にしない",
				api.Volume{
					Metadata: api.Metadata{NodeName: ws1},
					Status:   &api.Status{StatusCode: db.VOLUME_DELETING},
				}, statuses, false, ""),
		)
	})

	It("DELETING のボリュームは、失敗の判定ではスキップされず、削除の判定で削除対象になる", func() {
		vol := api.Volume{
			Metadata: api.Metadata{NodeName: ws1},
			Status:   &api.Status{StatusCode: db.VOLUME_DELETING},
		}

		shouldFail, _ := shouldFailVolumeForMissingAssignedNode(vol, statuses)
		Expect(shouldFail).To(BeFalse(), "削除中のボリュームは失敗にしてはならない")
		shouldDelete, reason := shouldDeleteVolumeForMissingAssignedNode(vol, statuses)
		Expect(shouldDelete).To(BeTrue())
		Expect(reason).To(Equal("assigned_node_not_found"))
	})
})

var _ = Describe("ボリュームコントローラーのステータス書き込み失敗", func() {
	var (
		c        *volumeController
		statuses []int
		messages []int
		created  int
		iscsi    int
		ops      volumeProvisionOps
		writeErr error
		// setStatus の呼び出しごとの結果。空の場合は常に成功する。
		setStatusResults []error
	)
	pendingVolume := api.Volume{
		Metadata: api.Metadata{Id: "vol01"},
		Status:   &api.Status{StatusCode: db.VOLUME_PENDING},
	}
	iscsiVolume := api.Volume{
		Metadata: api.Metadata{Id: "vol02"},
		Spec: api.VolSpec{
			Type:  util.StringPtr("lvm"),
			Kind:  util.StringPtr("data"),
			Iscsi: util.BoolPtr(true),
		},
		Status: &api.Status{StatusCode: db.VOLUME_PENDING},
	}

	BeforeEach(func() {
		c = &volumeController{unrecordedVolumes: map[string]struct{}{}}
		statuses, messages = nil, nil
		created, iscsi = 0, 0
		writeErr = errors.New("etcd unavailable")
		setStatusResults = nil
		ops = volumeProvisionOps{
			setStatus: func(_ string, status int) error {
				statuses = append(statuses, status)
				if len(setStatusResults) >= len(statuses) {
					return setStatusResults[len(statuses)-1]
				}
				return nil
			},
			setStatusMessage: func(_ string, status int, _ string) error {
				messages = append(messages, status)
				return nil
			},
			create:         func(string) error { created++; return nil },
			configureISCSI: func(string) error { iscsi++; return nil },
		}
	})

	Describe("retryVolumeStatusWrite", func() {
		It("書き込みが成功した時点で、nil を返す", func() {
			calls := 0
			err := retryVolumeStatusWrite(3, time.Millisecond, func() error {
				calls++
				if calls < 3 {
					return writeErr
				}
				return nil
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(calls).To(Equal(3))
		})

		It("すべての試行が失敗したら、最後のエラーを返す", func() {
			calls := 0
			err := retryVolumeStatusWrite(3, time.Millisecond, func() error {
				calls++
				return writeErr
			})
			Expect(err).To(MatchError(writeErr))
			Expect(calls).To(Equal(3))
		})
	})

	Describe("provisionPendingVolume", func() {
		It("ボリュームの作成後に、AVAILABLE を記録する", func() {
			c.provisionPendingVolume(pendingVolume, ops)
			Expect(created).To(Equal(1))
			Expect(statuses).To(Equal([]int{db.VOLUME_PROVISIONING, db.VOLUME_AVAILABLE}))
			Expect(c.unrecordedVolumes).To(BeEmpty())
		})

		It("PROVISIONING を記録できなければ、ボリュームを作成しない", func() {
			setStatusResults = []error{writeErr}
			c.provisionPendingVolume(pendingVolume, ops)
			Expect(created).To(Equal(0))
			Expect(statuses).To(Equal([]int{db.VOLUME_PROVISIONING}))
			Expect(messages).To(BeEmpty())
			Expect(c.unrecordedVolumes).To(BeEmpty())
		})

		It("作成に失敗したら、ERROR を記録し、AVAILABLE は記録しない", func() {
			ops.create = func(string) error { created++; return errors.New("lvcreate failed") }
			c.provisionPendingVolume(pendingVolume, ops)
			Expect(created).To(Equal(1))
			Expect(messages).To(Equal([]int{db.VOLUME_ERROR}))
			Expect(statuses).To(Equal([]int{db.VOLUME_PROVISIONING}))
		})

		It("iSCSI のボリュームに対してだけ、iSCSI を設定する", func() {
			c.provisionPendingVolume(pendingVolume, ops)
			Expect(iscsi).To(Equal(0))
			c.provisionPendingVolume(iscsiVolume, ops)
			Expect(iscsi).To(Equal(1))
		})

		It("iSCSI の設定に失敗したら、ERROR を記録し、AVAILABLE は記録しない", func() {
			ops.configureISCSI = func(string) error { iscsi++; return errors.New("targetcli failed") }
			c.provisionPendingVolume(iscsiVolume, ops)
			Expect(messages).To(Equal([]int{db.VOLUME_ERROR}))
			Expect(statuses).To(Equal([]int{db.VOLUME_PROVISIONING}))
		})

		It("AVAILABLE を記録できなくても、作成したボリュームは残し、記録を再試行する", func() {
			setStatusResults = []error{nil, writeErr, writeErr, writeErr}
			c.provisionPendingVolume(pendingVolume, ops)
			Expect(created).To(Equal(1))
			Expect(statuses).To(HaveLen(1 + volumeStatusWriteAttempts))
			Expect(messages).To(BeEmpty())
			Expect(c.unrecordedVolumes).To(HaveKey("vol01"))
		})

		It("再試行で AVAILABLE を記録できたら、ボリュームを未記録として登録しない", func() {
			setStatusResults = []error{nil, writeErr, nil}
			c.provisionPendingVolume(pendingVolume, ops)
			Expect(statuses).To(Equal([]int{db.VOLUME_PROVISIONING, db.VOLUME_AVAILABLE, db.VOLUME_AVAILABLE}))
			Expect(c.unrecordedVolumes).To(BeEmpty())
		})
	})

	Describe("retryUnrecordedVolume", func() {
		provisioning := func(deletionTimeStamp *time.Time, lastUpdate time.Time) api.Volume {
			return api.Volume{
				Metadata: api.Metadata{Id: "vol01"},
				Status: &api.Status{
					StatusCode:          db.VOLUME_PROVISIONING,
					DeletionTimeStamp:   deletionTimeStamp,
					LastUpdateTimeStamp: &lastUpdate,
				},
			}
		}

		It("未記録として登録されていないボリュームは、無視する", func() {
			Expect(c.retryUnrecordedVolume(provisioning(nil, time.Now()), ops.setStatus)).To(BeFalse())
			Expect(statuses).To(BeEmpty())
		})

		It("AVAILABLE を記録し、ボリュームの登録を解除する", func() {
			c.unrecordedVolumes["vol01"] = struct{}{}
			Expect(c.retryUnrecordedVolume(provisioning(nil, time.Now()), ops.setStatus)).To(BeTrue())
			Expect(statuses).To(Equal([]int{db.VOLUME_AVAILABLE}))
			Expect(c.unrecordedVolumes).To(BeEmpty())
		})

		It("書き込みが失敗し続ける間は、ボリュームを登録したままにし、古いものとして削除されないよう保護する", func() {
			c.unrecordedVolumes["vol01"] = struct{}{}
			setStatusResults = []error{writeErr}
			staleSince := time.Now().Add(-2 * VOLUME_STALE_TIMEOUT)
			Expect(c.retryUnrecordedVolume(provisioning(nil, staleSince), ops.setStatus)).To(BeTrue())
			Expect(c.unrecordedVolumes).To(HaveKey("vol01"))
		})

		It("削除を要求されたボリュームのステータスは、上書きしない", func() {
			c.unrecordedVolumes["vol01"] = struct{}{}
			deletion := time.Now()
			Expect(c.retryUnrecordedVolume(provisioning(&deletion, time.Now()), ops.setStatus)).To(BeFalse())
			Expect(statuses).To(BeEmpty())
			Expect(c.unrecordedVolumes).To(BeEmpty())
		})

		It("PROVISIONING ではなくなったステータスは、上書きしない", func() {
			c.unrecordedVolumes["vol01"] = struct{}{}
			vol := provisioning(nil, time.Now())
			vol.Status.StatusCode = db.VOLUME_DELETING
			Expect(c.retryUnrecordedVolume(vol, ops.setStatus)).To(BeFalse())
			Expect(statuses).To(BeEmpty())
			Expect(c.unrecordedVolumes).To(BeEmpty())
		})
	})

	Describe("forgetMissingUnrecordedVolumes", func() {
		It("存在しなくなったボリュームは、未記録の登録から外す", func() {
			c.unrecordedVolumes["vol01"] = struct{}{}
			c.unrecordedVolumes["gone"] = struct{}{}
			c.forgetMissingUnrecordedVolumes([]api.Volume{{Metadata: api.Metadata{Id: "vol01"}}})
			Expect(c.unrecordedVolumes).To(HaveKey("vol01"))
			Expect(c.unrecordedVolumes).NotTo(HaveKey("gone"))
		})
	})
})
