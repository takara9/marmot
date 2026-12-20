package db_test

import (
	"fmt"
	"os/exec"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

// ゲートウェイ、VPN ゲートウェイ、ロードバランサーの UNKNOWN に関する、状態の更新と、拒否の判定付きの更新を確認する
var _ = Describe("UnknownBackends", Ordered, func() {
	var port string = "23379"
	var url string = fmt.Sprintf("http://127.0.0.1:%s", port)
	var containerID string
	var v *db.Database

	BeforeAll(func(ctx SpecContext) {
		cmd := exec.Command("docker", "run", "-d", "--rm", "-p", fmt.Sprintf("%s:2379", port), "ghcr.io/takara9/etcd:3.6.5")
		output, err := cmd.CombinedOutput()
		if err != nil {
			Fail(fmt.Sprintf("Failed to start container: %s, %v", string(output), err))
		}
		containerID = string(output[:12])
		time.Sleep(10 * time.Second) // コンテナが起動するまで待機

		v, err = db.NewDatabase(url)
		Expect(err).NotTo(HaveOccurred())
	}, NodeTimeout(30*time.Second))

	AfterAll(func(ctx SpecContext) {
		if v != nil {
			_ = v.Close()
		}
		cmd := exec.Command("docker", "stop", containerID)
		if _, err := cmd.CombinedOutput(); err != nil {
			fmt.Printf("Failed to stop container: %v\n", err)
		}
	}, NodeTimeout(20*time.Second))

	Describe("ゲートウェイ", func() {
		var id string

		It("ゲートウェイの作成", func() {
			created, err := v.CreateGateway(api.Gateway{
				Metadata: api.Metadata{Name: "gw-unknown", NodeName: util.StringPtr("node2")},
				Spec: api.GatewaySpec{
					BindPublicIpAddress:    "192.0.2.10",
					InternalServerName:     "srv1",
					InternalVirtualNetwork: "net1",
					ServerPorts:            []string{"22"},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			id = api.GatewayID(created)
			Expect(v.UpdateGatewayStatusWithMessage(id, db.GATEWAY_ACTIVE, "")).NotTo(HaveOccurred())
		})

		It("UpdateGatewayStatusIfCode は、期待する状態のときだけ更新する", func() {
			applied, err := v.UpdateGatewayStatusIfCode(id, db.GATEWAY_ACTIVE, db.GATEWAY_UNKNOWN, "no contact")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			got, err := v.GetGatewayById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.GATEWAY_UNKNOWN))
			Expect(*got.Status.Status).To(Equal("UNKNOWN"))
			Expect(*got.Status.Message).To(Equal("no contact"))

			applied, err = v.UpdateGatewayStatusIfCode(id, db.GATEWAY_ACTIVE, db.GATEWAY_FAILED, "must not apply")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeFalse())
			got, err = v.GetGatewayById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.GATEWAY_UNKNOWN))

			By("ACTIVE に戻すと、メッセージが消える")
			applied, err = v.UpdateGatewayStatusIfCode(id, db.GATEWAY_UNKNOWN, db.GATEWAY_ACTIVE, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(applied).To(BeTrue())
			got, err = v.GetGatewayById(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status.StatusCode).To(Equal(db.GATEWAY_ACTIVE))
			Expect(got.Status.Message).To(BeNil())
		})
	})
})
