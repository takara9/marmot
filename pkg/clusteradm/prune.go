package clusteradm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
)

// ホスト情報の更新が、この時間以内のノードは稼働中とみなして、prune の対象外にする
const pruneAliveWindow = 30 * time.Second

type PruneOptions struct {
	ClusterID string
	NodeName  string
	DryRun    bool
	// nil でなければ、変更の実行前に呼び出し、false なら何も変更せず中止する
	Confirm func(summary string) bool
}

func networkSummary(networks []api.VirtualNetwork) string {
	names := make([]string, 0, len(networks))
	for _, n := range networks {
		role := "head"
		if n.Metadata.Labels != nil && db.GetNetworkSyncRole(*n.Metadata.Labels) == "follower" {
			role = "follower"
		}
		names = append(names, fmt.Sprintf("%s(%s, %s)", n.Metadata.Name, api.VirtualNetworkID(n), role))
	}
	return strings.Join(names, ", ")
}

func allocatedIPSummary(ips []AllocatedIP) string {
	parts := make([]string, 0, len(ips))
	for _, ip := range ips {
		state := "持ち主が不在"
		if ip.OwnerAlive {
			state = "使用中"
		}
		parts = append(parts, ip.String()+" "+state)
	}
	return strings.Join(parts, ", ")
}

// openPruneStore は、prune 系コマンドの事前チェックを行い、クラスタの etcd へ接続して返す。
func (e *Env) openPruneStore(clusterID string) (*nodeConfig, ClusterStore, *api.ClusterInfo, error) {
	if !e.IsRoot() {
		return nil, nil, nil, fmt.Errorf("root 権限で実行してください")
	}
	cfg, err := readNodeConfig(e.ConfigPath)
	if err != nil {
		return nil, nil, nil, err
	}
	currentURL := cfg.EtcdURL
	if currentURL == "" {
		currentURL = etcdURL("127.0.0.1")
	}
	store, err := e.OpenStore(currentURL)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("etcd (%s) へ接続できません: %w", currentURL, err)
	}
	info, err := store.GetClusterInfo()
	if isNotFound(err) {
		_ = store.Close()
		return nil, nil, nil, fmt.Errorf("このノードは、クラスタのメンバーではありません")
	} else if err != nil {
		_ = store.Close()
		return nil, nil, nil, fmt.Errorf("クラスタ情報を取得できません: %w", err)
	}
	if info.ClusterId != clusterID {
		_ = store.Close()
		return nil, nil, nil, fmt.Errorf("CLUSTER-ID が一致しません（指定: %s, このノードのクラスタ: %s）", clusterID, info.ClusterId)
	}
	return cfg, store, info, nil
}

// Prune は、すでに存在しない（応答しない）ノードが、クラスタの etcd に残した情報を取り除く。
// 離脱するノード自身が実行する Leave と違い、クラスタの任意のノードから実行できる。
// 対象ノードの VM とボリュームは、削除しない。
func Prune(ctx context.Context, env *Env, opts PruneOptions, out io.Writer) error {
	nodeName := strings.TrimSpace(opts.NodeName)
	if nodeName == "" {
		return fmt.Errorf("ノード名を指定してください")
	}
	cfg, store, info, err := env.openPruneStore(opts.ClusterID)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	if nodeName == strings.TrimSpace(cfg.NodeName) {
		return fmt.Errorf("ノード %s は、このノード自身です。自ノードは、maadm cluster leave で離脱してください", nodeName)
	}
	if info.MasterNode == nodeName {
		return fmt.Errorf("ノード %s は etcd を稼働させているマスターノードのため、対象にできません", nodeName)
	}

	hosts, err := store.ListHostStatus()
	if err != nil {
		return fmt.Errorf("クラスタのノード一覧を取得できません: %w", err)
	}
	var host *api.HostStatus
	for i := range hosts {
		if strings.TrimSpace(derefString(hosts[i].NodeName)) != nodeName {
			continue
		}
		host = &hosts[i]
		if host.LastUpdated != nil && host.LastUpdated.After(env.Now().Add(-pruneAliveWindow)) {
			return fmt.Errorf("ノード %s は稼働中です（ホスト情報が %s 以内に更新されています）。稼働中のノードは、そのノード上で maadm cluster leave を実行してください", nodeName, pruneAliveWindow)
		}
	}

	target, err := loadPruneNodeInfo(store, nodeName, host)
	if err != nil {
		return err
	}
	if host == nil && len(target.networks) == 0 && !target.hasOverrides {
		_, _ = fmt.Fprintf(out, "ノード %s に関する情報は、クラスタに残っていません。\n", nodeName)
		return nil
	}
	return env.runPrune(store, info, []pruneNodeInfo{target}, opts.DryRun, opts.Confirm, out)
}

// pruneNodeInfo は、prune で取り除く、1つのノードに関する情報
type pruneNodeInfo struct {
	node     string
	host     *api.HostStatus
	networks []api.VirtualNetwork
	servers  []ServerRef
	// node_overrides が残っているか
	hasOverrides bool
}

func loadPruneNodeInfo(store ClusterStore, nodeName string, host *api.HostStatus) (pruneNodeInfo, error) {
	networks, err := store.ListNetworksOnNode(nodeName)
	if err != nil {
		return pruneNodeInfo{}, fmt.Errorf("ノード %s のネットワークを取得できません: %w", nodeName, err)
	}
	servers, err := store.ListServersOnNode(nodeName)
	if err != nil {
		return pruneNodeInfo{}, fmt.Errorf("ノード %s の VM 一覧を取得できません: %w", nodeName, err)
	}
	overrides, err := store.ListNodeOverrides()
	if err != nil {
		return pruneNodeInfo{}, fmt.Errorf("ノード %s の node_overrides を取得できません: %w", nodeName, err)
	}
	_, hasOverrides := overrides[nodeName]
	return pruneNodeInfo{node: nodeName, host: host, networks: networks, servers: servers, hasOverrides: hasOverrides}, nil
}

func (t pruneNodeInfo) summary(store ClusterStore) (string, error) {
	summary := fmt.Sprintf("ノード %s\n", t.node)
	if len(t.networks) > 0 {
		summary += fmt.Sprintf("  仮想ネットワーク（%d 件）: %s\n", len(t.networks), networkSummary(t.networks))
		for _, n := range t.networks {
			ips, err := store.ListAllocatedIPs(n)
			if err != nil {
				return "", fmt.Errorf("ネットワーク %s の IP アドレスの割り当てを取得できません: %w", n.Metadata.Name, err)
			}
			if len(ips) > 0 {
				summary += fmt.Sprintf("    %s(%s) の割り当て済み IP: %s\n", n.Metadata.Name, api.VirtualNetworkID(n), allocatedIPSummary(ips))
			}
		}
	}
	if t.host != nil {
		summary += "  ホスト情報（/marmot/hoststatus）を削除\n"
	}
	if t.hasOverrides {
		summary += "  node_overrides を削除\n"
	}
	if len(t.servers) > 0 {
		summary += fmt.Sprintf("  警告: このノードに割り当てられた VM（%d 台）は、削除しません: %s\n", len(t.servers), serverNames(t.servers))
	}
	return summary, nil
}

// runPrune は、対象の内容を表示して確認を取り、ノードごとに、情報を取り除く。
func (e *Env) runPrune(store ClusterStore, info *api.ClusterInfo, targets []pruneNodeInfo, dryRun bool, confirm func(string) bool, out io.Writer) error {
	summary := fmt.Sprintf("クラスタ（%s）から、次のノードの情報を取り除きます。\n", info.ClusterId)
	for _, t := range targets {
		s, err := t.summary(store)
		if err != nil {
			return err
		}
		summary += s
	}
	summary += `処理:
  head のネットワークは、他のノードの follower へ引き継ぎます。follower のネットワークは削除します
  引き継げない mgmt 以外の head は、割り当て済みの IP アドレスの記録とともに削除します。
  ただし、持ち主（VM など）が存続する IP アドレスがある場合は、同名の他の head ネットワークへ IPAM を付け替えてから削除します。
  付け替えられない場合は、そのネットワークを削除せずに中止します
  OVN の SB DB から、ノード名と同名の chassis を削除します（失敗しても続行）
`
	_, _ = fmt.Fprint(out, summary)

	if dryRun {
		_, _ = fmt.Fprintln(out, "--dry-run が指定されたため、何も変更しません。")
		return nil
	}
	if confirm != nil && !confirm(summary) {
		return fmt.Errorf("中止しました")
	}

	for _, t := range targets {
		if err := e.pruneNode(store, t, out); err != nil {
			return err
		}
	}
	return nil
}

// verifyPruneTarget は、確認待ちの間にノードが復帰していないかを、ノードごとの処理の直前に再検証する。
func (e *Env) verifyPruneTarget(store ClusterStore, t pruneNodeInfo) error {
	hosts, err := store.ListHostStatus()
	if err != nil {
		return fmt.Errorf("クラスタのノード一覧を取得できません: %w", err)
	}
	for i := range hosts {
		if strings.TrimSpace(derefString(hosts[i].NodeName)) != t.node {
			continue
		}
		cur := hosts[i].LastUpdated
		if t.host == nil {
			return fmt.Errorf("ノード %s のホスト情報が確認後に登録されました。何も変更せず中止します", t.node)
		}
		if cur != nil && cur.After(e.Now().Add(-pruneAliveWindow)) {
			return fmt.Errorf("ノード %s は確認後に稼働中になりました。何も変更せず中止します", t.node)
		}
		if (cur == nil) != (t.host.LastUpdated == nil) || (cur != nil && !cur.Equal(*t.host.LastUpdated)) {
			return fmt.Errorf("ノード %s のホスト情報が確認後に更新されました。何も変更せず中止します", t.node)
		}
		return nil
	}
	if t.host != nil {
		return fmt.Errorf("ノード %s のホスト情報が確認後に削除されました。再実行してください", t.node)
	}
	return nil
}

func (e *Env) pruneNode(store ClusterStore, t pruneNodeInfo, out io.Writer) error {
	if err := e.verifyPruneTarget(store, t); err != nil {
		return err
	}
	// 削除前に、対象の内容を保存する
	backup, err := json.MarshalIndent(map[string]any{"hostStatus": t.host, "networks": t.networks}, "", "  ")
	if err != nil {
		return err
	}
	backupPath := fmt.Sprintf("%s.prune-%s-%d.json", e.ConfigPath, t.node, e.Now().Unix())
	if err := writeFileAtomic(backupPath, backup, 0o600); err != nil {
		return fmt.Errorf("バックアップを書き込めません。ノード %s は変更していません: %w", t.node, err)
	}
	_, _ = fmt.Fprintf(out, "ノード %s の削除前の内容を %s へ保存しました。\n", t.node, backupPath)

	// 失敗した場合は、原因を解消して再実行すると、残りの対象から続行する
	if err := handOverManagementHead(store, t.node, e.Now().Add(-pruneAliveWindow)); err != nil {
		return err
	}
	if err := store.DeleteFollowerNetworks(t.node); err != nil {
		return fmt.Errorf("ノード %s の follower ネットワークの削除に失敗しました。再実行してください: %w", t.node, err)
	}
	if err := store.DeleteHostStatus(t.node); err != nil {
		return fmt.Errorf("ノード %s の情報の削除に失敗しました。再実行してください: %w", t.node, err)
	}
	if err := store.DeleteNodeOverrides(t.node); err != nil {
		return fmt.Errorf("ノード %s の node_overrides の削除に失敗しました。再実行してください: %w", t.node, err)
	}
	e.pruneChassis(t.node, out)

	_, _ = fmt.Fprintf(out, "ノード %s の情報を取り除きました。\n", t.node)
	return nil
}

type PruneNetworksOptions struct {
	ClusterID string
	DryRun    bool
	// nil でなければ、変更の実行前に呼び出し、false なら何も変更せず中止する
	Confirm func(summary string) bool
}

// PruneNetworks は、クラスタのホスト情報に存在しないノードの仮想ネットワークを検出して、取り除く。
// ホスト情報が残っているノード（応答が途絶えただけのノードを含む）は、対象にしない。
// 特定のノードを指定する場合は、Prune を使う。
func PruneNetworks(ctx context.Context, env *Env, opts PruneNetworksOptions, out io.Writer) error {
	cfg, store, info, err := env.openPruneStore(opts.ClusterID)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	hosts, err := store.ListHostStatus()
	if err != nil {
		return fmt.Errorf("クラスタのノード一覧を取得できません: %w", err)
	}
	known := map[string]bool{strings.TrimSpace(cfg.NodeName): true, strings.TrimSpace(info.MasterNode): true}
	for _, h := range hosts {
		known[strings.TrimSpace(derefString(h.NodeName))] = true
	}
	networks, err := store.ListNetworks()
	if err != nil {
		return fmt.Errorf("仮想ネットワークの一覧を取得できません: %w", err)
	}
	seen := map[string]bool{}
	var nodes []string
	for _, n := range networks {
		node := strings.TrimSpace(derefString(n.Metadata.NodeName))
		if node != "" && !known[node] && !seen[node] {
			seen[node] = true
			nodes = append(nodes, node)
		}
	}
	if len(nodes) == 0 {
		_, _ = fmt.Fprintln(out, "存在しないノードの仮想ネットワークは、ありません。")
		return nil
	}
	sort.Strings(nodes)

	targets := make([]pruneNodeInfo, 0, len(nodes))
	for _, node := range nodes {
		t, err := loadPruneNodeInfo(store, node, nil)
		if err != nil {
			return err
		}
		targets = append(targets, t)
	}
	return env.runPrune(store, info, targets, opts.DryRun, opts.Confirm, out)
}

// pruneChassis は、marmotd が system-id に設定するホスト名と、ノード名が一致する chassis を削除する。
// ノード名とホスト名が異なる場合は、削除されないため、警告を表示して続行する。
func (e *Env) pruneChassis(nodeName string, out io.Writer) {
	remote, err := e.Run("ovs-vsctl", "get", "open", ".", "external_ids:ovn-remote")
	if err != nil {
		if !errors.Is(err, exec.ErrNotFound) {
			_, _ = fmt.Fprintf(out, "警告: ovn-remote を取得できないため、chassis の削除を省略します: %v\n", err)
		}
		return
	}
	remote = unquote(remote)
	if remote == "" {
		return
	}
	if _, err := e.Run("ovn-sbctl", "--db="+remote, "--if-exists", "chassis-del", nodeName); err != nil {
		_, _ = fmt.Fprintf(out, "警告: OVN SB DB から chassis %s を削除できませんでした: %v（手動: ovn-sbctl --db=%s chassis-list）\n", nodeName, err, remote)
	}
}
