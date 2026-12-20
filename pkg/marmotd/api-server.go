package marmotd

import (
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

// サーバーのリストを取得、フィルターは、パラメータで指定するようにする
func (s *Server) ApiGetServers(ctx echo.Context) error {
	slog.Debug("===", "ApiGetServers() is called", "===")
	var serverSpec api.Server
	if err := ctx.Bind(&serverSpec); err != nil {
		slog.Error("ApiGetServers()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	recs, err := s.Ma.GetServersManage()
	if err != nil {
		slog.Error("ApiGetServers()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	for i := range recs {
		recs[i].NormalizeMMImageAlias()
	}
	return ctx.JSON(http.StatusOK, recs)
}

// サーバーの作成
func (s *Server) ApiCreateServer(ctx echo.Context) error {
	slog.Debug("===ApiCreateServer() is called===", "err", 0)

	//var serverSpec api.Server
	var virtualServer api.Server
	if err := ctx.Bind(&virtualServer); err != nil {
		slog.Error("ApiCreateServer()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	virtualServer.NormalizeMMImageAlias()
	// storage_classes_enabled が false のとき、storageClass 付きの Storage を含む要求は受け付けない
	if virtualServer.Spec.Storage != nil {
		for i := range *virtualServer.Spec.Storage {
			if err := db.CheckStorageClassAllowed(&(*virtualServer.Spec.Storage)[i].Spec); err != nil {
				slog.Error("ApiCreateServer()", "err", err, "storage index", i)
				return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: fmt.Sprintf("storage[%d]: %s", i, err.Error())})
			}
		}
	}
	slog.Debug("Recived post body", "serverSpec=", virtualServer, "cpu=", virtualServer.Spec.Cpu, "memory=", virtualServer.Spec.Memory, "mmImage", virtualServer.Spec.MmImage)
	// nodeName の割当はスケジューラーが担当する。

	// リクエストをetcdに登録し、正常応答を返す
	slog.Debug("仮想マシンの使用を付与してDBへ登録、一意のIDを取得")
	vm, err := s.Ma.Db.MakeServerEntry(virtualServer)
	if err != nil {
		slog.Error("ApiCreateServer()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	slog.Debug("ApiCreateServer()", "Server Id", api.ServerID(vm))

	var resp api.Success
	resp.Id = api.ServerID(vm)
	resp.Message = util.StringPtr("Server created successfully")
	return ctx.JSON(http.StatusOK, resp)
}

// サーバーの詳細を取得
func (s *Server) ApiGetServerById(ctx echo.Context, id string) error {
	slog.Debug("=== ApiGetServerById() is called ===", "id", id)
	server, err := s.Ma.GetServerManage(id)
	if err != nil {
		slog.Error("ApiGetServerById()", "err", err)
		if errors.Is(err, db.ErrNotFound) {
			return ctx.JSON(http.StatusNotFound, api.Error{Code: 1, Message: "IDが存在しません"})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	server.NormalizeMMImageAlias()
	return ctx.JSON(http.StatusOK, server)
}

// サーバーの削除
func (s *Server) ApiDeleteServerById(ctx echo.Context, id string) error {
	slog.Debug("===ApiDeleteServerById() is called ===", "id", id)

	server, err := s.Ma.Db.GetServerById(id)
	if err != nil {
		slog.Error("ApiDeleteServerById() GetServerById failed", "id", id, "err", err)
		if errors.Is(err, db.ErrNotFound) {
			return ctx.JSON(http.StatusNotFound, api.Error{Code: 1, Message: "IDが存在しません"})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	reject, err := shouldRejectUnknownServerDelete(server, func(nodeName string) (bool, error) {
		if _, err := s.Ma.Db.GetHostStatus(nodeName); err != nil {
			if errors.Is(err, db.ErrNotFound) {
				return false, nil
			}
			return false, err
		}
		return true, nil
	})
	if err != nil {
		slog.Error("ApiDeleteServerById() GetHostStatus failed", "id", id, "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	if reject {
		return ctx.JSON(http.StatusConflict, api.Error{Code: 1, Message: serverUnknownMessage(server, "削除")})
	}

	if err := s.Ma.Db.SetDeleteTimestamp(id); err != nil {
		slog.Error("SetDeleteTimestamp()", "err", err)
		if errors.Is(err, db.ErrNotFound) {
			return ctx.JSON(http.StatusNotFound, api.Error{Code: 1, Message: "IDが存在しません"})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	var resp api.Success
	resp.Id = id
	resp.Message = util.StringPtr("Accepted the request to delete the server")
	return ctx.JSON(http.StatusOK, resp)
}

// shouldRejectUnknownServerDelete は、UNKNOWN のサーバーの削除を拒否するかを返す。
// 割当ノードがクラスタから取り除かれている場合（maadm cluster prune-node の実行後）は、
// ノードが復帰しないため、削除を拒否しない。
func shouldRejectUnknownServerDelete(server api.Server, hostExists func(nodeName string) (bool, error)) (bool, error) {
	if server.Status == nil || server.Status.StatusCode != db.SERVER_UNKNOWN {
		return false, nil
	}
	if server.Metadata.NodeName == nil || strings.TrimSpace(*server.Metadata.NodeName) == "" {
		return false, nil
	}
	return hostExists(strings.TrimSpace(*server.Metadata.NodeName))
}

// serverUnknownMessage は、UNKNOWN のサーバーへの操作を拒否するときのメッセージを返す。
func serverUnknownMessage(server api.Server, operation string) string {
	node := "(不明)"
	if server.Metadata.NodeName != nil && strings.TrimSpace(*server.Metadata.NodeName) != "" {
		node = strings.TrimSpace(*server.Metadata.NodeName)
	}
	return fmt.Sprintf("サーバー %s は UNKNOWN 状態のため、%sを拒否しました。割当ノード %s と疎通がなく、VM は動作を続けている可能性があります。"+
		"ノードの復帰を待ってください。別ノードでの起動は、二重起動（Split Brain）の危険があります",
		server.Metadata.Name, operation, node)
}

// サーバーの更新
func (s *Server) ApiUpdateServerById(ctx echo.Context, id string) error {
	slog.Debug("===", "ApiUpdateServerById() is called", "===")
	var serverSpec api.Server
	if err := ctx.Bind(&serverSpec); err != nil {
		slog.Error("ApiUpdateServerById()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	serverSpec.NormalizeMMImageAlias()

	if err := s.Ma.UpdateServerById(id, serverSpec); err != nil {
		slog.Error("UpdateServerById()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	var resp api.Success
	resp.Id = id
	resp.Message = util.StringPtr("Server updated successfully")
	return ctx.JSON(http.StatusOK, resp)
}

// サーバーの停止
// ステータスを STOPPING に更新してサーバーコントローラーに処理を委譲する
func (s *Server) ApiStopServerById(ctx echo.Context, id string) error {
	slog.Debug("===ApiStopServerById() is called ===", "id", id)

	server, err := s.Ma.Db.GetServerById(id)
	if err != nil {
		slog.Error("GetServerById()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	applied, err := s.Ma.Db.UpdateServerStatusUnlessCode(id, db.SERVER_UNKNOWN, db.SERVER_STOPPING, "")
	if err != nil {
		slog.Error("UpdateServerStatusUnlessCode()", "err", err, "id", id)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	if !applied {
		return ctx.JSON(http.StatusConflict, api.Error{Code: 1, Message: serverUnknownMessage(server, "停止")})
	}

	var resp api.Success
	resp.Id = id
	resp.Message = util.StringPtr("Stop request accepted")
	return ctx.JSON(http.StatusOK, resp)
}

// サーバーの起動
// ステータスを STARTING に更新してサーバーコントローラーに処理を委譲する
func (s *Server) ApiStartServerById(ctx echo.Context, id string) error {
	slog.Debug("===ApiStartServerById() is called ===", "id", id)

	server, err := s.Ma.Db.GetServerById(id)
	if err != nil {
		slog.Error("GetServerById()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	applied, err := s.Ma.Db.UpdateServerStatusUnlessCode(id, db.SERVER_UNKNOWN, db.SERVER_STARTING, "")
	if err != nil {
		slog.Error("UpdateServerStatusUnlessCode()", "err", err, "id", id)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	if !applied {
		return ctx.JSON(http.StatusConflict, api.Error{Code: 1, Message: serverUnknownMessage(server, "起動")})
	}

	var resp api.Success
	resp.Id = id
	resp.Message = util.StringPtr("Start request accepted")
	return ctx.JSON(http.StatusOK, resp)
}

// サーバーからイメージを作成
func (s *Server) ApiMakeImageEntryFromRunningVMById(ctx echo.Context, serverId string) error {
	slog.Debug("=== ApiMakeImageEntryFromRunningVMById() is called ===", "id", serverId)

	// イメージのリクエストをDBへ登録、実際の処理はコントローラーに委ねる
	var image api.Image
	if err := ctx.Bind(&image); err != nil {
		slog.Error("ApiMakeImageEntryFromRunningVMById()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	// serverIdから、ブートボリュームIDを取得
	server, err := s.Ma.GetServerManage(serverId)
	if err != nil {
		slog.Error("ApiGetServerById()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	// 新しいイメージ名の有無チェック
	imageName := strings.TrimSpace(image.Metadata.Name)
	if imageName == "" {
		slog.Error("Image name is not set, it must set for new image", "err", err)
		err := fmt.Errorf("Must set image name")
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	// イメージ作成の登録
	if _, err := s.Ma.Db.MakeImageEntryFromRunningVM(api.ServerID(server), imageName); err != nil {
		slog.Error("Image name is not set, it must set for new image", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	return ctx.JSON(http.StatusOK, api.Success{Id: serverId, Message: util.StringPtr("Image created successfully from server")})
}
