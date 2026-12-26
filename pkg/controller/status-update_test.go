package controller

import (
	"bytes"
	"errors"
	"log/slog"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// captureDefaultLogger は、デフォルトロガーの出力をバッファに取得し、テスト終了時に元へ戻す。
func captureDefaultLogger() *bytes.Buffer {
	GinkgoHelper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	DeferCleanup(func() { slog.SetDefault(old) })
	return &buf
}

var _ = Describe("logStatusUpdateError", func() {
	It("失敗を ERROR ログに出力し、元のエラーをそのまま返す", func() {
		buf := captureDefaultLogger()
		want := errors.New("etcd unavailable")

		got := logStatusUpdateError("gateway", "gw-1", 7, want)

		Expect(errors.Is(got, want)).To(BeTrue(), "元のエラーを返す")
		for _, s := range []string{"level=ERROR", "resource=gateway", "id=gw-1", "status=7", "etcd unavailable"} {
			Expect(buf.String()).To(ContainSubstring(s))
		}
	})

	It("成功したとき（エラーなし）は、ログを出力せず nil を返す", func() {
		buf := captureDefaultLogger()

		Expect(logStatusUpdateError("gateway", "gw-1", 7, nil)).To(Succeed())
		Expect(buf.Len()).To(BeZero(), "ログが出力されてはならない: %q", buf.String())
	})
})
