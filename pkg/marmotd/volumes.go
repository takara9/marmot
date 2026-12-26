package marmotd

// ボリュームの情報管理の関数群

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/ceph"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/lvm"
	"github.com/takara9/marmot/pkg/qcow"
	"github.com/takara9/marmot/pkg/util"
)

var targetcliCommandOutput = func(args ...string) ([]byte, error) {
	cmd := exec.Command("targetcli", args...)
	return cmd.CombinedOutput()
}

func runTargetcliAllowExists(args ...string) error {
	out, err := targetcliCommandOutput(args...)
	if err == nil {
		return nil
	}

	message := strings.ToLower(strings.TrimSpace(string(out)))
	if strings.Contains(message, "already exists") || strings.Contains(message, "exists") {
		return nil
	}

	return fmt.Errorf("targetcli %v failed: %w: %s", args, err, strings.TrimSpace(string(out)))
}

func runTargetcliAllowMissing(args ...string) error {
	out, err := targetcliCommandOutput(args...)
	if err == nil {
		return nil
	}

	message := strings.ToLower(strings.TrimSpace(string(out)))
	if strings.Contains(message, "not found") ||
		strings.Contains(message, "no such") ||
		strings.Contains(message, "does not exist") ||
		strings.Contains(message, "no storage object named") {
		return nil
	}

	return fmt.Errorf("targetcli %v failed: %w: %s", args, err, strings.TrimSpace(string(out)))
}

func collectClusterInitiatorIDs(m *Marmot) ([]string, error) {
	if m == nil || m.Db == nil {
		return nil, errors.New("marmot db is nil")
	}

	statuses, err := m.Db.GetAllHostStatus()
	if err != nil {
		return nil, err
	}

	set := make(map[string]struct{})
	for _, status := range statuses {
		if status.InitiatorId == nil {
			continue
		}
		id := strings.TrimSpace(*status.InitiatorId)
		if id == "" {
			continue
		}
		set[id] = struct{}{}
	}

	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

func (m *Marmot) configureISCSIForVolume(volSpec *api.Volume) error {
	if volSpec == nil {
		return errors.New("volume spec is nil")
	}
	volumeID := api.VolumeID(*volSpec)
	if volSpec.Spec.Iscsi == nil || !*volSpec.Spec.Iscsi {
		return nil
	}

	if volSpec.Spec.Type == nil || *volSpec.Spec.Type != "lvm" {
		return errors.New("iscsi volume requires lvm type")
	}
	if volSpec.Spec.Kind == nil || *volSpec.Spec.Kind != "data" {
		return errors.New("iscsi volume is supported only for data kind")
	}
	if volSpec.Spec.Path == nil || strings.TrimSpace(*volSpec.Spec.Path) == "" {
		return errors.New("iscsi volume requires logical volume path")
	}

	backstoreName := fmt.Sprintf("disk-%s", volumeID)
	targetIQN := fmt.Sprintf("iqn.2024-01.com.marmot:target-%s", volumeID)
	targetPath := fmt.Sprintf("/iscsi/%s/tpg1", targetIQN)

	if err := runTargetcliAllowExists("/backstores/block", "create", backstoreName, *volSpec.Spec.Path); err != nil {
		return err
	}
	if err := runTargetcliAllowExists("/iscsi", "create", targetIQN); err != nil {
		return err
	}
	if err := runTargetcliAllowExists(targetPath+"/luns", "create", fmt.Sprintf("/backstores/block/%s", backstoreName)); err != nil {
		return err
	}

	initiatorIDs, err := collectClusterInitiatorIDs(m)
	if err != nil {
		return err
	}
	if len(initiatorIDs) == 0 {
		slog.Warn("iSCSI ACL の対象となる InitiatorId が HostStatus に見つかりません", "volumeId", volumeID)
	}
	for _, initiatorID := range initiatorIDs {
		if err := runTargetcliAllowExists(targetPath+"/acls", "create", initiatorID); err != nil {
			return err
		}
	}

	if err := runTargetcliAllowExists("saveconfig"); err != nil {
		return err
	}

	volSpec.Spec.IscsiTargetIqn = util.StringPtr(targetIQN)
	if err := m.Db.UpdateVolume(volumeID, *volSpec); err != nil {
		return err
	}

	return nil
}

// ConfigureISCSIForVolumeByID は指定ボリュームIDに対して iSCSI 公開設定を行う。
func (m *Marmot) ConfigureISCSIForVolumeByID(id string) error {
	if len(strings.TrimSpace(id)) == 0 {
		return errors.New("volume id is required")
	}

	vol, err := m.Db.GetVolumeById(id)
	if err != nil {
		return err
	}

	return m.configureISCSIForVolume(&vol)
}

func (m *Marmot) cleanupISCSIForVolume(volSpec *api.Volume) error {
	if volSpec == nil {
		return nil
	}
	volumeID := api.VolumeID(*volSpec)

	// iSCSI を使っていないボリュームは対象外
	isISCSI := volSpec.Spec.Iscsi != nil && *volSpec.Spec.Iscsi
	hasTargetIQN := volSpec.Spec.IscsiTargetIqn != nil && strings.TrimSpace(*volSpec.Spec.IscsiTargetIqn) != ""
	if !isISCSI && !hasTargetIQN {
		return nil
	}

	targetIQN := fmt.Sprintf("iqn.2024-01.com.marmot:target-%s", volumeID)
	if hasTargetIQN {
		targetIQN = strings.TrimSpace(*volSpec.Spec.IscsiTargetIqn)
	}
	backstoreName := fmt.Sprintf("disk-%s", volumeID)
	targetPath := fmt.Sprintf("/iscsi/%s/tpg1", targetIQN)

	initiatorIDs, err := collectClusterInitiatorIDs(m)
	if err != nil {
		slog.Warn("iSCSI ACL の削除対象取得に失敗。ターゲット削除を継続します", "volumeId", volumeID, "err", err)
	} else {
		for _, initiatorID := range initiatorIDs {
			if err := runTargetcliAllowMissing(targetPath+"/acls", "delete", initiatorID); err != nil {
				return err
			}
		}
	}

	if err := runTargetcliAllowMissing("/iscsi", "delete", targetIQN); err != nil {
		return err
	}
	if err := runTargetcliAllowMissing("/backstores/block", "delete", backstoreName); err != nil {
		return err
	}
	if err := runTargetcliAllowExists("saveconfig"); err != nil {
		return err
	}

	return nil
}

// CleanupISCSIForVolumeByID は指定ボリュームIDに対して iSCSI 公開解除を行う。
func (m *Marmot) CleanupISCSIForVolumeByID(id string) error {
	if len(strings.TrimSpace(id)) == 0 {
		return errors.New("volume id is required")
	}

	vol, err := m.Db.GetVolumeById(id)
	if err != nil {
		return err
	}

	return m.cleanupISCSIForVolume(&vol)
}

func resolveImageTemplateByVolumeNode(m *Marmot, volSpec api.Volume) (api.Image, error) {
	osVariant := ""
	if volSpec.Spec.OsVariant != nil {
		osVariant = strings.TrimSpace(*volSpec.Spec.OsVariant)
	}
	if osVariant == "" {
		return api.Image{}, errors.New("osVariant is required for os volume")
	}

	targetNode := ""
	if volSpec.Metadata.NodeName != nil {
		targetNode = strings.TrimSpace(*volSpec.Metadata.NodeName)
	}

	if targetNode != "" {
		return m.Db.FindImageByNameAndNode(osVariant, targetNode)
	}

	return m.Db.FindImageByName(osVariant)
}

func resolveImageLVPath(img api.Image) (string, error) {
	if img.Spec.LvPath != nil && strings.TrimSpace(*img.Spec.LvPath) != "" {
		return strings.TrimSpace(*img.Spec.LvPath), nil
	}

	if img.Spec.VolumeGroup != nil && strings.TrimSpace(*img.Spec.VolumeGroup) != "" &&
		img.Spec.LogicalVolume != nil && strings.TrimSpace(*img.Spec.LogicalVolume) != "" {
		return filepath.Join("/dev", strings.TrimSpace(*img.Spec.VolumeGroup), strings.TrimSpace(*img.Spec.LogicalVolume)), nil
	}

	return "", errors.New("lvm image path is not defined")
}

// defaultOSVolumeSizeGB は、サイズ未指定のOSボリュームに使うサイズ(GB)を返す。
// 既定値16GBとイメージサイズのうち大きい方を採用する。
func defaultOSVolumeSizeGB(img api.Image) int {
	const defaultOSSizeGB = 16
	if img.Spec.Size != nil && *img.Spec.Size > defaultOSSizeGB {
		return *img.Spec.Size
	}
	return defaultOSSizeGB
}

func requestedOSVolumeSizeGB(volSpec api.Volume, img api.Image) (int, error) {
	const defaultOSSizeGB = 16
	const maxOSSizeGB = 100

	requestedSize := defaultOSSizeGB
	if volSpec.Spec.Size != nil && *volSpec.Spec.Size > 0 {
		requestedSize = *volSpec.Spec.Size
	}

	if requestedSize > maxOSSizeGB {
		return 0, fmt.Errorf("requested os volume size %dGB exceeds maximum %dGB", requestedSize, maxOSSizeGB)
	}

	imageSize := defaultOSSizeGB
	if img.Spec.Size != nil && *img.Spec.Size > 0 {
		imageSize = *img.Spec.Size
	}

	if requestedSize < imageSize {
		return 0, fmt.Errorf("requested os volume size %dGB is smaller than image size %dGB", requestedSize, imageSize)
	}

	return requestedSize, nil
}

func selectReusableVolume(volumes []api.Volume) (*api.Volume, error) {
	switch len(volumes) {
	case 0:
		return nil, nil
	case 1:
		volume := volumes[0]
		return &volume, nil
	default:
		return nil, fmt.Errorf("multiple volumes found with the same name")
	}
}

func (m *Marmot) waitForVolumeAvailable(volumeID string) (api.Volume, error) {
	for {
		vol, err := m.GetVolumeById(volumeID)
		if err != nil {
			slog.Error("GetVolumeById()", "err", err)
			return api.Volume{}, err
		}
		slog.Debug("ブートボリュームのステータス確認ループ", "volume id", volumeID, "status", vol.Status.Status)
		if vol.Status.StatusCode == db.VOLUME_AVAILABLE {
			slog.Debug("ブートボリュームのステータスがAVAILABLEになった", "volume id", volumeID)
			return *vol, nil
		}
		if vol.Status.StatusCode == db.VOLUME_ERROR {
			msg := "volume provisioning failed"
			if vol.Status.Message != nil && len(*vol.Status.Message) > 0 {
				msg = *vol.Status.Message
			}
			return api.Volume{}, fmt.Errorf("volume provisioning failed: %s", msg)
		}
		time.Sleep(1 * time.Second)
	}
}

func newCephVolumeOperationContext() (context.Context, context.CancelFunc) {
	return newTimeoutContext(context.Background(), CurrentConfig().CephVolumeOperationTimeout())
}

func (m *Marmot) CreateNewVolume(id string) (*api.Volume, error) {
	volSpec, err := m.Db.GetVolumeById(id)
	if err != nil {
		slog.Error("failed to get volume by id after creation", "err", err, "volId", id)
		return nil, err
	}
	if volSpec.Status == nil {
		volSpec.Status = &api.Status{}
	}
	volumeID := api.VolumeID(volSpec)

	slog.Debug("Creating volume", "volId", volumeID, "volType", *volSpec.Spec.Type, "volKind", *volSpec.Spec.Kind)

	// ボリュームの実体を作成
	switch *volSpec.Spec.Type {
	case "qcow2":
		switch *volSpec.Spec.Kind {
		case "os":
			slog.Debug("qcow2 OSボリュームの生成", "volKind", *volSpec.Spec.Kind, "volId", volumeID, "osVariant", volSpec.Spec.OsVariant)
			if volSpec.Spec.OsVariant == nil {
				slog.Error("osVariant is nil in volume spec", "volId", volumeID)
				m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, "osVariant is required for os volume")
				return nil, errors.New("osVariant is required for os volume")
			}
			img, err := resolveImageTemplateByVolumeNode(m, volSpec)
			if err != nil {
				slog.Error("failed to get os image template", "err", err, "osVariant", *volSpec.Spec.OsVariant)
				m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
				return nil, err
			}

			requestedSizeGB, err := requestedOSVolumeSizeGB(volSpec, img)
			if err != nil {
				slog.Error("invalid requested os volume size", "err", err, "volId", volumeID)
				m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
				return nil, err
			}
			volSpec.Spec.Size = util.IntPtrInt(requestedSizeGB)

			imageSizeGB := 16
			if img.Spec.Size != nil && *img.Spec.Size > 0 {
				imageSizeGB = *img.Spec.Size
			}

			//if img.Spec.Qcow2Path == nil || len(*img.Spec.Qcow2Path) == 0 {
			if img.Spec.Qcow2Path == nil {
				slog.Error("os image template has no qcow2 path", "", 0)
				m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, "os image template has no qcow2 path")
				return nil, errors.New("os image template has no qcow2 path")
			}

			slog.Debug("qcow2 OSボリュームをテンプレートから生成", "テンプレートパス", *img.Spec.Qcow2Path)
			err = qcow.CopyQcow(*img.Spec.Qcow2Path, *volSpec.Spec.Path)
			if err != nil {
				slog.Error("failed to copy qcow2 image template", "err", err, "src", *img.Spec.Qcow2Path, "dst", *volSpec.Spec.Path)
				m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
				return nil, err
			}

			if requestedSizeGB > imageSizeGB {
				err = qcow.ResizeQcow(*volSpec.Spec.Path, requestedSizeGB)
				if err != nil {
					slog.Error("failed to resize qcow2 os volume", "err", err, "path", *volSpec.Spec.Path, "sizeGB", requestedSizeGB)
					m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
					return nil, err
				}
			}

			// 取得したLV名とサイズで、データベースを更新
			slog.Debug("qcow2ボリュームの状態変更", "volId", volumeID)
			volSpec.Status.Message = nil
			volSpec.Status.StatusCode = db.VOLUME_AVAILABLE
			volSpec.Status.Status = util.StringPtr(db.VolStatus[db.VOLUME_AVAILABLE])
			volSpec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
			m.Db.UpdateVolumeStatus(volumeID, volSpec.Status.StatusCode)
			slog.Debug("qcow2ボリュームの更新完了", "volId", volumeID)

			return &volSpec, nil
		case "data":
			slog.Debug("qcow2 Dataボリュームの生成", "volKind", *volSpec.Spec.Kind, "volId", volumeID)
			err = qcow.CreateQcow(*volSpec.Spec.Path, *volSpec.Spec.Size)
			if err != nil {
				slog.Error("failed to create qcow2 data volume", "err", err, "path", *volSpec.Spec.Path)
				m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
				return nil, err
			}
			slog.Debug("Dataボリュームの情報更新 成功", "volId", volumeID)
			volSpec.Status.Message = nil
			volSpec.Status.StatusCode = db.VOLUME_AVAILABLE
			volSpec.Status.Status = util.StringPtr(db.VolStatus[db.VOLUME_AVAILABLE])
			volSpec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
			m.Db.UpdateVolumeStatus(volumeID, volSpec.Status.StatusCode)
			return &volSpec, nil
		default:
			err := errors.New("unsupported unknown volume kind and type")
			m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
			return nil, err
		}
	case "lvm":
		switch *volSpec.Spec.Kind {
		case "os":
			slog.Debug("LV OSボリュームの生成", "volKind", *volSpec.Spec.Kind, "volId", volumeID)

			slog.Debug("qcow2 OSボリュームの生成", "volKind", *volSpec.Spec.Kind, "volId", volumeID, "osVariant", volSpec.Spec.OsVariant)
			if volSpec.Spec.OsVariant == nil {
				slog.Error("osVariant is nil in volume spec", "volId", volumeID)
				m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, "osVariant is required for os volume")
				return nil, errors.New("osVariant is required for os volume")
			}
			img, err := resolveImageTemplateByVolumeNode(m, volSpec)
			if err != nil {
				slog.Error("failed to get os image template", "err", err, "osVariant", *volSpec.Spec.OsVariant)
				m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
				return nil, err
			}

			imageLVPath, err := resolveImageLVPath(img)
			if err != nil {
				slog.Error("failed to resolve lvm image path", "err", err, "imageId", img.Metadata.Id)
				m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
				return nil, err
			}
			if _, err := os.Stat(imageLVPath); err != nil {
				if os.IsNotExist(err) {
					err = fmt.Errorf("lvm image path does not exist: %s", imageLVPath)
				} else {
					err = fmt.Errorf("failed to inspect lvm image path %s: %w", imageLVPath, err)
				}
				slog.Error("lvm image path check failed", "err", err, "path", imageLVPath)
				m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
				return nil, err
			}

			slog.Debug("OSボリュームをスナップショットで生成", "volKind", *volSpec.Spec.Kind)
			size := uint64(4 * 1024 * 1024 * 1024) // スナップショットサイズは4GB固定
			err = lvm.CreateSnapshot(*img.Spec.VolumeGroup, *img.Spec.LogicalVolume, *volSpec.Spec.LogicalVolume, size)
			if err != nil {
				slog.Error("failed to create OS logical volume", "err", err, "vg", *img.Spec.VolumeGroup, "lv", *img.Spec.LogicalVolume)
				m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
				return nil, err
			}

			slog.Debug("OSボリュームののVGとLVでDBを更新", "Vol Id", volumeID) // 取得したLV名をデータベースの登録
			volSpec.Status.Message = nil
			volSpec.Status.StatusCode = db.VOLUME_AVAILABLE
			volSpec.Status.Status = util.StringPtr(db.VolStatus[db.VOLUME_AVAILABLE])
			volSpec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
			m.Db.UpdateVolumeStatus(volumeID, volSpec.Status.StatusCode)
			slog.Debug("OSボリュームの情報更新 成功", "volId", volumeID)
			return &volSpec, nil

		case "data":
			lvSize := uint64(*volSpec.Spec.Size) * 1024 * 1024 * 1024
			err = lvm.CreateLV(*volSpec.Spec.VolumeGroup, *volSpec.Spec.LogicalVolume, lvSize)
			if err != nil {
				m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
				return nil, err
			}

			slog.Debug("Dataボリュームの生成 成功", "LV Name", *volSpec.Spec.LogicalVolume, "VG Name", *volSpec.Spec.VolumeGroup, "Size", *volSpec.Spec.Size, "volId", volumeID)
			volSpec.Status.Message = nil
			volSpec.Status.StatusCode = db.VOLUME_AVAILABLE
			volSpec.Status.Status = util.StringPtr(db.VolStatus[db.VOLUME_AVAILABLE])
			volSpec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
			m.Db.UpdateVolumeStatus(volumeID, volSpec.Status.StatusCode)
			slog.Debug("Dataボリュームの情報更新 成功", "volId", volumeID)
			return &volSpec, nil
		default:
			m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, "unsupported volume kind")
			return nil, errors.New("unsupported volume kind")
		}
	case "ceph":
		if volSpec.Spec.Kind != nil && strings.TrimSpace(*volSpec.Spec.Kind) != "" && !strings.EqualFold(strings.TrimSpace(*volSpec.Spec.Kind), "data") {
			err := errors.New("ceph volume kind must be data")
			m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
			return nil, err
		}

		cfg := runtimeCephConfig()
		if !CurrentConfig().CephEnabled {
			err := errors.New("ceph is disabled")
			m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
			return nil, err
		}

		client, err := newCephVolumeClient(cfg)
		if err != nil {
			m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
			return nil, err
		}
		defer func() {
			if cleanupErr := client.Cleanup(); cleanupErr != nil {
				slog.Warn("ceph client cleanup failed", "err", cleanupErr, "volume", volumeID)
			}
		}()

		req, err := ceph.MapVolumeToRequest(volSpec, cfg)
		if err != nil {
			m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
			return nil, err
		}

		timeout := CurrentConfig().CephVolumeOperationTimeout()
		ctx, cancel := newCephVolumeOperationContext()
		defer cancel()
		if err := client.CreateVolume(ctx, req); err != nil {
			err = wrapDeadlineExceeded(err, "Ceph ボリューム作成", timeout)
			slog.Error("ceph.CreateVolume()", "err", err, "volume", volumeID)
			m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
			return nil, err
		}

		volSpec.Spec.Size = util.IntPtrInt(req.SizeGB)
		volSpec.Spec.StorageClass = util.StringPtr(req.StorageClass)
		if volSpec.Status == nil {
			volSpec.Status = &api.Status{}
		}
		volSpec.Status.Provider = util.StringPtr("ceph")
		volSpec.Status.ProviderVolumeId = util.StringPtr(req.ProviderVolumeID())
		volSpec.Status.AttachProtocol = util.StringPtr("rbd")
		volSpec.Status.Message = nil
		volSpec.Status.StatusCode = db.VOLUME_AVAILABLE
		volSpec.Status.Status = util.StringPtr(db.VolStatus[db.VOLUME_AVAILABLE])
		volSpec.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
		if err := m.Db.UpdateVolume(volumeID, volSpec); err != nil {
			m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, err.Error())
			return nil, err
		}
		slog.Debug("Cephボリュームの情報更新 成功", "volId", volumeID, "providerVolumeId", req.ProviderVolumeID())
		return &volSpec, nil
	case "raw":
		m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, "unsupported volume type: raw")
		return nil, errors.New("unsupported volume type")
	default:
		m.Db.UpdateVolumeStatusMessage(volumeID, db.VOLUME_ERROR, "unsupported volume type: "+*volSpec.Spec.Type)
		return nil, errors.New("unsupported volume type")
	}
}

// ボリューム削除,API, RemoveVolume(id)
func (m *Marmot) RemoveVolume(id string) error {
	// データベースからボリューム情報を取得
	vol, err := m.Db.GetVolumeById(id)
	if err != nil {
		return err
	}

	volType := strings.TrimSpace(util.OrDefault(vol.Spec.Type, ""))
	volKind := strings.TrimSpace(util.OrDefault(vol.Spec.Kind, ""))
	slog.Debug("RemoveVolume()", "volId", id, "volType", volType, "volKind", volKind)

	// LV と qcow2ファイルの判断
	switch volType {
	case "lvm":
		slog.Debug("Removing Logical volume", "id", id)

		// 物理的なボリュームの削除
		if vol.Spec.VolumeGroup != nil && vol.Spec.LogicalVolume != nil {
			if err := lvm.RemoveLV(*vol.Spec.VolumeGroup, *vol.Spec.LogicalVolume); err != nil {
				slog.Error("lvm.RemoveLV()", "err", err)
				vol.Status.Message = util.StringPtr(fmt.Sprintf("failed to remove logical volume: %v", err))
				// ここでエラーが発生して、err = "Logical volume vg1/oslv-76c5f is used by another device."　の場合
				// これは、論理ボリュームがまだ仮想マシンにアタッチされたままになっていることが原因で発生するエラーです。
				// そのため、論理ボリュームを削除する前に、仮想マシンからデタッチする必要があります。
			}
		}
	case "ceph":
		cfg := runtimeCephConfig()
		pool, image, err := resolveCephDeleteTarget(vol, cfg)
		if errors.Is(err, ErrCephVolumeNotProvisioned) {
			// Ceph 上に実体が無いため、DB のレコード削除のみ行う
			slog.Warn("providerVolumeId が未記録のため Ceph の削除をスキップ", "volId", id)
			return nil
		}
		if err != nil {
			return err
		}
		if !CurrentConfig().CephEnabled {
			return fmt.Errorf("ceph is disabled")
		}
		client, err := newCephVolumeClient(cfg)
		if err != nil {
			return err
		}
		defer func() {
			if cleanupErr := client.Cleanup(); cleanupErr != nil {
				slog.Warn("ceph client cleanup failed", "err", cleanupErr, "volume", id)
			}
		}()

		timeout := CurrentConfig().CephVolumeOperationTimeout()
		ctx, cancel := newCephVolumeOperationContext()
		defer cancel()
		if err := client.DeleteVolume(ctx, pool, image); err != nil {
			err = wrapDeadlineExceeded(err, "Ceph ボリューム削除", timeout)
			slog.Error("ceph.DeleteVolume()", "err", err, "pool", pool, "image", image)
			return err
		}
	case "qcow2":
		// qcow2ファイルの削除
		if vol.Spec.Path != nil {
			// 物理的なボリュームの削除
			if err := qcow.RemoveQcow(*vol.Spec.Path); err != nil {
				slog.Error("qcow.RemoveQcow()", "err", err)
			}
		}
	default:
		// 未知のタイプの場合データベースからのみ削除する
		slog.Error("Unknown volume type", "id", id)
	}

	return nil
}

// 全てのボリュームを取得する関数,API, GetVolumes()
func (m *Marmot) GetVolumes() ([]api.Volume, error) {
	vols, err := m.Db.GetVolumes()
	if err == db.ErrNotFound {
		return []api.Volume{}, nil
	} else if err != nil {
		return nil, err
	}

	return vols, nil
}

// ボリュームのリスト,API, GetVolumes(volType)
func (m *Marmot) GetOsVolumes() ([]api.Volume, error) {
	vols, err := m.Db.ListVolumes("os")
	if err == db.ErrNotFound {
		return []api.Volume{}, nil
	} else if err != nil {
		return nil, err
	}

	return vols, nil
}

// データボリュームの一覧取得,API, GetDataVolumes()
func (m *Marmot) GetDataVolumes() ([]api.Volume, error) {
	vols, err := m.Db.ListVolumes("data")
	if err == db.ErrNotFound {
		return []api.Volume{}, nil
	} else if err != nil {
		return nil, err
	}

	return vols, nil
}

// IDでボリュームの情報を取得する関数,API, GetVolumeById(volId)
func (m *Marmot) GetVolumeById(id string) (*api.Volume, error) {
	vol, err := m.Db.GetVolumeById(id)
	if err != nil {
		return nil, err
	}

	return &vol, nil
}

// IDでボリュームの情報を更新する関数,API, UpdateVolumeById(volId, volSpec)
func (m *Marmot) UpdateVolumeById(id string, volSpec api.Volume) (*api.Volume, error) {
	vol, err := m.Db.GetVolumeById(id)
	if err != nil {
		slog.Error("failed to get volume by key", "err", err, "volume id", id)
		return nil, err
	}

	util.PatchStruct(&vol, &volSpec)
	api.SetVolumeID(&vol, id)

	// データベースを更新
	if err := m.Db.UpdateVolume(id, vol); err != nil {
		return nil, err
	}

	return &vol, nil
}

// ErrVolumeBackingStoreMissing は、ボリュームの実体（qcow2 ファイル、論理ボリューム）が存在しないことを表す。
// 存在を確認できない他の失敗（権限の不足など）と区別するために使う。
var ErrVolumeBackingStoreMissing = errors.New("missing volume backing store")

func CheckVolumeBackingStore(volume api.Volume) error {
	backingPath, backingType := getVolumeBackingStore(&volume.Spec)
	if backingPath == "" {
		return nil
	}

	if _, err := os.Stat(backingPath); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %s %s", ErrVolumeBackingStoreMissing, backingType, backingPath)
		}
		return fmt.Errorf("failed to inspect %s %s: %w", backingType, backingPath, err)
	}

	return nil
}

/*
func getVolumeBackingStore(spec *api.VolSpec) (string, string) {
	if spec == nil {
		return "", ""
				requestedName := strings.TrimSpace(volReq.Metadata.Name)
				requestedKind := "data"
				if volReq.Spec.Kind != nil && strings.TrimSpace(*volReq.Spec.Kind) != "" {
					requestedKind = strings.TrimSpace(*volReq.Spec.Kind)
				}

				if requestedName != "" {
					existingVolumes, err := m.Db.FindVolumeByName(requestedName, requestedKind)
					if err != nil {
						slog.Error("FindVolumeByName()", "err", err, "name", requestedName, "kind", requestedKind)
						return api.Volume{}, err
					}
					existingVolume, err := selectReusableVolume(existingVolumes)
					if err != nil {
						slog.Error("selectReusableVolume()", "err", err, "name", requestedName, "kind", requestedKind)
						return api.Volume{}, err
					}
					if existingVolume != nil {
						slog.Debug("existing volume found; reusing it", "name", requestedName, "kind", requestedKind, "volume id", api.VolumeID(*existingVolume))
						return m.waitForVolumeAvailable(api.VolumeID(*existingVolume))
					}
	}

				vol, err := m.Db.CreateVolumeOnDB2(volReq)
	switch volType {
					slog.Error("CreateVolumeOnDB2()", "err", err)
		if path == "" {
			return "", ""
		}
				if _, err = m.CreateNewVolume(api.VolumeID(*vol)); err != nil {
					slog.Error("CreateNewVolume()", "err", err)
					return api.Volume{}, err

// ボリュームの拡張,API, ExpandVolume(volId, newSize)
				return m.waitForVolumeAvailable(api.VolumeID(*vol))
	return errors.New("not implemented")
}

// ボリュームの仮想マシンへのアタッチとデタッチ,API, AttachVol(vmId, volId), DetachVol(vmId, volId)
func AttachVol(vmId string, volId string) error {
	return errors.New("not implemented")
}

func DetachVol(vmId string, volId string) error {
	return errors.New("not implemented")
}

// ボリュームの複製,API, CopyVolume(volId)
func CopyVolume(volId string) error {
	return errors.New("not implemented")
}
*/

func getVolumeBackingStore(spec *api.VolSpec) (string, string) {
	if spec == nil {
		return "", ""
	}

	volType := strings.TrimSpace(util.OrDefault(spec.Type, ""))
	switch volType {
	case "qcow2":
		path := strings.TrimSpace(util.OrDefault(spec.Path, ""))
		if path == "" {
			return "", ""
		}
		return path, "qcow2 file"
	case "lvm":
		path := strings.TrimSpace(util.OrDefault(spec.Path, ""))
		if path != "" {
			return path, "logical volume"
		}

		volumeGroup := strings.TrimSpace(util.OrDefault(spec.VolumeGroup, ""))
		logicalVolume := strings.TrimSpace(util.OrDefault(spec.LogicalVolume, ""))
		if volumeGroup == "" || logicalVolume == "" {
			return "", ""
		}

		return filepath.Join("/dev", volumeGroup, logicalVolume), "logical volume"
	default:
		return "", ""
	}
}

// 以下は未実装

// ボリュームの拡張,API, ExpandVolume(volId, newSize)
func ExpandVolume(volId string, newSize int) error {
	return errors.New("not implemented")
}

// ボリュームの仮想マシンへのアタッチとデタッチ,API, AttachVol(vmId, volId), DetachVol(vmId, volId)
func AttachVol(vmId string, volId string) error {
	return errors.New("not implemented")
}

func DetachVol(vmId string, volId string) error {
	return errors.New("not implemented")
}

// ボリュームの複製,API, CopyVolume(volId)
func CopyVolume(volId string) error {
	return errors.New("not implemented")
}
