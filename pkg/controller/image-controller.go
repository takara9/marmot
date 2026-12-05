package controller

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"
)

const (
	IMAGE_CONTROLLER_INTERVAL = 5 * time.Second

	imageWatchMinInterval   = time.Second
	imageWatchRetryInterval = time.Second
)

// imageController はイメージコントローラー専用の構造体。
type imageController struct {
	db                *db.Database
	Lock              sync.Mutex
	marmot            *marmotd.Marmot
	deletionDelay     time.Duration // DeletionTimestamp 検知から削除実行までの待機時間
	stopChan          chan struct{}
	doneChan          chan struct{}
	stopOnce          sync.Once
	workers           sync.WaitGroup // イメージ作成・同期の goroutine
	imageSyncAuthMu   sync.Mutex     // imageSyncAPIToken の保護
	imageSyncAPIToken string
	syncingFollowers  sync.Map // 同期処理の goroutine が実行中の follower イメージ ID
}

// Stop はコントローラーの定期処理を停止し、進行中のイメージ作成・同期の完了を待機する。
func (c *imageController) Stop() {
	if c == nil {
		return
	}
	c.stopOnce.Do(func() {
		if c.stopChan != nil {
			close(c.stopChan)
		}
	})
	if c.doneChan != nil {
		<-c.doneChan
	}
	c.workers.Wait()
}

// イメージコントローラーの開始
// deletionDelaySeconds に 0 を渡した場合はデフォルト値 (10秒) が使用されます。
func StartImageController(node string, etcdUrl string, deletionDelaySeconds int) (*imageController, error) {
	var c imageController
	var err error

	if deletionDelaySeconds <= 0 {
		deletionDelaySeconds = 10
	}
	c.deletionDelay = time.Duration(deletionDelaySeconds) * time.Second

	// 初期化
	// marmotd との接続設定
	c.marmot, err = marmotd.NewMarmot(node, etcdUrl)
	if err != nil {
		slog.Error("Failed to create marmot instance", "err", err)
		return nil, err
	}
	c.db = c.marmot.Db // 正しくないけど
	c.stopChan = make(chan struct{})
	c.doneChan = make(chan struct{})

	// 定期実行と etcd watch 通知による実行の開始
	go func() {
		defer close(c.doneChan)
		ctx, cancel := context.WithCancel(context.Background())
		notifications := make(chan struct{}, 1)
		watchDone := make(chan struct{})
		go func() {
			defer close(watchDone)
			watchResourceChanges(ctx, c.db.Cli.Watch, db.ImagePrefix, "Image", notifications, imageWatchRetryInterval)
		}()
		runServerController(c.stopChan, notifications, IMAGE_CONTROLLER_INTERVAL, imageWatchMinInterval, c.imageControllerLoop)
		cancel()
		<-watchDone
		slog.Debug("イメージコントローラー停止")
	}()
	return &c, nil
}

// コントローラーの制御ループ
func (c *imageController) imageControllerLoop() {
	slog.Debug("イメージコントローラーの制御ループ実行", "CONTROLLER", time.Now().Format(time.DateTime))

	imgaes, err := c.marmot.GetImagesManage()
	if err != nil {
		slog.Error("failed to get images", "err", err)
		return
	}

	for _, image := range imgaes {
		if ok, assignedNode, reason := evaluateNodeAssignment(&image.Metadata, c.marmot.NodeName); !ok {
			objectName := image.Metadata.Name
			slog.Debug("別ノード割当のイメージをスキップ", "imageId", image.Metadata.Id, "imageName", objectName, "controllerNode", c.marmot.NodeName, "assignedNode", assignedNode, "reason", reason)
			continue
		}

		// 削除タイムスタンプの処理
		// 削除のタイムスタンプが一定時間以上経過しているかをチェックして、削除処理を実行する
		if image.Status != nil && image.Status.DeletionTimeStamp != nil {
			deletionTime := *image.Status.DeletionTimeStamp
			if time.Since(deletionTime) > c.deletionDelay {
				slog.Debug("削除のタイムスタンプが一定時間以上経過しているイメージ検出", "IMAGE", image.Metadata.Name)
				if dbErr := c.marmot.Db.UpdateImageStatus(image.Metadata.Id, db.IMAGE_DELETING); dbErr != nil {
					slog.Error("UpdateImageStatus() failed", "imageId", image.Metadata.Id, "err", dbErr)
				}
			}
		}

		//jsonBytes, err := json.MarshalIndent(image, "", "    ")
		//if err != nil {
		//	slog.Error("failed to marshal image", "err", err)
		//	continue
		//}
		//fmt.Println("details", string(jsonBytes))
		slog.Debug("イメージの状態を確認", "image", image.Metadata.Name, "state", db.ImageStatus[image.Status.StatusCode])

		// イメージの状態に応じた処理
		switch image.Status.StatusCode {
		case db.IMAGE_PENDING:
			slog.Debug("イメージの作成処理を実行", "image", image.Metadata.Name)
			if err := c.ensureFollowerImagesWaiting(image); err != nil {
				slog.Error("フォロワー用イメージエントリーの作成に失敗", "headImageId", image.Metadata.Id, "err", err)
			}
			source := ""
			if image.Metadata.Labels != nil {
				source = db.GetImageSource(*image.Metadata.Labels)
			}

			// bootVolume 由来のイメージは、インポート済み扱いにせず必ずVMコピー処理へ進める。
			if source != "bootVolume" && image.Spec.SourceUrl == nil && strings.TrimSpace(util.OrDefault(image.Spec.Qcow2Path, "")) != "" {
				slog.Debug("インポート済みQCOW2イメージを利用可能に遷移", "image", image.Metadata.Name, "imageId", image.Metadata.Id)
				if dbErr := c.marmot.Db.UpdateImageStatusMessage(image.Metadata.Id, db.IMAGE_AVAILABLE, ""); dbErr != nil {
					slog.Error("UpdateImageStatusMessage() failed", "imageId", image.Metadata.Id, "err", dbErr)
				}
				continue
			}
			if dbErr := c.marmot.Db.UpdateImageStatus(image.Metadata.Id, db.IMAGE_CREATING); dbErr != nil {
				slog.Error("UpdateImageStatus() failed", "imageId", image.Metadata.Id, "err", dbErr)
				continue
			}
			// ラベルの存在をチェック
			if image.Metadata.Labels != nil {
				if source == "bootVolume" {
					slog.Debug("実行中VMからイメージの作成", "image", image.Metadata.Name, "source", "bootVolume")
					serverId := db.GetImageServerID(*image.Metadata.Labels)
					c.workers.Add(1)
					go func(image api.Image, serverId string) {
						defer c.workers.Done()
						timeout := marmotd.CurrentConfig().ImageCreateFromVMTimeout()
						ctx, cancel := context.WithTimeout(context.Background(), timeout)
						defer cancel()
						if _, err := c.marmot.MakeImageEntryFromRunningVMWithContext(ctx, serverId, image.Metadata.Name, image); err != nil {
							slog.Error("実行中VMからのイメージ作成に失敗", "imageId", image.Metadata.Id, "serverId", serverId, "timeout", timeout, "err", err)
						}
					}(image, serverId)
				} else {
					slog.Debug("ダウンロードしてイメージの作成", "image", image.Metadata.Name, "source", "url")
					c.workers.Add(1)
					go func(image api.Image) {
						defer c.workers.Done()
						timeout := marmotd.CurrentConfig().ImageCreateFromURLTimeout()
						ctx, cancel := context.WithTimeout(context.Background(), timeout)
						defer cancel()
						if _, err := c.marmot.CreateNewImageManageWithContext(ctx, image.Metadata.Id); err != nil {
							slog.Error("URLからのイメージ作成に失敗", "imageId", image.Metadata.Id, "timeout", timeout, "err", err)
						}
					}(image)
				}
			} else {
				slog.Debug("ダウンロードしてイメージの作成", "image", image.Metadata.Name, "source", "url")
				c.workers.Add(1)
				go func(image api.Image) {
					defer c.workers.Done()
					timeout := marmotd.CurrentConfig().ImageCreateFromURLTimeout()
					ctx, cancel := context.WithTimeout(context.Background(), timeout)
					defer cancel()
					if _, err := c.marmot.CreateNewImageManageWithContext(ctx, image.Metadata.Id); err != nil {
						slog.Error("URLからのイメージ作成に失敗", "imageId", image.Metadata.Id, "timeout", timeout, "err", err)
					}
				}(image)
			}
		case db.IMAGE_CREATING:
			slog.Debug("イメージの作成処理を継続", "image", image.Metadata.Name)
			if err := c.retryOrphanedFollowerSync(image); err != nil {
				slog.Error("中断されたフォロワーイメージ同期の再試行準備に失敗", "imageId", image.Metadata.Id, "err", err)
			}
		case db.IMAGE_WAITING:
			slog.Debug("イメージはヘッドノード完了待ち", "image", image.Metadata.Name)
			if err := c.startFollowerSync(image); err != nil {
				slog.Error("フォロワーイメージの同期開始に失敗", "imageId", image.Metadata.Id, "err", err)
			}
		case db.IMAGE_CREATION_FAILED:
			slog.Debug("イメージの作成に失敗", "image", image.Metadata.Name)
			// ここにイメージの作成失敗時の処理を実装
		case db.IMAGE_AVAILABLE:
			slog.Debug("イメージは利用可能", "image", image.Metadata.Name)
			if err := marmotd.CheckImageBackingStore(image); err != nil {
				slog.Warn("AVAILABLE イメージの実体が見つからないため DELETED に更新", "imageId", image.Metadata.Id, "err", err)
				if dbErr := c.marmot.Db.UpdateImageStatusMessage(image.Metadata.Id, db.IMAGE_DELETED, err.Error()); dbErr != nil {
					slog.Error("UpdateImageStatusMessage() failed", "imageId", image.Metadata.Id, "err", dbErr)
				}
				continue
			}
			if err := c.reconcileFollowerImageSpec(image); err != nil {
				slog.Warn("フォロワーIMAGEのspec同期に失敗", "imageId", image.Metadata.Id, "err", err)
			}
		case db.IMAGE_DELETING:
			slog.Debug("イメージの削除処理を実行", "image", image.Metadata.Name)
			err := c.marmot.DeleteImageManage(image.Metadata.Id)
			if err != nil {
				slog.Error("DeleteImageById()", "err", err)
			}
		default:
			slog.Debug("イメージは安定状態", "image", image.Metadata.Name, "state", *image.Status.Status)
		}
	}
}

func (c *imageController) ensureFollowerImagesWaiting(headImage api.Image) error {
	if strings.TrimSpace(headImage.Metadata.Name) == "" {
		return nil
	}

	headNode := ""
	if headImage.Metadata.NodeName != nil {
		headNode = strings.TrimSpace(*headImage.Metadata.NodeName)
	}
	if headNode == "" {
		return fmt.Errorf("head image nodeName is empty: imageId=%s", headImage.Metadata.Id)
	}

	nodeStatuses, err := c.marmot.Db.GetAllHostStatus()
	if err != nil {
		return err
	}

	nodes := make(map[string]struct{}, len(nodeStatuses))
	for _, status := range nodeStatuses {
		if status.NodeName == nil {
			continue
		}
		node := strings.TrimSpace(*status.NodeName)
		if node == "" || node == headNode {
			continue
		}
		nodes[node] = struct{}{}
	}

	for followerNode := range nodes {
		newFollowerId, createErr := c.marmot.Db.MakeFollowerImageEntry(headImage, followerNode, headImage.Metadata.Id)
		if createErr != nil {
			slog.Error("フォロワーイメージエントリー作成失敗", "headImageId", headImage.Metadata.Id, "followerNode", followerNode, "err", createErr)
			continue
		}
		slog.Debug("フォロワーイメージをWAITINGで登録", "headImageId", headImage.Metadata.Id, "followerImageId", newFollowerId, "followerNode", followerNode)
	}

	return nil
}

func (c *imageController) startFollowerSync(waitingImage api.Image) error {
	if waitingImage.Metadata.Labels == nil {
		return fmt.Errorf("labels are required for waiting image: imageId=%s", waitingImage.Metadata.Id)
	}
	labels := *waitingImage.Metadata.Labels
	headImageID := db.GetHeadImageID(labels)
	if headImageID == "" {
		return fmt.Errorf("headImageId label is missing: imageId=%s", waitingImage.Metadata.Id)
	}

	headImage, err := c.marmot.Db.GetImage(headImageID)
	if err != nil {
		return err
	}
	if headImage.Status == nil {
		return fmt.Errorf("head image status is nil: headImageId=%s", headImageID)
	}

	switch headImage.Status.StatusCode {
	case db.IMAGE_AVAILABLE:
		if dbErr := c.marmot.Db.UpdateImageStatusMessage(waitingImage.Metadata.Id, db.IMAGE_CREATING, "ヘッドノードからQCOW2イメージを取得中"); dbErr != nil {
			slog.Error("UpdateImageStatusMessage() failed", "imageId", waitingImage.Metadata.Id, "err", dbErr)
		}
		// 制御ループは直列に実行されるため、このメソッドの復帰前に登録すれば、実行中の同期を中断済みと誤判定しない
		c.syncingFollowers.Store(waitingImage.Metadata.Id, struct{}{})
		c.workers.Add(1)
		go func(image api.Image, head api.Image) {
			defer c.workers.Done()
			defer c.syncingFollowers.Delete(image.Metadata.Id)
			if err := c.syncFollowerImageFromHead(image, head); err != nil {
				slog.Error("フォロワーイメージ同期に失敗", "imageId", image.Metadata.Id, "headImageId", head.Metadata.Id, "err", err)
				if dbErr := c.marmot.Db.UpdateImageStatusMessage(image.Metadata.Id, db.IMAGE_CREATION_FAILED, err.Error()); dbErr != nil {
					slog.Error("UpdateImageStatusMessage() failed", "imageId", image.Metadata.Id, "err", dbErr)
				}
			}
		}(waitingImage, headImage)
	case db.IMAGE_CREATION_FAILED, db.IMAGE_DELETED:
		msg := fmt.Sprintf("head image is not available: headImageId=%s status=%s", headImage.Metadata.Id, util.OrDefault(headImage.Status.Status, ""))
		if dbErr := c.marmot.Db.UpdateImageStatusMessage(waitingImage.Metadata.Id, db.IMAGE_CREATION_FAILED, msg); dbErr != nil {
			slog.Error("UpdateImageStatusMessage() failed", "imageId", waitingImage.Metadata.Id, "err", dbErr)
		}
	default:
		// WAITING を維持する。
	}

	return nil
}

// retryOrphanedFollowerSync は、CREATING のまま同期処理が実行されていない follower イメージを WAITING へ戻し、同期を再試行させる。
// 同期の失敗を FAILED として記録できなかった場合や、marmotd の再起動で同期が中断された場合に、CREATING のまま残るため。
func (c *imageController) retryOrphanedFollowerSync(image api.Image) error {
	if image.Metadata.Labels == nil || db.GetFollowerSyncRole(*image.Metadata.Labels) != "follower" {
		return nil
	}
	if _, running := c.syncingFollowers.Load(image.Metadata.Id); running {
		return nil
	}
	// 一覧の取得後に同期が完了している場合があるため、最新の状態を確認する
	latest, err := c.marmot.Db.GetImage(image.Metadata.Id)
	if err != nil {
		return err
	}
	if latest.Status == nil || latest.Status.StatusCode != db.IMAGE_CREATING {
		return nil
	}
	slog.Warn("同期処理が実行されていない CREATING のフォロワーイメージを WAITING へ戻します", "imageId", image.Metadata.Id, "nodeName", image.Metadata.NodeName)
	return c.marmot.Db.UpdateImageStatusMessage(image.Metadata.Id, db.IMAGE_WAITING, "同期が中断されたため再試行します")
}

func (c *imageController) syncFollowerImageFromHead(followerImage api.Image, headImage api.Image) error {
	if headImage.Metadata.NodeName == nil {
		return fmt.Errorf("head image nodeName is required: headImageId=%s", headImage.Metadata.Id)
	}
	headNode := strings.TrimSpace(*headImage.Metadata.NodeName)
	if headNode == "" {
		return fmt.Errorf("head image nodeName is empty: headImageId=%s", headImage.Metadata.Id)
	}

	headHostStatus, err := c.marmot.Db.GetHostStatus(headNode)
	if err != nil {
		return fmt.Errorf("failed to get head node host status: node=%s err=%w", headNode, err)
	}
	if headHostStatus.IpAddress == nil || strings.TrimSpace(*headHostStatus.IpAddress) == "" {
		return fmt.Errorf("head node ipAddress is empty: node=%s", headNode)
	}
	headIP := strings.TrimSpace(*headHostStatus.IpAddress)
	headURL := buildHeadImageDownloadURL(headIP, headImage.Metadata.Id)

	followerLatest, err := c.marmot.Db.GetImage(followerImage.Metadata.Id)
	if err != nil {
		return err
	}
	destinationPath := ""
	if followerLatest.Spec.Qcow2Path != nil {
		destinationPath = strings.TrimSpace(*followerLatest.Spec.Qcow2Path)
	}
	if destinationPath == "" {
		followerID := followerLatest.Metadata.Id
		imageDir := filepath.Join("/var/lib/marmot/images", followerID)
		destinationPath = filepath.Join(imageDir, fmt.Sprintf("osimage-%s.qcow2", followerID))
		followerLatest.Spec.Qcow2Path = util.StringPtr(destinationPath)
	}

	if err := os.MkdirAll(filepath.Dir(destinationPath), 0755); err != nil {
		return fmt.Errorf("failed to create follower image directory: %w", err)
	}

	authToken, err := c.imageSyncAuthToken()
	if err != nil {
		return fmt.Errorf("failed to obtain image sync auth token: %w", err)
	}

	timeout := marmotd.CurrentConfig().ImageDownloadTimeout()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := downloadImageFromHeadWithContext(ctx, headURL, destinationPath, authToken); err != nil {
		return err
	}

	moduleKey, err := marmotd.ApplyFollowerImageSpecByOS(&followerLatest, headImage)
	if err != nil {
		return fmt.Errorf("failed to resolve image module for follower sync: %w", err)
	}
	if followerLatest.Metadata.Labels != nil {
		labels := *followerLatest.Metadata.Labels
		db.SetFollowerSyncLabels(labels, "follower", headImage.Metadata.Id, headNode)
		followerLatest.Metadata.Labels = &labels
	}

	followerLatest.Status.StatusCode = db.IMAGE_AVAILABLE
	followerLatest.Status.Status = util.StringPtr(db.ImageStatus[db.IMAGE_AVAILABLE])
	followerLatest.Status.LastUpdateTimeStamp = util.TimePtr(time.Now())
	followerLatest.Status.Message = nil

	if err := c.marmot.Db.UpdateImage(followerLatest.Metadata.Id, followerLatest); err != nil {
		return err
	}
	slog.Debug("Sync image from head to follower",
		"head", headImage.Metadata.Name,
		"follower", followerLatest.Metadata.Name,
		"headNode", headImage.Metadata.NodeName,
		"followerNode", followerLatest.Metadata.NodeName,
		"module", moduleKey,
	)
	if dbErr := c.marmot.Db.UpdateImageStatus(followerLatest.Metadata.Id, db.IMAGE_AVAILABLE); dbErr != nil {
		slog.Error("UpdateImageStatus() failed", "imageId", followerLatest.Metadata.Id, "err", dbErr)
	}

	return nil
}

func (c *imageController) reconcileFollowerImageSpec(followerImage api.Image) error {
	if followerImage.Metadata.Labels == nil {
		return nil
	}
	labels := *followerImage.Metadata.Labels
	if db.GetFollowerSyncRole(labels) != "follower" {
		return nil
	}
	headImageID := db.GetHeadImageID(labels)
	if headImageID == "" {
		return nil
	}

	headImage, err := c.marmot.Db.GetImage(headImageID)
	if err != nil {
		return err
	}

	desired := followerImage
	moduleKey, err := marmotd.ApplyFollowerImageSpecByOS(&desired, headImage)
	if err != nil {
		slog.Error("failed to resolve image module while reconciling follower spec",
			"head", headImage.Metadata.Name,
			"follower", followerImage.Metadata.Name,
			"err", err,
		)
		return nil
	}

	changed := false
	changed = setStringPtrFromHead(&followerImage.Spec.Kind, desired.Spec.Kind) || changed
	changed = setStringPtrFromHead(&followerImage.Spec.Type, desired.Spec.Type) || changed
	changed = setStringPtrFromHead(&followerImage.Spec.SourceUrl, desired.Spec.SourceUrl) || changed
	changed = setStringPtrFromHead(&followerImage.Spec.OsName, desired.Spec.OsName) || changed
	changed = setStringPtrFromHead(&followerImage.Spec.OsVersion, desired.Spec.OsVersion) || changed
	changed = setIntPtrFromHead(&followerImage.Spec.Size, desired.Spec.Size) || changed

	if !changed {
		return nil
	}

	slog.Debug("Reconciled follower image spec by module",
		"head", headImage.Metadata.Name,
		"follower", followerImage.Metadata.Name,
		"module", moduleKey,
	)

	return c.marmot.Db.UpdateImage(followerImage.Metadata.Id, followerImage)
}

func setStringPtrFromHead(dst **string, src *string) bool {
	if src == nil {
		if *dst != nil {
			*dst = nil
			return true
		}
		return false
	}
	trimmed := strings.TrimSpace(*src)
	if trimmed == "" {
		if *dst != nil {
			*dst = nil
			return true
		}
		return false
	}
	if *dst != nil && strings.TrimSpace(**dst) == trimmed {
		return false
	}
	*dst = util.StringPtr(trimmed)
	return true
}

func setIntPtrFromHead(dst **int, src *int) bool {
	if src == nil {
		if *dst != nil {
			*dst = nil
			return true
		}
		return false
	}
	if *dst != nil && **dst == *src {
		return false
	}
	*dst = util.IntPtrInt(*src)
	return true
}

// imageSyncAuthToken は、他ノードの qcow2 ダウンロードAPI（Bearer認証必須）を呼び出すための
// 内部用APIキーを bootstrap admin 配下に遅延発行し、プロセス生存期間中キャッシュして再利用する。
func (c *imageController) imageSyncAuthToken() (string, error) {
	c.imageSyncAuthMu.Lock()
	defer c.imageSyncAuthMu.Unlock()

	if c.imageSyncAPIToken != "" {
		return c.imageSyncAPIToken, nil
	}

	sessionType := "generated"
	comment := fmt.Sprintf("image-controller internal replication (node=%s)", c.marmot.NodeName)
	_, rawToken, err := c.marmot.Db.CreateUserApiKey(db.BootstrapAdminUserID, api.ApiKeyCreateRequest{
		Comment:     util.StringPtr(comment),
		SessionType: &sessionType,
	})
	if err != nil {
		return "", err
	}
	c.imageSyncAPIToken = rawToken
	return c.imageSyncAPIToken, nil
}

func buildHeadImageDownloadURL(headIP, imageID string) string {
	cfg := marmotd.CurrentConfig()
	port := "8750"
	apiListenAddr := strings.TrimSpace(cfg.APIListenAddr)
	if host, p, err := net.SplitHostPort(apiListenAddr); err == nil {
		if strings.TrimSpace(p) != "" {
			port = p
		}
		_ = host
	} else if strings.HasPrefix(apiListenAddr, ":") {
		if p := strings.TrimPrefix(apiListenAddr, ":"); strings.TrimSpace(p) != "" {
			port = p
		}
	}

	// head の HTTPS 有無はフォロワー側の設定では決まらないため、まず HTTPS を試行し、
	// head が HTTP のみで image_sync_http_allowed_heads に明示された場合だけ
	// downloadImageFromHeadWithContext が HTTP へフォールバックする。
	return fmt.Sprintf("https://%s:%s/api/v1/image/%s/qcow2", headIP, port, imageID)
}

func downloadImageFromHeadWithContext(ctx context.Context, sourceURL, destPath, authToken string) error {
	err := downloadImageFromHeadOnce(ctx, sourceURL, destPath, authToken)
	if err != nil && strings.HasPrefix(sourceURL, "https://") && errors.Is(err, http.ErrSchemeMismatch) && isHTTPAllowedHead(sourceURL) {
		// 設定で明示的に許可された head が HTTP のみで待ち受けている場合（HTTPS 未移行の既存環境）だけ
		// HTTP で再試行する。それ以外は経路上の攻撃者による降格を避けるため再試行しない。
		return downloadImageFromHeadOnce(ctx, "http://"+strings.TrimPrefix(sourceURL, "https://"), destPath, authToken)
	}
	return err
}

func isHTTPAllowedHead(sourceURL string) bool {
	u, err := url.Parse(sourceURL)
	if err != nil {
		return false
	}
	host := u.Hostname()
	for _, allowed := range marmotd.CurrentConfig().ImageSyncHTTPAllowedHeads {
		if strings.TrimSpace(allowed) == host {
			return true
		}
	}
	return false
}

// imageSyncTLSConfig は head ノードの証明書を検証する TLS 設定を返す。
// image_sync_ca_file が指定されていれば、その CA／証明書をシステムの信頼ストアに追加する。
func imageSyncTLSConfig() (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	caFile := strings.TrimSpace(marmotd.CurrentConfig().ImageSyncCAFile)
	if caFile == "" {
		return cfg, nil
	}
	pemData, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("failed to read image sync CA file %q: %w", caFile, err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pemData) {
		return nil, fmt.Errorf("image sync CA file %q contains no valid certificates", caFile)
	}
	cfg.RootCAs = pool
	return cfg, nil
}

func downloadImageFromHeadOnce(ctx context.Context, sourceURL, destPath, authToken string) error {
	tlsConfig, err := imageSyncTLSConfig()
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: marmotd.CurrentConfig().ImageDownloadTimeout()}
	client.Transport = &http.Transport{
		Proxy:           http.ProxyFromEnvironment,
		TLSClientConfig: tlsConfig,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sourceURL, nil)
	if err != nil {
		return fmt.Errorf("create request failed: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+authToken)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to fetch head image: %w", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("head image fetch failed: status=%s", resp.Status)
	}

	tmpPath := destPath + ".part"
	f, err := os.Create(tmpPath)
	if err != nil {
		return fmt.Errorf("failed to create temp file: %w", err)
	}

	if _, err := io.Copy(f, resp.Body); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("failed to copy response body: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("failed to sync temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("failed to close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("failed to move temp file: %w", err)
	}

	return nil
}
