# etcd 直接アクセス方式のスケール見積もり

各ノードの `marmotd` が、同一の etcd クラスタへ直接アクセスする現在の方式が、どの規模までスケールできるかをまとめる。
数値はコードの読み取りに基づく概算であり、負荷試験で測った値ではない。
関連する資料は [MEMO-scheduler.md](MEMO-scheduler.md)、[MATMOT-CONTROLLERS.md](MATMOT-CONTROLLERS.md)、[MARMOT-CONTROLLER-ISSUES.md](MARMOT-CONTROLLER-ISSUES.md) を参照。

## 1. 結論

- 数十ノード、数千 VM の規模までは、実用上問題ない。
- 100 ノード以上、または 1 万オブジェクトを超える規模では、etcd のデータ量と読み取り負荷が制約になりやすい。

## 2. 現在のアクセス方式

- 全ノードの `marmotd` が、同一の etcd クラスタへ直接接続する。
- 各コントローラーは、一定周期で対象プレフィックスを全件取得（`WithPrefix`）し、自ノードが担当するものだけを絞り込んで処理する（ポーリング型）。

| コントローラー | 周期 |
|---|---|
| Server、Volume、Network、Image、Scheduler | 5 秒 |
| Host、Kubernetes Engine | 10 秒 |
| Gateway、VPN Gateway | 15 秒 |
| Application LB、Network LB | 各コントローラーの設定による |

- 全件取得の例は、`GetServers`（[db-servers.go](../pkg/db/db-servers.go)）と `GetAllHostStatus`（[db-host.go](../pkg/db/db-host.go)）である。
- Server コントローラーの `serverControllerLoop`（[server-controller.go](../pkg/controller/server-controller.go)）は、毎周期で全ノードの `HostStatus` と全 Server を取得し、その中から自ノード分だけを処理する。
- etcd の watch を使うのは、[server-controller.go](../pkg/controller/server-controller.go) の通知用だけである。周期処理を早く起動するための補助であり、ポーリングは残っている。
- スケジューラーのリーダー選出は、etcd の election（TTL 15 秒）で行う。リーダーは 1 ノードだけなので、負荷の主因にはならない。

## 3. 負荷の見積もり

ノード数を N、全オブジェクト（Server など）の数を S、1 件の JSON を約 2〜5KB とする。

- 1 ノードの読み取りは、全件取得の回数 × S に比例する。
- クラスタ全体の読み取りは、N × S × 周期あたりの回数に比例する。ノード数とオブジェクト数の積で増える（二乗的に増える）。

| 規模 | 見立て |
|---|---|
| 〜20 ノード / 〜2,000 オブジェクト | 余裕がある。etcd は 3 台で十分である。 |
| 〜50 ノード / 〜1 万オブジェクト | 動作する。CPU と etcd のレイテンシを監視する。 |
| 100 ノード以上 / 1 万オブジェクト超 | ボトルネックが出始める。全件取得の転送量が数十 MB/秒になり、5 秒周期のループが周期内に終わらなくなる可能性がある。 |

etcd 自体の上限は、既定で 2GB（`--quota-backend-bytes`）、推奨は 8GB までである。

## 4. 主なボトルネック

1. **全件ポーリング**: N × S のスケール特性が最も効く。
2. **HostStatus の読み取り**: ハートビートの書き込みは N ノード × 10 秒ごとで少量だが、`HostStatus` を全件読むループが多く、読み取りが増える。
3. **JSON の大きさ**: Server オブジェクトが大きいと、デコードの CPU 負荷が各ノードで毎周期発生する。
4. **リビジョンの肥大**: コンパクションと defrag を設定していないと、DB サイズが増えて遅くなる。

## 5. 改善策

- 自ノード分だけを読む（キーに nodeName を含める、またはインデックスキーを追加する）。
- 全件ポーリングを watch による差分更新に置き換え、ローカルキャッシュ（informer 方式）を持つ。
- `HostStatus` の読み取りを、リーダーまたはキャッシュ経由にする。
- etcd の自動コンパクションを設定し、SSD と専用ネットワークを使う。

## 6. 未実施の検証

- ノード数と Server 数を変えて、etcd のレイテンシと各コントローラーのループ所要時間を測る負荷試験は、まだ実施していない。上記の規模別の見立ては、その結果で見直す。
