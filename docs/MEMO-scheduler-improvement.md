# スケジューラー改善設計メモ（CPU・メモリ使用量を考慮したスコアリングへの発展）

[MEMO-hvcluster.md](MEMO-hvcluster.md) の方針（スコアは当面「稼働する VM の数」とし、CPU・メモリ・CPU 使用率は後日追加する。実 CPU コア数や搭載メモリ量を超えて配置してよい）を保ったまま、後日の機能追加が容易になる構造を先に作るための設計メモである。
現状のロジックは [MEMO-scheduler.md](MEMO-scheduler.md) を参照。本書は設計案であり、未実装である。

## 1. 目的と非目的

- 目的: スコア計算を 1 か所に集約し、ホストの実使用量を `HostStatus` に記録して API で見られるようにする。これにより、後日スコアラーの差し替えだけで CPU・メモリを考慮した配置へ発展できる。
- 非目的（今回の範囲外）:
  - 段階 2 と段階 4（重みを省略した場合）では、配置先の選定結果を変えない。選定結果が変わるのは、段階 3（集計規則の変更）と段階 5（重みの有効化）だけである（5 章）。
  - 空き容量による配置の拒否（オーバーコミットを許す方針のため、使用量は選ぶ順序の材料にとどめる）。
  - 稼働中の VM の再配置（ライブマイグレーション、フェイルオーバー）。

## 2. 現状と課題

収集と記録の仕組みは、すでにある。

- [host-controller.go](../pkg/controller/host-controller.go) が 10 秒周期で `CollectAndUpdateHostStatus()` を呼び、`HostStatus` を etcd に書く。
- [host.go](../pkg/marmotd/host.go) の `collectHostCapacity` が CPU コア数・メモリ搭載量・ディスク・CPU モデルを、`collectHostAllocation` が VM 台数・割当 CPU・割当メモリを集める。

課題は次のとおり。

| # | 課題 | 内容 |
|---|---|---|
| 1 | 実使用量がない | 記録しているのは割当量（`Spec.Cpu`、`Spec.Memory` の合計）だけで、CPU 使用率・メモリの実使用量はない |
| 2 | スコア計算が分散している | 本番で使われるのは [scheduler-controller.go](../pkg/controller/scheduler-controller.go) の `selectLeastLoadedNode` である。[scheduler.go](../pkg/marmotd/scheduler.go) の `SelectNode` は本番から呼ばれていないが、同じ規則を別に持つ（削除する。7 章） |
| 3 | 台数と割当量の集計規則が異なる | 台数: `buildNodeLoads` は `DELETING` を除く全 Server を数える。`collectHostAllocation` の `TotalVMs` は `Status` が `nil` の Server を数え、`DELETING` や `ERROR` も含む。割当量: `allocatedCpuCores`、`allocatedMemoryMB` は `RUNNING` の Server だけを足す。このため、台数に入る `PENDING` などの VM が、割当量には入らない。さらに `HostAllocation` は最大 10 秒古い |
| 4 | 鮮度の差 | スケジューラーは 5 秒周期、`HostStatus` は 10 秒周期で更新される。`HostStatus` の値だけで判断すると、直前の割り当てが反映されない |
| 5 | 集計の負荷 | 各ノードが 10 秒ごとに全 Server を取得して絞り込むため、ノード数に比例して etcd の読み出しが増える（対策は 8 章。当面は対応しない） |

## 3. 設計案（案 A: 現行構造の最小拡張）

### 3.1 スコアラーの抽象化

- `pkg/marmotd/scheduler.go` に、スコアラーの型と入力を定義する。

  ```go
  // NodeLoad は 1 ノードに配置済みの負荷。台数・vCPU・メモリを、同じ規則（3.3 節）で数える。
  type NodeLoad struct {
      Servers  int
      CPU      int
      MemoryMB int
  }

  // NodeView はスコア計算の入力。スケジューラー内で数えた配置済みの負荷と、HostStatus をまとめる。
  type NodeView struct {
      Name   string
      Status api.HostStatus
      Placed NodeLoad // 同一ループ内の割り当て結果を含む
  }

  // NodeScorer は値が小さいほど優先されるスコアを返す。
  type NodeScorer func(v NodeView) float64
  ```

- 既定のスコアラーは `Placed.Servers` を返すだけとする。並べ替えは「スコアの昇順、同点はノード名の昇順」に固定し、結果を決定的にする。
- 候補の絞り込みと順位付けを分ける。
  - フィルタ段: アクティブ、`unschedulable` でない、`nodeName` が空でない、`spec.cpuModel` の一致（現行の `activeNodeNames`、`nodesMatchingCPUModel` を整理する）。
  - スコア段: フィルタ後の候補をスコアラーで並べる。
- `selectLeastLoadedNode` をスコアラー経由にする。`SelectNode` は削除する（7 章）。

### 3.2 実使用量の記録

- `api/marmot-api-v1.yaml` の `HostStatus` に `usage`（`HostUsage`）を追加する。`HostAllocation`（割当量）とは分け、実測値だけを入れる。`api/marmot-api-v1.go` は直接編集せず、yaml から再生成する。

  | 項目 | 内容 |
  |---|---|
  | `cpuUsagePercent` | CPU 使用率（指数移動平均。4 章） |
  | `memoryUsedMB` | 使用メモリ（API での表示用。スコアには使わない） |
  | `memoryAvailableMB` | 利用可能メモリ（`MemAvailable`） |
  | `collectedAt` | 収集時刻 |

  スコアで使わない項目は、必要になるまで追加しない。ロードアベレージは、今回は入れない。

- `host.go` に `collectHostUsage()` を追加する。`/proc/stat`、`/proc/meminfo` を読む。CPU 使用率は前回サンプルとの差分で求めるため、前回値と移動平均の状態は `hostController` に保持する。
- 最初の収集には前回サンプルがないため、`cpuUsagePercent` を含む `usage` は省略する。2 回目の収集から記録し、移動平均は最初の差分値で初期化する。`marmotd` を再起動すると状態が失われるため、再起動直後も同様に、1 周期の間は `usage` が省略される。
- 収集に失敗しても `HostStatus` 全体の更新は止めず、`usage` を省略する。
- `/marmot/hoststatus/` を返す既存の API で `usage` も返す。ホストごとのリソース状況を API で見られるようにする（MEMO-hvcluster.md の要件）。

### 3.3 台数と割当量の数え方

- スケジューラー内に、台数・vCPU・メモリを集計する関数を 1 つ置く。`servers` を 1 回走査し、ノードごとに `NodeLoad`（3.1 節）を作る。台数と割当量の対象が必ず一致する。
- 数える対象は次のとおり（7 章の決定事項）。台数には 1 を、vCPU には `Spec.Cpu` を、メモリには `Spec.Memory` を足す。`Spec.Cpu` や `Spec.Memory` が `nil` の Server は 0 として足す（現行の `collectHostAllocation` と同じ）。

  | 状態 | 数える |
  |---|---|
  | `PENDING`（ノード割り当て済み）、`PROVISIONING`、`STARTING`、`RUNNING`、`STOPPING` | 数える |
  | `ERROR` | 数える |
  | `DELETING` | 数える |
  | `STOPPED` | 数えない |

- 現行との差: `buildNodeLoads` は `DELETING` を数えず、`STOPPED` を数える。決定後は、`DELETING` が増え、`STOPPED` が減る。そのため、選定結果が変わりうる。挙動を変えないスコアラーの共通化とは別の変更セットにする。
- 同一周期内の補正: Server を 1 件割り当てるたびに、その Server の台数 1、`Spec.Cpu`、`Spec.Memory` を、割り当て先ノードの `NodeLoad` に加える。現行の `nodeLoads[targetNode]++` を拡張したもので、同じ周期内で 1 つのノードに集中することを防ぐ。
- `HostAllocation`（`HostStatus` の `totalVMs`、`allocatedCpuCores`、`allocatedMemoryMB` など）は、API で見せる値としてそのまま残し、意味を変えない。`totalVMs`、`runningVMs`、`stoppedVMs` は API の利用者が `total = running + stopped` と読む可能性があり、`totalVMs` から `STOPPED` を除くと互換性を壊すためである。スケジューラーは `HostAllocation` を判断に使わない。`HostAllocation` は最大 10 秒古く、`RUNNING` だけを足すため、台数と対象が一致しない。

## 4. 将来の複合スコア

使用量を使う段階では、各指標を 0〜1 に正規化し、重み付けして足す。値が小さいほど優先する。

```
score = wVM    * (Placed.Servers / 全ノードの最大 Placed.Servers)
      + wCPU   * min(CPU使用率の平滑値, 1)
      + wMem   * (1 - memoryAvailableMB / 搭載メモリ)
      + wAlloc * (Placed.CPU / 実コア数)    // Placed は 3.3 節の NodeLoad。HostAllocation は使わない
```

- 割当量と実測値の両方を使う。実測だけでは起動直後の低負荷な VM を見落とし、割当だけでは実際に空いているノードを活かせない。
- メモリには `MemAvailable` を使う。`Spec.Memory` の合計は、ホストの実消費と一致しない。ゲストが触っていないページはホストの物理メモリを消費せず、KSM（同一ページの共有）やバルーニングが有効なら、さらに差が出る。Marmot の VM 定義には virtio の memballoon が付くが、回収の運用をしているかは確認していない。
- 正規化の規則:
  - 「全ノードの最大値」は、フィルタ後の候補ノードの中での最大値とする。最大値が 0 の項は 0 として扱う（0 除算を避ける）。
  - 候補ノードの中での相対値になるため、1 台の増減で全ノードのスコアが動く。順位は台数の大小と一致するため、重みが台数のみの場合は現行と同じ結果になる。
- 重みは `/etc/marmot/marmotd.json` で変更できる（7 章）。省略時は `wVM=1`、他は 0 とし、現行と同じ結果にする。
- 実測値（`usage`）を使う条件:
  - 候補ノードのすべてで、`usage` があり、`collectedAt` が 30 秒以内（`ActiveHostThreshold` と同じ）で、`Capacity.MemoryMB` と `Capacity.CpuCores` が取得できていること。
  - 1 台でも満たさなければ、クラスタ全体で台数のみで評価し、評価方法の混在を避ける。ローリングアップデート中に旧バージョンの `marmotd` が混在する間も、台数のみで評価する。
- 割り当て直後の補正は、3.3 節のとおり `NodeLoad` に加算する。`Spec.Cpu` と `Spec.Memory` も加えるため、`wAlloc` や将来の重みにも反映される。
- CPU 使用率は、収集側で指数移動平均（直近 1〜5 分）にして保存する。瞬間値は振れが大きい。

## 5. 実装の順序

各段階は、別の変更セット（別 PR）にする。

| 段階 | 内容 | 選定結果への影響 |
|---|---|---|
| 1 | `HostUsage` の追加（yaml、再生成、`collectHostUsage`、CPU 使用率の移動平均、API での公開） | なし |
| 2 | `SelectNode` とそのテストの削除、スコアラーの共通化（`NodeScorer`、フィルタとスコアの分離）、`NodeLoad` の導入と同一周期内の補正（既定のスコアは台数のみ。集計の対象は現行のまま）、[MEMO-scheduler.md](MEMO-scheduler.md) の 8 章（既知の制約）の `SelectNode` の記述を更新 | なし |
| 3 | 台数・割当量の集計規則の変更（3.3 節の表。`DELETING` を数え、`STOPPED` を数えない） | 状況により変わりうる |
| 4 | 複合スコアラーの追加と、重みの設定項目の追加（`marmotd.json`。省略時は台数のみ） | なし（省略時は） |
| 5 | 重みの有効化と実機検証 | あり（重みを有効にした場合） |

重みは段階 4 から設定できる。平滑化（段階 1）と同一周期内の補正（段階 2）が済んでいるため、使用量の振れや 1 台への集中による不具合は避けられる。段階 5 では、重みを有効にして実機で検証する。

## 6. 検証方法

- 段階 1: ホストの `usage` が API で返り、`/proc` の値と整合する。収集失敗時に `usage` が省略され、`HostStatus` の更新が続く。
- 段階 2: 既存のスケジューラーのテスト（[scheduler_test.go](../pkg/marmotd/scheduler_test.go)、[scheduler-controller_test.go](../pkg/controller/scheduler-controller_test.go)）が、変更前と同じ結果で通る。`go test ./pkg/marmotd/... ./pkg/controller/...`
- 段階 4 以降: 重みを変えたときの順位を、固定の `HostStatus` を与える単体テストで確認する。実測値を使う条件（4 章）、すなわち `usage` の欠落、`collectedAt` が 30 秒を超えて古い、`Capacity` の欠落のいずれかが 1 台でもあれば、台数のみで評価されることも確認する。最大値が 0 の場合に 0 除算にならないことも確認する。

## 7. 決定事項

- **台数の数え方**: `DELETING` と `ERROR` の VM は数える。停止中（`STOPPED`）の VM は数えない。詳細は 3.3 節の表を参照。`STOPPING`（停止処理中）は、まだ資源を使っているため数える。停止した VM を再起動すると、割り当て済みのノードの負荷が後から増える点は、許容する。
- **`SelectNode` の扱い**: 削除する。本番から呼ばれておらず、`selectLeastLoadedNode` と同じ規則を別に持つため、スコア計算を 1 か所にする。あわせて、`SelectNode` だけが使う `allocatedVMs` と、`scheduler_test.go` の `SelectNode` のテストも削除する。`filterActiveHosts`（`ovn_bootstrap.go`、`server.go` でも使用）と `ErrNoActiveHosts`（`scheduler-controller.go` で使用）は残す。削除は段階 2 で、コードの変更として実施する。
- **スコアの重み**: `/etc/marmot/marmotd.json` で変更可能にする。省略時は `wVM=1`、他は 0（台数のみ）とし、現行と同じ結果にする。運用データを見ながら、再ビルドなしで調整できる。ただし、反映には `marmotd` の再起動が必要である（現行の `CurrentConfig()` はロード時の値を使い、再読み込みの仕組みがない。今回も再読み込みは実装しない）。設定項目の名前と、値の検証（負値や全て 0 の扱い）は、段階 4 の実装時に決める。
  - 検討した別案: コード内の固定値にする案。単純だが、変更に再ビルドと配布が必要になるため採用しない。

### 設定例（案）

既存の項目（`deletion_delay_seconds` など）に合わせて snake_case とし、`scheduler_weights` オブジェクトにまとめる。項目名は仮の名前であり、実装時に確定する。

**省略した場合（現行と同じ。台数のみで評価する）**

```json
{
  "node_name": "hv0",
  "etcd_url": "http://127.0.0.1:2379"
}
```

`scheduler_weights` を書かなければ、`vm_count=1`、他は 0 として扱う。既存の設定ファイルは、変更なしで動く。

**CPU とメモリの使用状況も考慮する場合**

```json
{
  "node_name": "hv0",
  "etcd_url": "http://127.0.0.1:2379",
  "scheduler_weights": {
    "vm_count": 1.0,
    "cpu_usage": 0.5,
    "memory_usage": 0.5,
    "cpu_allocation": 0.0
  }
}
```

| 項目 | 対応する指標（4 章） | 意味 |
|---|---|---|
| `vm_count` | 配置済み VM 数（`Placed.Servers`） / 全ノードの最大値 | 台数の少ないノードを優先する度合い |
| `cpu_usage` | CPU 使用率の平滑値 | CPU が空いているノードを優先する度合い |
| `memory_usage` | `1 - memoryAvailableMB / 搭載メモリ` | メモリに余裕があるノードを優先する度合い |
| `cpu_allocation` | 配置済み vCPU 合計（`Placed.CPU`） / 実コア数 | オーバーコミット度の低いノードを優先する度合い |

- 値の大小は相対的で、合計が 1 である必要はない（スコアの並べ替えにだけ使う）。
- 例では、台数を最も重視し、CPU とメモリの実使用率を半分の重みで加えている。
- 全ノードの `usage` が揃っていないときは、設定にかかわらず台数のみで評価する（4 章）。
- 重みを使うのは、スケジューラーリーダーのノードだけである。リーダーのローカルの `marmotd.json` が使われるため、ノードごとに重みが異なると、リーダーが交代したときに配置の傾向が変わる。全ノードの `marmotd.json` の `scheduler_weights` を同じ内容にそろえる。
- 不一致を防ぐため、リーダーになったとき、および重みが有効なときのスケジューラーの起動時に、使用中の重みをログに出力する。ノード間の不一致を自動で検出する仕組み（重みの etcd での共有、`HostStatus` への記録と警告）は、8 章の将来の課題とする。
- 設定の反映には `marmotd` の再起動が必要である。重みを変更するときは、全ノードを順に再起動する。

## 8. 将来の課題（スケーリングを本格的に考える段階で対策する）

次の 3 件は、ノード数や Server 数が増えて、etcd の負荷が問題になった段階、またはクラスタの運用が拡大した段階で対策する。現時点では実施せず、本書の範囲外とする。未決事項は、現在ない。

1. **書き込み頻度の低減**: `usage` の更新（10 秒周期）で、ノード数に比例して etcd への書き込みが増える。変化が小さいときは書き込みを間引く、などの対策を検討する。
2. **台数カウンターの etcd 保持**: 全 Server の読み出しをなくす案。Server の割り当て・削除のトランザクション内でカウンターを増減する。台数が数千を超えてから検討する。ずれの修復用に再集計も必要になる。2 章の課題 5（集計の負荷）への対策でもある。
3. **重みの不一致の検出**: ノードごとの `marmotd.json` の重みが食い違っても、現状は検出できない。重みを etcd で共有する、または各ノードの重みを `HostStatus` に記録して、リーダーが不一致を警告する、などを検討する。

## 9. 採用しない案

- 外部メトリクス基盤（node_exporter、Prometheus）からの取得: 「自己ホストコントローラーが収集して etcd に記録する」という方針と合わないため。
