package db_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

var _ = Describe("Etcd", Ordered, func() {
	var port int = 20379
	var url string = "http://127.0.0.1:" + fmt.Sprintf("%d", port)
	var err error
	var d *db.Database
	var containerID string

	BeforeAll(func(ctx SpecContext) {
		// Dockerコンテナを起動
		url = fmt.Sprintf("http://127.0.0.1:%d", port)
		cmd := exec.Command("docker", "run", "-d", "--rm", "-p", fmt.Sprintf("%d:2379", port), "ghcr.io/takara9/etcd:3.6.5")
		output, err := cmd.CombinedOutput()
		if err != nil {
			Fail(fmt.Sprintf("Failed to start container: %s, %v", string(output), err))
		}
		containerID = string(output[:12]) // 最初の12文字をIDとして取得
		fmt.Printf("Container started with ID: %s\n", containerID)

		time.Sleep(10 * time.Second) // コンテナが起動するまで待機
	}, NodeTimeout(20*time.Second))

	AfterAll(func(ctx SpecContext) {
		fmt.Println("STOPPING CONTAINER:", containerID)
		// Dockerコンテナを停止・削除
		cmd := exec.Command("docker", "stop", containerID)
		_, err := cmd.CombinedOutput()
		if err != nil {
			fmt.Printf("Failed to stop container: %v\n", err)
		}
	}, NodeTimeout(20*time.Second))

	Describe("Test etcd", func() {
		Context("Test Connection to etcd", func() {
			It("Connection etcd", func() {
				d, err = db.NewDatabase(url)
				Expect(err).NotTo(HaveOccurred())
			})
		})

		Context("Test LockKey recovers from a stale session", func() {
			It("recreates the session and still acquires the lock", func() {
				// セッションを明示的に閉じ、リース失効(Done()がclose)を模擬する。
				Expect(d.Session.Close()).To(Succeed())
				mutex, err := d.LockKey("/lock/test/stale-session-recovery")
				Expect(err).NotTo(HaveOccurred())
				d.UnlockKey(mutex)
			})
		})

		Context("Test UnlockKey", func() {
			It("releases a lock without logging an error", func() {
				mutex, err := d.LockKey("/lock/test/unlock-success")
				Expect(err).NotTo(HaveOccurred())
				key := mutex.Key()
				var logs bytes.Buffer
				oldLogger := slog.Default()
				slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
				DeferCleanup(func() { slog.SetDefault(oldLogger) })

				d.UnlockKey(mutex)

				Expect(logs.String()).To(BeEmpty())
				result, err := d.Cli.Get(context.Background(), key)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.Count).To(BeZero())
			})

			It("logs an unlock failure and leaves the lock available for retry", func() {
				mutex, err := d.LockKey("/lock/test/unlock-failure")
				Expect(err).NotTo(HaveOccurred())
				key := mutex.Key()
				DeferCleanup(func() {
					if mutex.Key() == key {
						d.UnlockKey(mutex)
					}
				})
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				cancelledDB := &db.Database{Ctx: ctx}
				var logs bytes.Buffer
				oldLogger := slog.Default()
				slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
				DeferCleanup(func() { slog.SetDefault(oldLogger) })

				cancelledDB.UnlockKey(mutex)

				Expect(logs.String()).To(And(
					ContainSubstring("level=ERROR"),
					ContainSubstring("failed to release etcd lock"),
					ContainSubstring(key),
					ContainSubstring("context canceled"),
				))
				result, err := d.Cli.Get(context.Background(), key)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.Count).To(Equal(int64(1)))
				d.UnlockKey(mutex)
				result, err = d.Cli.Get(context.Background(), key)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.Count).To(BeZero())
			})
		})

		Context("Test Version", func() {
			It("Set version", func() {
				sv := "3.2.1"
				v := api.Version{
					ClientVersion: "1.2.3",
					ServerVersion: &sv,
				}
				err := d.SetVersion(v)
				Expect(err).NotTo(HaveOccurred())
			})
			It("Get version", func() {
				v, err := d.GetVersion()
				Expect(err).NotTo(HaveOccurred())
				Expect(v.ClientVersion).To(Equal("1.2.3"))
				Expect(*v.ServerVersion).To(Equal("3.2.1"))
			})

			It("Set version with nil", func() {
				v := api.Version{
					ClientVersion: "1.2.3",
				}
				err := d.SetVersion(v)
				Expect(err).NotTo(HaveOccurred())
			})

			It("Get version with nil", func() {
				v, err := d.GetVersion()
				Expect(err).NotTo(HaveOccurred())
				Expect(v.ClientVersion).To(Equal("1.2.3"))
				GinkgoWriter.Println("v.ServerVersion=", v.ServerVersion)
				Expect(v.ServerVersion).To(BeNil())
			})

			It("Delete version key", func() {
				err := d.DeleteJSON("version")
				Expect(err).NotTo(HaveOccurred())
			})
		})
	})
})
