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

var _ = Describe("Servers", Ordered, func() {
	var port string = "15379"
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

	Describe("サーバー管理テスト", func() {
		var v *db.Database
		var server *api.Server
		var serverSpec api.Server

		Context("基本アクセス", func() {
			var err error
			It("データベース接続の生成", func() {
				v, err = db.NewDatabase(url)
				Expect(err).NotTo(HaveOccurred())
			})

			It("サーバーの作成 #1", func() {
				server = &api.Server{
					Metadata: api.Metadata{
						Name: "server01",
					},
					Spec: api.ServerSpec{
						Cpu:    util.IntPtrInt(2),
						Memory: util.IntPtrInt(4096),
					},
				}
				serverSpec, err = v.MakeServerEntry(*server)
				Expect(err).NotTo(HaveOccurred())
				fmt.Println("Created server with ID:", api.ServerID(serverSpec))
			})

			It("Keyからサーバー情報を取得", func() {
				srv, err := v.GetServerById(api.ServerID(serverSpec))
				Expect(err).NotTo(HaveOccurred())
				bytes, err := json.MarshalIndent(srv, "", "  ")
				Expect(err).NotTo(HaveOccurred())
				fmt.Println(string(bytes))
			})

			It("サーバーの状態更新 #1", func() {
				srv := api.Server{
					Status: &api.Status{
						StatusCode: db.SERVER_RUNNING,
						Status:     util.StringPtr(db.ServerStatus[db.SERVER_RUNNING]),
					},
				}
				err = v.UpdateServer(api.ServerID(serverSpec), srv)
				Expect(err).NotTo(HaveOccurred())
			})

			It("UpdateServerStatus が SERVER_PENDING(0) を保持できる", func() {
				localDB, err := db.NewDatabase(url)
				Expect(err).NotTo(HaveOccurred())

				created, err := localDB.MakeServerEntry(api.Server{
					Metadata: api.Metadata{Name: "server-status-regression"},
				})
				Expect(err).NotTo(HaveOccurred())
				targetID := api.ServerID(created)

				Expect(localDB.UpdateServerStatus(targetID, db.SERVER_PROVISIONING, "provisioning")).NotTo(HaveOccurred())
				srv1, err := localDB.GetServerById(targetID)
				Expect(err).NotTo(HaveOccurred())
				Expect(srv1.Status).NotTo(BeNil())
				Expect(srv1.Status.StatusCode).To(Equal(db.SERVER_PROVISIONING))
				Expect(*srv1.Status.Status).To(Equal(db.ServerStatus[db.SERVER_PROVISIONING]))

				Expect(localDB.UpdateServerStatus(targetID, db.SERVER_PENDING, "retry")).NotTo(HaveOccurred())
				srv2, err := localDB.GetServerById(targetID)
				Expect(err).NotTo(HaveOccurred())
				Expect(srv2.Status).NotTo(BeNil())
				Expect(srv2.Status.StatusCode).To(Equal(db.SERVER_PENDING))
				Expect(*srv2.Status.Status).To(Equal(db.ServerStatus[db.SERVER_PENDING]))
				Expect(srv2.Status.Message).NotTo(BeNil())
				Expect(*srv2.Status.Message).To(Equal("retry"))
			})

			It("UpdateServerStatusUnlessCode は UNKNOWN のサーバーを上書きしない", func() {
				localDB, err := db.NewDatabase(url)
				Expect(err).NotTo(HaveOccurred())

				created, err := localDB.MakeServerEntry(api.Server{
					Metadata: api.Metadata{Name: "server-unless-unknown"},
				})
				Expect(err).NotTo(HaveOccurred())
				targetID := api.ServerID(created)
				// 後続の仕様が、サーバーの件数を確認するため、作成したサーバーを、この仕様の終了時に削除する
				DeferCleanup(func() {
					Expect(localDB.DeleteServerById(targetID)).NotTo(HaveOccurred())
				})

				By("UNKNOWN 以外では、状態を更新する")
				Expect(localDB.UpdateServerStatus(targetID, db.SERVER_RUNNING, "")).NotTo(HaveOccurred())
				applied, err := localDB.UpdateServerStatusUnlessCode(targetID, db.SERVER_UNKNOWN, db.SERVER_STOPPING, "")
				Expect(err).NotTo(HaveOccurred())
				Expect(applied).To(BeTrue())
				srv, err := localDB.GetServerById(targetID)
				Expect(err).NotTo(HaveOccurred())
				Expect(srv.Status.StatusCode).To(Equal(db.SERVER_STOPPING))

				By("UNKNOWN では、状態もメッセージも変えない")
				Expect(localDB.UpdateServerStatus(targetID, db.SERVER_UNKNOWN, "no contact")).NotTo(HaveOccurred())
				applied, err = localDB.UpdateServerStatusUnlessCode(targetID, db.SERVER_UNKNOWN, db.SERVER_STARTING, "")
				Expect(err).NotTo(HaveOccurred())
				Expect(applied).To(BeFalse())
				srv, err = localDB.GetServerById(targetID)
				Expect(err).NotTo(HaveOccurred())
				Expect(srv.Status.StatusCode).To(Equal(db.SERVER_UNKNOWN))
				Expect(*srv.Status.Status).To(Equal("UNKNOWN"))
				Expect(*srv.Status.Message).To(Equal("no contact"))
			})

			It("Keyからサーバー情報を取得", func() {
				srv, err := v.GetServerById(api.ServerID(serverSpec))
				Expect(err).NotTo(HaveOccurred())
				jsonData, err := json.MarshalIndent(srv, "", "  ")
				Expect(err).NotTo(HaveOccurred())
				fmt.Println(string(jsonData))
			})

			It("サーバーの作成 #2", func() {
				server = &api.Server{
					Metadata: api.Metadata{
						Name: "server02",
					},
					Spec: api.ServerSpec{
						Cpu:    util.IntPtrInt(2),
						Memory: util.IntPtrInt(4096),
					},
				}
				serverSpec, err = v.MakeServerEntry(*server)
				Expect(err).NotTo(HaveOccurred())
				fmt.Println("Created server with ID:", api.ServerID(serverSpec))
			})

			It("サーバーの作成 #3", func() {
				server = &api.Server{
					Metadata: api.Metadata{
						Name: "server03",
					},
					Spec: api.ServerSpec{
						Cpu:    util.IntPtrInt(2),
						Memory: util.IntPtrInt(4096),
					},
				}
				serverSpec, err = v.MakeServerEntry(*server)
				Expect(err).NotTo(HaveOccurred())
				fmt.Println("Created server with ID:", api.ServerID(serverSpec))
			})

			It("サーバーの一覧取得", func() {
				servers, err := v.GetServers()
				Expect(err).NotTo(HaveOccurred())
				Expect(len(servers)).To(Equal(4))
				fmt.Println("サーバー一覧:")
				for _, srv := range servers {
					jsonData, err := json.MarshalIndent(srv, "", "  ")
					Expect(err).NotTo(HaveOccurred())
					fmt.Println(string(jsonData))
				}
			})

			It("サーバーの削除", func() {
				servers, err := v.GetServers()
				Expect(err).NotTo(HaveOccurred())
				Expect(len(servers)).To(Equal(4))
				err = v.DeleteServerById(api.ServerID(servers[0]))
				Expect(err).NotTo(HaveOccurred())
			})

			It("サーバーの一覧取得", func() {
				servers, err := v.GetServers()
				Expect(err).NotTo(HaveOccurred())
				Expect(len(servers)).To(Equal(3))
				fmt.Println("サーバー一覧:")
				for _, srv := range servers {
					jsonData, err := json.MarshalIndent(srv, "", "  ")
					Expect(err).NotTo(HaveOccurred())
					fmt.Println(string(jsonData))
				}
			})
		})
	})
})
