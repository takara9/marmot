package marmotd

// イメージのAPIハンドラー群

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

func (s *Server) ApiCreateImage(ctx echo.Context) error {
	slog.Debug("===ApiCreateImage() is called===", "err", 0)

	var imageSpec api.Image
	if err := ctx.Bind(&imageSpec); err != nil {
		slog.Error("ApiCreateImage()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	// リクエストをetcdに登録し、正常応答を返す
	slog.Debug("イメージの使用を付与してDBへ登録、一意のIDを取得")
	if imageSpec.ApiVersion == "" {
		slog.Error("ApiCreateImage()", "err", "apiVersion is required")
		return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: "apiVersion is required"})
	}
	if imageSpec.Kind == "" {
		slog.Error("ApiCreateImage()", "err", "kind is required")
		return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: "kind is required"})
	}
	// URLの設定チェック
	if imageSpec.Spec.SourceUrl == nil {
		slog.Error("ApiCreateImage()", "err", "SourceUrl is required")
		return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: "SourceUrl is required"})
	}
	// 名前の設定チェック
	if strings.TrimSpace(imageSpec.Metadata.Name) == "" {
		slog.Error("ApiCreateImage()", "err", "Name is required")
		return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: "Name is required"})
	}
	if err := validateImageOSSpec(&imageSpec.Spec); err != nil {
		slog.Error("ApiCreateImage()", "err", err)
		return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: err.Error()})
	}
	assignNodeNameIfUnset(&imageSpec.Metadata, s.Ma.NodeName)
	assignedNodeName := ""
	if imageSpec.Metadata.NodeName != nil {
		assignedNodeName = *imageSpec.Metadata.NodeName
	}
	slog.Debug("Received post body", "imageSpec", imageSpec, "sourceUrl", *imageSpec.Spec.SourceUrl, "nodeName", assignedNodeName)

	id, err := s.Ma.Db.MakeImageEntryFromSpec(imageSpec)
	if err != nil {
		slog.Error("ApiCreateImage()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	slog.Debug("ApiCreateImage()", "Image Id", id)

	var resp api.Success
	resp.Id = id
	resp.Message = util.StringPtr("Image created successfully")
	return ctx.JSON(http.StatusOK, resp)
}

func (s *Server) ApiGetImages(ctx echo.Context) error {
	slog.Debug("===", "ApiGetImages() is called", "===")
	var imageSpec api.Image
	if err := ctx.Bind(&imageSpec); err != nil {
		slog.Error("ApiGetImages()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	// 直接DB関数を呼ばないで、マネージャーの関数を呼ぶようにする
	// そうすることで、マネージャーの関数もテストできるようになる
	recs, err := s.Ma.GetImagesManage()
	if err != nil {
		slog.Error("ApiGetImages()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	return ctx.JSON(http.StatusOK, recs)
}

func (s *Server) ApiGetImageById(ctx echo.Context, id string) error {
	slog.Debug("=== ApiGetImageById() is called ===", "id", id)

	// 直接DB関数を呼ばないで、マネージャーの関数を呼ぶようにする
	// そうすることで、マネージャーの関数もテストできるようになる
	image, err := s.Ma.GetImageManage(id)
	if err != nil {
		slog.Error("ApiGetImageById()", "err", err)
		if errors.Is(err, db.ErrNotFound) {
			return ctx.JSON(http.StatusNotFound, api.Error{Code: 1, Message: "IDが存在しません"})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	return ctx.JSON(http.StatusOK, image)
}

func (s *Server) ApiDeleteImageById(ctx echo.Context, id string) error {
	slog.Debug("===ApiDeleteImageById() is called ===", "id", id)

	// 指定 ID のイメージ名を取得
	target, err := s.Ma.Db.GetImage(id)
	if err != nil {
		slog.Error("ApiDeleteImageById() GetImage failed", "id", id, "err", err)
		if errors.Is(err, db.ErrNotFound) {
			return ctx.JSON(http.StatusNotFound, api.Error{Code: 1, Message: "IDが存在しません"})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	if strings.TrimSpace(target.Metadata.Name) == "" {
		slog.Error("ApiDeleteImageById() image name is empty", "id", id)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: "image name is empty"})
	}
	targetName := strings.TrimSpace(target.Metadata.Name)

	// 同じ IMAGE-NAME を持つ全イメージに削除タイムスタンプをセット
	allImages, err := s.Ma.Db.GetImages()
	if err != nil {
		slog.Error("ApiDeleteImageById() GetImages failed", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	// UNKNOWN のイメージが1つでもあれば、削除全体を拒否する。一部だけを削除して、UNKNOWN のフォロワーを残すと、
	// ノードの復帰後に、削除済みの名前のイメージが残るため。割当ノードが取り除かれたイメージは、拒否しない
	var rejected api.Image
	reject := s.rejectUnknownImage(true, &rejected)
	for _, img := range allImages {
		if strings.TrimSpace(img.Metadata.Name) != targetName {
			continue
		}
		isRejected, err := reject(img)
		if err != nil {
			slog.Error("ApiDeleteImageById() GetHostStatus failed", "id", id, "err", err)
			return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
		}
		if isRejected {
			return ctx.JSON(http.StatusConflict, api.Error{Code: 1, Message: imageUnknownMessage(rejected, "削除")})
		}
	}

	for _, img := range allImages {
		if strings.TrimSpace(img.Metadata.Name) == "" || strings.TrimSpace(img.Metadata.Name) != targetName {
			continue
		}
		if img.Status != nil && img.Status.DeletionTimeStamp != nil {
			// 既に削除予定済みのものはスキップ
			continue
		}
		// 判定の後に UNKNOWN になった場合に備えて、判定と更新を同じロックの中で行う
		applied, setErr := s.Ma.Db.SetDeleteTimestampImageUnless(img.Metadata.Id, reject)
		if setErr != nil {
			slog.Error("ApiDeleteImageById() SetDeleteTimestampImage failed", "imageId", img.Metadata.Id, "err", setErr)
		} else if !applied {
			return ctx.JSON(http.StatusConflict, api.Error{Code: 1, Message: imageUnknownMessage(rejected, "削除")})
		} else {
			slog.Debug("ApiDeleteImageById() 削除タイムスタンプをセット", "imageId", img.Metadata.Id, "imageName", targetName)
		}
	}

	var resp api.Success
	resp.Id = id
	resp.Message = util.StringPtr("Image deleted successfully")
	return ctx.JSON(http.StatusOK, resp)
}

// rejectUnknownImage は、UNKNOWN のイメージへの操作を拒否する判定関数を返す。
// 拒否したイメージは、メッセージの作成に使うため、rejected に保存する。
func (s *Server) rejectUnknownImage(allowWhenNodeRemoved bool, rejected *api.Image) func(api.Image) (bool, error) {
	return func(latest api.Image) (bool, error) {
		reject, err := shouldRejectUnknownImageOp(latest, allowWhenNodeRemoved, func(nodeName string) (bool, error) {
			if _, err := s.Ma.Db.GetHostStatus(nodeName); err != nil {
				if errors.Is(err, db.ErrNotFound) {
					return false, nil
				}
				return false, err
			}
			return true, nil
		})
		if reject {
			*rejected = latest
		}
		return reject, err
	}
}

func (s *Server) ApiUpdateImageById(ctx echo.Context, id string) error {
	slog.Debug("===", "ApiUpdateImageById() is called", "===")
	var imageSpec api.Image
	if err := ctx.Bind(&imageSpec); err != nil {
		slog.Error("ApiUpdateImageById()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	if err := validateImageOSSpec(&imageSpec.Spec); err != nil {
		slog.Error("ApiUpdateImageById()", "err", err)
		return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: err.Error()})
	}

	var rejected api.Image
	applied, err := s.Ma.Db.UpdateImageUnless(id, imageSpec, s.rejectUnknownImage(false, &rejected))
	if err != nil {
		slog.Error("ApiUpdateImageById()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	if !applied {
		return ctx.JSON(http.StatusConflict, api.Error{Code: 1, Message: imageUnknownMessage(rejected, "更新")})
	}

	var resp api.Success
	resp.Id = id
	resp.Message = util.StringPtr("Image updated successfully")
	return ctx.JSON(http.StatusOK, resp)
}
