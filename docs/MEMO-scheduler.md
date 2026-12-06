# スケジューラー（VM の配置先ノード選定）

クラスタ構成時に、Server（VM）をどのノードで動かすかを決めるスケジューラーのロジックをまとめる。
実装は [scheduler-controller.go](../pkg/controller/scheduler-controller.go) の `schedulerControllerLoop` と、
[scheduler.go](../pkg/marmotd/scheduler.go)、[leader_election.go](../pkg/marmotd/leader_election.go) である。
全体の位置づけは [MEMO-hvcluster.md](MEMO-hvcluster.md)、コントローラー全体は [MATMOT-CONTROLLERS.md](MATMOT-CONTROLLERS.md)、未解決の課題は [MARMOT-CONTROLLER-ISSUES.md](MARMOT-CONTROLLER-ISSUES.md) を参照。

## 1. 基本方針

- 配置先は `metadata.nodeName` に書き込んで表す。各ノードの VM コントローラーは、自ノードが `nodeName` のサーバーだけを処理し、`nodeName` が未設定のサーバーは処理しない。
- 割り当てを行うのは、クラスタ内でリーダーに選ばれた 1 ノードだけである。矛盾した割り当てを避けるため、スケジューラーは同時に 1 台だけ動かす。
- 評価は、割り当て済みの VM 台数だけで行う。CPU、メモリ、ストレージの空き容量は見ない（実 CPU コア数や搭載メモリ量を超えて配置してよい、という Marmot の方針に合わせている）。

## 2. 誰が決めるか（リーダー選出）

- 各ノードの `marmotd` が同じスケジューラーコントローラーを起動し、etcd の選挙（`concurrency.Election`、キー `/marmot/election/scheduler`）に立候補する。
- 選挙に勝ったノードがリーダーである。リースの TTL は 15 秒（`LeaderElectionTTLSeconds`）で、リーダーが停止すると TTL の経過後に別ノードへ移る。etcd とのセッションが失効した場合は、リーダー情報を破棄して再度立候補する。
- 制御ループの冒頭で `IsSchedulerLeader` を判定し、リーダーでなければ何もしない。選挙が未開始、またはリーダーが不明の間は、どのノードもリーダーではない。
- 経緯: 以前は、アクティブなノードのうち HOSTID が最小のノードをリーダーとしていた。現在は、HOSTID の大小はリーダーに影響しない（重複だけが不可）。詳細は [MARMOT-CONTROLLER-ISSUES.md](MARMOT-CONTROLLER-ISSUES.md) の共通課題 7 を参照。

## 3. 実行契機

- 5 秒周期（`SCHEDULER_CONTROLLER_INTERVAL`）。
- `/marmot/server/` の etcd watch の通知。変更時と、watch の開始・再作成時に実行する。watch 起因の実行は、前回の処理完了から 1 秒以上空ける。
- `/marmot/hoststatus/` は、ハートビートで定期更新されるため watch しない。リーダーの交代は 5 秒周期で検知する。

## 4. 配置先の候補ノード

`HostStatus` から、次の条件をすべて満たすノードを候補とする（`activeNodeNames`）。

| 条件 | 内容 |
|---|---|
| アクティブ | `LastUpdated` が 30 秒以内（`ActiveHostThreshold`）。ホストコントローラーが 10 秒周期で更新するため、3 周期分を許容する |
| スケジュール可能 | `unschedulable` が true でない（`maadm cluster leave` の実行中に、離脱するノードへ設定される） |
| ノード名 | `nodeName` が空でない |

候補が 1 台もない場合は、警告を出して何もしない。

## 5. 割り当ての手順

制御ループは、状態が `PENDING` のサーバーを 1 件ずつ、次の順に処理する。

1. **`metadata.nodeName` が指定済みの場合**: スケジューラーは配置先を選ばず、検証だけを行う。
   - 指定ノードがクラスタに存在しなければ、`ERROR` にする。
   - `spec.cpuModel` も指定されていて、指定ノードの CPU モデルと一致しなければ、`ERROR` にする。
2. **`nodeName` が未指定の場合**: 次の順に配置先を選ぶ。
   1. `spec.cpuModel` が指定されていれば、CPU モデルが一致する（大文字小文字を無視した完全一致）ノードだけに候補を絞る。一致するノードがなければ、警告を出して `PENDING` のまま待機する。
   2. 候補のうち、割り当て済み VM 数が最小のノードを選ぶ（`selectLeastLoadedNode`）。同数なら、ノード名の昇順で選ぶ。
   3. `AssignNodeToServer` で `metadata.nodeName` に書き込む。サーバー単位のロックと CAS（ModRevision による楽観排他）を使い、すでに `nodeName` が設定されていれば何もしない。
   4. 成功したら、ローカルの VM 数を 1 増やす。同じループ内で複数のサーバーを配置するときに、均等に分散させるためである。

割り当て済み VM 数は、ループの開始時に全 Server を数えて作る（`buildNodeLoads`）。`DELETING` のサーバーと、候補でないノードに割り当てられたサーバーは数えない。

## 6. スケジューラーを通らない配置

- **ストレージによる固定**: 事前に作成したボリュームのあるノードに配置が固定される場合は、スケジューラーではなく `ResolveAndAssignServerNodeByStorage`（[server.go](../pkg/marmotd/server.go)）が `nodeName` を設定する。ストレージ制約も `nodeName` の指定もないときは設定せず、スケジューラーに任せる。
- **利用者による指定**: 上記 5-1 のとおり、`metadata.nodeName` を指定すると、スケジューラーは検証だけを行う。
- **他リソースの VM**: LB や Kubernetes Engine のノードなど、コントローラーが作成する VM の配置先は、Server としてこのスケジューラーが決める（LB コントローラーは配置先を直接決めない）。

## 7. iSCSI ターゲットの担当ノード

iSCSI ターゲットを担当するノードの判定にも、リーダー選出を使う（`IsIscsiServer`）。

1. アクティブなノードの `HostStatus` に `IscsiServer=true` があれば、そのノードが担当する。
2. どのノードにも設定がなければ、スケジューラーリーダーが担当する。

## 8. 既知の制約

- 負荷の評価が VM 台数だけで、ノードごとの容量差を考慮しない（[MARMOT-CONTROLLER-ISSUES.md](MARMOT-CONTROLLER-ISSUES.md) の Scheduler の節を参照）。
- リーダーの古い操作を拒否するフェンシングトークンはない。
- ノードが停止しても、割り当て済みのサーバーを別ノードへ移す仕組みはない（フェイルオーバーなし）。
- [scheduler.go](../pkg/marmotd/scheduler.go) の `SelectNode`（`HostAllocation.TotalVMs` の少ない順、同数ならノード名の昇順）は、現在、本番のコードから呼ばれていない。
