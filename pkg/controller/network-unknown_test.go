package controller

import (
	"errors"

	"github.com/takara9/marmot/pkg/db"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("judgeUnknownHeadNetworkRecovery", func() {
	// exists は、libvirt にネットワークが定義されているかの確認結果を返す関数を作る。
	exists := func(found bool, err error) func(string) (bool, error) {
		return func(string) (bool, error) { return found, err }
	}
	// overlay は、オーバーレイの確認結果を返す関数を作る。
	overlay := func(err error) func() error { return func() error { return err } }

	DescribeTable("libvirt とオーバーレイの状態から、UNKNOWN のヘッドネットワークの復旧結果を判定する",
		func(existsFn func(string) (bool, error), overlayFn func() error, wantStatus int, wantErr, wantMsg bool) {
			got, err := judgeUnknownHeadNetworkRecovery("host-bridge", existsFn, overlayFn)
			if wantErr {
				Expect(err).To(HaveOccurred())
				Expect(got).To(BeNil())
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(got).NotTo(BeNil())
			Expect(got.Status).To(Equal(wantStatus))
			Expect(got.Message != "").To(Equal(wantMsg), "メッセージの有無")
		},
		Entry("定義済みで、オーバーレイも正常なら ACTIVE", exists(true, nil), overlay(nil), db.NETWORK_ACTIVE, false, false),
		Entry("libvirt に定義されていなければ ERROR（メッセージあり）", exists(false, nil), overlay(nil), db.NETWORK_ERROR, false, true),
		Entry("定義済みでも、オーバーレイが失敗したら ERROR（メッセージあり）", exists(true, nil), overlay(errors.New("ensure bridge failed")), db.NETWORK_ERROR, false, true),
		Entry("libvirt に問い合わせられなければ、判定せずエラーを返す", exists(false, errors.New("connection refused")), overlay(nil), 0, true, false),
	)

	It("定義が存在しない場合は、オーバーレイの確認を省略する", func() {
		called := false
		got, err := judgeUnknownHeadNetworkRecovery("host-bridge",
			func(string) (bool, error) { return false, nil },
			func() error { called = true; return nil })
		Expect(err).NotTo(HaveOccurred())
		Expect(got).NotTo(BeNil())
		Expect(got.Status).To(Equal(db.NETWORK_ERROR))
		Expect(called).To(BeFalse(), "定義が存在しないネットワークのオーバーレイを確認してはならない")
	})
})
