# Marmot コントローラーの課題・改善候補

この文書は、現在の実装から読み取れる運用上のリスクと保守性の改善候補をまとめたものです。提案はコード上の挙動を根拠にしていますが、すべてが再現確認済みの障害という意味ではありません。修正に着手する際は、影響範囲と既存仕様を確認し、回帰テストを追加してください。

優先度の目安:

- **高**: 条件によってデータ消失、サービス中断、またはリソース収束の停止につながる可能性がある。
- **中**: 復旧遅延、不要なリソース残存、または規模拡大時の性能・運用負荷につながる可能性がある。
- **低**: 可観測性やコード保守性の改善。

## 共通の課題

1. **周期ポーリングと全件処理の拡張性** — 多くのループが数秒ごとにリソース一覧を取得して順次処理します。リソース数や外部操作時間が増えると、変更検知の遅延や 1 回の reconcile の長時間化につながります。etcd watch / work queue の導入、処理時間・キュー長の計測、上限付き並列処理を段階的に検討します。例: [scheduler-controller.go](../pkg/controller/scheduler-controller.go#L73)、[network-controller.go](../pkg/controller/network-controller.go#L105)。
2. **状態書き込み失敗の扱いが不統一** — 一部の遷移では DB 更新エラーを無視しています。外部操作の成功後に状態だけ更新できない場合、実体と etcd の状態が食い違い、次の reconcile が二重実行・誤判定する可能性があります。ステータス更新の失敗を共通のログ／メトリクスへ記録し、必要な操作を安全に再実行できるようにします。例: [volume-controller.go](../pkg/controller/volume-controller.go#L203)、[gateway-controller.go](../pkg/controller/gateway-controller.go#L360)、[kubernetes-engine-controller.go](../pkg/controller/kubernetes-engine-controller.go#L226)。
   - **取り組み状況（Gateway、VPN Gateway、ALB、NLB、MKE は対応済み、Network は対象外）**: 状態更新の失敗を必ず構造化ログに残すようにしました。共通ヘルパー [logStatusUpdateError](../pkg/controller/status-update.go) を呼ぶ `setStatus` を各コントローラーに追加し、`_ = c.db.Update…` を `_ = c.setStatus(…)` に置き換えています。状態遷移、再試行回数、待機時間は変えていません。詳細は、後述の「共通の課題 8」の対応状況を参照してください。
     | 対象 | 置換箇所 | PR | 対応コミット |
     |---|---|---|---|
     | 共通ヘルパー、Gateway | 25 | #807 | [c1cebc99](https://github.com/takara9/marmot/commit/c1cebc99952ee84585c8f111c9153ae25bb772d7) |
     | VPN Gateway | 27 | #808 | [695168b6](https://github.com/takara9/marmot/commit/695168b6f310e735053325386fe69fd4c2551fdc) |
     | ALB、NLB、MKE | 42、31、18 | #809 | [498739ae](https://github.com/takara9/marmot/commit/498739ae363b4a47ef4f52944cd5ad2b82c29171) |
   - **対象外**: Network は、DB 層で失敗を既にログに出しているため、コードを変更していません。Server、Volume、Image は、従来からエラーを確認しています。
   - **残る課題**: メトリクスのカウンターは未導入です。実際の etcd で書き込みを失敗させる自動テストは整備していません。ALB、NLB、MKE のコントローラーには、状態遷移を検証するテストが少なく、置換が機械的であることで担保しています。ほかのコントローラーに、結果を捨てているラベル更新（例: ALB の `resetApplicationLoadBalancerAgentStateReadSuccesses`）が残っています。
3. **複数ステップ操作の進捗可視性** — VM 作成・Ansible・IPAM 解放など複数の副作用がある処理は、段階ごとの完了状態や所要時間を一貫して追跡できる仕組みがあると、障害時の原因特定と安全な再試行が容易になります。
4. **外部コマンドのタイムアウトとキャンセルが統一されていない**（優先度: 高〜中） — `exec.CommandContext` を使う箇所（ceph、lvm、`virt-customize`、`ovn-nbctl` / `ovn-sbctl`、`ip netns exec … curl` など）と、期限なしの `exec.Command` を使う箇所が混在します。`context.WithTimeout` を使う箇所も、親が `context.Background()` のため、コントローラーの `Stop()` や marmotd の停止とは連動しません。直列の制御ループでは、1 件のハングが同じコントローラーの全リソースを止めます。
   - **高 — 制御ループを止め得る箇所**:
     - `ansible-playbook`: [runAnsiblePlaybookWithLogging](../pkg/controller/ansible-playbook-log.go#L96) は期限もキャンセルもなく `cmd.Run()` で待ちます。Gateway、VPN Gateway、ALB、NLB が使います。渡しているのは SSH の `ConnectTimeout=5` だけで、接続後のハングは防げません。
     - ALB の `ssh`: agent 状態の読み取り（[application-load-balancer-ansible.go](../pkg/controller/application-load-balancer-ansible.go#L185)）と設定ハッシュの取得（[application-load-balancer-ansible.go](../pkg/controller/application-load-balancer-ansible.go#L241)）が、期限も `ConnectTimeout` もなしで毎周期の reconcile から呼ばれます。
     - MKE コントロールプレーンのホスト操作: `systemctl`（[kubernetes-engine-etcd-systemd.go](../pkg/controller/kubernetes-engine-etcd-systemd.go#L37)）、`ip` / `ovs-vsctl`（[kubernetes-engine-control-plane-network_linux.go](../pkg/controller/kubernetes-engine-control-plane-network_linux.go#L45)）、`iptables` / `sysctl`（[kubernetes-engine-control-plane-nat_linux.go](../pkg/controller/kubernetes-engine-control-plane-nat_linux.go#L17)）。
     - ジョブ実行: [db-job.go](../pkg/db/db-job.go#L261) はユーザー指定のコマンドを期限なしで実行します。
   - **中 — marmotd 本体のホスト操作**: `qemu-img` ほか（[qcow.go](../pkg/qcow/qcow.go#L17)）、ゲストのセットアップ（`qemu-nbd`、`mount`、`kpartx`、`parted`、`partprobe`、`udevadm settle`。[setup-linux.go](../pkg/util/setup-linux.go#L446)）、`genisoimage`（[cloud-init.go](../pkg/marmotd/cloud-init.go#L71)）、`targetcli`（[volumes.go](../pkg/marmotd/volumes.go#L26)）、`ovs-vsctl` / `ovs-ofctl`（[ovs.go](../pkg/networkfabric/ovs.go#L47)）、`netplan apply` / `virsh net-*`（[hostbridge.go](../pkg/util/hostbridge.go#L396)）。NBD デバイスの操作がハングすると、マウントや NBD 接続が残り、`defer` の後片付けも期限なしです。
   - **補助コントローラー**: mke-lb-controller の `haproxy -c` と `systemctl reload` / `restart`（[haproxy.go](../cmd/mke-lb-controller/haproxy.go#L70)）。marmot-lb-agent は「marmotd 外の補助コントローラー」の節を参照してください。
   - **対応案**: 共通ヘルパー（context、既定のタイムアウト、出力サイズの上限、エラーへの stderr 付与）を用意します。コントローラーの停止と連動する親 context を渡します。`ansible-playbook` や `ssh` は子プロセスを生成するため、プロセスグループ単位の停止（`Setpgid`、`WaitDelay`）が必要です。`ssh` には `ConnectTimeout` と `ServerAliveInterval` を付けます。
   - **対応済みに近いもの**: MKE ノードへの SSH 実行は、ダイヤル 10 秒、コマンド 5 分のタイムアウトがあり、期限切れで接続ごと強制クローズします（[kubernetes-engine-node-ssh.go](../pkg/controller/kubernetes-engine-node-ssh.go#L20)）。
5. **グレースフルシャットダウンがない**（優先度: 高） — marmotd は SIGTERM / SIGINT を受けても、各処理を止める順序が決まっていません（[marmotd-main.go](../cmd/marmotd/marmotd-main.go)）。
   - `signal.Notify` / `signal.NotifyContext` がありません。
   - 各コントローラーの `Stop()` は、起動時の戻り値を `_` に捨てているため、どこからも呼ばれません。
   - API サーバーは `e.Start()` / `e.StartTLS()` で起動し、`e.Shutdown()` を呼びません。処理中のリクエストを待たずに終了します。
   - 内部 DNS は `context.Background()` で起動しており、止める手段がありません。
   - `defer` で行っているログの flush と telemetry の終了は、`e.Start()` が戻らないため、SIGTERM では実行されません。etcd クライアントを閉じる処理（`Server.Close()`）も呼ばれません。
   - [marmot.service](../cmd/marmotd/marmot.service) は `ExecStart=/bin/sh -c "cd …; marmotd …"` で `exec` を使わず、SIGTERM が marmotd 本体に届かない可能性があります。`KillMode` と `TimeoutStopSec` の指定もないため、停止は cgroup 全体への SIGTERM と 90 秒後の SIGKILL になります。`Restart=always` なので、`systemctl restart` のたびに強制終了が起きます。
   - **影響**: 状態遷移の途中での中断（項目 6）、`ansible-playbook`、`qemu-nbd` + `mount`、`genisoimage`、`virt-customize` など子プロセスと一時リソースの残留、書き込み系 API の打ち切り、ログと telemetry の取りこぼし。
   - **注意**: 停止時に VM や libvirt のドメインは止めません。対象は marmotd 自身のプロセスだけです。進行中の長時間処理を待ち切れない場合は、期限付きで諦める必要があります。
   - **対応案**: `main` で `signal.NotifyContext(SIGTERM, SIGINT)` を受け、次の順で停止します。(1) API の新規受付を止める（`e.Shutdown(ctx)`、期限 10〜30 秒）、(2) 各コントローラーの `Stop()`（戻り値を保持する）、(3) 外部コマンドを context で期限付きキャンセル（項目 4 が前提）、(4) 内部 DNS の停止、(5) telemetry とログの flush、(6) etcd のクローズ。systemd は `exec marmotd …` にし、`TimeoutStopSec` をコントローラーの停止にかかる最長時間より少し長く設定します。
6. **再起動後の「途中状態」の回復方針がコントローラーごとに違う**（優先度: 中〜高） — 同じ目的の状態でも、再起動後の結果が次のように分かれます。
   | 方式 | コントローラー | 再起動後の挙動 |
   |---|---|---|
   | A. 状態から冪等に再開する | Network、Gateway、VPN Gateway、ALB、NLB、MKE | 実体の有無を確認して続きを進める。Gateway 系は `AnsibleRetries` と `ConfiguringSince` をラベルに永続化しており、再起動後も継続する |
   | B. 自動再開せず `ERROR` にする | Server（[server-controller.go](../pkg/controller/server-controller.go#L385)） | `PROVISIONING` は、再起動後に `ERROR` になり、再作成を求める |
   | C. 何もしないか、時間で整理する | Image（[image-controller.go](../pkg/controller/image-controller.go#L193)）、Volume（[volume-controller.go](../pkg/controller/volume-controller.go#L18)） | Image の `CREATING` は実装がなく、再起動で作成 goroutine が失われて滞留する。Volume の `PROVISIONING` / `ERROR` は、最終更新から 10 分で自動削除される |
   | D. 失敗すると `ERROR` に遷移する | Network の `PROVISIONING` 再開失敗、Server の `STARTING` / `STOPPING` | 以後の回復は `ERROR` の扱いに依存する。Server の `ERROR` は何もしない分岐（[server-controller.go](../pkg/controller/server-controller.go#L314)）で、Network の `ERROR` は自動復旧を試みる |
   - **問題点**: (1) 同じ「再起動」で結果が 3 通りに分かれ、ユーザーが予測できない。(2) 再試行の上限と永続化が一貫しない（Gateway 系はラベルに永続化するが、Server、Image、Volume にはなく、Volume の再試行はメモリ上だけ）。(3) 「進行中」か「中断された」かを判定する材料がバラバラ（Volume は更新日時だけ、Gateway 系は `ConfiguringSince` ラベル、Server と Image には判別情報がない）。(4) `ERROR` が終端のコントローラーと、自動復旧するコントローラーが混在する。
   - **対応案**: (1) 各 `PROVISIONING` 系の状態を「冪等に再開できる」と「再開できないので `FAILED` にして理由を残す」に分類して明文化する。(2) 開始時刻、所有ノード、最終 heartbeat などの共通の進行情報を、ステータスまたはラベルに持たせる。(3) 再試行の上限とバックオフを、Gateway 系の `AnsibleRetries` を参考に、永続化された共通の仕組みにする。(4) 移行は Image の `CREATING`、Server の `PROVISIONING`、Volume の `PROVISIONING` の順で揃える。方針の決定が先で、実装はその後です。
7. **複数ノード動作時の排他が統一されていない**（優先度: 中〜高） — 排他の仕組みが 3 層に分かれ、層ごとに方式が違います。
   - **担当ノードの判定**: 共通の [evaluateNodeAssignment](../pkg/controller/node-filter.go#L16)（`metadata.nodeName` を照合し、未設定は「担当なし」）を Server、Volume、Image、Network、Gateway、VPN Gateway、ALB、NLB が使います。**MKE は独自実装**で、`nodeName` 未設定を「自分が担当」とみなします（[isKubernetesEngineOwnerHost](../pkg/controller/kubernetes-engine-controller.go#L606)）。`nodeName` が未設定のデータが残っていると、複数ノードが同時にコントロールプレーンを構築し得ます（コード上のコメントもスプリットブレインを懸念しています）。
   - **担当ノードの決め方が 3 通り**: API の作成時に受け付けたノードを `assignNodeNameIfUnset` で割り当てる（Network、Gateway、ALB、NLB）、スケジューラーのリーダーが割り当てる（Server）、iSCSI サーバーのノードを探して割り当てる（Volume）。Server は、VM コントローラーの `ResolveAndAssignServerNodeByStorage`（[server.go](../pkg/marmotd/server.go#L272)。ストレージ制約や `nodeName` 指定がある場合だけ割り当て、`UpdateServer` で書き込む）と、スケジューラーの `AssignNodeToServer`（`CAS` 付き、設定済みならスキップ）の 2 経路があります。
   - **リーダー選出（etcd の選挙へ変更済み）**: 以前は、アクティブな HostStatus のうち `HostId` 最小のノードを Scheduler と Network のリーダーとしていました。etcd のリースやロックを使わないため、ハートビートの遅延や HostStatus の一時的なずれで、2 ノードが同時にリーダーを名乗り得ました。現在は、etcd の選挙（`concurrency.Election`、キー `/marmot/election/scheduler`）で選ばれたノードだけがリーダーです（[leader_election.go](../pkg/marmotd/leader_election.go)、[scheduler.go](../pkg/marmotd/scheduler.go#L35)）。リースの TTL は 15 秒で、etcd とのセッションが失効するとリーダー情報を破棄して再度立候補し、リーダーの停止時は TTL 経過後に別ノードへ移ります。HOSTID は重複さえしなければよく、大小はリーダーに影響しません。`mactl cluster join` は、リーダー選挙に未対応の稼働ノードがあると参加を拒否します（[join.go](../pkg/clusteradm/join.go#L142)）。**制約**: 旧リーダーの操作を拒否するフェンシングトークンはありません。ほかのコントローラーにはリーダーの概念がなく、「1 ノードだけでよい処理」の仕組みが分かれています。
   - **データ更新の排他**: `LockKey`（etcd の分散ミューテックス）と `PutJSONCAS`（ModRevision による楽観排他）の併用が基本ですが、使い方に差があります。Network の `UpdateVirtualNetworkStatus` は戻り値がなく、失敗が呼び出し元に伝わりません。`UpdateServerStatus` は競合時に上限なしで再試行します。[LockKey](../pkg/db/db-etcd.go#L140) は共有の `Database` のフィールド `d.Mutex` に毎回代入するため、1 つの `Database` を複数の goroutine（API ハンドラーなど）で共有すると、フィールドへの書き込みが競合します（戻り値のミューテックスで解放するため、通常は動作します）。
   - **フェイルオーバーがない**: リソースは担当ノードに固定され、そのノードが停止しても、別ノードが引き継ぎません。例外は mgmt ネットワークの head 引き継ぎだけです。
   - **対応案**: (1) MKE の `nodeName` 未設定時の扱いを共通関数と揃える（または共通関数で選べるようにする）。(2) リーダー選出は etcd の選挙で導入済み。残る課題として、フェンシングトークンを導入する。(3) 状態更新の API を共通化する（`CAS` 付き、競合時は上限付きで再試行、戻り値でエラーを返す）。(4) 担当ノード障害時のフェイルオーバー方針（自動か手動か）を決める。
8. **状態更新エラーを握りつぶしている箇所が、コントローラーごとに偏在していた（対応済み。Network は対象外）**（優先度: 低。残るのは可観測性の拡充のみ） — 項目 2 の実測と、その対応結果です。当初は、`pkg/controller/` の本体コードで、状態更新の失敗を呼び出し元で扱っていない箇所が、次のとおり 143 箇所ありました。Server、Volume、Image は、従来からエラーを確認しています。現在は、Gateway 系と MKE の 5 コントローラーで、すべて失敗をログに記録します（`pkg/controller/` に `_ = …db.Update…` は 0 件です）。
   | コントローラー | 当初の箇所数 | 現状 | PR | 対応コミット |
   |---|---|---|---|---|
   | ALB | 42 | 対応済み（`setStatus` 経由でログに記録） | #809 | [498739ae](https://github.com/takara9/marmot/commit/498739ae363b4a47ef4f52944cd5ad2b82c29171) |
   | NLB | 31 | 同上 | #809 | 同上 |
   | VPN Gateway | 27 | 同上 | #808 | [695168b6](https://github.com/takara9/marmot/commit/695168b6f310e735053325386fe69fd4c2551fdc) |
   | Gateway | 25 | 同上 | #807 | [c1cebc99](https://github.com/takara9/marmot/commit/c1cebc99952ee84585c8f111c9153ae25bb772d7) |
   | MKE | 18 | 同上 | #809 | [498739ae](https://github.com/takara9/marmot/commit/498739ae363b4a47ef4f52944cd5ad2b82c29171) |
   | Network | 27 | 対象外（DB 層で既にログされる。下記参照） | — | — |
   - **当初の形態**: (a) 戻り値を `_ =` で捨てる（Gateway 系、MKE）。DB 側の [UpdateGatewayStatusWithMessage](../pkg/db/db-gateway.go#L302) は、失敗してもログを出さずにエラーを返すだけなので、**書き込み失敗がログにも残りませんでした**。(b) 戻り値がない（Network）。エラーは DB 層で `slog.Error` に出しており、ログには残っています。
   - **実害の見立て**: 多くの遷移は、失敗しても状態が古いまま残り、次の reconcile で同じ条件が再判定されて再試行されます（例: `ACTIVE` → `CONFIGURING` は、設定ハッシュの差が残るため再検知されます）。そのため主な問題は、状態が食い違うことではなく、**失敗に気づけないこと**でした。例外は、外部操作（ansible など）が成功した後に状態だけ書けない場合で、次の周期で再実行されます（playbook は冪等ですが無駄な実行です）。
   - **実施内容**: 共通ヘルパー [logStatusUpdateError](../pkg/controller/status-update.go) を追加し、各コントローラーに、これを呼ぶ `setStatus` を置きました。`_ = c.db.Update…` を `_ = c.setStatus(…)` に置き換え、失敗時にリソース種別、ID、遷移先の状態、エラーを構造化ログ（`slog.Error`）に出します。**状態遷移、再試行回数、待機時間は変えておらず、ログが増える以外の挙動は変わりません**。すでにエラーを確認してログを出していた箇所（`PROVISIONING` などへの更新）は、そのままにしています。
   - **Network を対象外とした理由**: Network の状態更新（[UpdateVirtualNetworkStatusWithMessage](../pkg/db/db-virtual_network.go#L384)）は、DB 層で失敗を既にログに出しています（更新の失敗は `slog.Error`、対象の消失は `slog.Warn`、競合は再試行）。27 箇所に、成否で処理を変えるべき箇所は見当たりません（失敗しても次の周期で再判定されます）。一方、DB 関数の戻り値を `error` に変えると、[network.go](../pkg/marmotd/network.go)（15 箇所）、[network_management.go](../pkg/marmotd/network_management.go)（1 箇所）、テスト 3 ファイルにも影響が広がり、二重にログを出すことにもなるため、コードは変更しません。成否で処理を変える必要が生じた場合に、改めて検討します。
   - **残る課題**:
     - メトリクスのカウンターは未導入です。
     - 実際の etcd で書き込みを失敗させる自動テストは整備していません。ヘルパーの単体テストのみです（[status-update_test.go](../pkg/controller/status-update_test.go)）。
     - ALB、NLB、MKE のコントローラーには、状態遷移を検証するテストが少なく、置換が機械的であることで担保しています。
     - 結果を捨てているラベル更新が残っています（例: ALB の `resetApplicationLoadBalancerAgentStateReadSuccesses`、NLB の `handleNetworkLoadBalancerConfigFailure` 内の `updateNetworkLoadBalancerLabels`）。これは状態更新ではないため、今回の対象外です。
9. **バックグラウンド goroutine の管理が不足している**（優先度: 中〜高） — 各コントローラーのループは `stopChan` / `doneChan` / `stopOnce` で停止と待機ができますが（etcd watch の goroutine も context のキャンセルと待機が揃っています）、それ以外の goroutine は追跡も停止もできません。
   - **未追跡の goroutine**: Image コントローラーは、作成と同期の処理を 4 箇所の `go func` で起動します（[image-controller.go](../pkg/controller/image-controller.go#L163)、[image-controller.go](../pkg/controller/image-controller.go#L173)、[image-controller.go](../pkg/controller/image-controller.go#L184)、[image-controller.go](../pkg/controller/image-controller.go#L293)）。`WaitGroup` や `doneChan` に登録されておらず、親の context は `context.Background()` のため `Stop()` と連動しません。`Stop()` が戻っても動き続け、並列数にも上限がありません。
   - **同期 goroutine の重複起動**: [startFollowerSync](../pkg/controller/image-controller.go#L270) は、`CREATING` への状態更新に失敗しても、ログを出すだけで `return` せずに goroutine を起動します。`IMAGE_WAITING` は毎周期処理されるため、更新が失敗し続けると、同じ Image の同期 goroutine が周期ごとに増える可能性があります。`PENDING` 側は更新失敗時に `continue` するため安全です。**未再現**です。
   - **内部 DNS の停止が呼ばれない**: [StartInternalDNSServer](../pkg/internal-dns/dns-server.go#L80) には `ctx.Done()` を待つ停止用の goroutine がありますが、main は `context.Background()` を渡しており（[marmotd-main.go](../cmd/marmotd/marmotd-main.go#L189)）、キャンセルされません。停止の完了を待つ手段もありません。
   - **`Stop()` の待機に期限がない**: 各コントローラーの `Stop()` は `<-c.doneChan` を期限なしで待ちます（例: [server-controller.go](../pkg/controller/server-controller.go#L168)）。外部コマンドがハングしたループがあると、停止も戻りません。さらに `Stop()` は main から呼ばれていません（共通の課題 5）。
   - **panic からの保護がない**: テスト以外のコードに `recover()` がありません。コントローラーのループ、Image の作成、DNS、watch のどの goroutine で panic が起きても、marmotd プロセス全体が停止し、`PROVISIONING` 中の処理の中断（共通の課題 6）も同時に起きます。1 件のリソースの不正なデータで、全コントローラーが止まる可能性があります。
   - **管理方法が統一されていない**: `sync.WaitGroup` を使うのは [loki_slog.go](../pkg/marmotd/loki_slog.go) だけで、ほかはチャンネルで個別に待つ方式です。ログ送信の flush は、main の `defer` が SIGTERM で実行されないため、機能しません（共通の課題 5）。
   - **管理できている箇所**: API キー掃除用の goroutine（`cleanupCancel` / `cleanupDone`。ただし `Server.Close()` が呼ばれていません）、mgmt DNS のフォワーダー（セマフォで同時数を制限）、MKE ノードへの SSH 実行（タイムアウトで接続ごと閉じて goroutine を終了）。
   - **対応案**: (1) Image の作成と同期を、`WaitGroup` と、`Stop()` でキャンセルされる親 context で管理する。(2) 状態更新に成功した場合だけ goroutine を起動する（`startFollowerSync`）、または処理中の ID を記録して二重起動を防ぐ。(3) 内部 DNS に、キャンセル可能な context を渡し、停止完了を待つ。(4) `Stop()` の待機にタイムアウトを付け、超過をログに出す。(5) goroutine の入口に `recover` 付きの共通ラッパーを置き、ログを出して、対象リソースを `ERROR` にするか継続する。(6) Image の作成にセマフォまたはワーカープールを導入し、並列数を制限する。(1)(3)(4) は外部コマンドの期限とキャンセル（共通の課題 4）とグレースフルシャットダウン（共通の課題 5）が前提または同時対応です。
10. **管理対象 VM への SSH でホスト鍵を検証していない**（優先度: 中〜高、セキュリティ） — marmotd が VM へ SSH で接続するすべての経路で、ホスト鍵を検証しません。
   | 経路 | 設定 | 接続先 |
   |---|---|---|
   | MKE ノードへの SSH（Go の `x/crypto/ssh`） | `ssh.InsecureIgnoreHostKey()`（[kubernetes-engine-node-ssh.go](../pkg/controller/kubernetes-engine-node-ssh.go#L616)） | MKE ノード VM |
   | Gateway の ansible | `StrictHostKeyChecking=no`、`UserKnownHostsFile=/dev/null`（[gateway-ansible.go](../pkg/controller/gateway-ansible.go#L202)） | Gateway VM（`BindPublicIpAddress`） |
   | VPN Gateway の ansible | 同上（[vpn-gateway-ansible.go](../pkg/controller/vpn-gateway-ansible.go#L194)） | VPN Gateway VM |
   | NLB の ansible | 同上（[network-load-balancer-ansible.go](../pkg/controller/network-load-balancer-ansible.go#L179)） | NLB VM |
   | ALB の ansible | 同上（[application-load-balancer-ansible.go](../pkg/controller/application-load-balancer-ansible.go#L160)） | ALB VM |
   | ALB の `ssh`（状態読み取りとハッシュ取得） | 同上（[application-load-balancer-ansible.go](../pkg/controller/application-load-balancer-ansible.go#L180)、[application-load-balancer-ansible.go](../pkg/controller/application-load-balancer-ansible.go#L236)） | ALB VM |
   | mactl の `server ansible` | `ANSIBLE_HOST_KEY_CHECKING=False`、`UserKnownHostsFile=/dev/null`（[server_ansible.go](../cmd/mactl/cmd/server_ansible.go#L500)） | ユーザーの VM |
   - **状況**: いずれの経路でも鍵は保存も照合もされません。MKE ノードの箇所には、「使い捨ての VM で、事前にホスト鍵を検証する手段がない」ため無視する、というコメントがあります。
   - **影響**: 接続先のなりすましと中間者攻撃を検知できません。接続は root 権限で、ansible による設定の適用、`/etc` 配下への書き込み、MKE のクラスタ証明書や admin の kubeconfig の配布を行います。鍵認証のため秘密鍵そのものは漏れませんが、偽のホストへ設定やファイルを渡す、結果を偽装して `ACTIVE` と誤認させる、といった影響があります。Gateway は接続先がホストブリッジ上の公開側アドレスで、他の経路より外部に近く、攻撃面が広くなります。
   - **検証が難しい背景**: VM は cloud-init で作られ、初回起動時にゲスト側でホスト鍵が生成されます。marmotd 側にはその鍵を知る手段がなく、cloud-init で `ssh_keys` / `ssh_genkeytypes` / `phone_home` を指定する処理も `pkg/` 配下に見当たりません。`UserKnownHostsFile=/dev/null` のため、初回の鍵も保存されず、初回接続で信頼する方式（TOFU）にも必要な情報が残りません。
   - **対応案**: (1) 事前配布: marmotd が VM ごとにホスト鍵ペアを生成して cloud-init の `ssh_keys` で注入し、公開鍵を DB（VM のメタデータ）に保存して接続時に照合する。最も確実。(2) TOFU: 初回接続で得た鍵を DB に保存し、2 回目以降は照合する。鍵が変わったら失敗または `ERROR` にする。実装は小さいが、VM の再作成時に保存した鍵を更新する必要がある。(3) 実装: Go 側は `HostKeyCallback`（`ssh.FixedHostKey` または DB を引く独自のコールバック）を実装する。ansible と `ssh` コマンドは、`known_hosts` ファイルを用意して `StrictHostKeyChecking=yes` にする。(4) 優先順: 公開側に近い Gateway と、秘密を扱う MKE ノードを先にする。
   - **注意**: コード上の読み取りによる指摘で、攻撃の再現はしていません。mactl の経路は、ユーザーが自分の VM へ接続する用途のため、marmotd の自動接続とは影響が異なります。
11. **Gateway / VPN Gateway / ALB / NLB のコントローラーにコードの重複が大きい**（優先度: 中、保守性） — この 4 つのコントローラー（合計約 4,100 行）は、ほぼ同じ構造をコピーして作られています。共通の課題 4、8、9、10 などの課題が 4 箇所に同時に存在するのも、このためです。
   - **計測**: 重複検出ツール `dupl`（一時的にインストールし、計測後に削除。リポジトリのファイルは変更していません）による概数です。`pkg/controller/` のテストを除く約 14,800 行で、`-t 100` で 15 グループ、`-t 50` で 52 グループが見つかります。リポジトリ全体（`pkg/` と `cmd/`、テストと生成コードを除く）では `-t 100` で 62 グループです。閾値によって変わる目安で、重複の割合ではありません。
   - **構造の重複**: 関数の並びがほぼ同一です。`Start*Controller`、`*ControllerLoop`、`reconcile*Pending` / `Provisioning` / `Configuring` / `Active` / `Deleting`、`wait*SSHReadiness`、`handle*ConfigFailure`、`increment*ConfigRetries`、`ensure*ManagedServerLabel`、`update*Labels`、`ensure*ServerEntry`、`build*ServerSpec`、`*AppliedConfigHash`、`*ConfiguringSince` が、Gateway（[gateway-controller.go](../pkg/controller/gateway-controller.go)）と VPN Gateway（[vpn-gateway-controller.go](../pkg/controller/vpn-gateway-controller.go)）で対応しています。
   - **重複するブロック（30〜75 行）**: `Stop()` と起動処理（`Stop()` は 11 コントローラーに同じ形で存在）、`PENDING` からのサーバー作成（ALB、NLB、VPN）、`handle*ConfigFailure` と `increment*Retries`（Gateway、VPN、NLB）、`ensure*ServerEntry` と `build*ServerSpec`（Gateway と NLB で約 75 行が一致）、ALB と NLB の 40〜60 行のブロック。同名の補助関数も別々に存在します（`lookupNetworkMaskLen`、`deriveGatewayInternalInterfaceAddress`、`findServerByName`。[gateway-controller.go](../pkg/controller/gateway-controller.go#L510)、[vpn-gateway-controller.go](../pkg/controller/vpn-gateway-controller.go#L48)）。
   - **ansible の実行**: 4 つの `*-ansible.go` の末尾 22〜23 行が同一です。ログの共通処理（[runAnsiblePlaybookWithLogging](../pkg/controller/ansible-playbook-log.go#L96)）は切り出されています。
   - **DB 層**: [db-load-balancer.go](../pkg/db/db-load-balancer.go)、[db-network-load-balancer.go](../pkg/db/db-network-load-balancer.go)、[db-vpn-gateway.go](../pkg/db/db-vpn-gateway.go) で、約 76 行の同一ブロックが 3 つ重複しています。
   - **その他**: `kubernetes-engine-node-scale-in.go` の中で 23 行のブロックが 2 回、`kubernetes-engine-etcd-systemd.go` と `kubernetes-engine-pki.go` で 16 行の一致があります。Server、Volume、Network、Image、Host、MKE のループ起動部も、`ticker` + `stopChan` + `doneChan` の形を繰り返しています。
   - **影響**: 同じ修正を 4 箇所に入れる必要があり、漏れによるコントローラー間の挙動の差が既に出ています。例として、`ConnectTimeout=5` は Gateway と VPN の ansible にあり（[gateway-ansible.go](../pkg/controller/gateway-ansible.go#L202)、[vpn-gateway-ansible.go](../pkg/controller/vpn-gateway-ansible.go#L194)）、NLB と ALB にはありません。`ConfiguringSince` による SSH 待機も、Gateway と VPN にだけあります。課題を共通部分で直すほうが、個別に直すより効果が大きい構造です。
   - **対応案**: 「VM を持つ ansible 管理リソース」の共通フロー（`PENDING` → `PROVISIONING` → `CONFIGURING` → `ACTIVE` ⇄ `DELETING`、再試行、SSH 待機、設定ハッシュの比較）を共通化し、playbook の生成、サーバー仕様の作成、ハッシュの計算などリソース固有の部分をインターフェースとして差し込みます。全面的な書き換えはせず、既に同一のブロック（`Stop()` と起動処理、`incrementRetries`、`handleConfigFailure`、`updateLabels`、補助関数、DB 層の同一ブロック）から段階的に進めます。
   - **前提と注意**: コントローラーの単体テストが十分でない場合は、先に Ginkgo のテストで現行の挙動を固定します。重複そのものは機能の不具合ではないため、先に挙げた課題（共通の課題 4、8、9、10）の修正と同時に、共通化する部分から進めるのが効率的です。

## コントローラー別

### VM（Server）コントローラー

- **中 — Server 変更の検知が5秒周期のポーリングに依存する**: 現在は `time.Ticker` を契機に Server を全件取得して順次処理します（[server-controller.go](../pkg/controller/server-controller.go#L57)、[server-controller.go](../pkg/controller/server-controller.go#L102)）。改善案として、`/marmot/server/` 配下の etcd watch を通知に使い、変更時に既存の全件 reconcile を早めに実行します。5秒周期は維持し、削除猶予の経過、依存リソース待ちの再試行、libvirt の外部状態変化や watch 障害からの回復に利用します。
  - **設計上の注意**: 通知を集約し、reconcile は同時に1回だけ実行します。処理中の通知は次回の実行に反映し、状態更新による自己通知が連続実行を引き起こさないよう実行頻度を制限します。watch の切断・再接続・compaction は記録し、再接続後に全件 reconcile します。停止時は watch をキャンセルします。ノード割り当てや既存の状態遷移は変更しません。
  - **検証**: 通知の集約、同時実行防止、停止、自己通知の制御を単体テストし、etcd の更新検知、切断・再接続、compaction 後の回復と、VM の作成・停止・削除、失敗後の再試行、外部停止の検知を確認します。全件取得は残るため、変更検知時間と取得回数を測定し、必要に応じて Server ID 単位の処理を別途検討します。
  - **対応状況**: 5秒周期を維持し、Server の etcd watch 通知でも全件 reconcile を実行します。通知は集約し、前回の処理完了から watch 起因の次の処理まで1秒以上空けます。watch の開始時と再作成時にも reconcile を要求し、watch が終了または compaction などで失敗した場合はログに記録して再試行します。停止時は watch の終了を待ちます。全件取得と直列処理は残るため、VM 操作が長引く場合は後続の通知も待機します。
- **高 — VM 削除に失敗しても Server 定義の削除まで進み得る**: `DeleteServerByIdManage` がエラーを返すと `ERROR` を記録しますが、その後も後片付けと Server 定義の削除へ進みます（[server-controller.go](../pkg/controller/server-controller.go#L243)、[server-controller.go](../pkg/controller/server-controller.go#L244)、[server-controller.go](../pkg/controller/server-controller.go#L295)）。VM が残ったまま定義を失う可能性があるため、VM 削除が失敗した場合は定義削除を保留し、再試行できる状態を維持します。
  - **対応状況（対応済み）**: `DeleteServerByIdManage` が失敗した場合（libvirt への接続失敗とドメイン削除失敗を含む）は、IP 解放などの後片付けと Server 定義の削除へ進まず、`DELETING` のまま失敗メッセージを記録して次の周期で再試行します（[server-controller.go](../pkg/controller/server-controller.go#L249)）。ドメイン削除に失敗した場合は、VM が参照するディスクが削除対象にならないよう、ボリュームの削除タイムスタンプも設定しません（[server.go](../pkg/marmotd/server.go#L1790)）。あわせて `DeleteDomain` は、停止中のドメインには `Destroy` を呼ばずに定義削除へ進むようにしました。従来は停止中の VM で `Destroy` が失敗し、libvirt に定義が残っていました（[libvirtXml2.go](../pkg/virt/libvirtXml2.go#L817)）。`Destroy` の要否の判定は [libvirtXml2_destroy_test.go](../pkg/virt/libvirtXml2_destroy_test.go) で単体テストしています。**制約**: 再試行に回数の上限はなく、恒久的に失敗する VM は `DELETING` のまま毎周期エラーログを出します。削除を保留する分岐自体は、etcd と libvirt が必要なため自動テストを整備していません。
  - **対応コミット**: [d410ed6e](https://github.com/takara9/marmot/commit/d410ed6e6514748802f3db5361d98eda14c08f1b)、[302b9034](https://github.com/takara9/marmot/commit/302b90346ee898a42c144069e49de4d2fe9388ea)
- **中 — 削除時の後片付け失敗が残留リソースになり得る**: IP 解放、OVN 論理ポート削除、DNS エントリー削除に失敗しても処理を続けます（[server-controller.go](../pkg/controller/server-controller.go#L253)、[server-controller.go](../pkg/controller/server-controller.go#L265)、[server-controller.go](../pkg/controller/server-controller.go#L278)）。後片付けの成否を記録し、失敗した副作用を安全に再実行できる状態を残す方法を検討します。
  - **対応状況（対応済み）**: OVN 論理ポート・内部 DNS・IP の後片付けを `cleanupDeletedServerNetwork` に集約しました（[server-controller.go](../pkg/controller/server-controller.go#L328)）。OVN と DNS は全 NIC 分を試行して失敗を集約し、いずれかが失敗した場合は IP の解放に進まず、Server 定義を残して `DELETING` のまま失敗メッセージを記録し、次の周期で再試行します（[server-controller.go](../pkg/controller/server-controller.go#L274)）。IP の解放は OVN と DNS の成功後に、割り当て記録の所有者（`HostId` = Server 名）が一致する場合だけ、読み取り時の ModRevision を条件とする etcd トランザクションで削除します（[db-ipam.go](../pkg/db/db-ipam.go#L506)、[db-ipam.go](../pkg/db/db-ipam.go#L537)）。再実行しても、解放後に他の Server へ再割り当てされた IP を誤って解放せず、IP ネットワークが存在しない場合は成功扱いです。残留 IP の回収（`ReleaseIPsByHostID`、[db-ipam.go](../pkg/db/db-ipam.go#L655)）の失敗も再試行の対象です。再試行でボリュームの削除タイムスタンプを上書きしないようにもしました（[db-volumes.go](../pkg/db/db-volumes.go#L422)）。所有者を確認する IP 解放は [db-ipam_test.go](../pkg/db/db-ipam_test.go) で単体テストしています。**制約**: 再試行に回数の上限はなく、恒久的に失敗する場合は `DELETING` のまま毎周期エラーログを出します（全体を見て調整予定）。Server 名が空の場合は所有者を確認できないため、IP の解放をスキップします。削除ループ本体は、etcd と OVN が必要なため自動テストを整備していません。
  - **対応コミット**: [68c5a6f6](https://github.com/takara9/marmot/commit/68c5a6f628552cb19d02f14312238ba2481f6e51)、[66fe8a34](https://github.com/takara9/marmot/commit/66fe8a34dc75adf881bbc7e614e6c69171e7ce45)、[24a50300](https://github.com/takara9/marmot/commit/24a503008031098aaca4f17d219de8489b4e1d94)
- **中 — 削除済み VM の cloud-init ISO とディレクトリが残留する**: 作成時に `/var/lib/marmot/isos/<Server ID>/cloud-init.iso` を生成し（[server.go](../pkg/marmotd/server.go#L886)、[server.go](../pkg/marmotd/server.go#L894)、[cloud-init.go](../pkg/marmotd/cloud-init.go#L69)）、VM の CD-ROM として接続します（[server.go](../pkg/marmotd/server.go#L913)）。削除処理は libvirt ドメイン削除とボリュームの削除予約を行いますが、この ISO を削除しません（[server.go](../pkg/marmotd/server.go#L1701)、[libvirtXml2.go](../pkg/virt/libvirtXml2.go#L727)）。Server 定義を削除した後は ID から ISO を回収する契機もなく、VM 作成失敗後にも生成済み ISO が残る可能性があります。VM 削除の後片付けに ISO と空ディレクトリの削除を加え、失敗時に再試行できるようにします。既存の残留分は、稼働 VM の CD-ROM 参照や Server ID と照合してから安全に回収します。
  - **対応状況（対応済み）**: 削除時（`DELETING`）に cloud-init ISO と空になったディレクトリを削除するようにしました（[server-controller.go](../pkg/controller/server-controller.go#L260)、[server.go](../pkg/marmotd/server.go#L1726)）。ISO の削除は、libvirt ドメインの削除成功または不存在を確認できた場合に限ります。確認できない場合や ISO 削除に失敗した場合は Server 定義を残して `DELETING` のまま再試行し、IP 解放は ISO 削除の成功後に行います。VM 作成が起動前に失敗した場合は生成済み ISO を削除し、VM 起動後の処理で失敗した場合は稼働中の VM が参照しているため残します（[server.go](../pkg/marmotd/server.go#L892)）。想定外のファイルが残るディレクトリは削除しません。単体テストは [cloud-init_cleanup_test.go](../pkg/marmotd/cloud-init_cleanup_test.go) に追加しました。**注意**: すでに残留している ISO の一括回収は含まれません。
  - **対応コミット**: [02066638](https://github.com/takara9/marmot/commit/02066638dcd39a80bc5133f217e567797b80ebdf)、[eeb49d9a](https://github.com/takara9/marmot/commit/eeb49d9a36b438f2c585f60cf28848e4120b6693)、[160aada5](https://github.com/takara9/marmot/commit/160aada5065376dd34e6811e50b3f36e88ff263c)、[bebf0a17](https://github.com/takara9/marmot/commit/bebf0a178b05474768fda68d070aff7f5733ed7a)
- **中 — `PROVISIONING` の再起動復旧が手動対応**: 起動後に `PROVISIONING` が見つかると `ERROR` に遷移し、自動再開しないメッセージを設定します（[server-controller.go](../pkg/controller/server-controller.go#L304)）。作成工程を冪等に再開できるチェックポイント、または安全に再作成できる復旧手順を整備します。
- **高 — 外部から停止・削除した VM の実状態を `RUNNING` と照合しない**: `RUNNING` 分岐は `SyncServerResourcesManage` を呼びますが（[server-controller.go](../pkg/controller/server-controller.go#L192)）、CPU / Memory の両方が未指定なら同関数は libvirt を確認せず戻ります（[server.go](../pkg/marmotd/server.go#L1814)）。指定がある場合も確認するのはドメイン定義 XML の CPU / Memory 差分であり（[libvirtXml2.go](../pkg/virt/libvirtXml2.go#L977)、[libvirtXml2.go](../pkg/virt/libvirtXml2.go#L983)）、稼働状態ではありません。そのため `virsh destroy` で停止して定義が残った VM は、設定差分がなければ `RUNNING` のままです。`virsh undefine` で定義も消えた場合は、CPU / Memory 指定があると確認エラーから `ERROR` になる一方、両方未指定なら検知されません。定期的にドメインの定義有無と実行状態を観測し、外部停止時に自動再起動するのか `STOPPED` / `ERROR` として報告するのか、期待状態の方針を定義します。
  - **対応状況（対応済み）**: `RUNNING` の Server を libvirt の実状態と照合するようにしました（[server.go](../pkg/marmotd/server.go#L1967)、[libvirtXml2.go](../pkg/virt/libvirtXml2.go#L739)）。CPU / Memory 未指定でも検知します。外部停止は `STOPPED`、ドメイン定義の消失は `ERROR` に更新します。`STOPPED` の Server が外部操作（`virsh start` など）で起動されていた場合は `RUNNING` に更新します（[server.go](../pkg/marmotd/server.go#L2014)、[server-controller.go](../pkg/controller/server-controller.go#L213)）。外部停止・外部起動は Warn ログに記録します。実状態を取得できない場合は状態を変更せず、次の周期で再確認します。状態の更新は、観測時の状態とインスタンス名が一致する場合に限り行うため（[db-servers.go](../pkg/db/db-servers.go#L256)）、API が受理した `STARTING` / `STOPPING` などを上書きしません。判定ロジックの単体テストは [server_running_domain_test.go](../pkg/marmotd/server_running_domain_test.go) と [libvirtXml2_domain_state_test.go](../pkg/virt/libvirtXml2_domain_state_test.go) に追加しました。**制約**: 自動再起動はしません。autostart は変更しないため、API で停止した後に外部から起動した場合、autostart は無効のままです。一時停止・クラッシュなど停止と断定できない状態は、状態を変更しません。

  - **対応コミット**: [5bd636bf](https://github.com/takara9/marmot/commit/5bd636bf2ea3d68a23b62f06232f55c9663e1612)、[bca4bee8](https://github.com/takara9/marmot/commit/bca4bee89f26afc5c8ecdff941ae462926ef4f12)

### Volume コントローラー

- **対応状況 — Volume 変更の検知**: `/marmot/volume/` の etcd watch を通知に使い、変更時と watch の開始・再作成時に全件 reconcile を要求します。通知は集約し、watch 起因の実行は前回の処理完了から1秒以上空けます。5秒周期と直列処理は維持し、watch の終了・エラーはログに記録して再試行します。停止時は watch の終了を待ちます。全件取得は残り、長い処理中の通知は後続の reconcile まで待機します。
- **中 — 作成中の Volume を、更新日時だけで失敗と判定して削除する可能性がある**: 最終更新から 10 分以上 `ERROR` / `PROVISIONING` のままの Volume には `DeletionTimeStamp` が付与され、その後 `DELETING` の処理で実体も削除されます（[volume-controller.go](../pkg/controller/volume-controller.go#L184)、[volume-controller.go](../pkg/controller/volume-controller.go#L176)）。作成に失敗した Volume や中断された Volume を自動で回収する動作は妥当であり、維持します。`ERROR` へ遷移するのは作成処理または削除処理の失敗時だけで、`AVAILABLE` から `ERROR` へ遷移する経路は見当たらないため、これらの Volume にユーザーデータは入っていません。そのため `spec.persistent` はこの判定の対象外とします。
  - **懸念**: `PROVISIONING` は更新日時だけで判定します。大きなイメージのコピーなどで作成が 10 分を超え、その間に更新日時が更新されない場合、作成中の Volume が削除され、作成が失敗する可能性があります（[CreateNewVolumeWithWait](../pkg/marmotd/server.go#L2051) は実体の作成中も `PROVISIONING` のまま登録します）。**未再現**です。
  - **対応案**: 実際に 10 分を超える作成で、更新日時の更新タイミングと誤削除の有無を確認します。誤削除が確認できた場合は、作成処理の進行中であることを判定に加える（作成中は更新日時を更新する、または猶予時間を調整する）ことを検討します。あわせて、自動削除の適用条件と猶予時間を [MATMOT-CONTROLLERS.md](./MATMOT-CONTROLLERS.md) に明記します。削除と同時に `ERROR` のメッセージも失われるため、削除前にログへ原因を残します。
- **中 — 状態更新エラーが処理継続を妨げない**: `PROVISIONING`、`AVAILABLE`、削除タイムスタンプなどの更新結果を一部確認していません（[volume-controller.go](../pkg/controller/volume-controller.go#L178)、[volume-controller.go](../pkg/controller/volume-controller.go#L203)、[volume-controller.go](../pkg/controller/volume-controller.go#L221)）。DB 更新が失敗したときに、後続の実体操作を続けるかどうかを明示的に定義します。
  - **対応状況（対応済み）**: Volume の状態更新と削除タイムスタンプの設定がエラーを返すようにし（[db-volumes.go](../pkg/db/db-volumes.go#L384)、[db-volumes.go](../pkg/db/db-volumes.go#L415)）、コントローラーが失敗に応じて後続の処理を判断します。`PENDING` から `PROVISIONING` への更新は実体作成の前提であり、失敗した場合は実体を作成せず、次の周期で再試行します（[volume-controller.go](../pkg/controller/volume-controller.go#L273)）。実体の作成後に `AVAILABLE` を記録できない場合は、実体を削除せず、最大 3 回の即時の再試行の後、記録できるまで周期ごとに再試行し、その間は古いボリュームの自動削除から除外します（[volume-controller.go](../pkg/controller/volume-controller.go#L317)、[volume-controller.go](../pkg/controller/volume-controller.go#L352)）。削除要求などで状態が変わったボリュームは、状態を上書きしません。`DELETING` への更新に失敗した場合は、古い状態のまま作成などの処理へ進まず、次の周期で再試行します（[volume-controller.go](../pkg/controller/volume-controller.go#L204)）。`UNAVAILABLE` / `ERROR` の更新と削除タイムスタンプの設定は、失敗をエラーログに記録し、次の周期の再実行で収束させます。`DeleteVolume` が失敗した場合に、「削除成功」とログに出さないようにしました。単体テストは [volume-controller_test.go](../pkg/controller/volume-controller_test.go) に追加しました。**制約**: 再試行の対象はコントローラーのメモリ上にあり、再起動すると失われます。その場合、10 分後に従来どおり自動削除されます。`CreateNewVolume` 内部の `AVAILABLE` の書き込みは変更しておらず、[CreateNewVolumeWithWait](../pkg/marmotd/server.go#L2051) 経由の作成では、書き込みに失敗すると `PROVISIONING` のまま残ります。状態の無条件上書き（現在の状態を確認しない更新）と、`DELETING` への更新に成功した後に更新前の状態で処理が続く動作は、今回の対象外です。実際の etcd で書き込みを失敗させる自動テストは整備していません。

### Network コントローラー

- **対応状況 — Network 変更の検知**: `/marmot/network/` の etcd watch を通知に使い、変更時と watch の開始・再作成時に全件 reconcile を要求します。`/marmot/network-load-balancer/` のキーは対象外です。通知は集約し、watch 起因の実行は前回の処理完了から1秒以上空けます。5秒周期と直列処理は維持し、watch の終了・エラーはログに記録して再試行します。停止時は watch の終了を待ちます。クラスタメンバーの変更は、`/marmot/hoststatus/` がハートビートで定期更新されるため watch せず、従来どおり5秒周期で検知します。単体テストは [network-controller_test.go](../pkg/controller/network-controller_test.go) に追加しました。**制約**: 全件取得と直列処理は残ります。`ERROR` のネットワークは自動復旧のたびに状態を書き込むため、自己通知により、復旧の再試行が最短1秒間隔になります（従来は5秒）。

- **高 — オーバーレイ再調整失敗後に同じ変更を再試行しない場合がある**: メンバー変更を検出すると、再調整を実行する前に `lastNetworkMemberSignature` を新しい値に更新します。再調整が失敗しても署名は戻されず、次周期では変更なしと判定されて再試行されません（[network-controller.go](../pkg/controller/network-controller.go#L130)、[network-controller.go](../pkg/controller/network-controller.go#L137)）。再調整成功後にのみ署名を確定するか、失敗時に再試行対象として残すようにします。
  - **対応状況（対応済み）**: リーダーの再調整が成功した場合にだけ署名を確定し、失敗した場合は署名を更新せず、次の周期で同じ変更を再試行します（[network-controller.go](../pkg/controller/network-controller.go#L421)）。従来の再調整関数は、フォロワーの作成や削除予約に失敗してもログに記録するだけで常に成功を返していたため、失敗をエラーとして返すようにしました（[network-controller.go](../pkg/controller/network-controller.go#L440)）。一部だけ成功した場合も、変更済みのネットワークは再取得します。再実行では、作成済みのフォロワーや削除予約済みのものを重複して処理しません。リーダー以外のノードは再調整しないため、従来どおり署名を即時に更新します。単体テストは [network-controller_test.go](../pkg/controller/network-controller_test.go) に追加しました。**制約**: 再試行に回数の上限はなく、恒久的に失敗する場合は毎周期ログを出します。非リーダー中に確定した変更は保留として記録し、リーダーを獲得した後に同じ署名でも一度再調整します（`memberReconcilePending`、[network-controller.go](../pkg/controller/network-controller.go#L427)）。
- **中 — 削除依存関係の検査が全件一覧に依存する**: ネットワーク削除前に Server、ALB、Gateway、VPN Gateway の一覧を取得して依存関係を調べます（[network-controller.go](../pkg/controller/network-controller.go#L790)）。対象数の増加で削除処理が重くなるため、etcd のインデックス／キー設計や依存リソースの逆引き方法を検討します。

### Host コントローラー

- **対応方針 — etcd watch の対象外**: Host コントローラーは etcd のリソースを reconcile せず、自ノードの情報を収集して `hoststatus` へ書き込みます。watch する対象がなく、書き込みが自己通知になるだけなので、10 秒周期のままとします。
- **中 — ホスト状態の更新失敗で OVN bootstrap の再試行もスキップする**: 定期処理では HostStatus の収集・更新が失敗すると戻り、後続の OVN bootstrap を実行しません（[host-controller.go](../pkg/controller/host-controller.go#L81)）。両処理を独立させ、片方の一時障害で他方の復旧が妨げられないようにします。
- **低 — 初回 HostStatus の失敗はログのみで起動を継続する**: 初回収集エラーでもサービスは続行します（[host-controller.go](../pkg/controller/host-controller.go#L35)）。起動後、状態が正常に登録されるまでの readiness / health を明示すると、スケジューラーや運用監視が初期化途中のノードを判別しやすくなります。

### Scheduler コントローラー

ロジックの全体は [MEMO-scheduler.md](MEMO-scheduler.md) を参照。

- **対応状況 — Server 変更の検知**: `/marmot/server/` の etcd watch を通知に使い、変更時と watch の開始・再作成時に、リーダー判定と未割当 `PENDING` Server の割り当てを含む全件 reconcile を要求します。通知は集約し、watch 起因の実行は前回の処理完了から1秒以上空けます。5秒周期と直列処理は維持し、watch の終了・エラーはログに記録して再試行します。停止時は watch の終了を待ちます。`/marmot/hoststatus/` はハートビートで定期更新されるため watch せず、リーダーの交代は5秒周期で検知します。VM コントローラーによる Server の状態更新や自身の割り当て書き込みでも通知されますが、実行は1秒以上空けるため、非リーダーのノードは `hoststatus` の取得のみ、リーダーは Server の全件取得が増えます。単体テストは [image-scheduler-watch_test.go](../pkg/controller/image-scheduler-watch_test.go) に追加しました。
- **中 — ノード負荷を Server 台数だけで評価する**: `buildNodeLoads` は削除中でない Server の数を数え、最少台数のノードへ割り当てます（[scheduler-controller.go](../pkg/controller/scheduler-controller.go#L167)、[scheduler-controller.go](../pkg/controller/scheduler-controller.go#L193)）。CPU / メモリ / ストレージ容量や Server 要求量を考慮しないため、ノードごとの容量差が大きい環境では偏りが残ります。まず配置制約と容量の情報源を明文化し、容量を考慮したスコアリングを検討します。
- **対応状況（対応済み）— リーダーは etcd の選挙で決まる**: 以前はアクティブな HostStatus から毎周期リーダーを決めていたため、ホスト状態の更新遅延で二重実行が起こり得ました。現在は、起動時に `LeaderElector` が選挙を開始し、各周期の確認は選挙結果を参照します（[scheduler-controller.go](../pkg/controller/scheduler-controller.go#L46)、[scheduler.go](../pkg/marmotd/scheduler.go#L35)）。**制約**: フェンシングトークンは未導入です（共通の課題 7）。

### Image コントローラー

- **対応状況 — Image 変更の検知**: `/marmot/image/` の etcd watch を通知に使い、変更時と watch の開始・再作成時に全件 reconcile を要求します。`/marmot/osTemplateImage/` のキーは対象外です。通知は集約し、watch 起因の実行は前回の処理完了から1秒以上空けます。5秒周期と直列処理は維持し、watch の終了・エラーはログに記録して再試行します。停止時は watch の終了を待ちます。作成・同期の重い処理は従来どおり goroutine で実行するため、制御ループは短時間で終わります。全件取得は残ります。単体テストは [image-scheduler-watch_test.go](../pkg/controller/image-scheduler-watch_test.go) に追加しました。
- **中 — 非同期作成中の Image は再起動後に自動再開しない**: `PENDING` から `CREATING` に変更して作成処理を goroutine で起動しますが、後続の `CREATING` 分岐はログのみです（[image-controller.go](../pkg/controller/image-controller.go#L151)、[image-controller.go](../pkg/controller/image-controller.go#L160)、[image-controller.go](../pkg/controller/image-controller.go#L190)）。プロセス終了で goroutine が失われた場合に作成が滞留するため、処理の永続化、起動時の再開判定、またはタイムアウト後の明示的な失敗遷移を設けます。
- **中 — 作成 goroutine の並列数に上限がない**: 同一ループ内で複数の `PENDING` Image があればそれぞれ goroutine を起動します（[image-controller.go](../pkg/controller/image-controller.go#L133)）。大量同時登録時の帯域・CPU・ディスク負荷を抑えるため、並列数制御とキャンセル可能なワークキューを検討します。

### Gateway コントローラー

- **中 — `ACTIVE` は希望設定のハッシュを照合し、実機の設定状態までは確認しない**: 適用済みハッシュと desired hash の差は検知しますが（[gateway-controller.go](../pkg/controller/gateway-controller.go#L355)）、iptables や systemd の実際の状態を周期的に検証する処理はこの分岐にありません。手動変更や VM 内の状態消失も復旧したい場合は、軽量な実状態チェックと再適用を追加します。
- **低 — 状態更新のエラーを無視する箇所がある**: 特に `ACTIVE` から `CONFIGURING` への遷移は更新結果を確認していません（[gateway-controller.go](../pkg/controller/gateway-controller.go#L360)）。遷移失敗を記録し、次の reconcile で再試行できるようにします。

### VPN Gateway コントローラー

- **中 — `ACTIVE` の実状態検証が desired hash 中心**: 設定ハッシュの差は検知しますが（[vpn-gateway-controller.go](../pkg/controller/vpn-gateway-controller.go#L395)）、OpenVPN サービスの稼働や実設定の健全性をこの処理では検査しません。VPN の稼働状態を表す観測結果を追加し、停止・設定消失を検知したときの再構成方針を定義します。
- **低 — 状態更新のエラーを無視する箇所がある**: 状態遷移の DB 更新結果を複数箇所で破棄しています（[vpn-gateway-controller.go](../pkg/controller/vpn-gateway-controller.go#L176)、[vpn-gateway-controller.go](../pkg/controller/vpn-gateway-controller.go#L395)）。Gateway と同様に永続化失敗を可観測にします。

### Application Load Balancer コントローラー

- **中 — desired 設定の適用と実サービスの健全性確認が分かれている**: コントローラーは agent の state を読み、`LastAppliedHash` や `LastError` を使って状態を更新します（[application-load-balancer-controller.go](../pkg/controller/application-load-balancer-controller.go#L759)）。agent が「適用済み」を報告した後に HAProxy プロセスが停止した場合も検知できるよう、プロセス／ヘルスチェック結果を state に含めることを検討します。
- **低 — agent 状態の観測中に行う一部状態更新の失敗が見えにくい**: 失敗回数や状態遷移の更新結果を無視する箇所があります（[application-load-balancer-controller.go](../pkg/controller/application-load-balancer-controller.go#L760)）。DB に状態を書けない場合も運用者が検知できるログ・メトリクスを整えます。

### Network Load Balancer コントローラー

- **中 — `ACTIVE` は設定ハッシュで desired state を比較するが、iptables の実状態は直接確認しない**: 設定差分が見つかった場合は再構成します（[network-load-balancer-controller.go](../pkg/controller/network-load-balancer-controller.go#L395)）。ノード再起動や手動変更後に実際のルールが失われてもハッシュが一致する場合は検知できない可能性があるため、実ルールのチェックと復旧を検討します。
- **低 — 多くの状態更新結果が無視される**: 例としてバックエンド不在時の `DEGRADED` 遷移や適用後の `ACTIVE` 遷移があります（[network-load-balancer-controller.go](../pkg/controller/network-load-balancer-controller.go#L326)、[network-load-balancer-controller.go](../pkg/controller/network-load-balancer-controller.go#L351)）。状態永続化の失敗を一貫して記録します。

### Kubernetes Engine（MKE）コントローラー

- **中 — コントローラーの説明コメントが実装に追いついていない**: 型コメントは「実際のクラスタ構築は今後実装」と記述していますが（[kubernetes-engine-controller.go](../pkg/controller/kubernetes-engine-controller.go#L40)）、Provisioning では control plane、LB、ノードを構築して Ready を待ちます（[kubernetes-engine-controller.go](../pkg/controller/kubernetes-engine-controller.go#L226)）。コードコメントを現行機能に合わせ、将来の仕様判断で誤解されないようにします。
- **中 — 一時障害と恒久障害の分類・再試行上限が明確でない**: Provisioning / Upgrading で失敗をメッセージに記録して同じ状態に留める経路があります（[kubernetes-engine-controller.go](../pkg/controller/kubernetes-engine-controller.go#L226)、[kubernetes-engine-controller.go](../pkg/controller/kubernetes-engine-controller.go#L378)）。一時的な障害は再試行し、入力不備など恒久障害は `FAILED` にする分類、回数・待機時間、運用者による再開手段を定義します。
- **低 — 削除時の VIP 解放はベストエフォート**: VIP 解放エラーを記録して削除フローを続けます（[kubernetes-engine-controller.go](../pkg/controller/kubernetes-engine-controller.go#L501)）。失敗が後から回収可能かを確認できる残タスク記録や、削除完了後の孤立 VIP 検査を検討します。

### 内部 DNS サーバー

- **中 — DNS 問い合わせごとに etcd を検索する**: `handleRequest` は問い合わせごとに lookup key を順番に etcd へ照会します（[dns-server.go](../pkg/internal-dns/dns-server.go#L148)、[dns-server.go](../pkg/internal-dns/dns-server.go#L166)）。問い合わせ量が増えると etcd 負荷と名前解決遅延に影響するため、更新通知と整合する短期キャッシュ、または watch で更新されるローカル索引を検討します。
- **低 — 正常な名前解決も毎回標準ログへ出力する**: A レコードを etcd から返すたび `log.Printf` しています（[dns-server.go](../pkg/internal-dns/dns-server.go#L187)）。高 QPS 時のログ量を抑えられるよう、構造化ログのレベル制御や集計メトリクスへ移行します。

## marmotd 外の補助コントローラー

### mke-node-controller

- **中 — Service の削除を監視する状態がプロセス内メモリのみ**: 削除済み Service の VIP 解放は `knownServiceVIPs` に前回観測した Service が残っている場合に行います（[reconcile.go](../cmd/mke-node-controller/reconcile.go#L93)、[reconcile.go](../cmd/mke-node-controller/reconcile.go#L121)）。コントローラー停止中に Service が削除されると、再起動後の空の map では対象を特定できず VIP が残る可能性があります。IPAM 側からこのクラスタが管理する VIP を列挙して照合するか、削除を耐久化する仕組みを検討します。
- **低 — Node と LoadBalancer の reconcile を直列実行する**: ループで Node 調整の後に Service LoadBalancer 調整を呼び出します（[main.go](../cmd/mke-node-controller/main.go#L73)）。Node 側の API 呼び出しが遅い場合に VIP 処理も遅れるため、処理時間の計測とタイムアウトを設けます。

### mke-lb-controller

- **高 — Node 一覧取得に失敗しても HAProxy 設定を適用し得る**: `ListNodes` 失敗時はログを出すだけで処理を続け（[main.go](../cmd/mke-lb-controller/main.go#L68)）、そのまま HAProxy 設定を生成・適用します（[main.go](../cmd/mke-lb-controller/main.go#L170)）。一時的な kube-apiserver 障害で空の backend 構成を適用し、既存トラフィックを失う可能性があります。必要な入力の取得に失敗した場合は更新を中止して最後の正常設定を保持します。
- **中 — Host-bridge 情報取得失敗時に backend 候補を空にする可能性がある**: 取得失敗を記録した後も、取得できたアドレスだけで `haproxyNodes` を再構成します（[main.go](../cmd/mke-lb-controller/main.go#L80)）。不完全な観測結果で設定を更新しないための最小件数・鮮度判定と、前回設定を保持する条件を定義します。

### marmot-lb-agent

- **中 — 適用済みハッシュ一致時は HAProxy の実状態を検査せず終了する**: `LastAppliedHash` が desired hash と一致すると、設定検証や systemd 状態確認をせず reconcile を返します（[main.go](../cmd/marmot-lb-agent/main.go#L91)）。HAProxy 停止や active config の手動変更を検知できるよう、プロセス稼働と active config の整合性も確認します。
- **低 — 外部コマンドに実行期限がない**: `haproxy -c` と `systemctl reload` を同期実行します（[main.go](../cmd/marmot-lb-agent/main.go#L104)、[main.go](../cmd/marmot-lb-agent/main.go#L119)）。コマンドが停止した場合に次の reconcile や停止処理へ進めないため、期限付き実行と中断時の結果記録を検討します。

## 取り組み順の提案

1. Volume の作成が 10 分を超える場合に、作成中の Volume が誤って自動削除されないか確認する。
2. Network のメンバー再調整を失敗時に再試行できるようにする。
3. mke-lb-controller の入力取得失敗時に最後の正常 HAProxy 設定を維持する。
4. Image / mke-node-controller のプロセス再起動をまたぐ処理状態を回復可能にする。
5. 各コントローラーの状態永続化エラーと reconcile 所要時間を共通に可観測化する。
6. 外部コマンドの共通ヘルパー（期限とキャンセル）を導入する。まず `runAnsiblePlaybookWithLogging` と ALB の `ssh` 2 箇所に適用し、次に MKE のホスト操作、残りの順に置き換える（共通の課題 4）。
7. グレースフルシャットダウンを導入する。外部コマンドのキャンセル伝播（項目 6）が前提で、同時か直後に行う（共通の課題 5）。
8. Gateway、VPN Gateway、ALB、NLB、MKE の状態更新エラーの扱いを共通化する（共通の課題 8）。
9. 再起動後の途中状態の回復方針を決めて揃える。Image の `CREATING`、Server の `PROVISIONING`、Volume の `PROVISIONING` の順（共通の課題 6）。
10. MKE の担当ノード判定を共通関数と揃え、リーダー選出（etcd の選挙は導入済み）にフェンシングを追加する（共通の課題 7）。
11. goroutine の入口に `recover` 付きの共通ラッパーを置き、Image の作成・同期の二重起動を防ぎ、`Stop()` と連動して追跡する（共通の課題 9）。`startFollowerSync` の二重起動の確認と `recover` は、他の項目と独立して先に着手できる。
12. SSH のホスト鍵検証を導入する。まず Gateway と MKE ノードに適用し、VM ごとのホスト鍵の生成・保存・照合の方式（事前配布か TOFU か）を決める（共通の課題 10）。
13. Gateway / VPN Gateway / ALB / NLB の共通フローを共通化する。現行の挙動をテストで固定したうえで、同一のブロックから段階的に進め、共通の課題 4、8、9、10 の修正を共通部分に入れる（共通の課題 11）。
