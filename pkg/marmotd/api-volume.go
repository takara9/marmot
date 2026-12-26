package marmotd

import (
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/ceph"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

func normalizeIncomingVolumeSpecForCompatibility(volume *api.Volume) {
	if volume == nil {
		return
	}
	if volume.Spec.Type != nil && strings.EqualFold(strings.TrimSpace(*volume.Spec.Type), "iscsi") {
		volume.Spec.Type = util.StringPtr("lvm")
		volume.Spec.Iscsi = util.BoolPtr(true)
	}
	if volume.Spec.Iscsi != nil && *volume.Spec.Iscsi {
		if volume.Spec.Type == nil || strings.TrimSpace(*volume.Spec.Type) == "" {
			volume.Spec.Type = util.StringPtr("lvm")
		}
		if volume.Spec.Kind == nil || strings.TrimSpace(*volume.Spec.Kind) == "" {
			volume.Spec.Kind = util.StringPtr("data")
		}
	}
}

func isISCSIDataLVMVolume(volume *api.Volume) bool {
	if volume == nil {
		return false
	}
	return volume.Spec.Type != nil && *volume.Spec.Type == "lvm" &&
		volume.Spec.Kind != nil && *volume.Spec.Kind == "data" &&
		volume.Spec.Iscsi != nil && *volume.Spec.Iscsi
}

func findISCSIServerNodeName(statuses []api.HostStatus) string {
	annotated := annotateIscsiServerStatuses(statuses)
	for _, status := range annotated {
		if status.IscsiServer == nil || !*status.IscsiServer || status.NodeName == nil {
			continue
		}
		node := strings.TrimSpace(*status.NodeName)
		if node != "" {
			return node
		}
	}
	return ""
}

func resolveVolumeCreationNode(ma *Marmot, volume *api.Volume) string {
	fallback := ""
	if ma != nil {
		fallback = strings.TrimSpace(ma.NodeName)
	}
	if !isISCSIDataLVMVolume(volume) || ma == nil || ma.Db == nil {
		return fallback
	}

	statuses, err := ma.Db.GetAllHostStatus()
	if err != nil {
		slog.Warn("GetAllHostStatus() failed while resolving iSCSI server node; fallback to request node", "err", err)
		return fallback
	}

	node := findISCSIServerNodeName(statuses)
	if node == "" {
		return fallback
	}
	return node
}

// ボリュームの生成 implements api.ServerInterface.
func (s *Server) ApiCreateVolume(ctx echo.Context) error {
	slog.Debug("===", "ApiCreateVolume() is called", "===")
	var volume api.Volume

	err := ctx.Bind(&volume)
	if err != nil {
		volumeString, err2 := json.MarshalIndent(volume, "", "  ")
		slog.Error("ApiCreateVolume()", "err", err, "volume", string(volumeString), "err2", err2)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	normalizeIncomingVolumeSpecForCompatibility(&volume)
	assignedNode := resolveVolumeCreationNode(s.Ma, &volume)
	assignNodeNameIfUnset(&volume.Metadata, assignedNode)

	// etcdへの登録と状態の変更だけにして、実際のボリュームの作成はコントローラーが実施する
	requestedVolume, err := s.Ma.Db.CreateVolumeOnDB2(volume)
	if err != nil {
		slog.Error("ApiCreateVolume()", "err", err)
		if errors.Is(err, db.ErrInvalidStorageClass) {
			return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: err.Error()})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	slog.Debug("ApiCreateVolume()", "volKey", *requestedVolume.Metadata.Key)

	return ctx.JSON(http.StatusCreated, requestedVolume)

}

// IDを指定してボリュームを削除 implements api.ServerInterface.
func (s *Server) ApiDeleteVolumeById(ctx echo.Context, id string) error {
	slog.Debug("===", "ApiDeleteVolumeById() is called", "===", "volumeId", id)

	// レコードは状態だけを変更して、実際の削除はコントローラーが実施する
	v := api.Volume{
		Status: &api.Status{
			StatusCode:          db.VOLUME_DELETING,
			Status:              util.StringPtr(db.VolStatus[db.VOLUME_DELETING]),
			DeletionTimeStamp:   util.TimePtr(time.Now()),
			LastUpdateTimeStamp: util.TimePtr(time.Now()),
		},
	}
	// UNKNOWN の判定と更新は、同じロックの中で行う。割当ノードが取り除かれている場合は、削除を拒否しない
	var rejected api.Volume
	applied, err := s.Ma.Db.UpdateVolumeUnless(id, v, s.rejectUnknownVolume(true, &rejected))
	if err != nil {
		slog.Error("ApiDeleteVolumeById()", "volumeId", id, "err", err)
		if errors.Is(err, db.ErrNotFound) {
			return ctx.JSON(http.StatusNotFound, api.Error{Code: 1, Message: "IDが存在しません"})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	if !applied {
		return ctx.JSON(http.StatusConflict, api.Error{Code: 1, Message: volumeUnknownMessage(rejected, "削除")})
	}

	return ctx.JSON(http.StatusOK, api.ReplyMessage{Message: "Successfully deleted"})
}

// rejectUnknownVolume は、UNKNOWN のボリュームへの操作を拒否する判定関数を返す。
// 拒否したボリュームは、メッセージの作成に使うため、rejected に保存する。
func (s *Server) rejectUnknownVolume(allowWhenNodeRemoved bool, rejected *api.Volume) func(api.Volume) (bool, error) {
	return func(latest api.Volume) (bool, error) {
		reject, err := shouldRejectUnknownVolumeOp(latest, allowWhenNodeRemoved, func(nodeName string) (bool, error) {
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

// ボリュームのリストを取得 implements api.ServerInterface.
func (s *Server) ApiListVolumes(ctx echo.Context) error {
	slog.Debug("===", "ApiListVolumes() is called", "===")
	vols, err := s.Ma.GetDataVolumes()
	if err != nil {
		slog.Error("ApiListVolumes()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	vols2, err := s.Ma.GetOsVolumes()
	if err != nil {
		slog.Error("ApiListVolumes()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	vols = append(vols, vols2...)

	return ctx.JSON(http.StatusOK, vols)
}

// 有効なストレージクラスの一覧を取得 implements api.ServerInterface.
// LVM は storage_classes_enabled が true のとき、Ceph は ceph_enabled が true のときだけ含める。
func (s *Server) ApiListStorageClasses(ctx echo.Context) error {
	slog.Debug("===", "ApiListStorageClasses() is called", "===")
	cfg := CurrentConfig()
	classes := make([]api.StorageClass, 0, len(cfg.StorageClasses)+len(cfg.CephPoolByClass))
	if cfg.StorageClassesEnabled {
		for _, entry := range cfg.StorageClasses {
			classes = append(classes, api.StorageClass{Name: entry.Name, Type: api.Lvm, VolumeGroup: util.StringPtr(entry.VolumeGroup)})
		}
	}
	if cfg.CephEnabled {
		poolByClass := ceph.EffectivePoolByClass(cfg.CephPoolByClass)
		names := make([]string, 0, len(poolByClass))
		for name := range poolByClass {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			classes = append(classes, api.StorageClass{Name: name, Type: api.Ceph, Pool: util.StringPtr(poolByClass[name])})
		}
	}
	return ctx.JSON(http.StatusOK, classes)
}

// IDを指定してボリュームの詳細を取得 implements api.ServerInterface.
func (s *Server) ApiShowVolumeById(ctx echo.Context, volumeId string) error {
	slog.Debug("===", "ApiShowVolumeById() is called", "===", "volumeId", volumeId)
	vol, err := s.Ma.GetVolumeById(volumeId)
	if err != nil {
		slog.Error("ApiShowVolumeById()", "err", err)
		if errors.Is(err, db.ErrNotFound) {
			return ctx.JSON(http.StatusNotFound, api.Error{Code: 1, Message: "IDが存在しません"})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	slog.Debug("ApiShowVolumeById()", "vol", vol)

	return ctx.JSON(http.StatusOK, vol)
}

// IDを指定してボリュームを更新 implements api.ServerInterface.
func (s *Server) ApiUpdateVolumeById(ctx echo.Context, volumeId string) error {
	slog.Debug("===", "ApiUpdateVolumeById() is called", "===", "volumeId", volumeId)
	var volume api.Volume
	if err := ctx.Bind(&volume); err != nil {
		slog.Error("ApiUpdateVolumeById()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	key := db.VolumePrefix + "/" + volumeId
	var rejected api.Volume
	applied, err := s.Ma.Db.UpdateVolumeUnless(volumeId, volume, s.rejectUnknownVolume(false, &rejected))
	if err != nil {
		slog.Error("ApiUpdateVolumeById()", "err", err)
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	if !applied {
		return ctx.JSON(http.StatusConflict, api.Error{Code: 1, Message: volumeUnknownMessage(rejected, "更新")})
	}
	volume.Metadata.Key = &key
	api.SetVolumeID(&volume, volumeId)

	return ctx.JSON(http.StatusOK, volume)
}
