# maadm cluster コマンドで marmot クラスタを構成する

`maadm cluster` は、marmotd を介さずに etcd と `/etc/marmot/marmotd.json` を直接変更して、
ノードをクラスタへ編入（`init` / `join`）、離脱（`leave`）させる管理者用コマンドです。
すべてのサブコマンドは **root 権限** で実行します。

| サブコマンド | 実行するノード | 役割 |
|---|---|---|
| `maadm cluster init` | クラスタのコントロールノード（マスター） | シングルノードの marmot をクラスタのマスターへ変更し、CLUSTER-ID を発行する |
| `maadm cluster join CLUSTER-UUID` | 追加するノード | マスターのクラスタへ編入する |
| `maadm cluster leave CLUSTER-UUID` | 離脱するノード | クラスタから離脱して、シングルノードへ戻る |
| `maadm cluster prune-node CLUSTER-UUID NODE-NAME` | クラスタの稼働中のノード | 応答しないノードが残した仮想ネットワークとホスト情報を取り除く |
| `maadm cluster prune-networks CLUSTER-UUID` | クラスタの稼働中のノード | ホスト情報に存在しないノードの仮想ネットワークを検出して、取り除く |

クラスタの確認は `mactl cluster` を使います（`maadm` に状態表示のコマンドはありません）。

構成手順の全体像や手動構成は [HOWTO-install-marmot-cluster.md](HOWTO-install-marmot-cluster.md)、
設計メモは [MEMO-maadm-cluster-command.md](MEMO-maadm-cluster-command.md) を参照してください。

## 共通事項

- 変更の前に、変更内容を表示して `続行しますか? [y/N]:` を確認します。`--force` で省略できます。
- `--dry-run` を指定すると、変更内容を表示するだけで何も変更しません。最初に必ず実行してください。
- 変更するファイルは `*.bak` へ退避されます。`init` と `join` は失敗すると元のシングルノード構成へ戻します。
- 各ノードで次のファイルが設定済みであることが必要です。
    - `/etc/marmot/marmotd.json` の `node_name`（クラスタ内で重複しない名前）
    - `/etc/hostid`（クラスタ内で重複しない HOSTID。[HOWTO-install-marmot-cluster.md](HOWTO-install-marmot-cluster.md) 参照）
- ノード間で次のポートが通ること。
    - etcd: TCP 2379（マスターへ）
    - OVN SB DB: TCP 6642（OVN 利用時）
    - Geneve: UDP 6081（ノード間）

## クラスタを構成する

### 1. マスターノードで init を実行する

marmot と etcd がシングルノードとして稼働している（`etcd.service` と `marmot.service` が active）ノードで実行します。

```bash
sudo maadm cluster init --etcd-ip 10.1.0.13 --underlay-interface br0
```

| オプション | 説明 | 既定値 |
|---|---|---|
| `--etcd-ip` | etcd が待ち受け、他ノードへ公開する IPv4 アドレス | `--underlay-interface` の IPv4 アドレス |
| `--underlay-interface` | ノード間の Geneve に使うインターフェース。`default_underlay_interface` に設定される | 現在の `default_underlay_interface`、未設定なら `br0` |
| `--dry-run` | 変更内容の表示のみ | 無効 |
| `--force` | 確認プロンプトを省略 | 無効 |

実行内容:

1. 事前チェック（root、etcd / marmot の稼働、インターフェースの IPv4 アドレス）。すでにクラスタが有効なら、CLUSTER-ID を表示して何も変更せず終了する。
2. drop-in `/etc/systemd/system/etcd.service.d/marmot-cluster.conf` を作成し、etcd を `127.0.0.1:2379` と `<etcd-ip>:2379` で待ち受けるよう変更して再起動する（`etcd.service` 本体は変更しない）。
   `ETCD_LISTEN_CLIENT_URLS` / `ETCD_ADVERTISE_CLIENT_URLS` が設定済みの場合は、競合を避けるため drop-in で無効化する。
3. `marmotd.json` の `etcd_url` と `default_underlay_interface` を更新する（他の項目は変更しない）。
4. etcd へ CLUSTER-ID（UUID）とマスターのノード名を保存する。
5. marmot を再起動する。OVN の設定（`ovn-encap-ip` など）は marmotd が自動で行う。

marmot の再起動中は API が一時的に使えなくなりますが、稼働中の VM は停止しません。

成功すると、他のノードで実行するコマンドが表示されます。

```
CLUSTER-ID: 6f1c0c0e-....
etcd: http://10.1.0.13:2379
他のノードで次のコマンドを実行してください:
  maadm cluster join 6f1c0c0e-.... --master-node 10.1.0.13
```

### 2. 他のノードで join を実行する

```bash
sudo maadm cluster join 6f1c0c0e-.... --master-node 10.1.0.13 --underlay-interface br0
```

| オプション | 説明 | 既定値 |
|---|---|---|
| `--master-node` | マスターの IP アドレスまたはホスト名（必須。ポート番号は含めない。etcd は 2379 固定） | なし |
| `--underlay-interface` | ノード間の Geneve に使うインターフェース | `br0`（ノードの現在の設定値は引き継がない） |
| `--dry-run` / `--force` | init と同じ | 無効 |

実行内容:

1. 事前チェック。次の場合はエラーになり、何も変更しない。
    - すでにクラスタのメンバーである。
    - **ローカルの etcd に VM・ネットワークなどの管理対象が 1 件でもある**（クラスタへ引き継がれないため）。
2. マスターの etcd へ接続し、CLUSTER-ID の一致、`node_name` と HOSTID が既存ノードと重複しないことを確認する。
3. marmot を停止し、ローカルの etcd を `systemctl disable --now` で停止・無効化する。`marmotd.json` の `etcd_url` をマスターの etcd へ、`default_underlay_interface` を指定値へ更新する。
4. marmot を起動する。
5. マスターの etcd に自ノードが登録されるのを待つ（最大 30 秒）。失敗した場合は、マスター上の自ノードの情報を削除して元のシングルノード構成へ戻す。

成功するとノード一覧が表示されます。以降のこのノードのデータはマスターの etcd に保存されます。

### 3. 確認する

```bash
mactl cluster
```

クラスタが有効なら CLUSTER-ID とノード一覧が表示され、無効ならエラーになります。
Geneve トンネルの状態は [HOWTO-trableshort-geneve](HOWTO-trableshort-geneve) を参照してください。

## クラスタから離脱する

離脱するノード上で実行します。**このノード上の VM とボリュームは削除され、復元できません。** 必要なデータは事前にバックアップしてください。

```bash
sudo maadm cluster leave 6f1c0c0e-....
```

| オプション | 説明 |
|---|---|
| `--dry-run` | 削除される VM と変更内容の表示のみ |
| `--force` | 確認プロンプトを省略 |

離脱できない条件（エラーになり、何も変更しない）:

- このノードがクラスタのメンバーでない、または CLUSTER-ID が一致しない。
- このノードが **マスターノード**（etcd を稼働させているノード）である。
- このノードが **OVN central の接続先**（etcd の `/marmot/ovn/central` に登録されたノード）である。
- マスターの etcd へ接続できない。
- VM があるのに marmot が停止している（VM の削除に marmot の稼働が必要）。

実行内容:

1. 事前チェックと、削除される VM の一覧表示・確認。
2. このノードを配置禁止（cordon）にし、VM をシャットダウンして削除する（シャットダウンは最大 120 秒、超えると強制停止。削除とボリューム消滅の確認は各最大 300 秒）。
3. marmot を停止し、自ノードが head の仮想ネットワークを残りのノードへ引き継ぐ（mgmt 以外で、引き継げる follower が無いものは、割り当て済みの IP アドレスの記録とともに削除する。持ち主が存続する IP の割り当てがある場合は、削除せずに中止する）。続けて、クラスタ上の自ノードの follower ネットワークとホスト情報を削除する。
4. `marmotd.json` の `etcd_url` を `http://127.0.0.1:2379` へ戻し、ローカルの etcd を `systemctl enable --now` で起動する。
5. OVN のクリーンアップ（`ovn-remote` の削除、SB DB からの chassis 削除、follower ネットワークの libvirt 定義の削除）。失敗しても警告を表示して続行する。
6. marmot を起動する（シングルノード）。

### 途中で失敗した場合

- 手順2（VM の削除）で失敗した場合は、クラスタのメンバーのままです。原因を解消して再実行すると、残りの VM から続行します。
- 手順3以降で失敗した場合、`join` / `init` のようなロールバックは **行いません**。`/etc/marmot/marmotd.json.leave` に状態が記録されるため、同じコマンド（同じ CLUSTER-ID）を再実行すると、未完了の手順から続行します。
- 削除待ちのボリューム ID は `/etc/marmot/marmotd.json.leave-volumes` に記録され、再実行時に引き継がれます。

離脱後のノードはローカルの etcd だけを使うシングルノードとして動作し、再び `join` できます。

## 応答しないノードの情報を取り除く

ノードが故障や再構築で失われると、そのノード上で `leave` を実行できません。その場合、`mactl get net` に、存在しないノードの仮想ネットワークが残ります。
`mactl delete net` は、対象ノードのコントローラーが処理するため、これらを削除できません。
クラスタの **稼働中の任意のノード** で、`prune-node` を実行します。

```bash
# 1. 削除される内容を確認する
sudo maadm cluster prune-node 6f1c0c0e-.... m1 --dry-run

# 2. 実行する
sudo maadm cluster prune-node 6f1c0c0e-.... m1
```

`NODE-NAME` は、`mactl get net` の NODE 列に表示される、取り除くノードの名前です。

| オプション | 説明 |
|---|---|
| `--dry-run` | 対象と変更内容の表示のみ |
| `--force` | 確認プロンプトを省略 |

実行内容:

1. 対象のネットワークとホスト情報を、`/etc/marmot/marmotd.json.prune-<NODE-NAME>-<UNIX時刻>.json` へ保存する。
2. 対象ノードが head の仮想ネットワーク（mgmt を含む）を、残りのノードの follower へ引き継ぐ。mgmt 以外で、引き継げる follower が無いものは、割り当て済みの IP アドレスの記録とともに削除する。
    - IP アドレスの持ち主が存続するかは、VM 名、MKE の control plane、Kubernetes の LoadBalancer VIP（内部 DNS の登録）で判定する。
    - 持ち主が存続する IP がある場合は、**IPAM（IP ネットワークと割り当て記録）を、同名の他の head ネットワークへ付け替えて**から削除する。付け替え先は、そのネットワークを削除した後に、名前（例: `host-bridge`）で引かれる head ネットワークで、IP ネットワークを持たないものに限る。
    - 付け替えられない場合（同名の head が無い、付け替え先が別の IP ネットワークを持つ、付け替え先が削除要求済み）は、何も削除せずに中止し、該当の IP と持ち主を表示する。
    - 付け替えると、VM の NIC に記録された IP ネットワークの ID はそのまま有効ですが、ネットワーク ID（`mactl describe` などの表示）は、削除したネットワークの ID のままになります。VM の IP とその解放には影響しません。
3. 対象ノードの follower ネットワークとホスト情報を削除する。
4. OVN の SB DB から、ノード名と同名の chassis を削除する。失敗しても警告を表示して続行する。

実行できない条件（エラーになり、何も変更しない）:

- CLUSTER-ID が一致しない、またはこのノードがクラスタのメンバーでない。
- 対象がこのノード自身、またはマスターノードである。
- 対象のホスト情報が 30 秒以内に更新されている（稼働中のノードは、そのノード上で `leave` を実行してください）。

注意:

- 対象ノードに割り当てられた **VM とボリュームは削除しません**。VM がある場合は、警告に一覧を表示します。
- chassis は、ノード名と OVS の `system-id`（既定ではホスト名）が一致する場合だけ削除されます。違う場合は、`ovn-sbctl chassis-list` で確認して、手動で削除してください。
- 途中で失敗した場合は、原因を解消して同じコマンドを再実行すると、残りの対象から続行します。

### 存在しないノードの仮想ネットワークを、まとめて取り除く

ノード名を調べずに、**ホスト情報（`mactl cluster` に表示されるノード）に存在しないノード** の仮想ネットワークを、検出して取り除くこともできます。
`prune-node` と同じ処理を、検出したノードごとに行います。

```bash
sudo maadm cluster prune-networks 6f1c0c0e-.... --dry-run
sudo maadm cluster prune-networks 6f1c0c0e-....
```

- 対象は、ネットワークの `nodeName` が、ホスト情報にもマスターノードにも自ノードにも該当しないものです。
- ホスト情報が残っているノードは、応答が途絶えているだけでも対象にしません。そのノードは、`prune-node` で指定します。
- 確認画面に、検出したノードごとの仮想ネットワークと、割り当て済みの IP アドレス（使用中、または持ち主が不在）を表示します。
- オプションは `--dry-run` と `--force` で、バックアップ、失敗時の再実行、VM を削除しない点は `prune-node` と同じです。

## 現状の問題点・制限事項

### 可用性・セキュリティ

- **etcd は単一構成で、マスターが単一障害点です。** マスターの etcd が停止すると、クラスタ全体の API と各ノードの marmotd が影響を受けます。
- etcd の通信は **平文の HTTP で、認証もありません**（`http://<etcd-ip>:2379`）。信頼できる管理ネットワークでのみ利用し、TCP 2379 へのアクセスをファイアウォールで制限してください。
- マスターの etcd は設計上 1 台のため、マスターノードを離脱・移行する手段がありません（`leave` はマスターを拒否します）。マスターを入れ替える場合は、クラスタ全体の再構築が必要です。
- `init` を取り消すコマンド（クラスタの解体）はありません。全ノードを `leave` しても、マスターは元のシングルノードへは戻りません（etcd の公開設定とクラスタ情報が残ります）。

### join の制限

- ローカルの管理対象（VM、ネットワークなど）が残っているノードは `join` できません。VM などを削除してから実行します（既存データの移行機能はありません）。
- マスターの etcd に OVN central（`/marmot/ovn/central`）が登録されていない場合は `join` を拒否します。既存ノードの marmotd を更新して再起動してから実行してください。HOSTID の大小は、スケジューラーリーダー（etcd の選挙で決まる）にも OVN central にも影響しません（重複のみ不可）。
- `--underlay-interface` の既定値は常に `br0` で、`marmotd.json` の現在値は使われません。`br0` 以外を使うノードでは明示してください。
- `--master-node` にポート番号は指定できません（2379 固定）。

### leave の制限

- VM とボリュームは **強制的に削除** されます（移動・退避はできません）。先に別ノードへ作り直すかバックアップしてください。
- OVN central の接続先（`/marmot/ovn/central` に登録されたノード）は離脱できません。OVN DB とゲスト論理ポートの移行手段が未提供のため、central を別ノードへ移す運用手順が必要です。
- 手順3以降の失敗はロールバックされず、再実行による続行が前提です。状態ファイル（`*.leave`, `*.leave-volumes`）を削除しないでください。
- OVN のクリーンアップの失敗は警告のみです。警告に表示された手動コマンド（`ovn-sbctl chassis-del` など）を確認してください。
- mgmt ネットワークの head を引き継ぐには、他のノードの follower ネットワークが作成済みである必要があります。作成待ちで失敗した場合は、時間をおいて再実行します。

### その他

- `init` / `join` は marmot（`join` では etcd も）を再起動・停止するため、実行中は API が一時的に利用できません。`init` では稼働中の VM は停止しません。
- `maadm cluster` はクラスタの状態表示を持ちません。応答しないノードの仮想ネットワークとホスト情報は `prune-node` で取り除けますが、そのノードに割り当てられた VM とボリュームは、手動で削除する必要があります。
- マスターの etcd 公開設定は `maadm` の drop-in（`marmot-cluster.conf`）で行うため、手動で `etcd.service` を編集した環境では、競合する設定が無効化される点に注意してください（`init` の確認画面に表示されます）。
- 手動で構成した既存クラスタを `maadm` の管理へ移行する手順は、[HOWTO-install-marmot-cluster.md](HOWTO-install-marmot-cluster.md) を参照してください。
