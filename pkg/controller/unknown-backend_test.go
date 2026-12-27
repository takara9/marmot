package controller

import (
	"errors"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("backendServerIsUnknown", func() {
	DescribeTable("バックエンドのサーバーが UNKNOWN かどうかを判定する",
		func(server api.Server, want bool) {
			Expect(backendServerIsUnknown(server)).To(Equal(want))
		},
		Entry("UNKNOWN", api.Server{Status: &api.Status{StatusCode: db.SERVER_UNKNOWN}}, true),
		Entry("RUNNING", api.Server{Status: &api.Status{StatusCode: db.SERVER_RUNNING}}, false),
		Entry("ERROR", api.Server{Status: &api.Status{StatusCode: db.SERVER_ERROR}}, false),
		Entry("ステータスなし", api.Server{}, false),
	)
})

var _ = Describe("decideUnknownBackendRecovery", func() {
	server := func(status int) api.Server { return api.Server{Status: &api.Status{StatusCode: status}} }

	DescribeTable("バックエンドのサーバーの状態から、復旧の判定を決める",
		func(srv api.Server, lookupErr error, want backendRecovery, wantErr bool) {
			got, err := decideUnknownBackendRecovery(srv, lookupErr)
			if wantErr {
				Expect(err).To(HaveOccurred())
			} else {
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(got).To(Equal(want))
		},
		Entry("サーバーがまだ UNKNOWN", server(db.SERVER_UNKNOWN), nil, backendStillUnknown, false),
		Entry("サーバーが RUNNING", server(db.SERVER_RUNNING), nil, backendRecovered, false),
		Entry("サーバーが STOPPED", server(db.SERVER_STOPPED), nil, backendRecovered, false),
		Entry("サーバーが ERROR（ACTIVE の reconcile が FAILED にする）", server(db.SERVER_ERROR), nil, backendRecovered, false),
		Entry("サーバーが存在しない", api.Server{}, db.ErrNotFound, backendMissing, false),
		Entry("サーバーを読み出せない", api.Server{}, errors.New("etcd down"), backendStillUnknown, true),
	)
})
