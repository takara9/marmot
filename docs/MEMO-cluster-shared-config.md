# クラスタ共有設定の設計メモ

marmot をクラスタ化したとき、ノード固有の設定を除く `marmotd.json` の項目を etcd に置き、マスターノードの設定をクラスタで共有する設計のメモです。現時点では未実装で、設計方針と実装の段階をまとめています。

## 背景と現状

- `MarmotdConfig`（`pkg/marmotd/marmotd-config.go`）に、ノード固有の項目と共通の項目が混在している。
- `cmd/marmotd/marmotd-main.go` は `LoadConfig(file)`、`SetRuntimeConfig` の順に処理し、設定の取得元はローカルファイルだけである。
- `maadm cluster join` は、ローカルの `marmotd.json` の `etcd_url` などを書き換えるだけで、マスターの設定を引き継がない。
- etcd には、すでに `/marmot/cluster`（CLUSTER-ID）と `/marmot/hoststatus`（ホスト情報）がある。
- `SetRuntimeConfig` と `CurrentConfig` は、設定を実行時に入れ替える前提の作りになっている。

## 項目の分類

| 区分 | 項目 | 保存先 |
|---|---|---|
| ノード固有 | `node_name`、`default_underlay_interface`、`os_volume_group`、`data_volume_group`、`storage_classes[].volume_group`（VG 名）、起動用の `etcd_url` | `/etc/marmot/marmotd.json` |
| クラスタ共有 | 上記以外すべて。`api_listen_addr`、`api-advertise-host-bridge-address`、`dns_listen_addr`、`etcd_url`（共有値）、`domain`、`dns_upstream`、`dns_client_allow_cidrs`、`overlay_mtu`、各種タイムアウト、`os_images`、`loki_push_url`、`ceph_*`、`management_network_acl_allow`、`apt_cacher_ng_enabled`、`session_idle_timeout`、`host-bridge-*`、`storage_classes` のクラス名と有効フラグ | etcd `/marmot/cluster/config` |
| TLS 証明書・鍵 | `tls_cert_file`、`tls_key_file` の指す証明書と鍵の中身 | etcd `/marmot/cluster/tls` |
| ノードごとの上書き | 共有項目のうち、特定ノードだけ値を変えたいもの | etcd `/marmot/cluster/config/nodes/<node_name>` |

`storage_classes` は分割する。クラス名と有効フラグは共有し、クラスから VG への対応だけをノードごとに持たせる。

## 設計

1. **構造体の分割**: `NodeConfig` と `ClusterConfig` に分ける。JSON のキー名は現行のままにし、既存の `marmotd.json` をそのまま読めるようにする。`DisallowUnknownFields` も維持する。
2. **etcd のデータ**: `/marmot/cluster/config` に `ClusterConfig` と `revision` を JSON で保存する。更新は etcd の Txn（ModRevision の比較）で行い、同時編集を防ぐ。
3. **起動時のマージ**: `LoadConfig` の後、etcd 接続の後に適用し、既存の `SetRuntimeConfig` へ渡す。
    - クラスタ有効時（`/marmot/cluster` が存在するとき）の優先順位は、`node_overrides` > etcd の共有値 > ローカルファイルの共有項目、とする。ローカルファイルの共有項目は無視して、警告をログに出す。
    - クラスタ無効時（単独ノード）は、現行どおりファイルだけを使う。
4. **配布のタイミング**:
    - `maadm cluster init` は、マスターの現在の共有項目を etcd へ初期投入する。投入後の正は etcd であり、マスターのファイルは参照しない。
    - `maadm cluster join` は、ローカルの `marmotd.json` に、ノード固有の項目と `etcd_url` だけを書く。
5. **変更の反映**: marmotd が `/marmot/cluster/config` を watch する。
    - 即時反映できる項目: タイムアウト、`session_idle_timeout`、ACL、`apt_cacher_ng_enabled`、`os_images`。
    - 再起動が必要な項目: DNS 上流、Loki、`overlay_mtu`、`host-bridge-*`。ログと `mactl` の表示で「要再起動」と示す。
6. **編集手段**: `mactl cluster config get|set|edit` を追加する。`api/marmot-api-v1.yaml` に API を追加してコードを再生成する。更新前に、`normalizeConfig` とバリデーションを通す。
7. **etcd 障害対策**: 取得した共有設定を `/var/lib/marmot/cluster-config.cache.json` にキャッシュする。起動時に etcd から読めない場合は、このキャッシュで起動する。

## 個別項目の決定事項

| 項目 | 決定 |
|---|---|
| `etcd_url` | ローカルはブートストラップ用に残し、etcd にも共有値として保存する。起動時に両者を比較し、差異があれば警告する。`maadm cluster join` が書く共有項目は、この値だけである。 |
| `api-advertise-host-bridge-address` | マスターまたは VIP を指す、単一の公開エンドポイントとして共有する。MKE のロードバランサ URL の構築に使われる。 |
| `dns_listen_addr` | IP 指定のまま共有する。全ノードがその IP（VIP など）を持つ前提とする。持たないノードでは bind に失敗するため、起動時に検出してエラーメッセージを出す。そのノードだけ `node_overrides` で回避できる。 |
| `api_listen_addr` | `0.0.0.0:8750` のようなワイルドカードなら、そのまま共有できる。 |
| `tls_cert_file`、`tls_key_file` | 証明書と鍵の中身を etcd の `/marmot/cluster/tls` に保存して配布する。各ノードは起動時に `/etc/marmot/tls/` へ 0600 で書き出し、`tls_cert_file` と `tls_key_file` はそのパスを指す。 |
| `node_overrides` | 導入する。ノードごとの上書きに使う。 |

## セキュリティ上の注意

秘密鍵を etcd に置くため、次を守る。

- 鍵は、`mactl cluster config get` の出力にも、API のレスポンスにも含めない。
- etcd の通信は TLS と認証で保護することを推奨する。現状は `http://` の平文であり、導入ドキュメントに注意を記載する。
- 鍵の更新は、専用のコマンドで行う。
- etcd から読めずキャッシュで起動する場合、キャッシュには鍵を含めない。`/etc/marmot/tls/` に書き出し済みのファイルを使う。

## 実装の段階（各段階 1 PR）

1. **共有設定の読み込み**: `NodeConfig` と `ClusterConfig` の分割、etcd の get/put、起動時のマージ、キャッシュ。
    - 変更範囲: `pkg/marmotd/marmotd-config.go`、`pkg/db/db-cluster-config.go`（新規）、`cmd/marmotd/marmotd-main.go`。
    - 完了条件: `go build ./...` の成功、マージ処理と db の単体テスト（優先順位、クラスタ無効時の現行互換）の成功、既存の `marmotd-config` のテストが回帰しないこと。
2. **maadm の対応**: `maadm cluster init` と `join` の対応、`node_overrides` の保存。
3. **TLS の配布**: `/marmot/cluster/tls` への保存と、起動時の書き出し。
4. **動的反映と編集手段**: watch による動的反映、`mactl cluster config`、API の追加。

## 関連ドキュメント

- [MEMO-hvcluster.md](./MEMO-hvcluster.md)
- [MEMO-maadm-cluster-command.md](./MEMO-maadm-cluster-command.md)
