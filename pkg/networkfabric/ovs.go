package networkfabric

import (
	"context"
	"fmt"
	"hash/fnv"
	"log/slog"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/takara9/marmot/api"
)

// OVSFabric はシェルコマンドベースの OVS/Geneve 実装。
// 本番環境では将来 libopenswitch バインディングへの切り替えを前提に、
// ここではコマンド呼び出しでプロトタイピングする。
type OVSFabric struct {
	// 必要に応じて設定を保持（例: underlay_interface）
}

const (
	splitHorizonCookie = "0x6d61726d6f740001"
	ovsCommandTimeout  = 30 * time.Second
)

const bridgeDeviceWaitTimeout = 10 * time.Second

var ovsVSCTLDebugLogging = false

// SetOVSVSCTLDebugLogging enables/disables ovs-vsctl syslog verbosity.
// When disabled, ovs-vsctl "Called as ..." INFO logs are suppressed.
func SetOVSVSCTLDebugLogging(enabled bool) {
	ovsVSCTLDebugLogging = enabled
}

func ovsVSCTLArgs(args ...string) []string {
	if !ovsVSCTLDebugLogging {
		return append([]string{"--verbose=vsctl:syslog:off"}, args...)
	}
	return args
}

func ovsVSCTLCmd(args ...string) *exec.Cmd {
	return exec.Command("ovs-vsctl", ovsVSCTLArgs(args...)...)
}

func ovsVSCTLCmdCtx(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "ovs-vsctl", ovsVSCTLArgs(args...)...)
}

// NewOVSFabric は OVSFabric インスタンスを生成する。
func NewOVSFabric() *OVSFabric {
	return &OVSFabric{}
}

// protectedBridgeNames は Marmot が作成・削除の対象としない共有インフラのブリッジ名。
// api.OVNIntegrationBridgeName ("br-int") はOVNが管理する統合ブリッジであり、
// 既存を前提として扱う(issue #696)。
var protectedBridgeNames = map[string]struct{}{
	api.OVNIntegrationBridgeName: {},
}

func isProtectedBridge(bridgeName string) bool {
	_, ok := protectedBridgeNames[strings.TrimSpace(bridgeName)]
	return ok
}

// EnsureBridge は OVS ブリッジを作成または確認する。
func (o *OVSFabric) EnsureBridge(vnet *api.VirtualNetwork) error {
	if vnet == nil || vnet.Spec.BridgeName == nil {
		return fmt.Errorf("invalid vnet or missing bridge name")
	}

	bridgeName := *vnet.Spec.BridgeName

	if isProtectedBridge(bridgeName) {
		// 共有インフラのブリッジは既存を前提とし、作成・再作成の対象にしない。
		slog.Debug("skip ensure for protected bridge", "bridge", bridgeName)
		return nil
	}

	// ブリッジ存在確認
	checkCtx, checkCancel := context.WithTimeout(context.Background(), ovsCommandTimeout)
	defer checkCancel()
	cmd := ovsVSCTLCmdCtx(checkCtx, "br-exists", bridgeName)
	if err := cmd.Run(); err == nil {
		// OVS DB 上にあっても Linux 側デバイスが無いケースがあるため確認する。
		if waitLinuxBridgeDeviceReady(bridgeName, bridgeDeviceWaitTimeout) {
			slog.Debug("OVS bridge already exists", "bridge", bridgeName)
			return nil
		}

		slog.Warn("OVS bridge exists in OVSDB but Linux device is missing; recreating bridge", "bridge", bridgeName)
		if err := recreateBridge(bridgeName); err != nil {
			return err
		}
		if waitLinuxBridgeDeviceReady(bridgeName, bridgeDeviceWaitTimeout) {
			slog.Debug("OVS bridge recreated and Linux device became ready", "bridge", bridgeName)
			return nil
		}
		return fmt.Errorf("bridge %s exists in OVSDB but Linux device is not ready", bridgeName)
	} else if checkCtx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("timeout while checking OVS bridge %s", bridgeName)
	}

	// ブリッジ作成
	addCtx, addCancel := context.WithTimeout(context.Background(), ovsCommandTimeout)
	defer addCancel()
	cmd = ovsVSCTLCmdCtx(addCtx, "--may-exist", "add-br", bridgeName)
	if output, err := cmd.CombinedOutput(); err != nil {
		if addCtx.Err() == context.DeadlineExceeded {
			// タイムアウトでも作成完了している場合があるため、再確認して存在すれば成功扱いにする。
			recheckCtx, recheckCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer recheckCancel()
			recheckCmd := ovsVSCTLCmdCtx(recheckCtx, "br-exists", bridgeName)
			if recheckErr := recheckCmd.Run(); recheckErr == nil {
				slog.Warn("OVS bridge create timed out but bridge exists", "bridge", bridgeName)
				return nil
			}
			return fmt.Errorf("timeout while creating bridge %s", bridgeName)
		}

		// エラーでも競合で既存化している場合があるため再確認する。
		recheckCtx, recheckCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer recheckCancel()
		recheckCmd := ovsVSCTLCmdCtx(recheckCtx, "br-exists", bridgeName)
		if recheckErr := recheckCmd.Run(); recheckErr == nil {
			slog.Warn("OVS bridge create returned error but bridge exists", "bridge", bridgeName, "err", err, "output", string(output))
			return nil
		}

		slog.Error("failed to create OVS bridge", "bridge", bridgeName, "err", err, "output", string(output))
		return fmt.Errorf("failed to create bridge %s: %w", bridgeName, err)
	}

	if !waitLinuxBridgeDeviceReady(bridgeName, bridgeDeviceWaitTimeout) {
		return fmt.Errorf("bridge %s created in OVSDB but Linux device is not ready", bridgeName)
	}

	slog.Debug("OVS bridge created", "bridge", bridgeName)
	return nil
}

func recreateBridge(bridgeName string) error {
	delCtx, delCancel := context.WithTimeout(context.Background(), ovsCommandTimeout)
	defer delCancel()
	delCmd := ovsVSCTLCmdCtx(delCtx, "--if-exists", "del-br", bridgeName)
	if output, err := delCmd.CombinedOutput(); err != nil {
		if delCtx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("timeout while deleting stale bridge %s", bridgeName)
		}
		return fmt.Errorf("failed to delete stale bridge %s: %w (output=%s)", bridgeName, err, strings.TrimSpace(string(output)))
	}

	addCtx, addCancel := context.WithTimeout(context.Background(), ovsCommandTimeout)
	defer addCancel()
	addCmd := ovsVSCTLCmdCtx(addCtx, "--may-exist", "add-br", bridgeName)
	if output, err := addCmd.CombinedOutput(); err != nil {
		if addCtx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("timeout while recreating bridge %s", bridgeName)
		}
		return fmt.Errorf("failed to recreate bridge %s: %w (output=%s)", bridgeName, err, strings.TrimSpace(string(output)))
	}

	return nil
}

func waitLinuxBridgeDeviceReady(bridgeName string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if linuxBridgeDeviceExists(bridgeName) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func linuxBridgeDeviceExists(bridgeName string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ip", "link", "show", bridgeName)
	return cmd.Run() == nil
}

// EnsureOverlayMesh はピアノードへのオーバーレイトンネルを作成・確認する。
func (o *OVSFabric) EnsureOverlayMesh(vnet *api.VirtualNetwork, peers []string) error {
	if vnet == nil || vnet.Spec.BridgeName == nil {
		return fmt.Errorf("invalid vnet or missing bridge name")
	}

	bridgeName := *vnet.Spec.BridgeName
	vni := uint32(100)
	if vnet.Spec.Vni != nil {
		if *vnet.Spec.Vni < 0 || *vnet.Spec.Vni > 16777215 {
			return fmt.Errorf("invalid vni %d", *vnet.Spec.Vni)
		}
		vni = uint32(*vnet.Spec.Vni)
	}

	underlayIf := ""
	if vnet.Spec.UnderlayInterface != nil {
		underlayIf = strings.TrimSpace(*vnet.Spec.UnderlayInterface)
	}

	validPeers := make([]string, 0, len(peers))
	for _, peerIP := range peers {
		peerIP = strings.TrimSpace(peerIP)
		if peerIP == "" {
			continue
		}
		validPeers = append(validPeers, peerIP)
	}
	if len(validPeers) == 0 {
		slog.Debug("no overlay peers resolved, skipping tunnel ensure", "bridge", bridgeName)
		return nil
	}

	localIP, err := resolveInterfaceIPv4(underlayIf)
	if err != nil {
		return err
	}

	for _, peerIP := range validPeers {

		// トンネル名はブリッジ毎に一意化し、別ネットワーク間の名前衝突を避ける。
		tunnelName := tunnelNameForPeer(bridgeName, peerIP)

		// トンネル存在確認
		exists, err := portExistsOnBridge(bridgeName, tunnelName)
		if err != nil {
			return fmt.Errorf("failed to check existing tunnel %s on %s: %w", tunnelName, bridgeName, err)
		}
		if exists {
			slog.Debug("overlay tunnel already exists", "bridge", bridgeName, "tunnel", tunnelName, "peer", peerIP)
		}

		if !exists {
			createCmd := ovsVSCTLCmd("add-port", bridgeName, tunnelName)
			if output, err := createCmd.CombinedOutput(); err != nil {
				slog.Error("failed to add overlay tunnel port", "bridge", bridgeName, "tunnel", tunnelName, "peer", peerIP, "err", err, "output", string(output))
				return fmt.Errorf("failed to add tunnel port %s to %s: %w (output=%s)", tunnelName, peerIP, err, strings.TrimSpace(string(output)))
			}
		}

		// トンネル設定（既存トンネルも毎回再同期）
		args := []string{
			"set", "interface", tunnelName,
			"type=" + overlayTunnelType(vnet),
			fmt.Sprintf("options:key=%d", vni),
			fmt.Sprintf("options:remote_ip=%s", peerIP),
		}
		if localIP != "" {
			args = append(args, fmt.Sprintf("options:local_ip=%s", localIP))
		}

		setCmd := ovsVSCTLCmd(args...)
		if output, err := setCmd.CombinedOutput(); err != nil {
			slog.Error("failed to configure overlay tunnel", "bridge", bridgeName, "tunnel", tunnelName, "peer", peerIP, "err", err, "output", string(output))
			return fmt.Errorf("failed to configure tunnel %s to %s: %w (output=%s)", tunnelName, peerIP, err, strings.TrimSpace(string(output)))
		}

		slog.Debug("overlay tunnel created", "bridge", bridgeName, "tunnel", tunnelName, "peer", peerIP, "tunnelType", overlayTunnelType(vnet), "vni", vni, "underlayInterface", underlayIf, "localIP", localIP)
	}

	// ブリッジがホストを跨ぐGeneveトンネルを持つ場合、カプセル化オーバーヘッド分だけ
	// ブリッジ自体のMTUを下げておく(物理NICはMTU 1500のまま、ジャンボフレーム未対応の
	// 前提)。VM側のMTU補正と合わせて、大容量転送がMTU超過でブラックホール化するのを防ぐ。
	if output, err := ovsVSCTLCmd("set", "interface", bridgeName, fmt.Sprintf("mtu_request=%d", overlayBridgeMTU)).CombinedOutput(); err != nil {
		slog.Warn("failed to set overlay bridge MTU", "bridge", bridgeName, "err", err, "output", strings.TrimSpace(string(output)))
	}

	if err := reconcileSplitHorizonFlows(bridgeName); err != nil {
		return fmt.Errorf("failed to reconcile split-horizon flows on %s: %w", bridgeName, err)
	}

	return nil
}

// overlayBridgeMTU は、Geneveオーバーレイのカプセル化オーバーヘッド(外側Ethernet+IP+UDP+Geneve
// で約50バイト)を見込んだブリッジの安全なMTU。物理NICのMTU(1500、ジャンボフレーム未対応)を
// 超えないようにする。
const overlayBridgeMTU = 1450

func overlayTunnelType(vnet *api.VirtualNetwork) string {
	_ = vnet
	return "geneve"
}

func tunnelNameForPeer(bridgeName, peerIP string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.TrimSpace(bridgeName)))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(strings.TrimSpace(peerIP)))
	return fmt.Sprintf("gnv-%08x", h.Sum32())
}

func portExistsOnBridge(bridgeName, portName string) (bool, error) {
	cmd := ovsVSCTLCmd("list-ports", bridgeName)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return false, fmt.Errorf("ovs-vsctl list-ports %s failed: %w (output=%s)", bridgeName, err, strings.TrimSpace(string(output)))
	}

	for _, port := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if strings.TrimSpace(port) == portName {
			return true, nil
		}
	}

	return false, nil
}

func resolveInterfaceIPv4(interfaceName string) (string, error) {
	name := strings.TrimSpace(interfaceName)
	if name == "" {
		return "", nil
	}

	iface, err := net.InterfaceByName(name)
	if err != nil {
		return "", fmt.Errorf("underlay interface %s not found: %w", name, err)
	}
	if iface.Flags&net.FlagUp == 0 {
		return "", fmt.Errorf("underlay interface %s is down", name)
	}

	addrs, err := iface.Addrs()
	if err != nil {
		return "", fmt.Errorf("failed to get addresses on %s: %w", name, err)
	}

	for _, addr := range addrs {
		var ip net.IP
		switch v := addr.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil || ip.IsLoopback() || ip.To4() == nil {
			continue
		}
		return ip.String(), nil
	}

	return "", fmt.Errorf("no ipv4 address found on underlay interface %s", name)
}

// PruneOverlayMesh は残すべきピア以外のトンネルを削除する。
func (o *OVSFabric) PruneOverlayMesh(vnet *api.VirtualNetwork, remainPeers []string) error {
	if vnet == nil || vnet.Spec.BridgeName == nil {
		return fmt.Errorf("invalid vnet or missing bridge name")
	}

	bridgeName := *vnet.Spec.BridgeName

	// 現在のトンネル一覧を取得
	cmd := ovsVSCTLCmd("list-ports", bridgeName)
	output, err := cmd.CombinedOutput()
	if err != nil {
		slog.Error("failed to list ports", "bridge", bridgeName, "err", err)
		return fmt.Errorf("failed to list ports: %w", err)
	}

	currentPorts := strings.Split(strings.TrimSpace(string(output)), "\n")

	// 残すべき tunnel 名リストを作成
	keepTunnels := make(map[string]bool)
	for _, peerIP := range remainPeers {
		peerIP = strings.TrimSpace(peerIP)
		if peerIP != "" {
			tunnelName := tunnelNameForPeer(bridgeName, peerIP)
			keepTunnels[tunnelName] = true
		}
	}

	// gnv- で始まる不要なトンネルを削除
	for _, port := range currentPorts {
		port = strings.TrimSpace(port)
		isOverlayTunnelPort := strings.HasPrefix(port, "gnv-") ||
			strings.HasPrefix(port, "vx-") ||
			strings.HasPrefix(port, "vxlan-")
		if isOverlayTunnelPort && !keepTunnels[port] {
			delCmd := ovsVSCTLCmd("del-port", bridgeName, port)
			if output, err := delCmd.CombinedOutput(); err != nil {
				slog.Warn("failed to delete overlay tunnel", "bridge", bridgeName, "tunnel", port, "err", err, "output", string(output))
			} else {
				slog.Debug("overlay tunnel deleted", "bridge", bridgeName, "tunnel", port)
			}
		}
	}

	if err := reconcileSplitHorizonFlows(bridgeName); err != nil {
		return fmt.Errorf("failed to reconcile split-horizon flows on %s: %w", bridgeName, err)
	}

	return nil
}

func reconcileSplitHorizonFlows(bridgeName string) error {
	overlayPorts, err := listOverlayTunnelPortsOnBridge(bridgeName)
	if err != nil {
		return err
	}
	if len(overlayPorts) == 0 {
		// オーバーレイトンネルポートが無い場合は split-horizon フローは不要。
		// 単一ノード時やブリッジ初期化直後に ovs-ofctl が
		// "not a bridge or a socket" を返すケースを避ける。
		slog.Debug("no overlay tunnel ports on bridge, skipping split-horizon flow reconciliation", "bridge", bridgeName)
		return nil
	}

	accessPorts, err := listAccessPortsOnBridge(bridgeName)
	if err != nil {
		return err
	}

	// アクセスポートの ofport リストを構築する。
	accessActions := "drop"
	if len(accessPorts) > 0 {
		parts := make([]string, 0, len(accessPorts))
		for _, ap := range accessPorts {
			ofport, ready, err := getInterfaceOfportIfReady(ap)
			if err != nil {
				return err
			}
			if !ready {
				slog.Warn("access port ofport is not ready, skipping from split-horizon actions", "bridge", bridgeName, "port", ap)
				continue
			}
			parts = append(parts, fmt.Sprintf("output:%d", ofport))
		}
		if len(parts) > 0 {
			accessActions = strings.Join(parts, ",")
		}
	}

	// 投入すべきフローセットを構築する。
	desired := make([]string, 0, 1+len(overlayPorts))
	desired = append(desired, fmt.Sprintf("cookie=%s,priority=0,actions=NORMAL", splitHorizonCookie))
	readyOverlayPorts := 0
	for _, port := range overlayPorts {
		ofport, ready, err := getInterfaceOfportIfReady(port)
		if err != nil {
			return err
		}
		if !ready {
			slog.Warn("overlay tunnel port ofport is not ready, skipping split-horizon rule for now", "bridge", bridgeName, "port", port)
			continue
		}
		readyOverlayPorts++
		desired = append(desired, fmt.Sprintf("cookie=%s,priority=300,in_port=%d,dl_dst=01:00:00:00:00:00/01:00:00:00:00:00,actions=%s", splitHorizonCookie, ofport, accessActions))
	}
	if readyOverlayPorts == 0 {
		slog.Debug("all overlay tunnel ports are not ready, skipping split-horizon flow reconciliation", "bridge", bridgeName)
		return nil
	}

	// 現在のフローセットと比較して変化がなければスキップする。
	current, err := getCurrentSplitHorizonFlows(bridgeName)
	if err == nil && flowSetsEqual(normalizeFlows(current), normalizeFlows(desired)) {
		slog.Debug("split-horizon flows unchanged, skipping", "bridge", bridgeName)
		return nil
	}

	// bundle トランザクションでアトミックに差し替える（delFlows→addFlow の
	// 間にフローが消えてパケットがドロップするウィンドウをなくす）。
	if err := syncFlowsAtomically(bridgeName, desired); err != nil {
		return err
	}

	slog.Debug("split-horizon flows reconciled", "bridge", bridgeName, "overlayPorts", readyOverlayPorts, "accessPorts", len(accessPorts))
	return nil
}

// syncFlowsAtomically は ovs-ofctl bundle を使い、cookie に紐づく全フローを
// 一括でアトミックに入れ替える。delFlows と addFlow を逐次実行した場合の
// 「フローが空になる瞬間」がなくなり、その間のパケットロスを防ぐ。
func syncFlowsAtomically(bridgeName string, flows []string) error {
	// bundle スクリプトを組み立てる:
	//   flow delete cookie=<cookie>/-1   (既存フロー全削除)
	//   flow add <flow1>
	//   flow add <flow2>  ...
	sb := buildFlowBundleScript(flows)

	cmd := exec.Command("ovs-ofctl", "-O", "OpenFlow13", "bundle", bridgeName, "-")
	cmd.Stdin = strings.NewReader(sb)
	if output, err := cmd.CombinedOutput(); err != nil {
		// bundle が失敗した場合の非アトミック更新へのフォールバック
		slog.Warn("ovs-ofctl bundle failed, falling back to non-atomic update", "bridge", bridgeName, "err", err, "output", strings.TrimSpace(string(output)))
		return syncFlowsFallback(bridgeName, flows)
	}
	return nil
}

// buildFlowBundleScript は ovs-ofctl bundle に渡すスクリプトを組み立てる。
// bundle の各行は "flow add" / "flow delete" のようにメッセージ種別で始める
// 必要がある（del_flows/add_flow はサブコマンド名、add/delete 単独も不可）。
func buildFlowBundleScript(flows []string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "flow delete cookie=%s/-1\n", splitHorizonCookie)
	for _, f := range flows {
		fmt.Fprintf(&sb, "flow add %s\n", f)
	}
	return sb.String()
}

// syncFlowsFallback は bundle 非対応環境向けの非アトミック差し替え。
func syncFlowsFallback(bridgeName string, flows []string) error {
	if err := delFlows(bridgeName, fmt.Sprintf("cookie=%s/-1", splitHorizonCookie)); err != nil {
		return err
	}
	for _, f := range flows {
		if err := addFlow(bridgeName, f); err != nil {
			return err
		}
	}
	return nil
}

// getCurrentSplitHorizonFlows は現在 OVS に投入されている cookie 一致フローの
// actions 文字列スライスを返す（比較用の簡易表現）。
func getCurrentSplitHorizonFlows(bridgeName string) ([]string, error) {
	cmd := exec.Command("ovs-ofctl", "-O", "OpenFlow13", "dump-flows", bridgeName,
		fmt.Sprintf("cookie=%s/-1", splitHorizonCookie))
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("dump-flows failed: %w", err)
	}
	var result []string
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "OFPST") || strings.HasPrefix(line, "NXST") {
			continue
		}
		// priority と actions 部分だけ抽出してキーとする
		if idx := strings.Index(line, "priority="); idx >= 0 {
			result = append(result, line[idx:])
		}
	}
	return result, nil
}

// normalizeFlows は dump-flows 由来の表現（"priority=0 actions=NORMAL"）と
// 投入用の表現（"cookie=...,priority=0,actions=NORMAL"）を同じ形式にそろえる。
func normalizeFlows(flows []string) []string {
	out := make([]string, 0, len(flows))
	for _, f := range flows {
		f = strings.ReplaceAll(f, " actions=", ",actions=")
		var parts []string
		for _, tok := range strings.Split(f, ",") {
			tok = strings.TrimSpace(tok)
			if tok == "" || strings.HasPrefix(tok, "cookie=") {
				continue
			}
			parts = append(parts, tok)
		}
		out = append(out, strings.Join(parts, ","))
	}
	return out
}

// flowSetsEqual は2つのフロー記述リストが同じ内容かを順序非依存で比較する。
func flowSetsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]int, len(a))
	for _, f := range a {
		set[f]++
	}
	for _, f := range b {
		set[f]--
		if set[f] < 0 {
			return false
		}
	}
	return true
}

func listAccessPortsOnBridge(bridgeName string) ([]string, error) {
	cmd := ovsVSCTLCmd("list-ports", bridgeName)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("ovs-vsctl list-ports %s failed: %w (output=%s)", bridgeName, err, strings.TrimSpace(string(output)))
	}

	ports := strings.Split(strings.TrimSpace(string(output)), "\n")
	accessPorts := make([]string, 0, len(ports))
	for _, port := range ports {
		port = strings.TrimSpace(port)
		if port == "" {
			continue
		}
		typeCmd := ovsVSCTLCmd("get", "interface", port, "type")
		typeOut, typeErr := typeCmd.CombinedOutput()
		if typeErr != nil {
			return nil, fmt.Errorf("ovs-vsctl get interface %s type failed: %w (output=%s)", port, typeErr, strings.TrimSpace(string(typeOut)))
		}
		t := strings.Trim(strings.TrimSpace(string(typeOut)), "\"")
		if t == "" {
			// type が空 = TAP/vnet ポート（VM アクセスポート）
			accessPorts = append(accessPorts, port)
		}
	}
	return accessPorts, nil
}

func listOverlayTunnelPortsOnBridge(bridgeName string) ([]string, error) {
	cmd := ovsVSCTLCmd("list-ports", bridgeName)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("ovs-vsctl list-ports %s failed: %w (output=%s)", bridgeName, err, strings.TrimSpace(string(output)))
	}

	ports := strings.Split(strings.TrimSpace(string(output)), "\n")
	overlayPorts := make([]string, 0, len(ports))
	for _, port := range ports {
		port = strings.TrimSpace(port)
		if port == "" {
			continue
		}

		typeCmd := ovsVSCTLCmd("get", "interface", port, "type")
		typeOut, typeErr := typeCmd.CombinedOutput()
		if typeErr != nil {
			return nil, fmt.Errorf("ovs-vsctl get interface %s type failed: %w (output=%s)", port, typeErr, strings.TrimSpace(string(typeOut)))
		}

		t := strings.Trim(strings.TrimSpace(string(typeOut)), "\"")
		if t == "geneve" {
			overlayPorts = append(overlayPorts, port)
		}
	}

	return overlayPorts, nil
}

func getInterfaceOfport(portName string) (int, error) {
	ofport, ready, err := getInterfaceOfportIfReady(portName)
	if err != nil {
		return 0, err
	}
	if !ready {
		return 0, fmt.Errorf("invalid ofport for interface %s: not ready", portName)
	}
	return ofport, nil
}

func getInterfaceOfportIfReady(portName string) (int, bool, error) {
	cmd := ovsVSCTLCmd("get", "interface", portName, "ofport")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return 0, false, fmt.Errorf("ovs-vsctl get interface %s ofport failed: %w (output=%s)", portName, err, strings.TrimSpace(string(output)))
	}

	ofport, ready, parseErr := parseInterfaceOfport(strings.TrimSpace(string(output)))
	if parseErr != nil {
		return 0, false, fmt.Errorf("invalid ofport for interface %s: %w", portName, parseErr)
	}
	return ofport, ready, nil
}

func parseInterfaceOfport(raw string) (int, bool, error) {
	text := strings.TrimSpace(raw)
	text = strings.Trim(text, "\"")
	ofport, convErr := strconv.Atoi(text)
	if convErr != nil {
		return 0, false, fmt.Errorf("%q", text)
	}
	if ofport <= 0 {
		return 0, false, nil
	}

	return ofport, true, nil
}

func addFlow(bridgeName string, flow string) error {
	cmd := exec.Command("ovs-ofctl", "-O", "OpenFlow13", "add-flow", bridgeName, flow)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ovs-ofctl add-flow %s failed: %w (flow=%s, output=%s)", bridgeName, err, flow, strings.TrimSpace(string(output)))
	}
	return nil
}

func delFlows(bridgeName string, match string) error {
	cmd := exec.Command("ovs-ofctl", "-O", "OpenFlow13", "del-flows", bridgeName, match)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ovs-ofctl del-flows %s failed: %w (match=%s, output=%s)", bridgeName, err, match, strings.TrimSpace(string(output)))
	}
	return nil
}

// DeleteBridge はブリッジをすべて削除する。
func (o *OVSFabric) DeleteBridge(vnet *api.VirtualNetwork) error {
	if vnet == nil || vnet.Spec.BridgeName == nil {
		return fmt.Errorf("invalid vnet or missing bridge name")
	}

	bridgeName := *vnet.Spec.BridgeName

	if isProtectedBridge(bridgeName) {
		// 共有インフラのブリッジは削除しない(誤ってOVN統合ブリッジ等を破壊するのを防ぐ)。
		slog.Warn("refusing to delete protected bridge", "bridge", bridgeName)
		return nil
	}

	// ブリッジ存在確認
	checkCmd := ovsVSCTLCmd("br-exists", bridgeName)
	if err := checkCmd.Run(); err != nil {
		// 既に存在しない
		slog.Debug("OVS bridge does not exist, skipping delete", "bridge", bridgeName)
		return nil
	}

	// ブリッジ削除
	cmd := ovsVSCTLCmd("del-br", bridgeName)
	if output, err := cmd.CombinedOutput(); err != nil {
		slog.Error("failed to delete OVS bridge", "bridge", bridgeName, "err", err, "output", string(output))
		return fmt.Errorf("failed to delete bridge %s: %w", bridgeName, err)
	}

	slog.Debug("OVS bridge deleted", "bridge", bridgeName)
	return nil
}

// GetBridgeStatus はブリッジ状態を返す。
func (o *OVSFabric) GetBridgeStatus(vnet *api.VirtualNetwork) (bool, int, error) {
	if vnet == nil || vnet.Spec.BridgeName == nil {
		return false, 0, fmt.Errorf("invalid vnet or missing bridge name")
	}

	bridgeName := *vnet.Spec.BridgeName

	// ブリッジ存在確認
	checkCmd := ovsVSCTLCmd("br-exists", bridgeName)
	if err := checkCmd.Run(); err != nil {
		return false, 0, nil
	}

	// ポート数を取得
	listCmd := ovsVSCTLCmd("list-ports", bridgeName)
	output, err := listCmd.CombinedOutput()
	if err != nil {
		return true, 0, err
	}

	ports := strings.Split(strings.TrimSpace(string(output)), "\n")
	overlayCount := 0
	for _, port := range ports {
		if strings.HasPrefix(port, "gnv-") {
			overlayCount++
		}
	}

	return true, overlayCount, nil
}
