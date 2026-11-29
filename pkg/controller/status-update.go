package controller

import "log/slog"

// logStatusUpdateError は状態更新の失敗を構造化ログに記録し、受け取った err をそのまま返す。
// 次の reconcile で状態が再判定されるため、多くの呼び出し元は戻り値を破棄してよい。
// 実体操作の前提となる更新は、戻り値を確認して処理を中断すること。
func logStatusUpdateError(resource, id string, status int, err error) error {
	if err != nil {
		slog.Error("status update failed; the next reconcile will retry",
			"resource", resource, "id", id, "status", status, "err", err)
	}
	return err
}
