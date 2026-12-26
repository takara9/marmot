package controller

import (
	"errors"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

// backendRecovery は、UNKNOWN のゲートウェイ、VPN ゲートウェイ、ロードバランサーを、戻すかどうかの判定結果。
type backendRecovery int

const (
	// バックエンドのサーバーが UNKNOWN のまま。UNKNOWN を維持する。
	backendStillUnknown backendRecovery = iota
	// バックエンドのサーバーが UNKNOWN でない。ACTIVE に戻し、その後の状態（DEGRADED、CONFIGURING、FAILED など）は、
	// 既存の ACTIVE の照合に任せる。
	backendRecovered
	// バックエンドのサーバーが存在しない。既存の ACTIVE の照合と同じく、PENDING に戻す。
	backendMissing
)

// backendServerIsUnknown は、バックエンドのサーバーが UNKNOWN（割当ノードと疎通がない）かを返す。
func backendServerIsUnknown(server api.Server) bool {
	return server.Status != nil && server.Status.StatusCode == db.SERVER_UNKNOWN
}

// decideUnknownBackendRecovery は、UNKNOWN のオブジェクトを戻すかを、バックエンドのサーバーの状態から判定する。
// サーバーの取得に失敗した場合（存在しない場合を除く）は、判定できないため、エラーを返す。
func decideUnknownBackendRecovery(server api.Server, lookupErr error) (backendRecovery, error) {
	if lookupErr != nil {
		if errors.Is(lookupErr, db.ErrNotFound) {
			return backendMissing, nil
		}
		return backendStillUnknown, lookupErr
	}
	if backendServerIsUnknown(server) {
		return backendStillUnknown, nil
	}
	return backendRecovered, nil
}

// backendUnknownMessage は、バックエンドのサーバーが UNKNOWN のために、UNKNOWN にしたときのメッセージ。
const backendUnknownMessage = "バックエンドのサーバーが UNKNOWN のため、状態を確認できません"
