# クラスタ共有設定の設計メモ

marmot をクラスタ化したとき、ノード固有の設定を除く `marmotd.json` の項目を etcd に置き、マスターノードの設定をクラスタで共有する設計のメモです。段階 1〜3（共有設定の読み込み、maadm の対応、動的反映）は実装済みで、設計方針と実装の段階をまとめています。

## 背景と現状

- `MarmotdConfig`（`pkg/marmotd/marmotd-config.go`）に、ノード固有の項目と共通の項目が混在している。
- `cmd/marmotd/marmotd-main.go` は `LoadConfig(file)`、`SetRuntimeConfig` の順に処理し、設定の取得元はローカルファイルだけである。
- `maadm cluster join` は、ローカルの `marmotd.json` の `etcd_url` などを書き換えるだけで、マスターの設定を引き継がない。
- etcd には、すでに `/marmot/cluster`（CLUSTER-ID）と `/marmot/hoststatus`（ホスト情報）がある。
- `SetRuntimeConfig` と `CurrentConfig` は、設定を実行時に入れ替える前提の作りになっている。

## 項目の分類

| 区分 | 項目 | 保存先 |
|---|---|---|
| ノード固有 | 下の「全項目の割り当て」を参照 | `/etc/marmot/marmotd.json` |
| ブートストラップ（両方に持つ） | `etcd_url` | `marmotd.json`（起動用）と、etcd `/marmot/cluster/config`（クラスタの公式エンドポイントの参照値） |
| クラスタ共有 | 下の「全項目の割り当て」を参照 | etcd `/marmot/cluster/config` |
| TLS 証明書・鍵 | `tls_cert_file`、`tls_key_file` の指す証明書と鍵の中身 | etcd `/marmot/cluster/tls` |
| ノードごとの上書き | 共有項目のうち、特定ノードだけ値を変えたいもの | etcd `/marmot/cluster/config/nodes/<node_name>` |
| 共有項目の変更元 | 共有項目と、`node_overrides`、TLS の指定（管理者が編集し、`maadm cluster config push` で etcd へ反映する） | 管理ノードの `/etc/marmot/cluster-config.json` |

### 全項目の割り当て

`MarmotdConfig` のすべての JSON キーを、次のいずれかに割り当てる。「それ以外は共有」という定義は使わない。新しいキーを追加したときに分類を忘れないよう、全キーが分類済みであることを単体テストで検証する。

| 区分 | キー |
|---|---|
| ノード固有 | `node_name`、`dns_listen_addr`（ノードが持つ IP を指定するため。省略時は `127.0.0.1:53`）、`default_underlay_interface`、`os_volume_group`、`data_volume_group`、`iscsi_server`、`storage_classes[].volume_group` |
| ブートストラップ | `etcd_url` |
| 共有 | `domain`、`api_listen_addr`、`api-advertise-host-bridge-address`、`dns_upstream`、`dns_client_allow_cidrs`、`overlay_mtu`、`host-bridge-ip-net-addr`、`host-bridge-ip-addr-start`、`host-bridge-ip-addr-end`、`host-bridge-default`、`deletion_delay_seconds`、`session_idle_timeout`、`image_create_from_vm_timeout_seconds`、`image_create_from_url_timeout_seconds`、`image_download_timeout_seconds`、`image_resize_timeout_seconds`、`image_delete_timeout_seconds`、`ceph_volume_operation_timeout_seconds`、`os_images`、`loki_push_url`、`tls_cert_file`、`tls_key_file`、`image_sync_http_allowed_heads`、`ceph_enabled`（全ノードで Ceph を使う前提）、`storage_classes_enabled`、`storage_classes[].name`、`ceph_crush_rule_by_class`、`ceph_pool_by_class`、`management_network_acl_allow`、`management_network_cidr`（`node_overrides` では指定不可）、`apt_cacher_ng_enabled`（クラスタ全体で同じ） |

- `iscsi_server` は、「このホストが iSCSI ターゲットを担当するか」を示すノードごとの役割なので、ノード固有とする（`marmotd-config.go` のコメントによる）。
- `etcd_url` は、`push` の「ノード固有項目はエラー」の例外とし、`cluster-config.json` に書ける。etcd に保存した値は参照値であり、各ノードの起動には使わない。起動時にローカルの値と比較し、差異があれば警告する。

### `storage_classes` の分割

JSON のキー `storage_classes` は、ノード側と共有側で、別の構造体として持つ。

- **共有側**（etcd）: `{ "name": "…" }` の一覧。名前は空でなく、重複しない。`storage_classes_enabled` もここに置く。
- **ノード側**（`marmotd.json`）: `{ "name": "…", "volume_group": "…" }` の一覧。既存の `validateStorageClasses` は、ノード側にだけ適用する（`name` と `volume_group` が必須）。
- **結合**: クラス名で結合する。共有側に無いクラス名がノード側にあれば、無視して警告を出す。
- **ノードに `volume_group` の定義が無いクラス**: そのノードは、起動を継続し、警告を出す。そのクラスは、そのノードでは利用不可とし、そのクラスを要求する VM は、そのノードにスケジュールしない。スケジューラが、ノードごとの利用可能なクラスを判断できる仕組み（ホスト情報への反映など）は、現行の実装を調査したうえで、実装時に設計する。
- **単独ノード**: 従来どおり、ファイルの `storage_classes`（`name` と `volume_group`）だけを使う。

## 設計

1. **構造体の分割**: `NodeConfig` と `ClusterConfig` に分け、`MarmotdConfig` がその両方を埋め込む（JSON は平坦なまま）。JSON のキー名は現行のままにし、既存の `marmotd.json` をそのまま読めるようにする。`DisallowUnknownFields` も維持する。現行の `MarmotdConfig.UnmarshalJSON` は、旧キー（`dns_upstream_allow_cidrs`）と綴りの誤り（`dns_client_allow_ciders`）を受け付けるため、`cluster-config.json` と etcd の値を読む処理も、同じ処理を通す。
2. **etcd のデータ**: `/marmot/cluster/config` に、`ClusterConfig` と更新メタデータ（`updated_at`、`updated_by`＝`push` を実行したホスト名）を JSON で保存する。楽観ロックには、etcd の ModRevision を使い、JSON には `revision` を持たない。更新は etcd の Txn（ModRevision の比較）で行い、同時編集を防ぐ。`node_overrides` は、別キー `/marmot/cluster/config/nodes/<node_name>` に保存する。`/marmot/cluster/config` を prefix で watch するとき、`nodes/` 配下も対象になる。TLS の `/marmot/cluster/tls` は、このプレフィックスの外に置く。
3. **起動時のマージ**: `LoadConfig` の後、etcd 接続の後に適用し、既存の `SetRuntimeConfig` へ渡す。ロガーの初期化（`loki_push_url` は共有項目）は、この後に行う。
    - **クラスタ参加の判定**: `marmotd.json` の `etcd_url` がローカル以外（`127.0.0.1` 以外）のときを、クラスタ参加の印とする（`maadm cluster leave` の `isLocalURL` と同じ基準）。新しい印は設けない。
    - **クラスタ有効時**（`/marmot/cluster` が etcd に存在するとき）: 共有項目は、etcd の共有値に、そのノードの `node_overrides` を適用した値とする。`node_overrides` は、共有項目だけを上書きできる（ノード固有項目と、`host-bridge-ip-net-addr`、`host-bridge-ip-addr-start/end`、`host-bridge-default` は上書きできず、`push` で拒否する）。ローカルファイルにある共有項目は無視して、警告をログに出す。
    - **etcd から共有設定を読めない場合**（クラスタが有効かどうかは、読めなければ判定できない）: `etcd_url` がローカル以外のときは、キャッシュ（設計 7）で起動する。キャッシュが無いときは、既定値で動作することを避けるため、起動に失敗させる。`etcd_url` がローカルのときは、単独ノードとして扱う。
    - **クラスタ無効時（単独ノード）**: 現行どおりファイルだけを使う。`host-bridge-*` を含む全項目を、完全な `marmotd.json` から読む。etcd の共有設定は読まず、`cluster-config.json` も不要である。`MarmotdConfig` の構造とキー名は変えないので、単独運用の既存環境に変更は不要である。
    - **`node_overrides` の照合名**: marmotd が実際に使うノード名（起動時に、OS のホスト名で `node_name` が上書きされた後の値）を使う。ただし、「未確定事項」の 1 を参照。
4. **配布のタイミング**:
    - `maadm cluster init` は、マスターの現在の共有項目を `cluster-config.json`（設計 6 を参照）として書き出し、etcd へ初期投入する。投入後、マスターの `marmotd.json` から共有項目を取り除く（元のファイルは `.bak` に保存する）。取り除かないと、「ローカルの共有項目は無視」の警告が毎回出るためである。
    - `maadm cluster join` は、元の `marmotd.json` を `.bak` に保存し、ローカルの `marmotd.json` に、ノード固有の項目と `etcd_url` だけを書く。
    - `maadm cluster leave` は、etcd の現在の共有項目に、そのノードの `node_overrides` を適用した値（実効値）を、`marmotd.json` に書き戻し、元のシングルノード構成に戻す。そのノードの `node_overrides`（`/marmot/cluster/config/nodes/<node_name>`）は、etcd から削除する。`prune-node` も、対象ノードの `node_overrides` を削除する。TLS 鍵は、`/etc/marmot/tls/` の書き出し済みのファイルを指す。現行の `leave` は `etcd_url` だけを戻すため、この書き戻しがないと、`host-bridge-*` などを失った設定ファイルになる。
    - `push` は、共有側に無いと動作に支障が出る項目（`host-bridge-*` など）を必須項目として検証する。
5. **変更の反映**（段階 3 で実装済み）: marmotd が `/marmot/cluster/config`（`nodes/` 配下の node_overrides を含む）を watch する。通知を 500ms まとめて、起動時と同じ処理で設定を読み直し、反映できる項目だけを実行中の設定へ入れ替える。`normalizeConfig` とバリデーションを先に通し、失敗した場合や etcd から読めない場合は、キャッシュを使わず、現在の設定を保持してエラーをログに出す（`SetRuntimeConfig` は、不正な `session_idle_timeout` などで `panic` するため、検証前に呼ばない）。単独ノードでは、監視しない。分類は、`pkg/marmotd/cluster-config-reload.go` の一覧で決め、全キーが、どちらかに分類済みであることを、単体テストで検証する。
    - 再起動なしで反映する項目: 各種タイムアウト、`session_idle_timeout`、`api-advertise-host-bridge-address`、`ceph_*`（`ceph_enabled` は、`/etc/ceph` の検査が通る場合だけ）、`image_sync_http_allowed_heads`、`storage_classes_enabled` と `storage_classes`、`apt_cacher_ng_enabled`（新しく作る VM から効く）。
    - 再起動が必要な項目: `domain`、`api_listen_addr`、`dns_upstream`、`dns_client_allow_cidrs`、`overlay_mtu`、`host-bridge-*`、`deletion_delay_seconds`（起動時にコントローラーへ渡す）、`os_images`（起動時に取得する）、`loki_push_url`、`tls_*`、`management_network_acl_allow`（既存のネットワークへの再適用の契機を確認できていないため）、`management_network_cidr`（起動時にだけ反映する。ゲストが接続していると変更できない）。変更を検知すると、反映せず、ログに警告（要再起動）を出す。
6. **編集手段（設定ファイル + `maadm cluster config push`）**: 一般ユーザー向けの `mactl` には、編集手段を持たせない。管理者用の `maadm`（root 権限で etcd を直接操作する）で行う。
    - **変更元（source of truth）**: 管理ノードの `/etc/marmot/cluster-config.json`。共有項目だけを持つ。`node_overrides` と TLS の指定も、このファイルに書く。管理者は Git などで版管理できる。
    - **実行時の正**: etcd の `/marmot/cluster/config`。marmotd は etcd だけを参照し、`cluster-config.json` は読まない。
    - **コマンド**:
        - `maadm cluster config push [-f FILE] [--dry-run]`: ファイルを検証して etcd へ反映する。`--dry-run` は、etcd との差分だけを表示する。`push` は、etcd の共有設定と `node_overrides` を、ファイルの内容と一致させる。ファイルに無いノードの `node_overrides`（`/marmot/cluster/config/nodes/<node_name>`）は、etcd から削除する。
        - `maadm cluster config diff [-f FILE]`: ファイルと etcd の差分を表示する。`node_overrides` も対象とする。
        - `maadm cluster config pull [-f FILE]`: etcd の現在値（共有設定と、すべてのノードの `node_overrides`）をファイルへ書き出す。ファイルを失ったときや、他ノードで編集するときに使う。TLS 鍵は書き出さない。
    - **検証と競合**: `push` は `normalizeConfig` とバリデーションを通し、ファイルに含まれるノード固有項目（`etcd_url` を除く）と、`node_overrides` に含まれる、上書きできない項目（ノード固有項目、`host-bridge-ip-net-addr`、`host-bridge-ip-addr-start/end`、`host-bridge-default`）は、エラーにする。更新は、`push` が etcd を読んでから書くまでの間の競合を、ModRevision の Txn で検出する。
    - **乖離の防止**: ファイルには `revision` を持たない。`push` の前に、`diff` で etcd との差分を確認する。`push` は、etcd の最終更新時刻と更新者のホスト名を表示し、別ノードで更新されていた場合に気付けるようにする。
    - **TLS**: ファイルの `tls_cert_file` と `tls_key_file` は、`push` を実行するノードで読む元のパスである。`push` は中身を `/marmot/cluster/tls` へ保存し、etcd 上の `tls_cert_file` と `tls_key_file` は、各ノードの書き出し先（`/etc/marmot/tls/…`）へ書き換える。etcd には、中身の SHA-256 も保存する。
        - ファイルで `tls_cert_file` と `tls_key_file` が省略または空のときは、「変更しない」を意味する。TLS の削除（HTTP への切り替え）は、`push --clear-tls` で明示する。
        - `pull` は、`tls_cert_file` と `tls_key_file` を書き出さない（省略する）。
        - `diff` は、パスではなく、ファイルの指す中身の SHA-256 と、etcd に保存した値を比較する。パスの違い（元のパスと書き出し先）は、差分としない。
7. **etcd 障害対策**: 取得した共有設定（`node_overrides` 適用後の実効値）を `/var/lib/marmot/cluster-config.cache.json` にキャッシュする。TLS の中身は含めない。キャッシュは、marmotd が共有設定を取得するたびに更新し、`maadm cluster init` と `join` が、初回の内容を書く（起動時に etcd に届かない場合に備えるため）。`leave` は、キャッシュを削除する。
8. **設定取得の一本化**: 共有設定を適用済みの設定を返す関数（例: `LoadEffectiveConfig`）を設け、`LoadConfig` を直接呼んでいる箇所を、これに置き換える。現行の呼び出し元は、`cmd/marmotd/marmotd-main.go`、`pkg/internal-dns/dns-server.go`（`cfg` が `nil` のとき）、`cmd/mactl/test-helper.go` である。置き換えないと、DNS サーバーなどが、共有設定を持たないファイルだけの設定を読む。

## `maadm cluster init` / `join` での `marmotd.json` と `cluster-config.json` の扱い

変更対象のファイルは、現行の `maadm` と同じく、変更前に `*.bak` へ退避する。いずれかの手順で失敗した場合は、`.bak` から復元し、元のシングルノード構成へ戻す。`cluster-config.json` を作成済みの場合は削除する。`init` が etcd へ投入済みの `/marmot/cluster/config` と `/marmot/cluster/tls` がある場合も削除する（`/marmot/cluster` の CLUSTER-ID は、最後の手順で保存するため、それ以前の失敗では存在しない）。

以降の表は、現行の `init` と `join` の手順（etcd の外部公開、marmotd の再起動、OVN の設定など。[MEMO-maadm-cluster-command.md](./MEMO-maadm-cluster-command.md) を参照）への、`marmotd.json` と `cluster-config.json` に関する差分だけを示す。

### `init`（マスターノード）

| 手順 | `marmotd.json` | `cluster-config.json` | etcd |
|---|---|---|---|
| 1 | 変更前に `marmotd.json.bak` へ退避する。 | 存在しない場合は、作成する。すでに存在する場合（クラスタを作り直す場面で、前回のファイルが残っている場合）は、`cluster-config.json.<YYYYMMDDhhmmss>.bak` へ退避してから作成する。 | |
| 2 | `marmotd.json` から共有項目を取り出す。 | 取り出した共有項目を書き出す（0600）。`tls_cert_file` と `tls_key_file` は、元の `marmotd.json` に書かれていたパスを入れる。`etcd_url` は、`--etcd-ip` で公開する URL にする。 | |
| 3 | | | `cluster-config.json` を検証して `/marmot/cluster/config` へ投入する。TLS の証明書と鍵の中身は、`/marmot/cluster/tls` へ保存する。 |
| 4 | 共有項目を取り除く。残すのは、「全項目の割り当て」のノード固有の項目（`storage_classes` は `name` と `volume_group`）と、`etcd_url`（`http://<etcd-ip>:2379` に変更する）だけである。 | | |
| 5 | | | CLUSTER-ID を `/marmot/cluster` へ保存して、marmotd を再起動する。 |

- すでにクラスタが有効な場合は、現行どおり CLUSTER-ID を表示して正常終了する。このとき、どちらのファイルも変更せず、`cluster-config.json` も再作成しない。
- 手順 4 で共有項目を取り除かないと、「ローカルの共有項目は無視」の警告が、毎回の起動で出る。
- `host-bridge-*` など、共有側に無いと支障が出る項目が `marmotd.json` に無い場合は、手順 3 で必須項目の検証に失敗して、エラーで終了する。

### `join`（参加ノード）

| 手順 | `marmotd.json` | `cluster-config.json` | etcd |
|---|---|---|---|
| 1 | 変更前に `marmotd.json.bak` へ退避する。 | 作成しない。参加ノードには不要である。 | 読み取りのみ（マスターの `/marmot/cluster` と、登録済みノードの確認）。 |
| 2 | ノード固有の項目と、`etcd_url` だけを残して、書き直す。 | | |
| 3 | `etcd_url` を、マスターの etcd の URL にする。`default_underlay_interface` を、`--underlay-interface` の値にする。それ以外のノード固有の項目（「全項目の割り当て」を参照。`node_name`、`os_volume_group`、`data_volume_group`、`iscsi_server`、`storage_classes` の `volume_group`）は、元の値を残す。 | | |
| 4 | | | marmotd の起動時に、`/marmot/cluster/config` と `/marmot/cluster/tls` を読み、共有項目を適用する。 |

- 参加ノードの `marmotd.json` にあった共有項目の値は、クラスタの共有値で置き換わる。元の値は、`marmotd.json.bak` に残る。
- `host-bridge-ip-net-addr`、`host-bridge-ip-addr-start/end`、`host-bridge-default` は、`node_overrides` で上書きできないため、ノードのローカル値を維持できない。`join` は、元の `marmotd.json` のこれらの値が、クラスタの共有値と異なる場合に、警告を表示し、確認プロンプトを出す（`--force` で省略できる）。異なる値のまま参加すると、ローカルの値が捨てられるためである。
- 上書きできる共有項目（`dns_upstream` など）のローカル値を維持したい場合は、管理者が `cluster-config.json` の `node_overrides` に書き、`push` で反映する。`join` が `node_overrides` へ自動で移す処理は、行わない。
- `cluster-config.json` が必要な場合（別ノードで編集するときなど）は、`maadm cluster config pull` で作成する。

### `leave` との対応（参考）

`leave` は、`.bak` からではなく、etcd の現在の共有項目を `marmotd.json` に書き戻して、元のシングルノード構成へ戻す（「設計 4」を参照）。`cluster-config.json` は、`leave` では削除しない。マスターは `leave` できないため、`cluster-config.json` を持つのは、`init` を実行したノードか、`pull` を実行したノードである。

## `node_overrides` の記述例

キーは、marmotd が実際に使うノード名である（現状は OS のホスト名。「未確定事項」の 1 を参照）。書いたキーだけが上書きされ、書かないキーは共有値のままである。

### `cluster-config.json`

```json
{
  "dns_upstream": "8.8.8.8:53",
  "overlay_mtu": 1442,
  "loki_push_url": "http://192.168.1.9:3100/loki/api/v1/push",

  "node_overrides": {
    "hv3": {
      "overlay_mtu": 1400
    },
    "hv4": {
      "dns_upstream": "10.245.0.1:53",
      "loki_push_url": "http://192.168.2.9:3100/loki/api/v1/push"
    }
  }
}
```

- `hv3` は、underlay の MTU が小さいため、`overlay_mtu` だけを下げる。
- `hv4` は、`dns_upstream` と `loki_push_url` だけを変える。
- `hv1` と `hv2` は、記載が無いので、共有値のままである。

### 適用後の実効値

| ノード | `overlay_mtu` | `dns_upstream` | `loki_push_url` |
|---|---|---|---|
| hv1、hv2 | `1442` | `8.8.8.8:53` | `http://192.168.1.9:3100/…` |
| hv3 | `1400`（上書き） | `8.8.8.8:53` | `http://192.168.1.9:3100/…` |
| hv4 | `1442` | `10.245.0.1:53`（上書き） | `http://192.168.2.9:3100/…`（上書き） |

### etcd での保存

`push` は、ノードごとに別のキーへ保存する。

```
/marmot/cluster/config               … 共有設定（ClusterConfig と updated_at、updated_by）
/marmot/cluster/config/nodes/hv3     … {"overlay_mtu": 1400}
/marmot/cluster/config/nodes/hv4     … {"dns_upstream": "10.245.0.1:53", "loki_push_url": "http://192.168.2.9:3100/loki/api/v1/push"}
```

ファイルから `hv4` の記載を削除して `push` すると、`/marmot/cluster/config/nodes/hv4` も、etcd から削除される（`push` は、`node_overrides` をファイルの内容と一致させるため）。

### `push` が拒否する例

```json
"node_overrides": {
  "hv3": {
    "default_underlay_interface": "br1",
    "host-bridge-ip-addr-start": "192.168.1.200"
  }
}
```

- `default_underlay_interface` は、ノード固有の項目であり、`marmotd.json` に書く。
- `host-bridge-ip-addr-start` は、同じ IP ネットワークのオブジェクトを、ノードごとに異なる範囲で更新して競合するため、上書きできない。

どちらも、`push` でエラーになる。

## 個別項目の決定事項

| 個別項目 | 決定 |
|---|---|
| `etcd_url` | ローカルはブートストラップ用に残し、etcd にも参照値として保存する。起動時に両者を比較し、差異があれば警告する。`push` の「ノード固有項目はエラー」の例外とする（「全項目の割り当て」を参照）。 |
| `api-advertise-host-bridge-address` | マスターまたは VIP を指す、単一の公開エンドポイントとして共有する。MKE のロードバランサ URL の構築に使われる。 |
| `dns_listen_addr` | ノード固有とする（`marmotd.json` に書く）。ノードごとに異なる IP を指定する項目であり、共有すると、その IP を持たないノードで bind に失敗するためである。省略時は `127.0.0.1:53` とする。以前は共有項目だったため、旧クラスタの etcd の共有設定と `node_overrides` に残っている値は、無視して、起動時に警告を出す。`push` は、共有設定と `node_overrides` に書かれた `dns_listen_addr` を、エラーにする。 |
| `api_listen_addr` | `0.0.0.0:8750` のようなワイルドカードなら、そのまま共有できる。 |
| `tls_cert_file`、`tls_key_file` | 証明書と鍵の中身を etcd の `/marmot/cluster/tls` に保存して配布する。各ノードは起動時に `/etc/marmot/tls/` へ 0600 で書き出し、`tls_cert_file` と `tls_key_file` はそのパスを指す。全ノードで同じ証明書を使うため、証明書の SAN には、全ノードのアドレスまたは名前と、`api-advertise-host-bridge-address` の指す名前または IP を含める。 |
| `host-bridge-*` | 共有する。全ノードが同じ L2 セグメントに接続している前提とする。host-bridge の IP ネットワークは、etcd 上のオブジェクトとして管理され、割り当て済みアドレスも etcd で調整される（`pkg/db/db-ipam.go` の `ReconcileHostBridgeIPNetwork`）ため、共有により、ノード間で IP が重複しない。`host-bridge-ip-net-addr`、`host-bridge-ip-addr-start/end`、`host-bridge-default` は、`node_overrides` で上書きできない（`push` で拒否する）。ノードごとに値を変えると、同じ IP ネットワークのオブジェクトを、ノードが異なる範囲で更新しようとして競合するためである。セグメントが異なるノードを扱うには、別の仮想ネットワークが必要であり、この設計の対象外とする。単独ノードでは、`marmotd.json` に書く。 |
| `node_overrides` | 導入する。ノードごとの上書きに使う。 |

## 未確定事項

1. **ノード名の優先順位（`node_name` と OS のホスト名）**: 現行の marmotd は、OS のホスト名を取得できれば、`marmotd.json` の `node_name` を常に上書きする（`cmd/marmotd/marmotd-main.go`。コメントは「クラスタ構成では設定ファイルより OS のホスト名を優先する」）。一方、`maadm cluster init/join/leave` と `HOWTO-install-marmot-cluster.md` は、`marmotd.json` の `node_name` を使う前提である。両者が異なる環境では、etcd に登録される名前と、`maadm` が使う名前が食い違う。この設計では、現行のコードを維持し、`node_overrides` のキーを、marmotd が実際に使うノード名（OS のホスト名）とする。`node_name` を優先する方針への変更や、`maadm` とドキュメントの整合は、この設計の外で決める。決定までは、`node_name` が OS のホスト名と一致する環境を前提とする。

## セキュリティ上の注意

秘密鍵を etcd に置くため、次を守る。

- 鍵は、`maadm cluster config pull` の出力にも、API のレスポンスにも含めない。`mactl` には、共有設定の編集手段も参照手段も追加しない。
- `cluster-config.json` は、`tls_key_file` が指す鍵ファイルとは別に、root のみ読める権限（0600）で管理する。鍵ファイル自体は、Git に含めない。
- etcd の通信は TLS と認証で保護することを推奨する。現状は `http://` の平文であり、導入ドキュメントに注意を記載する。
- [HOWTO-dump-etcd-entry.md](./HOWTO-dump-etcd-entry.md) の手順（`etcdctl get /marmot --prefix`）では、`/marmot/cluster/tls` の秘密鍵が表示される。実装時に、この手順書へ、鍵が表示される旨と、`/marmot/cluster/tls` を除く方法の注意を追記する。
- 鍵の更新は、`maadm cluster config push` で行う。
- etcd から読めずキャッシュで起動する場合、キャッシュには鍵を含めない。`/etc/marmot/tls/` に書き出し済みのファイルを使う。

## 実装の段階（各段階 1 PR）

1. **共有設定の読み込み**: `NodeConfig` と `ClusterConfig` の分割（`storage_classes` の分割を含む）、全キーの分類テスト、etcd の get/put、起動時のマージ、キャッシュ、設定取得の一本化（設計 8）、TLS の中身の書き出し（`/etc/marmot/tls/` へ 0600）。
    - 変更範囲（着手時に、運用ルールの範囲（最大 3 つ）に収まるか再確認し、収まらない場合は分割する）: `pkg/marmotd/marmotd-config.go`、`pkg/db/db-cluster-config.go`（新規）、`cmd/marmotd/marmotd-main.go`、`pkg/internal-dns/dns-server.go`、`cmd/mactl/test-helper.go`。
    - 完了条件: `go build ./...` の成功、マージ処理と db の単体テスト（`node_overrides` の適用、クラスタ無効時の現行互換、etcd に届かない場合の動作）の成功、既存の `marmotd-config` のテストが回帰しないこと。
    - **手順 1-1（構造体の分割）の分割**: `MarmotdConfig` を、埋め込みにすると、複合リテラル（`MarmotdConfig{NodeName: …}`）では、埋め込み先のフィールドを直接指定できず、現行の 9 ファイル・17 箇所のテストのリテラルが、コンパイルエラーになる。1 つの変更セットの範囲（最大 3 ファイル）に収めるため、先にテストのリテラルを、分割の前後どちらでもコンパイルできる代入形式に書き換え、最後に構造体を変更する。
        - 1-1a: `pkg/internal-dns/dns-server_test.go`、`pkg/controller/kubernetes-engine-cloudprovider-provision_test.go`、`pkg/controller/image-controller_test.go`
        - 1-1b: `pkg/marmotd/ceph_integration_test.go`、`network_management_acl_test.go`、`network_management_aptcacher_test.go`
        - 1-1c: `pkg/marmotd/network_management_dns_test.go`、`server_spice_listen_test.go`、`marmotd-config_internal_test.go`
        - 1-1d: `pkg/marmotd/marmotd-config.go`（`NodeConfig` と `ClusterConfig` への分割と、埋め込み）、`pkg/marmotd/marmotd-config-classes_test.go`（新規。全キーの分類テスト）
        - 1-1a〜1-1c は、テストの書き換えだけで、動作を変えない。
2. **maadm の対応**: `maadm cluster init`、`join`、`leave`、`prune-node` の対応（`marmotd.json` の書き換えと `.bak` の保存、`leave` での共有項目の書き戻し、`init` の etcd 側のロールバック、`leave` と `prune-node` での `node_overrides` の削除を含む）、`maadm cluster config push|diff|pull`（`cluster-config.json` の読み書き、`node_overrides` の保存、TLS の中身の `/marmot/cluster/tls` への保存を含む）。TLS を、この段階に含める。`maadm` の既存の JSON 更新関数（`pkg/clusteradm/config.go` の `updateJSONStrings` など）は、キーの更新と追加だけで、削除できないため、`join` と `init` での共有項目の取り除きには、キーの削除に対応する関数を追加する。`init` が `marmotd.json` から `tls_*` を取り除くため、etcd への TLS の保存を後の段階に回すと、マスターの API が HTTP に変わってしまうためである。
3. **動的反映**（実装済み）: marmotd による `/marmot/cluster/config` の watch。`mactl` と REST API には、変更を加えない。

## 関連ドキュメント

- [MEMO-hvcluster.md](./MEMO-hvcluster.md)
- [MEMO-maadm-cluster-command.md](./MEMO-maadm-cluster-command.md)
