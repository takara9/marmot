## クラスタコントローラーの設計メモ

## 目的

実行時にクラスタの状態を判定して、必要な処置をとる機能（メンバーシップの管理）を、新しいクラスタコントローラーに集約する。

対象とする機能は次の4つである。
- 停止ノードの検知
- 自動 cordon
- 停止ノード上のサーバー状態の更新（新設する `SERVER_UNKNOWN`）
- ログへの出力による通知

## 対象外

- サーバーの再配置、強制停止、自動フェイルオーバーは実施しない。ネットワーク分断で停止を誤判定すると、同じ VM が2か所で動き、共有ストレージ（Ceph RBD など）に二重に書き込まれる危険があるため。
- 起動時の設定解決（`ResolveClusterConfig`）は、現状のままとする。
- `maadm cluster` 系の機能（`init`、`join`、`leave`、`prune-node` など）の動作は変えない。ただし、cordon の設定者を記録するため、`pkg/clusteradm/system.go` の `CordonNode`（`SetHostUnschedulable` の呼び出し）を修正する。
- ハートビートの書き込み（`host-controller.go`）は、現状のままとする。
- スケジューラー、ネットワーク、イメージ、サーバー削除のゲートの、ノードの稼働判定は、変更しない（「他のコントローラーとの関係」を参照）。

---

## 停止判定の閾値

ハートビートの `LastUpdated` が更新されない時間で、2段階に判定する。

| 段階 | 閾値 | 処置 |
|---|---|---|
| 疑い（Suspect） | 30秒（現状の `ActiveHostThreshold` を維持） | 配置対象から外すだけ。cordon、状態更新はしない。状態の遷移をログに出力する |
| 停止（Down） | 90秒（約9回分の欠落） | 自動 cordon、サーバー状態の更新、ログへの出力 |

### 閾値の根拠

- ハートビートの書き込み間隔は10秒（`HOST_CONTROLLER_INTERVAL`）である。書き込みに失敗した周期は `LastUpdated` が更新されない。
- スケジューラーの判定ループは5秒間隔である。リーダー選出の TTL は15秒（`LeaderElectionTTLSeconds`）である。
- `LastUpdated` はノード自身の時計で書かれ、判定側の時計と比較される。時計のずれがそのまま誤判定になる。
- 90秒は、収集の詰まりや etcd の一時的な遅延、数秒から数十秒の時計のずれで誤確定しない値である。一方で、運用者が約1分半で障害に気付ける。

### 状態の遷移

| 遷移 | 条件 |
|---|---|
| Active → Suspect | ハートビート（`LastUpdated`）が、30秒を超えて更新されていない |
| Suspect → Active | ハートビートが、30秒以内に更新されたことを確認した（1回） |
| Active または Suspect → Down | ハートビートが、90秒を超えて更新されておらず、判定ループで2回連続して確認した（補助条件1）。Active から、Suspect を経由せずに Down になることがある（リーダー交代の直後など） |
| Down → Active | 新しいハートビートを、連続2回確認した（補助条件3）。Suspect は経由しない |
| Down → Suspect | なし |

- 補助条件2（判定側の異常）に該当する場合は、どの遷移も行わない。
- Suspect と Down のノードは、どちらもスケジューラーの配置対象から外れる。
- 遷移のたびに、ログを出力する（「通知」を参照）。

### 誤判定を防ぐ補助条件

1. 連続確認：Down は、判定ループ（5秒間隔）で2回連続して閾値超過を確認してから確定する。
2. 全ノード同時停止の除外：判定側の異常（etcd との接続、時計）で、全ノードが停止して見える場合は、処置しない。
   - 自ノード以外が3台以上のときだけ、「自ノード以外の全ノードが同時に閾値超過した場合は、判定側の異常とみなし、処置しない」を適用する。2台以下のときは、この条件を適用しない。2ノードのクラスタで、相手が1台停止しただけの場合に、Down が永久に確定しなくなるのを防ぐため。
   - 3台未満のときは、代わりに、次の2つを毎回確認し、どちらかを満たさない場合は、処置しない。
     - etcd の読み取りの成功：ホスト情報の一覧の取得が成功していること。
     - 判定側の時計の妥当性（案）：判定ループの実経過時間（単調時計）と、時計の進みの差が小さいこと（時刻の飛びがない）。および、他ノードの `LastUpdated` が、判定側の現在時刻より大きく未来になっていないこと（時計のずれがある）。許容値は、実装時に決める。
   - 3台以上のときも、上の2つの確認を行う。
3. 復帰判定：新しいハートビートを連続2回（約20秒）確認してから復帰とする。
4. 自動 uncordon：コントローラーが cordon したノードに限る。運用者が手動で cordon したノードは触らない。そのため、cordon の設定者を記録する項目が必要である。
   - 自動 cordon を行うとき、すでに `Unschedulable` が true のノードは、cordon も設定者の変更もしない。運用者の cordon を、`controller` に書き換えて、自動 uncordon の対象にしてしまうのを防ぐため。
   - 運用者が uncordon したときは、設定者の記録も消す。
5. 閾値の設定：Suspect（30秒）と Down（90秒）の閾値は、1段階目では固定値（定数）とする。クラスタ共有設定のキーにはしない。環境による調整が必要になった場合に、別の変更として、共有設定のキーを追加する。

---

## 設計方針

### クラスタコントローラーの実行主体

- クラスタコントローラーは、スケジューラーのリーダーノードだけで動かす。リーダーの判定は、スケジューラーと同じ仕組み（`marmotd.SetSchedulerLeaderResolver`、`LeaderElector`）を使う。リーダーでないノードでは、判定も書き込みもしない。
- 判定ループは5秒間隔とする（スケジューラーの `SCHEDULER_CONTROLLER_INTERVAL` と同じ）。
- 判定の対象は、自ノード以外のノード。自ノード（リーダー）は、ハートビートを書いているため、Down と判定しない。自ノードの状態は Active として記録する。
- リーダーが交代する間は、判定が止まる（リーダー選出の TTL は15秒）。連続確認の回数カウントはメモリのため、新しいリーダーでは、最初から数え直す。この遅れは、90秒の猶予に含めて考える。
- リーダーが停止したノードだった場合、そのノードの判定は、新しいリーダーが引き継ぎ、前のリーダーのハートビートが途絶えてから、同じ閾値で判定する。
- 保存した判定結果が古くならないよう、最終判定時刻を記録する（次節）。

### 判定結果の保存と API

- 判定結果は、etcd の `/marmot/hoststatus/<node>`（`HostStatus`）に、項目を追加して保存する。別のキーは作らない。
- 追加する項目（案）：
  - 状態（Active / Suspect / Down）
  - 状態に変わった時刻
  - 判定時に最後に観測したハートビートの時刻
  - 最終判定時刻（クラスタコントローラーが、このノードを最後に判定した時刻）
  - cordon の設定者（`controller`：コントローラーによる自動 cordon、`operator`：`maadm cluster leave` などの運用者の操作）
  - 判定したノード名
- 最終判定時刻は、クラスタコントローラーが動いていない間に、保存した状態が古いまま残り、誤解を招くことを防ぐために使う。`mactl cluster` は、最終判定時刻が古い場合、STATE を `N/A` と表示する（「mactl cluster の表示」を参照）。
- 最終判定時刻の書き込みは、判定ループ（5秒）ごとには行わない。全ノードのレコードを5秒ごとに書くと、ノードの定期更新との衝突と、etcd への書き込みが増えるため。状態が変わったとき、または前回の書き込みから10秒以上経過したときに、更新する（案）。
- cordon の設定者は、補助条件4（自動 uncordon はコントローラーが cordon したノードに限る）の判定に使う。設定者の項目がない既存のレコードで `Unschedulable` が true のものは、運用者の操作とみなし、自動 uncordon しない。
- `SetHostUnschedulable`（`pkg/db/db-host.go`）は、cordon の設定者を引数で受け取り、`Unschedulable` と同時に記録する。`maadm cluster leave` の cordon（`clusteradm/system.go` の `CordonNode`）は、運用者の操作として記録する。
- 取得は、`HostStatus` を返す既存の API に、追加した項目を含める。API の項目は `api/marmot-api-v1.yaml` に追加して、コード生成を行う。`api/marmot-api-v1.go` は直接編集しない。
- 判定結果を保存するため、リーダーが交代しても、状態と「コントローラーが cordon したか」を引き継げる。連続確認の回数カウントは、メモリのままでよい。

#### 同じレコードに書くことの注意

- 各ノードは、10秒ごとに `PutHostStatus`（`pkg/db/db-host.go`）で、自分のレコードを書き換える。コントローラーも、同じレコードの判定項目を書く。
- 書き込みは、リビジョンを使った比較付き更新（`PutJSONCAS`）で、衝突すると最大10回再試行する。コントローラーの更新も、同じ方式で、判定項目だけを変更する。
- `PutHostStatus` は、現状 `Unschedulable` だけを既存のレコードから引き継ぐ。追加する判定項目も、同様に引き継がないと、ノードの定期更新が判定結果を消してしまう。
- Down のノードは、自分のレコードを更新しない。そのため、コントローラーの書き込みは衝突しにくい。ノードが復帰した直後は、衝突する可能性があるため、再試行の動作をテストで確認する。

### SERVER_UNKNOWN

- `pkg/db/db-servers.go` に `SERVER_UNKNOWN` を追加し、`ServerStatus` の対応表にも追加する。
- 意味：割当ノードと疎通がなく、サーバーの実際の状態を確認できない。
- サーバーは停止しているとは限らない。ネットワーク分断なら、VM が動き続けていて、運用者が別ノードで同じ VM を起動すると、Split Brain になる危険がある。この危険を、状態のメッセージと `mactl` の表示で運用者に示す。
  - メッセージの例：「ノード <node> と疎通がありません。VM は動作を続けている可能性があります。別ノードでの起動は、二重起動（Split Brain）の危険があります」
- 対象は、割当ノードが Down のサーバーのうち、RUNNING、STARTING、STOPPING のもの。
- 対象外は、割当ノードが Down でも、STOPPED、PROVISIONING、PENDING のサーバー。状態を変えず、そのまま残す。ノードが復帰するまで、PROVISIONING と PENDING が進まないことがあるが、運用者の対応に委ねる。
- 復帰：ノードが復帰した後に、UNKNOWN を実際の状態に自動で戻す。詳細は「UNKNOWN からの復帰」に記載する。

### SERVER_UNKNOWN の影響範囲

- `pkg/controller/server-controller.go` の状態ごとの分岐に、UNKNOWN がない。分岐を追加する（扱いは次節）。
- `SERVER_ERROR` を個別に扱っている処理で、UNKNOWN は、ERROR 相当にせず、待機として扱う。どの処理も、UNKNOWN のための分岐は追加しない（ゲートウェイ、ロードバランサー、VPN ゲートウェイ、Kubernetes Engine のロードバランサーと同様に扱う）。各処理の現状の動作と、UNKNOWN の扱いは、次のとおり。

| 処理 | 現状 | UNKNOWN の扱い |
|---|---|---|
| Kubernetes Engine のノード待機（`kubernetes-engine-node.go`） | RUNNING で完了、ERROR でエラー、それ以外は待機 | 待機のまま（変更不要）。ただし、待機が続く場合のタイムアウトの有無を確認する |
| `maadm cluster leave`（`clusteradm/leave.go`） | STOPPED、DELETING、ERROR 以外は、シャットダウン待ち。待ちがタイムアウトすると、強制停止して削除する | 待機のまま（変更不要）。UNKNOWN は、STOPPED、DELETING、ERROR 以外として、既存のタイムアウトまで待つ |
| ゲートウェイ、ロードバランサー、VPN ゲートウェイ、Kubernetes Engine のロードバランサー | RUNNING で次の処理へ進み、ERROR で失敗にする。それ以外は、何もしない（待機） | 何もしない（変更不要）。UNKNOWN は、RUNNING でも ERROR でもないため、待機になる |
| `mactl` の待機処理（`server_lifecycle_by_name.go`、`server_ansible.go`） | 期待する状態になるまで待ち、ERROR を失敗として扱う | 待機のまま（変更不要）。期待する状態にならなければ、既存のタイムアウトになる |

- 待機が長く続く場合は、サーバーの状態が UNKNOWN になっていないかを、運用者が `mactl` の表示で確認する。

### UNKNOWN のサーバーの扱い

- UNKNOWN のサーバーに対して、クラスタコントローラーは、状態を UNKNOWN にする以外は何もしない（再配置、強制停止、起動、停止、削除の自動実行はしない）。表示のみとし、対応は運用者に委ねる。
- ノードが復帰した後の UNKNOWN の解消だけは、次節のとおり、割当ノードのサーバーコントローラーが自動で行う。
- 運用者の操作（起動、停止、削除）は、API で拒否する。拒否することで、運用者が、UNKNOWN のサーバーを別ノードで起動して Split Brain になること、および、操作の要求（STARTING など）が UNKNOWN の状態を上書きして、復帰の処理が働かなくなることを防ぐ。

### UNKNOWN のサーバーへの操作の拒否

- 対象の API は、サーバーの起動（`ApiStartServerById`）、停止（`ApiStopServerById`）、削除（`ApiDeleteServerById`）で、いずれも `pkg/marmotd/api-server.go` にある。
- 現状の起動と停止は、現在の状態を確認せず、`UpdateServerStatus` で STARTING と STOPPING に上書きする。そのため、UNKNOWN の確認を、更新の前に追加する。確認と更新の間に状態が変わる場合に備えて、DB の層に、「UNKNOWN でない場合だけ更新する」条件付き更新の関数を追加し、API はそれを使う。API は、更新が拒否された場合に、409 を返す。
- 拒否するときは、HTTP 409（Conflict）を返し、メッセージに、割当ノードと疎通がないこと、ノードの復帰を待つこと、または運用者がノードの状態を確認することを示す。
- `api/marmot-api-v1.yaml` に、3つの API の 409 応答を追加して、コード生成を行う。
- 削除の例外：割当ノードが `HostStatus` から取り除かれている場合（`maadm cluster prune-node` の実行後）は、削除を拒否しない。ノードが復帰せず、UNKNOWN の状態が解消されないサーバーを、削除できなくなるのを防ぐため。このとき、削除の処理は、既存の `shouldBypassNodeGateForDeletingServer` の `assigned_node_not_found` により、ノードなしで進む。
- サーバーの更新（`ApiUpdateServerById`）は、今回の対象に含めない。
- 内部のコントローラーが、API を通さずに、DB を直接操作して、サーバーの削除を要求する経路は、この拒否の対象外とする。該当する経路は、`kubernetes-engine-controller.go` の、スケールインとクラスタ削除の `SetDeleteTimestamp` である。削除は VM を起動せず、Split Brain を起こさない。また、運用者の削除の意図を反映するものであるため。
  - スケールインでは、削除の要求の前に、cordon と drain（Kubernetes の API）を行う。ノードが停止している場合は、drain が失敗して、削除の要求まで進まない。
- 削除を要求された UNKNOWN のサーバーは、DELETING になり、「疎通なし」のメッセージは、上書きされる。

### 割当ノードが復帰しない場合の削除

- 割当ノードが停止している間は、DELETING のサーバーの削除は進まない。ノードのレコードが `HostStatus` に残っていると、他のノードのサーバーコントローラーは、別ノード割当としてスキップするため（`shouldBypassNodeGateForDeletingServer`）。この間は、サーバー定義、IP の割当、内部 DNS のエントリ、OVN の論理ポートが残り、同じ IP を再利用できない。
- 解消する方法は、運用者が `maadm cluster prune-node <CLUSTER-UUID> <NODE-NAME>` を実行すること。
  - 割当ノードの `HostStatus` が取り除かれ、「割当ノードが `HostStatus` に存在しない」ことになり、他のノードのサーバーコントローラーが、削除を引き継ぐ。
  - VM は、そのノードには存在しないため、「不存在」として成功扱いになり、cloud-init ISO、OVN の論理ポート、DNS、IP の後片付けを行い、サーバー定義を削除する。
  - `prune-node` を実行できるのは、ハートビートが一定時間（`pruneAliveWindow`）以上更新されていないノードに限る。
- 注意：ネットワーク分断だけで、ノードが実際には動いている場合に `prune-node` を実行すると、VM が、そのノード上で動き続けたまま残る（`prune-node` は VM を削除しない）。IP は解放されて、他に割り当てられるため、IP の重複の恐れがある。運用者が、ノードの実際の状態を確認してから実行する。
- 割当ノードが停止している DELETING のサーバーに、削除が進まない原因を示すメッセージは、表示しない。クラスタコントローラーは、DELETING のサーバーの状態やメッセージを更新しない（「UNKNOWN にする以外は何もしない」方針を維持する）。運用者は、`mactl cluster` の STATE が Down のノードを確認して、原因に気付く。

### UNKNOWN からの復帰

- 戻す処理は、割当ノードのサーバーコントローラーが行う。サーバーコントローラーは、自ノードに割り当てられたサーバーだけを処理する（`evaluateNodeAssignment`）。そのため、ノードが復帰して動き出すと、自ノードの UNKNOWN のサーバーだけを処理できる。
- 実際の状態は、既存の libvirt の状態照合（`queryLibvirtDomainState`、`judgeRunningDomain`）で取得する。

| libvirt の実状態 | 戻す先 |
|---|---|
| 実行中 | RUNNING |
| 停止 | STOPPED |
| 定義なし | ERROR（メッセージ：libvirt 上に VM の定義が見つかりません） |
| 一時停止・クラッシュなど、停止と断定できない状態（`DomainStateOther`） | UNKNOWN のまま。次の周期で再確認する |
| 取得できない | UNKNOWN のまま。次の周期で再確認する |

- 戻す条件：自ノードの判定が Active に戻っていること（補助条件3の復帰判定を満たした後）。ハートビートが遅れているだけで、サーバーコントローラーは動いているノードで、UNKNOWN と RUNNING が短い周期で入れ替わるのを防ぐため。Active への更新は、クラスタコントローラー（リーダー）が行うため、リーダーが不在の間は、UNKNOWN は戻らない。
- 更新は、「現在も UNKNOWN で、インスタンス名が一致する場合だけ」更新する条件付き更新（`UpdateServerStatusIfCurrent`）で行い、運用者の操作や他の更新を上書きしない。
- UNKNOWN になる前に受け付けていた STARTING や STOPPING の要求は、失われる。復帰後は、実際の状態に戻るため、運用者が必要なら、操作をやり直す。
- 運用者が、復帰を待たずに UNKNOWN のサーバーを操作した場合は、API が拒否する（「UNKNOWN のサーバーへの操作の拒否」を参照）。

### 通知

- 能動的な通知（メール、Webhook、イベント API など）は行わない。ログへの出力で、運用者に知らせる。
- ログを出力するタイミング（案）：
  - ノードの状態が変わったとき（Active、Suspect、Down の間の遷移）。ノード名、遷移前後の状態、最後に観測したハートビートの時刻を含める。
  - 自動 cordon と自動 uncordon を行ったとき。
  - サーバーを UNKNOWN にしたとき、および UNKNOWN から戻したとき。UNKNOWN にしたときは、Split Brain の危険を示すメッセージを含める。
  - 全ノード同時停止とみなして、処置をしなかったとき。
- 状態が遷移したときだけ出力し、判定ループ（5秒間隔）ごとには出力しない。ログがあふれるのを防ぐため。
- ログの重大度（案）：Down と UNKNOWN は警告（Warn）、復帰は情報（Info）とする。
- 判定結果は、`HostStatus` の項目としても確認できる。

### 他のコントローラーとの関係

- スケジューラー、ネットワーク、イメージの各コントローラーと、サーバー削除のゲートは、従来どおり、`LastUpdated` またはホスト情報の有無で判定する。保存した状態（Active、Suspect、Down）は参照しない。
- Suspect の閾値（30秒）は、現状の `ActiveHostThreshold`（`pkg/marmotd/scheduler.go`）を、そのまま共有する。値を変えないため、スケジューラーの動作は変わらない。
- 保存した状態は、`mactl cluster` の表示、UNKNOWN の復帰、自動 uncordon の判定に使う。
- 判定の基準が二重になるが、スケジューラーなどの既存の動作を、今回の変更に巻き込まないことを優先する。共通の判定関数への統合は、別の変更として扱う。

### 判定結果の取得 API

- 判定結果は、`HostStatus` を返す既存の API の項目に含めるだけとする。専用の API は追加しない。

### mactl cluster の表示

- `mactl cluster`（`cmd/mactl/cmd/marmot_cluster.go` の `printHostCluster`）のテキスト表示に、次の3列を追加する。現状は、疎通の有無と cordon を表示しない。

| 列 | 内容 |
|---|---|
| STATE | 判定結果。ACTIVE、SUSPECT、DOWN のいずれか（サーバーの状態と同じ大文字で表示する。`HostStatus` の `healthState` の値は、Active、Suspect、Down のまま）。次の場合は `N/A` と表示する。<br>・項目がない（コントローラーが未判定、または古いバージョンのノード）<br>・最終判定時刻が、一定時間（案：30秒）より古い（クラスタコントローラーが動いていない可能性がある） |
| CORDON | 配置対象から外れていなければ `-`。外れている場合は、設定者（`controller` または `operator`）。設定者が不明な場合は `N/A` |
| JUDGED | 最終判定時刻からの経過時間。表示の形式は、AGE 列と同じ（`timeSinceText`）。項目がない場合は `N/A` |

- 最終判定時刻が古いかどうかは、`mactl` が、現在時刻との差で判断する。30秒の根拠は、判定ループが5秒、最終判定時刻の更新が最大10秒間隔、リーダー交代の遅れが約15秒であること（案）。
- JSON と YAML の出力は、`HostStatus` をそのまま出力しているため、追加した項目（最終判定時刻を含む）が自動的に含まれる。STATE の `N/A` への置き換えは、テキスト表示だけで行う。
- 表示を変えるため、`cmd/mactl/cmd/marmot_cluster_test.go` の列の期待値を更新する。
- `mactl cluster` は API 経由で `HostStatus` を取得する。`maadm cluster` には、一覧表示のサブコマンドを追加しない。

### ボリューム、イメージ、ネットワークの扱い

サーバーだけでなく、Down のノード上の実体を持つオブジェクトも、UNKNOWN にする。割当ノードが Down でも、`mactl get server` は UNKNOWN になるのに、`mactl get vol`、イメージ、ネットワークが、変わらないままになるのを防ぐため。

#### 対象と状態

- 割当ノード（`Metadata.NodeName`）が Down のノードと一致するオブジェクトが対象。割当ノードが未設定のものは、対象外。
- 種類ごとに、別の状態コードの表を持つため、種類ごとに `UNKNOWN` を新設する（コードは、他の状態や、コメントアウトされた `VOLUME_DELETED = 6` と重ならない値にする）。
- サーバーと同じ考え方で、稼働中の状態だけを UNKNOWN にする。作成中や削除中の状態は変えない。

| 種類 | 新設する状態 | UNKNOWN にする状態 | 変えない状態 |
|---|---|---|---|
| ボリューム | `VOLUME_UNKNOWN = 7` | AVAILABLE | PENDING、PROVISIONING、ERROR、UNAVAILABLE、DELETING |
| イメージ | `IMAGE_UNKNOWN = 7` | AVAILABLE | PENDING、CREATING、FAILED、WAITING、DELETING、DELETED |
| ネットワーク | `NETWORK_UNKNOWN = 8`（7 は `NETWORK_DEL_PENDING` が使用済み） | ACTIVE | PENDING、PROVISIONING、INACTIVE、ERROR、DELETING、DEL-PENDING、WAITING |

#### 対象を絞る条件

- **ボリューム**：割当ノードに実体を持つ種類（`qcow2`、`lvm`）だけを対象にする。`ceph` は、実体がノードにないため、対象外とする（「ノードと疎通がないため確認できない」という意味が、実態と合わないため）。`lvm` の iSCSI ボリュームは、そのノードの LV が実体のため、対象にする。
- **イメージ**：ラベル `syncRole` が `follower` のもの（`db.GetFollowerSyncRole`）だけを対象にする。ヘッドは、他のノードのフォロワーの同期元になるため、影響を確認してから判断する。
- **ネットワーク**：ラベル `syncRole` が `follower` のものと、**他のノードにフォロワーを持たないヘッド**（ラベルなしを含む。ノード専用の `host-bridge` など）を対象にする（`marmotd.IsNetworkUnknownTarget`）。`host-bridge` は、各ノードが自分の libvirt から取り込み、`syncRole` ラベルを付けないため、ヘッドとして扱われる。フォロワーのラベル `headNetworkId` が指すヘッドは、「フォロワーを持つヘッド」で、対象外とする。フォロワーを持つヘッド（例：`mgmt` のヘッド）は、オーバーレイ全体の整合の処理への影響を確認してから判断する。
- **イメージ**：ヘッドを対象にしない方針は、変えない（フォロワーを持たないヘッドも対象外）。
- フォロワーを持つヘッドのネットワークと、ヘッドのイメージは、割当ノードが Down でも、状態が変わらない。この間の動作は、実装時に確認して、メモに記載する。

#### 復帰

ノードが Active に戻った後に、そのノードのコントローラーが、実状態に合わせて戻す。サーバーと同じ条件（自ノードの `healthState` が Active）で、更新は、「現在も UNKNOWN の場合だけ」更新する条件付き更新で行う。

| 種類 | 実状態の確認 | 戻す先 |
|---|---|---|
| ボリューム | 既存の `CheckVolumeBackingStore` | 実体あり：AVAILABLE、実体なし：UNAVAILABLE（実体欠損の既存の状態） |
| イメージ | 実体（qcow2 または LV）の有無 | 実体あり：AVAILABLE、実体なし：DELETED（既存の AVAILABLE の照合と同じ扱い） |
| ネットワーク | フォロワー：既存の ACTIVE の照合処理（`reconcileFollowerActiveNetwork`：libvirt の定義とオーバーレイの確認）を再利用。フォロワーを持たないヘッド：libvirt の定義の有無の確認と、ACTIVE のヘッドの既存の照合（オーバーレイ） | 成功：ACTIVE、失敗：ERROR（その後は、既存の ERROR の自動復旧）。libvirt に問い合わせられない場合は、UNKNOWN のまま |

- 実状態を確認できない場合は、UNKNOWN のまま、次の周期で再確認する。
- 各コントローラーの状態ごとの分岐に、UNKNOWN を追加する。ボリュームは、現状、未知の状態を「不明なステータスのボリュームをスキップ」と警告するため、UNKNOWN の間、毎周期、警告が出ないようにする。

#### API の拒否

- UNKNOWN のボリューム、イメージ、ネットワークへの、更新と削除を、HTTP 409 で拒否する。サーバーと同じ方針で、ボリューム、イメージ、ネットワークのどれにも適用する。
- イメージの削除 API は、同じ名前の全イメージ（ヘッドとフォロワー）に削除日時をセットする。UNKNOWN のイメージが1つでもある場合は、削除全体を拒否する（割当ノードが取り除かれたイメージは、対象外）。一部だけを削除して、UNKNOWN のフォロワーを残すと、ノードの復帰後に、削除済みの名前のイメージが残るため。この結果、フォロワーのノードが Down の間は、そのイメージを削除できない（ノードの復帰、または `maadm cluster prune-node` まで）。
- 割当ノードが `HostStatus` から取り除かれている場合（`maadm cluster prune-node` の実行後）は、削除を拒否しない。
- 確認と更新は、サーバーの `UpdateServerStatusUnlessCode` と同様に、種類ごとに、同じロックの中で行う関数を DB に追加する。
- `maadm cluster prune-node` と `leave` は、フォロワーのネットワークの削除を、DB を直接操作して行う（`DeleteFollowerNetworks`）ため、状態に依存せず、UNKNOWN のネットワークでも動作する（実装時に確認済み）。
- ネットワークの API の拒否は、操作の対象のネットワーク自身（更新、削除）に適用する。ヘッドの削除が、フォロワーへ削除意図を配布する処理は、内部の処理（DB を直接操作）のため、拒否の対象外とする。UNKNOWN のフォロワーは、ノードの復帰後に削除される。
- ヘッドの引き継ぎの候補は、ACTIVE のフォロワーだけのため、UNKNOWN のフォロワーは、候補から自動的に外れる。

#### 表示

- `mactl get vol`、`mactl get image`、`mactl get network` の状態の表示に、`UNKNOWN` を追加する。

### 未決事項

- なし。

---

## 実装計画

1変更セット = 1機能、1変更セット = 別 PR とする。順序は 1 → 2 → 3 → 4 → 5（5 は 1 の後なら、いつでもよい）。

| # | 内容 | 主な変更 |
|---|---|---|
| 1 | HostStatus の項目追加と cordon の設定者の記録 | `api/marmot-api-v1.yaml`（状態、状態に変わった時刻、最後に観測したハートビート、最終判定時刻、cordon の設定者、判定したノード）と再生成。`pkg/db/db-host.go`（`PutHostStatus` の項目の引き継ぎ、`SetHostUnschedulable` の設定者の引数）。`pkg/clusteradm/system.go`（`CordonNode` は運用者として記録）。動作は変わらない |
| 2 | `SERVER_UNKNOWN` の追加と、起動、停止、削除の API 拒否 | `pkg/db/db-servers.go`（定数、対応表、「UNKNOWN でない場合だけ更新する」関数）、`pkg/marmotd/api-server.go`（409 を返す）、`api/marmot-api-v1.yaml`（409 応答）、`pkg/controller/server-controller.go`（UNKNOWN の分岐を追加し、何もしない）。この時点では UNKNOWN になるサーバーがなく、安全 |
| 3 | UNKNOWN からの復帰 | `pkg/controller/server-controller.go`（割当ノードが Active のとき、libvirt の実状態で、RUNNING、STOPPED、ERROR へ戻す）、`pkg/marmotd` の libvirt 照合の関数。コントローラー導入前に入れるため、UNKNOWN が復帰できずに残らない |
| 4 | クラスタコントローラー本体 | `pkg/controller/cluster-controller.go`（新設）、`cmd/marmotd/marmotd-main.go` と `cmd/mactl/test-helper.go` への組み込み、閾値の定数（`pkg/marmotd/scheduler.go`）。状態の遷移、補助条件、自動 cordon と uncordon、UNKNOWN への更新、ログ出力 |
| 5 | `mactl cluster` の表示 | `cmd/mactl/cmd/marmot_cluster.go`（STATE、CORDON、JUDGED の3列）、`marmot_cluster_test.go`、`docs/COMMAND-REFERENCE-mactl.md` |
| 6 | ボリュームの UNKNOWN（`qcow2`、`lvm`） | `VOLUME_UNKNOWN`、条件付き更新、API の拒否、クラスタコントローラーの対象の追加、ボリュームコントローラーの復帰 |
| 7 | イメージの UNKNOWN（フォロワーだけ） | 変更セット6と同様 |
| 8 | ネットワークの UNKNOWN（フォロワーだけ） | 変更セット6と同様。`prune-node` と `leave` への影響の確認を含む |

変更セット6〜8は、変更セット1〜5の後に、種類ごとに、別の変更として行う。ボリュームは、実体の確認の仕組みと、UNAVAILABLE の先例があるため、最初に行う。ネットワークは、ヘッドとフォロワー、オーバーレイの整合の処理との結合が最も強いため、最後に行う。

### 流用する既存の部品

- リーダー判定は `marmotd.IsSchedulerLeader` を使う。ループの枠組みは `runServerController` と `StartSchedulerController` を流用する。
- `HostStatus` の書き込みは、`pkg/db/db-host.go` の比較付き更新（`PutJSONCAS`）を使う。
- サーバーの状態更新は、`updateServerStatusIfCurrent`（`pkg/db/db-servers.go`）と同じ、ロックと比較付き更新の方式にする。
- API は `make generate` で生成する。`api/marmot-api-v1.go` は直接編集しない。

### テストの方針

- 状態の判定は、時刻を引数で受け取る純粋な関数にする。etcd なしで、遷移、連続確認、補助条件2（3台以上、時計の妥当性）、cordon の設定者の保護を、表形式のテストで確認する。
- `HostStatus` の項目の引き継ぎと、「UNKNOWN でない場合だけ更新する」は、既存の etcd を使うテストの基盤で確認する。

### 実装上の注意

- ノードを1台ずつ更新する間は、古いバージョンのノードが混在する。古いノードは、UNKNOWN を復帰できない。リーダーが新しいバージョンになる前に、全ノードを更新する手順が必要。`HostStatus` の `marmotVersion` で、混在を確認できる。
- クラスタコントローラーは、`LastUpdated` を書き換えない。ノードのハートビートを偽装してしまうため。
- リーダーの交代時に、前のリーダーが書いた状態が残らないことを確認する。

---

## 現状分析
「クラスタ構成かどうか」は、1か所で判定しているわけではなく、層ごとに別の基準で判定しています。

**1. marmotd の起動時：設定の読み込み**
`pkg/marmotd/cluster-config-merge.go` の `ResolveClusterConfig` が判定します。
- `etcd_url` が 127.0.0.1、localhost、::1 のいずれかなら、シングルノードとみなします（`IsLocalEtcdURL`、111行目付近）。この場合はローカルの設定ファイルだけを使い、etcd は読みません。
- それ以外の場合は `readClusterConfig` が etcd を確認します。
  - `/marmot/cluster` キーがなければ（`GetClusterInfo` が `db.ErrNotFound`）、クラスタは無効とみなし、ローカル設定を使います。
  - 共有設定（`GetClusterConfig`）が未登録の場合も、ローカル設定を使います。
  - 共有設定があれば、それを適用してキャッシュに保存します。etcd に届かないときは、キャッシュを使います。

**2. クラスタ有効の実体**
`pkg/db/db-cluster.go` で、etcd の `/marmot/cluster`（`ClusterInfoKey`）が存在すればクラスタ有効と定義しています。このキーは `maadm cluster init` や `join` といった `pkg/clusteradm/` の処理が作成します。

**3. API**
`pkg/marmotd/api-host.go` の `ApiGetMarmotClusterInfo` が、キーがなければ 404「cluster is not enabled」を返します。

**4. 実行時のコントローラ**
- `pkg/controller/server-controller.go` の `clusterHasAnyNode` は、ホストステータス一覧に有効なノードが1つでもあるかを見ます。
- `pkg/controller/scheduler-controller.go` の `clusterHasNode` は、特定のノードが一覧に含まれるかを見ます。
- `pkg/controller/network-controller.go` の `collectClusterMemberNodes` と `clusterMemberSignature` は、メンバーノードの集合を作り、その構成が変わったかを検出します。

 
現状は、**ノード停止を検知して新規の配置を止める**ところまでです。停止ノード上の仮想サーバーの状態を操作したり、別ノードへ移したりする機能はありません。

**ある機能：停止ノードを配置対象から外す**
- 各 marmotd は `CollectAndUpdateHostStatus`（`host.go`）で、自ノードの `HostStatus` と `LastUpdated` を etcd に書き込みます。これがハートビートの役割です。
- 判定は `scheduler-controller.go` の `activeNodeNames` で行います。`LastUpdated` が `ActiveHostThreshold`（30秒、`scheduler.go`）より古いノードは「停止」とみなし、配置候補から外します。
- `Unschedulable=true`（cordon）のノードも配置候補から外れます。設定は `SetHostUnschedulable`（`db-host.go`）が行い、`maadm cluster leave` などの `clusteradm` が使います。
- PENDING のサーバーは、残った稼働ノードから負荷の少ないノードを選んで割り当てます（`selectLeastLoadedNode`）。稼働ノードがない場合、または `spec.cpuModel` に合うノードがない場合は、PENDING のまま待機します。
- スケジューラは、リーダー選出（`leader_election.go`）で選ばれたノードが動かします。

**ない機能**
- **停止ノード上のサーバー**：RUNNING などの状態のまま残ります。ERROR や UNKNOWN への更新も、強制停止も、別ノードへの再配置（フェイルオーバー）もありません。`LastUpdated` を見て停止を判定しているのは、新規配置、`clusteradm` の leave、prune、join だけです。
- **`metadata.nodeName` が割り当て済みのサーバー**：割当先ノードが停止していても、そのまま残ります。`clusterHasNode` は、ホストステータスのエントリが存在するかだけを見ており、稼働しているかどうかは見ません。
- **削除中のサーバー**：`shouldBypassNodeGateForDeletingServer`（`server-controller.go`）は、割当ノードがクラスタにいない場合だけ削除処理を進めます。ノードが停止しているだけの場合は、ノードが復帰するまで削除は進みません。
- **自動 cordon**：停止を検出して自動で `Unschedulable` を立てる処理はなく、手動の leave 処理だけです。

---