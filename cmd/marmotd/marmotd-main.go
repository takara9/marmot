package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takara9/marmot/pkg/controller"
	internaldns "github.com/takara9/marmot/pkg/internal-dns"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"
)

var controllerCounter uint64 = 0

const (
	apiShutdownTimeout    = 30 * time.Second
	controllerStopTimeout = 60 * time.Second
	dnsStopTimeout        = 6 * time.Second
	etcdCloseTimeout      = 10 * time.Second
)

// 定期的に実行したい関数
//func dispatchJobTask() {
//	slog.Debug("ジョブの要求チェックと実行", "JOB", 0)
//}

//func startDispatcher() {
//	ticker := time.NewTicker(15 * time.Second)
// TODO: 停止処理を加えること
//	go func() {
//		for {
//			select {
//			case <-ticker.C:
//				dispatchJobTask()
//			}
//		}
//	}()
//}

func main() {
	// LoadConfig 失敗時のエラー出力用の仮ロガー。
	// SetRuntimeConfig 後に SetupDefaultLogger で Loki 対応ロガーに置き換えられる。
	//opts := &slog.HandlerOptions{
	//	AddSource: true,
	//	Level:     slog.LevelDebug,
	//}
	opts := &slog.HandlerOptions{
		AddSource: true,
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, opts))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	// 停止対象を起動順に積み、逆順で止める
	var stoppers []func()
	addStopper := func(name string, f func()) {
		stoppers = append(stoppers, func() {
			slog.Info("Stopping", "component", name)
			f()
		})
	}

	configPath := flag.String("config", marmotd.DefaultConfigPath, "Path to JSON config file")
	flag.Parse()

	// クラスタ構成では設定ファイルより OS のホスト名を優先する。
	// node_overrides の照合にも、このノード名を使うため、設定の読み込み前に決める。
	nodeName, err := os.Hostname()
	if err != nil {
		slog.Warn("Failed to get OS hostname, fallback to configured node name", "err", err)
		nodeName = ""
	}

	// コンフィグファイルの読み込み（クラスタの共有設定を適用する）
	loaded, err := marmotd.LoadEffectiveConfig(*configPath, nodeName)
	if err != nil {
		slog.Error("Failed to load config file", "path", *configPath, "err", err)
		return
	}
	cfg := loaded.Config
	// クラスタ共有の TLS を書き出し、tls_cert_file と tls_key_file を、その場所にする
	tlsMessage, err := marmotd.SetupClusterTLS(cfg, loaded)
	if err != nil {
		slog.Error("Failed to set up the cluster TLS", "err", err)
		return
	}
	marmotd.SetRuntimeConfig(cfg)
	logShutdown, err := marmotd.SetupDefaultLogger(cfg)
	if err != nil {
		slog.Warn("Failed to initialize Loki logger; continuing with stderr logger", "err", err)
	}
	slog.Info("Config loaded", "source", loaded.Source, "node_name", cfg.NodeName)
	if tlsMessage != "" {
		slog.Info("Cluster TLS", "status", tlsMessage)
	}
	for _, w := range loaded.Warnings {
		slog.Warn("Cluster config", "warning", w)
	}
	if len(loaded.UnavailableStorageClasses) > 0 {
		slog.Warn("Storage classes without a volume group on this node are unavailable", "classes", loaded.UnavailableStorageClasses)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := logShutdown(ctx); err != nil {
			slog.Warn("Failed to flush logger on shutdown", "err", err)
		}
	}()

	// VMを起動できない環境では、起動を継続せず停止する
	if err := marmotd.CheckKVMSupport(); err != nil {
		slog.Error("KVM virtualization check failed; marmotd cannot start", "err", err)
		flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = logShutdown(flushCtx)
		cancel()
		os.Exit(1)
	}

	if err := marmotd.EnsureGatewayRuntimeAssets(); err != nil {
		slog.Error("Failed to initialize gateway runtime assets", "err", err)
		return
	}
	slog.Debug("Config loaded",
		"node_name", cfg.NodeName,
		"etcd_url", cfg.EtcdURL,
		"api_listen_addr", cfg.APIListenAddr,
		"dns_listen_addr", cfg.DNSListenAddr,
		"dns_upstream", cfg.DNSUpstream,
		"dns_client_allow_cidrs", cfg.DNSUpstreamAllowCIDRs,
		"os_volume_group", cfg.OSVolumeGroup,
		"data_volume_group", cfg.DataVolumeGroup,
		"deletion_delay_seconds", cfg.DeletionDelaySeconds,
		"image_create_from_vm_timeout_seconds", cfg.ImageCreateFromVMTimeoutSeconds,
		"image_create_from_url_timeout_seconds", cfg.ImageCreateFromURLTimeoutSeconds,
		"image_download_timeout_seconds", cfg.ImageDownloadTimeoutSeconds,
		"image_resize_timeout_seconds", cfg.ImageResizeTimeoutSeconds,
		"image_delete_timeout_seconds", cfg.ImageDeleteTimeoutSeconds,
		"loki_push_url", cfg.LokiPushURL)

	// Setup host-bridge for libvirt
	util.SetupHostBridge()

	// REST-APIサーバーの処理
	slog.Debug("Starting api server", "nodeName", cfg.NodeName, "etcdURL", cfg.EtcdURL, "apiListenAddr", cfg.APIListenAddr)

	e := echo.New()
	slog.Debug("Starting api server #2", "nodeName", cfg.NodeName, "etcdURL", cfg.EtcdURL, "apiListenAddr", cfg.APIListenAddr)
	Server := marmotd.NewServer(cfg.NodeName, cfg.EtcdURL)
	Server.KubernetesEngineKubeconfigProvider = func(clusterName, hostBindAddress string, apiServerPort int) ([]byte, error) {
		return controller.EnsureKubernetesEngineAdminKubeconfig(controller.DefaultKubernetesEnginePkiDir, clusterName, hostBindAddress, apiServerPort)
	}
	telemetry, err := marmotd.RegisterOpenTelemetryMetrics(e, Server.Ma.Db)
	if err != nil {
		slog.Error("Failed to initialize OpenTelemetry metrics", "err", err)
		return
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := telemetry.Shutdown(ctx); err != nil {
			slog.Warn("Failed to shutdown telemetry", "err", err)
		}
	}()

	if err := Server.Ma.CollectAndUpdateHostStatus(); err != nil {
		slog.Warn("Failed to collect initial host status before OVN bootstrap", "err", err)
	}
	if err := marmotd.EnsureOVNRuntimeBootstrap(Server.Ma, cfg); err != nil {
		slog.Warn("Failed to ensure OVN runtime bootstrap", "err", err)
	}
	marmotd.RegisterRoutes(e, Server, "/api/v1")

	// コントローラーの開始
	slog.Debug("Starting controllers", "nodeName", cfg.NodeName, "etcdURL", cfg.EtcdURL, "deletionDelaySeconds", cfg.DeletionDelaySeconds)

	// 仮想マシンコントローラー
	vmc, err := controller.StartVmController(cfg.NodeName, cfg.EtcdURL, cfg.DeletionDelaySeconds) // VMコントローラーの開始
	if err != nil {
		slog.Error("Failed to start controller", "err", err)
		return
	}
	addStopper("vm-controller", vmc.Stop)
	// ボリュームコントローラー
	volc, err := controller.StartVolController(cfg.NodeName, cfg.EtcdURL, cfg.DeletionDelaySeconds) // ボリュームコントローラーの開始
	if err != nil {
		slog.Error("Failed to start controller", "err", err)
		return
	}
	addStopper("volume-controller", volc.Stop)

	// ネットワークコントローラー
	netc, err := controller.StartNetController(cfg.NodeName, cfg.EtcdURL, cfg.DeletionDelaySeconds) // ネットワークコントローラーの開始
	if err != nil {
		slog.Error("Failed to start controller", "err", err)
		return
	}
	addStopper("network-controller", netc.Stop)

	// ゲートウェイコントローラー
	gwc, err := controller.StartGatewayController(cfg.NodeName, cfg.EtcdURL)
	if err != nil {
		slog.Error("Failed to start gateway controller", "err", err)
		return
	}
	addStopper("gateway-controller", gwc.Stop)

	// VPNゲートウェイコントローラー
	vpnc, err := controller.StartVpnGatewayController(cfg.NodeName, cfg.EtcdURL)
	if err != nil {
		slog.Error("Failed to start vpn gateway controller", "err", err)
		return
	}
	addStopper("vpn-gateway-controller", vpnc.Stop)

	// アプリケーションロードバランサーコントローラー
	albc, err := controller.StartApplicationLoadBalancerController(cfg.NodeName, cfg.EtcdURL)
	if err != nil {
		slog.Error("Failed to start application load balancer controller", "err", err)
		return
	}
	addStopper("alb-controller", albc.Stop)

	// ネットワークロードバランサーコントローラー
	nlbc, err := controller.StartNetworkLoadBalancerController(cfg.NodeName, cfg.EtcdURL)
	if err != nil {
		slog.Error("Failed to start network load balancer controller", "err", err)
		return
	}
	addStopper("nlb-controller", nlbc.Stop)

	// KubernetesEngineコントローラー（MKE）
	mkec, err := controller.StartKubernetesEngineController(cfg.NodeName, cfg.EtcdURL, "")
	if err != nil {
		slog.Error("Failed to start kubernetes engine controller", "err", err)
		return
	}
	addStopper("kubernetes-engine-controller", mkec.Stop)

	// DNSサーバーコントローラー
	// シグナル用 ctx とは独立させ、API とコントローラーの停止後に DNS を止める
	dnsCtx, dnsCancel := context.WithCancel(context.Background())
	defer dnsCancel()
	dnsServer, err := internaldns.StartInternalDNSServer(dnsCtx, cfg.NodeName, cfg.EtcdURL, cfg) // DNSサーバーコントローラーの開始
	if err != nil {
		slog.Error("Failed to start DNS server", "err", err)
		return
	}

	// Provision OS images from configuration
	if err := marmotd.ProvisionOSImages(Server.Ma, cfg.OSImages); err != nil {
		slog.Warn("OS image provisioning encountered an error", "err", err)
		// Continue startup even if provisioning fails
	}

	// イメージコントローラーの開始
	imgc, err := controller.StartImageController(cfg.NodeName, cfg.EtcdURL, cfg.DeletionDelaySeconds)
	if err != nil {
		slog.Error("Failed to start image controller", "err", err)
		return
	}
	addStopper("image-controller", imgc.Stop)

	// ホストコントローラーの開始
	hostc, err := controller.StartHostController(cfg.NodeName, cfg.EtcdURL)
	if err != nil {
		slog.Error("Failed to start host controller", "err", err)
		return
	}
	addStopper("host-controller", hostc.Stop)

	// スケジューラーコントローラーの開始
	schedc, err := controller.StartSchedulerController(cfg.NodeName, cfg.EtcdURL)
	if err != nil {
		slog.Error("Failed to start scheduler controller", "err", err)
		return
	}
	addStopper("scheduler-controller", schedc.Stop)

	// クラスタコントローラーの開始。スケジューラーのリーダーでだけ動くため、スケジューラーコントローラーの後に起動する
	clusterc, err := controller.StartClusterController(cfg.NodeName, cfg.EtcdURL)
	if err != nil {
		slog.Error("Failed to start cluster controller", "err", err)
		return
	}
	addStopper("cluster-controller", clusterc.Stop)

	// クラスタ共有設定の変更を、再起動なしで反映する（単独ノードでは何もしない）。
	// 反映できなくても、marmotd の動作は妨げないため、失敗は警告に留める
	stopReloader, err := marmotd.StartClusterConfigReloader(context.Background(), *configPath, cfg.NodeName, cfg.EtcdURL)
	if err != nil {
		slog.Warn("Failed to start the cluster config reloader; shared config changes need a restart", "err", err)
	} else {
		addStopper("cluster-config-reloader", stopReloader)
	}

	slog.Debug("Starting API server", "addr", cfg.APIListenAddr)

	serveErr := make(chan error, 1)
	go func() {
		// Use TLS if both cert and key are configured, otherwise use HTTP.
		if cfg.TLSCertFile != "" && cfg.TLSKeyFile != "" {
			slog.Debug("Starting API server with TLS", "addr", cfg.APIListenAddr, "cert", cfg.TLSCertFile, "key", cfg.TLSKeyFile)
			serveErr <- e.StartTLS(cfg.APIListenAddr, cfg.TLSCertFile, cfg.TLSKeyFile)
		} else {
			slog.Warn("Starting API server without TLS (no cert/key configured)", "addr", cfg.APIListenAddr)
			serveErr <- e.Start(cfg.APIListenAddr)
		}
	}()

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("API server stopped", "err", err)
		}
	case <-ctx.Done():
		slog.Info("Shutdown signal received")
	}

	// 1. API の新規受付を止め、処理中のリクエストを待つ
	shutCtx, cancel := context.WithTimeout(context.Background(), apiShutdownTimeout)
	defer cancel()
	if err := e.Shutdown(shutCtx); err != nil {
		slog.Warn("API server shutdown timed out", "err", err)
	}

	// 2. 全コントローラーへ起動の逆順で停止を通知し、共通の期限内で完了を待つ。
	// 各 Stop() は通知後に完了を待つため、個別の goroutine で実行し、1つが長引いても他の通知を妨げない
	var stopWg sync.WaitGroup
	for i := len(stoppers) - 1; i >= 0; i-- {
		stopWg.Add(1)
		go func(stopFn func()) {
			defer stopWg.Done()
			stopFn()
		}(stoppers[i])
	}
	stopped := make(chan struct{})
	go func() {
		stopWg.Wait()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(controllerStopTimeout):
		slog.Warn("Controllers did not stop in time; exiting anyway")
	}

	// 3. 内部 DNS を停止し、期限付きで完了を待つ
	dnsCancel()
	select {
	case <-dnsServer.Done():
	case <-time.After(dnsStopTimeout):
		slog.Warn("Internal DNS server did not stop in time; exiting anyway")
	}

	// 4. etcd を閉じる。logger と telemetry の flush は defer が行う
	// セッション終了のリース解放が長引く場合は、期限後にクライアントを閉じてリースの自然失効に任せる
	closeDone := make(chan error, 1)
	go func() { closeDone <- Server.Ma.Db.Close() }()
	select {
	case err := <-closeDone:
		if err != nil {
			slog.Warn("Failed to close etcd client", "err", err)
		}
	case <-time.After(etcdCloseTimeout):
		slog.Warn("etcd close timed out; closing client and leaving lease to expire")
		if cli := Server.Ma.Db.Cli; cli != nil {
			_ = cli.Close()
		}
	}
}
