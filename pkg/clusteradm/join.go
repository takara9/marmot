package clusteradm

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/marmotd"
)

type JoinOptions struct {
	ClusterID         string
	MasterNode        string
	UnderlayInterface string
	DryRun            bool
	// nil でなければ、変更の実行前に呼び出し、false なら何も変更せず中止する
	Confirm func(summary string) bool
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func printNodes(out io.Writer, statuses []api.HostStatus) {
	sort.Slice(statuses, func(i, j int) bool {
		return derefString(statuses[i].NodeName) < derefString(statuses[j].NodeName)
	})
	_, _ = fmt.Fprintf(out, "%-16s %-10s %s\n", "NODE", "HOSTID", "IP")
	for _, st := range statuses {
		_, _ = fmt.Fprintf(out, "%-16s %-10s %s\n", derefString(st.NodeName), derefString(st.HostId), derefString(st.IpAddress))
	}
}

// Join は、シングルノードの marmot をクラスタのメンバーへ編入する。
func Join(ctx context.Context, env *Env, opts JoinOptions, out io.Writer) error {
	// 1. 事前チェック
	if !env.IsRoot() {
		return fmt.Errorf("root 権限で実行してください")
	}
	masterNode := strings.TrimSpace(opts.MasterNode)
	if masterNode == "" || strings.Contains(masterNode, ":") {
		return fmt.Errorf("--master-node には、ポート番号を含まない IP アドレスまたはホスト名を指定してください: %q", opts.MasterNode)
	}
	cfg, err := readNodeConfig(env.ConfigPath)
	if err != nil {
		return err
	}
	if cfg.NodeName == "" {
		return fmt.Errorf("%s に node_name が設定されていません", env.ConfigPath)
	}
	iface := opts.UnderlayInterface
	if iface == "" {
		iface = DefaultUnderlayInterface
	}
	if _, err := env.InterfaceIPv4(iface); err != nil {
		return err
	}
	underlayMTU, err := env.InterfaceMTU(iface)
	if err != nil {
		return err
	}
	guestMTU, err := overlayMTU(underlayMTU)
	if err != nil {
		return fmt.Errorf("インターフェース %s: %w", iface, err)
	}
	hostID, err := env.HostID()
	if err != nil {
		return err
	}

	currentURL := cfg.EtcdURL
	if currentURL == "" {
		currentURL = etcdURL("127.0.0.1")
	}
	local, err := env.OpenStore(currentURL)
	if err != nil {
		return fmt.Errorf("etcd (%s) へ接続できません: %w", currentURL, err)
	}
	info, err := local.GetClusterInfo()
	if err == nil {
		_ = local.Close()
		return fmt.Errorf("このノードは既にクラスタ %s のメンバーです", info.ClusterId)
	} else if !isNotFound(err) {
		_ = local.Close()
		return fmt.Errorf("クラスタ情報を取得できません: %w", err)
	}
	objects, err := local.ListManagedObjects()
	_ = local.Close()
	if err != nil {
		return fmt.Errorf("ローカルの管理対象を確認できません: %w", err)
	}
	if len(objects) > 0 {
		shown := objects
		if len(shown) > 5 {
			shown = shown[:5]
		}
		return fmt.Errorf("ローカルの etcd に VM やネットワークなどの管理対象が %d 件あります（クラスタへ引き継がれません）。削除してから実行してください: %s",
			len(objects), strings.Join(shown, ", "))
	}

	// 2. マスターノードへの問い合わせ
	masterURL := etcdURL(masterNode)
	master, err := env.OpenStore(masterURL)
	if err != nil {
		return fmt.Errorf("マスターの etcd (%s) へ接続できません: %w", masterURL, err)
	}
	defer func() { _ = master.Close() }()
	masterInfo, err := master.GetClusterInfo()
	if isNotFound(err) {
		return fmt.Errorf("マスター (%s) でクラスタが有効になっていません。先に maadm cluster init を実行してください", masterNode)
	} else if err != nil {
		return fmt.Errorf("マスターのクラスタ情報を取得できません: %w", err)
	}
	if masterInfo.ClusterId != opts.ClusterID {
		return fmt.Errorf("CLUSTER-ID が一致しません（指定: %s, マスター: %s）", opts.ClusterID, masterInfo.ClusterId)
	}
	members, err := master.ListHostStatus()
	if err != nil {
		return fmt.Errorf("マスターのノード一覧を取得できません: %w", err)
	}
	for _, m := range members {
		if derefString(m.NodeName) == cfg.NodeName {
			return fmt.Errorf("node_name %q は、既にクラスタへ登録されています", cfg.NodeName)
		}
		if derefString(m.HostId) == hostID {
			return fmt.Errorf("HOSTID %s は、クラスタ内のノード %q と重複しています（/etc/hostid を変更してください）", hostID, derefString(m.NodeName))
		}
	}
	if _, err := master.GetOvnCentral(); isNotFound(err) {
		return fmt.Errorf("マスター (%s) に OVN central が登録されていないため、クラスタへ参加できません。既存ノードの marmotd を更新して再起動してから実行してください", masterNode)
	} else if err != nil {
		return fmt.Errorf("マスターの OVN central 情報を取得できません: %w", err)
	}
	// 未更新のノードは従来の最小 HOSTID 判定で ovn-remote を変更するため、全稼働ノードの対応を確認する
	candidates, err := master.ListSchedulerElectionCandidates()
	if err != nil {
		return fmt.Errorf("マスターのリーダー選挙の参加ノードを取得できません: %w", err)
	}
	if legacy := legacyActiveMembers(members, candidates, time.Now()); len(legacy) > 0 {
		return fmt.Errorf("リーダー選挙に未対応のノードがあるため、クラスタへ参加できません。全ノードの marmotd を更新して再起動してから実行してください: %s", strings.Join(legacy, ", "))
	}

	// 共有設定が登録されているクラスタでは、marmotd.json をノード固有の項目だけにする。
	// 登録されていない（共有設定の導入前に作られた）クラスタでは、従来どおり、overlay_mtu を書く
	shared, err := ReadClusterSharedConfig(master, cfg.NodeName)
	if err != nil {
		return err
	}
	localRaw, err := os.ReadFile(env.ConfigPath)
	if err != nil {
		return err
	}
	var newConfig []byte
	var configLine string
	var warnings []string
	if shared == nil {
		newConfig, err = updateJSONValues(localRaw, map[string]any{
			"etcd_url":                   masterURL,
			"default_underlay_interface": iface,
			"overlay_mtu":                guestMTU,
		})
		if err != nil {
			return fmt.Errorf("%s の更新に失敗: %w", env.ConfigPath, err)
		}
		configLine = fmt.Sprintf("etcd_url=%s, default_underlay_interface=%s, overlay_mtu=%d（%s の MTU %d - Geneve オーバーヘッド %d）",
			masterURL, iface, guestMTU, iface, underlayMTU, GeneveOverhead)
	} else {
		var moved, unclassified []string
		newConfig, moved, unclassified, err = NodeSideConfig(localRaw, masterURL, iface)
		if err != nil {
			return fmt.Errorf("%s の更新に失敗: %w", env.ConfigPath, err)
		}
		configLine = fmt.Sprintf("etcd_url=%s, default_underlay_interface=%s。overlay_mtu は書かず、クラスタの共有設定の値を使う", masterURL, iface)
		if len(moved) > 0 {
			configLine += fmt.Sprintf("\n  %s から、共有項目 %d 件を削除し、クラスタの共有設定の値を使う（元の内容は %s.bak と %s.pre-join へ退避）: %s",
				env.ConfigPath, len(moved), env.ConfigPath, env.ConfigPath, strings.Join(moved, ", "))
		}
		diffs, err := HostBridgeDifferences(localRaw, shared)
		if err != nil {
			return err
		}
		for _, d := range diffs {
			warnings = append(warnings, "host-bridge の設定がクラスタと異なります。クラスタの値が使われ、このノードの値は破棄されます（"+d.String()+"）")
		}
		mtu, err := CheckOverlayMTU(guestMTU, shared)
		if err != nil {
			return err
		}
		if mtu.TooSmall() {
			warnings = append(warnings, fmt.Sprintf("%s（%s の MTU %d）。このノード上のゲストが大きなパケットを送ると、通信できなくなります", mtu, iface, underlayMTU))
		}
		if len(unclassified) > 0 {
			warnings = append(warnings, "共有項目か、ノード固有項目か、分類できないキーがあります。ノード側に残します: "+strings.Join(unclassified, ", "))
		}
	}
	cache := ClusterConfigCacheFor(cfg.NodeName, shared)

	summary := fmt.Sprintf(`以下の変更を行います。
  %s と %s を停止し、ローカルの %s を無効化（disable --now）
  %s: %s
`, MarmotUnit, EtcdUnit, EtcdUnit, env.ConfigPath, configLine)
	if cache != nil {
		summary += fmt.Sprintf("  共有設定のキャッシュを %s へ書き込み\n", env.CachePath)
	}
	summary += fmt.Sprintf(`  %s を起動し、マスターの etcd へノード %s が登録されることを確認
  このノード上の既存の管理対象は引き継がれません（0 件であることを確認済み）
`, MarmotUnit, cfg.NodeName)
	for _, w := range warnings {
		summary += "  警告: " + w + "\n"
	}
	_, _ = fmt.Fprint(out, summary)

	if opts.DryRun {
		_, _ = fmt.Fprintln(out, "--dry-run が指定されたため、何も変更しません。")
		return nil
	}

	if opts.Confirm != nil && !opts.Confirm(summary) {
		return fmt.Errorf("中止しました")
	}

	// 以降は失敗したら、元のシングルノード構成へ戻す
	marmotWasActive := env.UnitActive(MarmotUnit)
	marmotTouched, etcdDisabled := false, false
	var marmotStartedAt time.Time
	var cfgBackup, cacheBackup *fileBackup
	rollback := func(cause error) error {
		_, _ = fmt.Fprintf(out, "エラー: %v\n", cause)
		if !marmotStartedAt.IsZero() {
			if errs := env.marmotErrors(marmotStartedAt); len(errs) > 0 {
				_, _ = fmt.Fprintf(out, "%s が出力したエラー（新しい順。詳細は journalctl -u %s）:\n", MarmotUnit, MarmotUnit)
				for _, msg := range errs {
					_, _ = fmt.Fprintf(out, "  %s\n", msg)
				}
			}
		}
		_, _ = fmt.Fprintln(out, "元のシングルノード構成へ戻します。")
		report := func(err error) {
			if err != nil {
				_, _ = fmt.Fprintf(out, "ロールバック失敗: %v\n", err)
			}
		}
		if marmotTouched {
			// 停止後に、マスターへ残った自ノードの follower と情報を削除する。
			// いずれかが失敗したら構成を復元せず中断し、再試行できるようにする
			if err := env.Systemctl("stop", MarmotUnit); err != nil {
				return fmt.Errorf("cluster join のロールバックに失敗しました（%s を停止できないため構成を復元していません。解消後に再実行してください）: %w", MarmotUnit, err)
			}
			if err := master.DeleteFollowerNetworks(cfg.NodeName); err != nil {
				return fmt.Errorf("cluster join のロールバックに失敗しました（follower ネットワークを削除できないため構成を復元していません。解消後に再実行してください）: %w", err)
			}
			if err := master.DeleteHostStatus(cfg.NodeName); err != nil {
				return fmt.Errorf("cluster join のロールバックに失敗しました（HostStatus を削除できないため構成を復元していません。解消後に再実行してください）: %w", err)
			}
		}
		if cfgBackup != nil {
			report(cfgBackup.restore())
		}
		if cacheBackup != nil {
			report(cacheBackup.restore())
		}
		if etcdDisabled {
			if err := env.Systemctl("enable", "--now", EtcdUnit); err != nil {
				report(err)
			} else {
				report(env.waitEtcd(ctx, currentURL))
			}
		}
		if marmotTouched && marmotWasActive {
			report(env.Systemctl("restart", MarmotUnit))
		}
		return fmt.Errorf("cluster join に失敗しました（元の構成へ戻しました）: %w", cause)
	}

	// 3. ローカル構成の変更
	cfgBackup, err = backupFile(env.ConfigPath)
	if err != nil {
		return err
	}
	if marmotWasActive {
		marmotTouched = true
		if err := killMarmot(env); err != nil {
			return rollback(err)
		}
	}
	etcdDisabled = true
	if err := env.Systemctl("disable", "--now", EtcdUnit); err != nil {
		return rollback(err)
	}
	if err := writeFileAtomic(env.ConfigPath, newConfig, cfgBackup.mode); err != nil {
		return rollback(err)
	}
	if cache != nil {
		if cacheBackup, err = backupFile(env.CachePath); err != nil {
			return rollback(err)
		}
		if err := marmotd.WriteClusterConfigCache(env.CachePath, *cache); err != nil {
			return rollback(fmt.Errorf("共有設定のキャッシュを書き込めません: %w", err))
		}
	}

	// 4. marmotd の起動
	marmotTouched = true
	marmotStartedAt = env.Now()
	if err := env.Systemctl("start", MarmotUnit); err != nil {
		return rollback(err)
	}
	if err := env.waitUnitActive(ctx, MarmotUnit); err != nil {
		return rollback(err)
	}

	// 5. 登録の確認
	var statuses []api.HostStatus
	err = env.waitFor(ctx, "ノード "+cfg.NodeName+" のクラスタへの登録", func() error {
		list, err := master.ListHostStatus()
		if err != nil {
			return err
		}
		for _, st := range list {
			if derefString(st.NodeName) == cfg.NodeName {
				statuses = list
				return nil
			}
		}
		return fmt.Errorf("node %s is not registered yet", cfg.NodeName)
	})
	if err != nil {
		return rollback(err)
	}

	// leave は .bak を上書きするため、join 前の内容は別のファイルにも保存する
	if cfgBackup.existed {
		orig, err := os.ReadFile(env.ConfigPath + ".bak")
		if err == nil {
			err = writeFileAtomic(env.ConfigPath+".pre-join", orig, cfgBackup.mode)
		}
		if err != nil {
			_, _ = fmt.Fprintf(out, "警告: join 前の設定を %s.pre-join へ保存できませんでした: %v\n", env.ConfigPath, err)
		}
	}

	_, _ = fmt.Fprintf(out, "クラスタに編入しました。\nCLUSTER-ID: %s\n", masterInfo.ClusterId)
	printNodes(out, statuses)
	return nil
}

// killMarmot は、marmotd の終了処理を待たずに SIGKILL で即時停止する。
// marmot.service は Restart=always のため、先に stop を要求して再起動を抑止してから kill する。
func killMarmot(env *Env) error {
	if err := env.Systemctl("stop", "--no-block", MarmotUnit); err != nil {
		return err
	}
	// 既に終了していて kill できない場合があるため、結果は最後の stop で確認する
	_ = env.Systemctl("kill", "-s", "SIGKILL", MarmotUnit)
	return env.Systemctl("stop", MarmotUnit)
}

// legacyActiveMembers は、稼働中でリーダー選挙に立候補していないノード名を返す。
func legacyActiveMembers(members []api.HostStatus, candidates []string, now time.Time) []string {
	elected := make(map[string]bool, len(candidates))
	for _, c := range candidates {
		elected[strings.TrimSpace(c)] = true
	}
	var legacy []string
	for _, m := range members {
		name := strings.TrimSpace(derefString(m.NodeName))
		if name == "" || m.LastUpdated == nil || !m.LastUpdated.After(now.Add(-30*time.Second)) || elected[name] {
			continue
		}
		legacy = append(legacy, name)
	}
	sort.Strings(legacy)
	return legacy
}
