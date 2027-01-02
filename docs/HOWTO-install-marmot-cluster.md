# marmot cluster構成のインストール方法

このドキュメントは、複数の Ubuntu 24.04 をインストールしたサーバーに、 marmot をインストールして、クラスタを構成する時の手順です。

前提条件とdebパッケージのインストールまでは、[marmot シングル構成のインストール手順](HOWTO-install-marmot.md)と同じです。
このドキュメントでは、debパッケージをインストールした後、クラスタ構成のために必要な手順を記述します。

## marmot clusterのノード構成

marmotd が動くノードには、Kubernetesと同様に、マスターと単なるノードの２種類があります。
マスターの役割は、mactl コマンドからのリクエストを受けること、サーバー、ネットワーク、ボリュームなどのコントローラーを実行、および、ノードの機能を果たします。
ノードは、仮想マシンの実行、ストレージ管理、OSイメージの管理など、仮想マシンを起動するうえで、必要な機能を担当します。

marmotクラスタ上で作られるオブジェクトの情報は、すべてetcdに保存され、etcd上の情報と、オブジェクトの状態が一致するように制御しています。
マスターと各ノードから、etcdをアクセスしていますので、同じetcdサーバーをアクセスするように、設定する必要があります。

etcdの可用性は、etcdクラスタを構成することで対応を計画していますが、2026/6現在、etcdクラスタ構成には対応していません。



## maadm cluster でクラスタを構成する（推奨）

`maadm cluster` コマンドで、ノードをクラスタへ編入、離脱させることができます。
`maadm` は、marmot デーモンを介さずに、etcd の設定、`/etc/marmot/marmotd.json`、クラスタ情報を変更する管理者用のコマンドで、root 権限が必要です。
いずれのサブコマンドも、`--dry-run` で変更内容の表示だけを行い、`--force` で確認プロンプトを省略できます。
変更するファイルは `*.bak` に退避し、途中で失敗した場合は、`init` と `join` は元のシングルノード構成へ戻します。

### 事前準備

- 全ノードで、deb パッケージのインストールが終わり、シングルノードとして marmot と etcd が動作していること。
- 全ノードで、一意な HOSTID を設定すること（後述の「ベアメタル導入時のユニークな hostid 設定」を参照）。
- 全ノードで、`node_name`（`/etc/marmot/marmotd.json`）が重複していないこと。
- ノード間で、次のポートが通ること。etcd は TCP 2379、OVN SB DB は TCP 6642、Geneve は UDP 6081 です。
- マスターの `/etc/marmot/marmotd.json` の共有項目（`host-bridge-*`、`dns_upstream` など）が、クラスタの共有設定になります。`init` の前に、値を確認してください（次の「クラスタの共有設定」を参照）。
- 各ノードの `marmotd.json` に、そのノードが持つ IP の `dns_listen_addr`（例: `"192.168.1.201:53"`）を設定してください。`dns_listen_addr` は、ノードごとの項目です。省略すると `127.0.0.1:53` になり、他のノードや VM からは参照できません。

## クラスタの共有設定

クラスタでは、`marmotd.json` の項目を、ノード固有の項目と、クラスタで共有する項目に分けて管理します。
共有項目は etcd（`/marmot/cluster/config`）に保存され、各ノードの marmotd は、起動時に etcd の値を読み込んで適用します。
ノードごとに値を変えたい共有項目は、`node_overrides` で上書きします。

| 区分 | 主な項目 | 保存先 |
|---|---|---|
| ノード固有 | `node_name`、`dns_listen_addr`、`default_underlay_interface`、`os_volume_group`、`data_volume_group`、`iscsi_server`、`storage_classes[].volume_group` | 各ノードの `/etc/marmot/marmotd.json` |
| 起動用 | `etcd_url` | 各ノードの `/etc/marmot/marmotd.json`（マスターの etcd を指す） |
| 共有 | `domain`、`api_listen_addr`、`api-advertise-host-bridge-address`、`dns_upstream`、`dns_client_allow_cidrs`、`overlay_mtu`、`management_network_cidr`、`host-bridge-*`、`os_images`、`loki_push_url`、`tls_cert_file`、`tls_key_file`、`ceph_*`、各種タイムアウトなど | etcd |
| ノードごとの上書き | 共有項目のうち、特定のノードだけ値を変えたいもの | etcd（`node_overrides`） |

全項目の分類は、[MEMO-cluster-shared-config.md](MEMO-cluster-shared-config.md) を参照してください。

- `init` は、マスターの `marmotd.json` から共有項目を取り出して、`/etc/marmot/cluster-config.json`（0600）へ書き出し、etcd へ登録します。
  その後、マスターの `marmotd.json` からは共有項目を取り除きます（元のファイルは `marmotd.json.bak` へ退避）。
- `join` は、参加ノードの `marmotd.json` を、ノード固有の項目と `etcd_url` だけにします（元のファイルは `marmotd.json.bak` と `marmotd.json.pre-join` へ退避。`leave` は `.bak` を上書きするため、`join` 前の内容は `.pre-join` に残る）。共有項目は、クラスタの値が使われます。
- 共有設定の変更元は、`cluster-config.json` です。編集して `maadm cluster config push` で etcd へ反映します。marmotd は、`cluster-config.json` を読まず、etcd だけを参照します。
- 共有設定は、`/var/lib/marmot/cluster-config.cache.json` にキャッシュされます。起動時に etcd へ届かない場合は、このキャッシュで起動します。
- `push` した共有設定の変更は、稼働中の marmotd が検知して、次の項目だけを、再起動なしで反映します。
  各種タイムアウト、`session_idle_timeout`、`api-advertise-host-bridge-address`、`ceph_*`、`image_sync_http_allowed_heads`、`storage_classes_enabled` と `storage_classes`、`apt_cacher_ng_enabled`（新しく作る VM から効きます）。
- 上記以外の項目（`domain`、`api_listen_addr`、`dns_upstream`、`dns_client_allow_cidrs`、`overlay_mtu`、`host-bridge-*`、`deletion_delay_seconds`、`os_images`、`loki_push_url`、`tls_*`、`management_network_acl_allow`、`management_network_cidr`）は、反映に marmotd の再起動が必要です。変更を検知した marmotd は、ログに警告を出します。
- 変更が不正な場合（値の誤り、`ceph_enabled` で `/etc/ceph` が無い場合など）や、etcd から読めない場合、marmotd は現在の設定を保持して、ログにエラーを出します。`journalctl -u marmot` で確認してください。

### 共有設定の編集と反映

`maadm cluster config` を、root 権限で実行します。

| サブコマンド | 説明 |
|---|---|
| `pull` | etcd の共有設定と、全ノードの `node_overrides` を、設定ファイルへ書き出します（TLS の証明書と秘密鍵は書き出しません）。既存のファイルを上書きするには `--force` が必要です。 |
| `diff` | 設定ファイルと etcd の差分を表示します。何も変更しません。 |
| `push` | 設定ファイルを検証して、etcd へ反映します。`--dry-run` で差分の表示だけを行い、`--force` で確認を省略できます。 |

設定ファイルは、`-f` で指定します（既定: `/etc/marmot/cluster-config.json`）。

```console
root@marmot1:~# maadm cluster config diff
root@marmot1:~# vi /etc/marmot/cluster-config.json
root@marmot1:~# maadm cluster config push --dry-run
root@marmot1:~# maadm cluster config push
```

- `push` は、etcd の共有設定と `node_overrides` を、ファイルの内容に一致させます。**ファイルに無いノードの `node_overrides` は、etcd から削除されます。**
  別のノードで編集する場合や、ファイルを失った場合は、先に `pull` で書き出してから編集してください。
- ファイルに、ノード固有の項目（`etcd_url` を除く）を書くとエラーになります。
- TLS を使う場合は、ファイルの `tls_cert_file` と `tls_key_file` に、`push` を実行するノードの証明書と秘密鍵のパスを書きます。中身が etcd に保存され、各ノードの `/etc/marmot/tls/` へ書き出されます。
  両方を省略すると TLS は変更されません。TLS を削除する（HTTP へ切り替える）ときは、`--clear-tls` を指定します。

### ノードごとの上書き（node_overrides）

共有項目のうち、特定のノードだけ値を変える場合は、`cluster-config.json` の `node_overrides` に、ノード名（`node_name`、OS のホスト名）をキーにして書きます。
書いたキーだけが上書きされ、書かないキーは共有値のままです。

```json
{
  "dns_upstream": "8.8.8.8:53",
  "loki_push_url": "http://192.168.1.9:3100/loki/api/v1/push",
  "node_overrides": {
    "marmot2": {
      "dns_upstream": "10.245.0.1:53"
    }
  }
}
```

- 上書きできないのは、ノード固有の項目（`dns_listen_addr` を含む）と、`host-bridge-ip-net-addr`、`host-bridge-ip-addr-start`、`host-bridge-ip-addr-end`、`host-bridge-default` です（`push` でエラーになります）。
- `join` は、参加ノードのローカルの共有項目を、`node_overrides` へ自動で移しません。ローカルの値を維持したい場合は、`join` の前に `node_overrides` へ書いて `push` してください。
- `dns_listen_addr` は、ノード固有の項目なので、`join` 後も、そのノードの `marmotd.json` に残ります。

#### `dns_listen_addr` が共有設定に残っている旧クラスタ

以前のバージョンでは、`dns_listen_addr` は共有項目でした。etcd の共有設定や `node_overrides` に、この値が残っている場合、marmotd は値を無視して、起動時に警告を出します。
旧バージョンの `join` は、このキーを参加ノードの `marmotd.json` から取り除いたため、そのノードは、`dns_listen_addr` が省略された状態（`127.0.0.1:53`）になります。次の手順で移行してください。

1. 各ノードの `marmotd.json` に、そのノードが持つ IP の `dns_listen_addr` を書き、`marmot` を再起動する。
2. マスターで `maadm cluster config pull` し、`cluster-config.json` から `dns_listen_addr`（共有設定と `node_overrides`）を削除して `push` する。`dns_listen_addr` が残っていると、`push` はエラーになります。

### マスターノードで init を実行する

クラスタのコントロールノードにするノードで、`maadm cluster init` を実行します。

```console
root@marmot1:~# maadm cluster init --etcd-ip 172.16.100.101 --underlay-interface enp2s0
以下の変更を行います。
  /etc/systemd/system/etcd.service.d/marmot-cluster.conf: DAEMON_ARGS で etcd を http://172.16.100.101:2379 へ公開
  /etc/marmot/marmotd.json: etcd_url=http://172.16.100.101:2379, default_underlay_interface=enp2s0
  etcd 内: クラスタ情報（CLUSTER-ID, マスター=marmot1）を保存
  etcd.service と marmot.service を再起動します（API が一時的に利用できなくなります。稼働中の VM は停止しません）
続行しますか? [y/N]: y
CLUSTER-ID: 6f1c0c0e-....
etcd: http://172.16.100.101:2379
他のノードで次のコマンドを実行してください:
  maadm cluster join 6f1c0c0e-.... --master-node 172.16.100.101 --underlay-interface enp2s0
```

| オプション | 説明 | 既定値 |
|---|---|---|
| `--etcd-ip` | etcd が待ち受け、他ノードへ公開する IPv4 アドレス | `--underlay-interface` の IPv4 アドレス |
| `--underlay-interface` | ノード間のオーバーレイ（Geneve）に使うインターフェース。`default_underlay_interface` に設定する | 現在の `default_underlay_interface`、未設定なら `br0` |

`init` は、次の変更を行います。

- `etcd.service` 本体は変更せず、drop-in（`/etc/systemd/system/etcd.service.d/marmot-cluster.conf`）で `DAEMON_ARGS` を上書きして、etcd を `--etcd-ip` の IP だけで待ち受けさせる（`127.0.0.1` では待ち受けません）。
  このため、`init` 後にマスターで `etcdctl` を使うときは、`--endpoints=http://<etcd-ip>:2379` を指定してください。`marmotd.json` の `etcd_url` も、`http://<etcd-ip>:2379` に変更されます。
  また、drop-in には `After=network-online.target` と、待ち受ける IP が割り当てられるまで最大 60 秒待つ `ExecStartPre=` を含めます。再起動時に IP の割り当て前に etcd が起動して、`bind: cannot assign requested address` で失敗するのを防ぎます。60 秒待っても IP が付かない場合は、etcd の起動を失敗させます。
  `etcd.service` や `/etc/default/etcd` で独自の引数を指定している場合は、その引数が上書きされるので、drop-in に含めてください。
  また、`ETCD_LISTEN_CLIENT_URLS` と `ETCD_ADVERTISE_CLIENT_URLS` の環境変数（`override.conf` など）が設定されていると、etcd はフラグと競合して起動できないため、drop-in の `UnsetEnvironment=` で無効化する。該当する変数がある場合は、実行前の確認画面に表示される。
- `marmotd.json` の `etcd_url` と `default_underlay_interface` を更新し、共有項目を `cluster-config.json` と etcd へ移して、`marmotd.json` から取り除く。`marmotd.json` に認識できないキーがあるとエラーになる。元のファイルは `marmotd.json.bak` に退避する。
- 既に `cluster-config.json` がある場合（クラスタの作り直し）は、`cluster-config.json.<日時>.bak` へ退避してから作成する。
- CLUSTER-ID（UUID v4）とマスターノード名を etcd に保存する。
- `etcd.service` と `marmot.service` を再起動する。OVN の設定（`ovn-encap-type`、`ovn-encap-ip`、`ovn-remote`）は、起動時に marmotd が自動で行う。

すでにクラスタが有効なノードで再実行しても、何も変更せず、CLUSTER-ID を表示して正常終了します。

### 他のノードで join を実行する

クラスタへ編入するノードで、`init` が表示した CLUSTER-ID と、マスターの IP アドレスを指定して、`maadm cluster join` を実行します。

```console
root@marmot2:~# maadm cluster join 6f1c0c0e-.... --master-node 172.16.100.101 --underlay-interface enp2s0
```

| オプション | 説明 | 既定値 |
|---|---|---|
| `--master-node` | マスターノードの IP アドレス（必須）。etcd のポートは 2379 | なし |
| `--underlay-interface` | ノード間のオーバーレイ（Geneve）に使うインターフェース | `br0` |

`join` は、次の場合に、何も変更せずにエラーで終了します。

- すでにクラスタのメンバーである。
- ローカルの etcd に、VM やネットワークなどの管理対象がある（クラスタへ引き継がれないため。marmotd が自動作成する `mgmt` ネットワークは対象外）。
- マスターへ接続できない、マスターでクラスタが有効になっていない、または CLUSTER-ID が一致しない。
- `node_name` または HOSTID が、すでに登録されているノードと重複している。

事前チェックを通ると、marmot を停止して、ローカルの etcd を無効化（`systemctl disable --now etcd`）し、`marmotd.json` を書き換えてから marmot を起動します。
共有設定が登録されているクラスタでは、`marmotd.json` を、ノード固有の項目と `etcd_url`、`default_underlay_interface` だけにします。共有項目は、クラスタの値に置き換わります（元の内容は `marmotd.json.bak` と `marmotd.json.pre-join` に退避）。`overlay_mtu` も、クラスタの値を使います。
`host-bridge-*` がクラスタの値と異なる場合や、underlay インターフェースの MTU が不足する場合は、警告が表示されます。
マスターの etcd にこのノードが登録されたことを確認して、CLUSTER-ID とノード一覧を表示します。登録を確認できない場合は、元のシングルノード構成へ戻します。

#### join が失敗するとき

`join` のエラーが「ノード ... のクラスタへの登録がタイムアウトした」の場合は、起動した marmotd が異常終了している可能性があります。
参加ノードで、marmotd のログを確認してください。

```console
root@marmot2:~# journalctl -u marmot.service --since "-30min" --no-pager | grep -E '"level":"(ERROR|WARN)"'
```

次のエラーは、`dns_listen_addr` に指定した IP を、このノードが持たない場合に出ます。

```
Startup preflight check failed: ... failed to check dns listen address 10.1.10.101:53: listen udp ...: bind: cannot assign requested address
```

この場合は、そのノードの `marmotd.json` の `dns_listen_addr` を、そのノードが持つ IP（または `0.0.0.0:53`）に直して、`join` を再実行してください。

`join` の失敗時は、ロールバックされるため、ノードは単独構成に戻ります。

### ノードをクラスタから離脱させる

離脱するノードで、`maadm cluster leave` を実行します。

```console
root@marmot2:~# maadm cluster leave 6f1c0c0e-....
```

**このノード上の VM は、シャットダウンして削除され、復元できません。**
必要なデータは、事前にバックアップしてください。実行すると、削除される VM の一覧が表示されます。`--dry-run` で、変更せずに確認できます。

- マスターノードは離脱できません。マスターを外す場合は、先に他のノードを離脱させてください。
- VM の削除には、離脱するノードの `marmot.service` が稼働している必要があります。VM のシャットダウンが 120 秒で完了しない場合は、強制停止して削除します。
- VM を削除できなかった場合は、メンバーのまま中断します。再実行すると、残りの VM から続行します。
- 離脱するノードが head の仮想ネットワークは、残りのノードの follower へ引き継ぎます。mgmt 以外で、引き継げる follower が無いものは、割り当て済みの IP アドレスの記録とともに削除します。ただし、持ち主（VM など）が存続する IP の割り当てがある場合は、削除せずに中止します。
- クラスタから自ノードの情報を削除した後、`init` が作った etcd の drop-in（`marmot-cluster.conf`）があれば削除し、ローカルの etcd を有効にして、`etcd_url` を `http://127.0.0.1:2379` に戻し、OVN の `ovn-remote` と SB DB 上の chassis を削除して、marmot をシングルノードとして起動します。
  `leave` は、`etcd_url` に加えて、離脱前にクラスタから適用されていた共有項目（このノードの `node_overrides` を適用した値）を、`marmotd.json` へ書き戻します。共有設定が登録されていない旧クラスタでは、書き戻しません。
  ノード固有の項目（`storage_classes` の `volume_group` を含む）は、そのまま残ります。離脱の途中で中断した場合に備え、書き戻す値は `marmotd.json.leave-shared` に記録され、離脱の完了時に削除されます。
  OVN のクリーンアップに失敗した場合は、警告と手動コマンドを表示して、離脱は完了します。
- ローカル構成の復元で失敗した場合は、原因を解消して再実行すると、その手順から続行します。
- 再びクラスタへ参加する場合は、`maadm cluster join` を実行します。

### 応答しないノードの情報をクラスタから取り除く

ノードが故障や再構築で失われ、`leave` を実行できない場合は、`mactl get net` に、存在しないノードの仮想ネットワークが残ります。
`mactl delete net` では削除できないため、クラスタの稼働中のノードで、`maadm cluster prune-node` を実行します。

```console
root@marmot1:~# maadm cluster prune-node 6f1c0c0e-.... m1 --dry-run
root@marmot1:~# maadm cluster prune-node 6f1c0c0e-.... m1
```

- 最初に `--dry-run` で、削除される内容を確認してください。`m1` には、`mactl get net` の NODE 列に表示される名前を指定します。
- 対象ノードの仮想ネットワークとホスト情報を、`/etc/marmot/marmotd.json.prune-<ノード名>-<UNIX時刻>.json` へ保存してから、head の引き継ぎまたは削除と、follower とホスト情報の削除を行い、OVN の chassis を削除します。
- 対象ノードに割り当てられた VM とボリュームは、削除しません。
- マスターノード、実行ノード自身、稼働中のノード（ホスト情報が 30 秒以内に更新されている）は、対象にできません。
- 削除するネットワークに、稼働中の VM が使用中の IP がある場合は、IPAM を、同名の他の head ネットワーク（例: 他のノードの `host-bridge`）へ付け替えてから削除します。付け替えられない場合は、何も削除せずに中止します。
- ノード名を指定せず、ホスト情報に存在しないノードのネットワークをまとめて取り除くには、`maadm cluster prune-networks <CLUSTER-ID>` を使います。
- 詳しくは、[HOWTO-marmot-cluster.md](HOWTO-marmot-cluster.md) を参照してください。

### 手動構成のクラスタを maadm の管理へ移行する

以前の手順（次の「手動での構成手順」）で構成したクラスタは、クラスタ情報が etcd にないため、`mactl cluster` がエラーになります。
マスターで `maadm cluster init` を実行すると、クラスタ情報が登録されます（etcd と marmot が再起動されます。稼働中の VM は停止しません）。

## 手動での構成手順（maadm を使わない場合）

以降の手順は、`maadm cluster` を使わずに、手作業でクラスタを構成する場合の手順です。
この手順では、共有設定（etcd）を使わず、各ノードの `marmotd.json` に、すべての項目を書きます。
「ベアメタル導入時のユニークな hostid 設定」は、maadm を使う場合も必要です。
「/etc/resolve.confの編集」「イメージの再ロード」「クラスタ構成の確認」は、どちらの場合も共通です。
手動で構成した場合、`mactl cluster` を使うには、マスターで `maadm cluster init` の実行が必要です。

## インストール後の操作

それぞれのサーバーで、パッケージのインストールが終わったら、marmot と etcd を停止させる。

```console
/tmp# systemctl stop marmot
/tmp# systemctl stop etcd
```

マスター以外のノードは、etcdが起動しないようにします。

```console
/tmp# systemctl disabel etcd
```

## ベアメタル導入時のユニークな hostid 設定

`mactl cluster` の `HOSTID` 列は、各ノードで `hostid` コマンドを実行した値です。
この値は、`join` 時のノードの重複チェックにも使われるため、
クラスタ内の全ノードで一意である必要があります（大小は、リーダー選出などに影響しません）。

クローンしたOSイメージや `/etc/hosts` のホスト名解決が `127.0.1.1` のままのベアメタル機では、
`/etc/hostid` が存在しないと glibc の `gethostid()` がホスト間で同じ値を返し、
複数ノードの HOSTID が重複することがあります。marmot / etcd を起動する前に、
各ノードで一意な `/etc/hostid` を設定してください。

```console
root@marmot1:/tmp# hostid
007f0100
root@marmot1:/tmp# sudo bash -c 'head -c4 /dev/urandom > /etc/hostid'
root@marmot1:/tmp# hostid
61e3eba0
```

上記をクラスタの全ノードで実施し、`hostid` の出力がノードごとに異なることを確認してから、
次の手順に進んでください。

## マスターの etcd を 他ノードからアクセス可能にする

クラスタの他メンバーと etcd を共有できるように、クラスタネットワークのIPアドレスにポートを開くように設定する。

```console
root@marmot1:/tmp# vi  /usr/lib/systemd/system/etcd.service
root@marmot1:/tmp# grep DAEMON_ARGS=  /usr/lib/systemd/system/etcd.service
Environment=DAEMON_ARGS="--listen-client-urls http://172.16.100.101:2379 --advertise-client-urls http://172.16.100.101:2379"
```

変更した設定を再読込してetcdを起動する。

```console
root@marmot1:/tmp# systemctl daemon-reload
root@marmot1:/tmp# systemctl start etcd
root@marmot1:/tmp# systemctl status etcd
● etcd.service - etcd - highly-available key value store
     Loaded: loaded (/usr/lib/systemd/system/etcd.service; enabled; preset: enabled)
     Active: active (running) since Wed 2026-06-10 02:36:24 UTC; 45s ago
       Docs: https://etcd.io/docs
```

## /etc/marmot/marmotd.jsonの編集

マスター側のJSONの etcd のアドレスを、他クラスタのメンバーからアクセス可能なアドレスに変更します。
オーバーレイネットワークのためのインタフェース名をセットします。

```json
{
  "node_name": "marmot1",
  "etcd_url": "http://172.16.100.101:2379",  このアドレスは、クラスタに公開するIPアドレスを設定します。
  "dns_listen_addr": "192.168.1.201:53",　 他のクラスタメンバー、VMからも参照できるアドレスを設定します。
  "default_underlay_interface": "enp2s0",　marmot ノード間で、オーバーレイ・ネットワークに使用する インターフェースです。
　＜他省略＞
}
```

ノード側は、のJSONの etcd のアドレスは、マスターのアドレスと同じアドレスにします。
オーバーレイネットワークのためのインタフェース名をセットします。

```json
{
  "node_name": "marmot2",
  "etcd_url": "http://172.16.100.101:2379",　　マスターのIPアドレスを設定します。
  "dns_listen_addr": "192.168.1.202:53",     他のクラスタメンバー、VMからも参照できるアドレスを設定します。
  "default_underlay_interface": "enp2s0",　　オーバーレイネットワーク用のNICを指定します。
　＜他省略＞
}
```


## /etc/resolve.confの編集

マスターとノードのそれぞれの`/etc/resolv.conf`について設定変更を確認します。

マスター `/etc/resolv.conf`
```yaml
# generate by marmotd
nameserver 192.168.1.201
options edns0 trust-ad
search host-bridge
```

ノード  `/etc/resolv.conf`
```yaml
# generate by marmotd
nameserver 192.168.1.202
options edns0 trust-ad
search host-bridge
```

## イメージの再ロード

仮想マシンのOSイメージがロードに失敗している可能性があります。
問題を解消するには、イメージを削除した後に、`systemctl restart marmot` を実行することで、
クラスタメンバーのイメージを同期させることができます。

```console
$ mactl get image
$ mactl delete image ubuntu22.04
$ mactl delete image ubuntu24.04
$ mactl get image
$ sudo systemctl restart marmot
```


## クラスタ構成の確認

`mactl cluster` コマンドで、CLUSTER-ID とクラスタメンバーを表示することができます。
クラスタが有効でない場合（`maadm cluster init` を実行していない場合）は、エラーになります。

```console
ubuntu@ws1:~$ mactl cluster
ID: 6f1c0c0e-....
NODE             HOSTID     IP                CAP_CPU CAP_MEM(MB)  TOTAL RUNNING STOPPED     VCPU  MEM(MB)    VNETS AGE
marmot1          61e3eba0   172.16.100.101          8      15991      0       0       0        0        0        6 56d
marmot2          9bffb5e3   172.16.100.102          8      15991      0       0       0        0        0        6 56d
marmot3          67aa9474   172.16.100.103          8      15991      0       0       0        0        0        6 56d
```

`-o json` と `-o yaml` では、メンバーの一覧だけが出力されます。
Geneve トンネルの状態は、[HOWTO-trableshort-geneve](HOWTO-trableshort-geneve) の手順で確認します。
