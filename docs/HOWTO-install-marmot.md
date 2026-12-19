# marmot シングル構成のインストール手順

marmot を Ubuntu ハイパーバイザーノードへインストールする手順です。  


## 前提条件

- OS: Ubuntu 24.04 (amd64)です。 22.04には対応していません。
- KVM が利用できること（`kvm-ok` で確認）
- SSH 公開鍵認証でログインできること

---

## 1. debパッケージのインストール

GitHub Releases からパッケージを/tmpにダウンロードしてインストールします。

```bash
# 2026-06-30 時点の最新バージョン
VERSION=0.25.1

# パッケージをダウンロード
curl -OL https://github.com/takara9/marmot/releases/download/v${VERSION}/marmot_v${VERSION}_amd64.deb

# インストール (依存パッケージも自動で入る)
sudo apt-get update
sudo apt install -y ./marmot_v${VERSION}_amd64.deb
sudo rm -f ./marmot_v${VERSION}_amd64.deb
```


---

## 2. 設定ファイルの確認・編集

インストール後、各ノードの設定ファイルを確認・必要に応じて編集してください。

```bash
sudo vi /etc/marmot/marmotd.json
```

主な設定項目:

| キー | 説明 | デフォルト |
|------|------|-----------|
| `node_name` | ノード名（自動でホスト名がセットされる） | `localhost` |
| `etcd_url` | etcd の URL | `http://127.0.0.1:2379` |
| `api_listen_addr` | API サーバーのリッスンアドレス | `0.0.0.0:8750` |
| `dns_listen_addr` | 内部 DNS のリッスンアドレス | `127.0.0.1:53` |
| `dns_upstream` | 上位 DNS | `8.8.8.8:53` |
| `dns_client_allow_cidrs` | upstream DNS への転送を許可するクライアント CIDR 一覧 | `[]` |
| `session_idle_timeout` | ログインセッションのアイドルタイムアウト（`m`/`h`/`d`） | `1h` |
| `os_volume_group` | OS ボリューム用 LVM VG 名 | `vg1` |
| `data_volume_group` | データボリューム用 LVM VG 名 | `vg2` |
| `storage_classes_enabled` | LVM ストレージクラス機能の有効/無効。`false` の間は `storage_classes` を読み取らない | `false` |
| `storage_classes` | LVM ストレージクラスの定義（`name` と `volume_group` の配列）。`storage_classes_enabled` が `true` のときだけ有効。Volume の `storageClass` から Volume Group を選ぶ | `[]` |
| `default_underlay_interface` | アンダーレイ NIC 名（Geneve 等で使用） | `""` |
| `tls_cert_file` | HTTPS 用証明書ファイル（未設定なら HTTP） | `""` |
| `tls_key_file` | HTTPS 用秘密鍵ファイル（未設定なら HTTP） | `""` |
| `os_images` | 起動時に自動ダウンロード・登録する OS イメージ定義 | `[]` |
| `loki_push_url` | Loki へログ送信する Push API URL（未設定なら送信なし） | `""` |
| `iscsi_server` | iSCSI ターゲットサーバーとして動作させる場合 `true` | (未設定) |

設定例:

```json
{
  "node_name": "marmot1",
  "etcd_url": "http://192.168.1.200:12379",
  "api_listen_addr": "0.0.0.0:8750",
  "dns_listen_addr": "127.0.0.1:53",
  "dns_upstream": "8.8.8.8:53",
  "dns_client_allow_cidrs": [
    "192.168.1.0/24"
  ],
  "session_idle_timeout": "1h",
  "default_underlay_interface": "enp4s0f0",
  "os_volume_group": "vg1",
  "data_volume_group": "vg2",
  "deletion_delay_seconds": 10,
  "tls_cert_file": "",
  "tls_key_file": ""
}
```

### marmotd.json の補足

- `dns_listen_addr` は単一ノードでローカル利用する場合 `127.0.0.1:53` のままで構いません。
- VM からホスト DNS を直接参照させる構成や、複数ノード構成では、各ノードの到達可能な IP アドレスに変更してください。
- `dns_client_allow_cidrs` は、外部 DNS へのフォワードを許可するクライアントネットワークを明示する用途です。空の場合は upstream 転送を制限します。
- `storage_classes` は、NVMe・SSD・HDD や、LVM のミラー・ストライプなど、性質の異なる Volume Group を名前で使い分けるための定義です。
  - `storage_classes_enabled` を `true` にしたときだけ有効になります。`false`（省略時）の間は `storage_classes` を読み取らず（定義の検証も行いません）、`type: ceph` 以外のボリュームに `storageClass` を指定した Volume / Server の作成要求はエラー（HTTP 400）になります。`type: ceph` の `storageClass` は従来どおり Ceph のプール選択に使われます。
  - 設定例: `"storage_classes_enabled": true, "storage_classes": [{"name": "fast-nvme", "volume_group": "vg-nvme"}, {"name": "mirror", "volume_group": "vg-mirror"}]`
  - `name` は重複不可、`name` と `volume_group` はどちらも必須です。定義が不正な場合、marmotd は設定の読み込みでエラーになります。
  - Volume Group は各ノードに事前に作成しておいてください。存在確認はボリューム作成時に行われ、無い場合はボリュームの作成が失敗します。
  - Volume の `spec.storageClass` にクラス名を指定すると、そのクラスの Volume Group に LVM のデータボリュームを確保します。`spec.type` は省略でき、省略時は `lvm` になります。
  - 未定義のクラス名、`qcow2` や OS ボリューム（`kind: os`）との組み合わせはエラーです。`type: ceph` の `storageClass` は従来どおり Ceph のプール選択に使われ、この設定の影響を受けません。
  - `storageClass` を指定しない LVM ボリュームは、従来どおり `data_volume_group` から確保します。

  ```yaml
  # 単体の Volume
  apiVersion: v1
  kind: Volume
  metadata:
    name: lvm-vol1
  spec:
    size: 5
    persistent: true
    storageClass: fast-nvme
  ```

  ```yaml
  # Server 作成時に確保する Volume（var-01 は fast-nvme の VG、for-vg1-01 は qcow2）
  spec:
    storage:
      - metadata:
          name: var-01
        spec:
          size: 2
          storageClass: fast-nvme
      - metadata:
          name: for-vg1-01
        spec:
          size: 1
  ```
- `session_idle_timeout` は、未操作状態が続いたときにログインセッションを失効させるまでの時間です。`30m`、`24h`、`3d` のように指定します。
- HTTPS を使う場合は `tls_cert_file` と `tls_key_file` の両方を設定し、`api_listen_addr` は証明書のホスト名と整合するアドレスで待ち受けてください。
- `os_images` は marmotd 起動時に利用準備するイメージ一覧です。`name`、`url`、`osName`、`osVersion` を揃えて記述してください。
- `loki_push_url` は OpenTelemetry ログの送信先です。例: `http://192.168.1.9:3100/loki/api/v1/push`。
- 設定変更後は `sudo systemctl restart marmot` で再起動し、`sudo systemctl status marmot` で反映を確認します。

設定変更後はサービスを再起動します。

```bash
sudo systemctl restart marmot
sudo systemctl status marmot
```

### etcd の容量上限と自動メンテナンス

etcd は保存データが既定で 2GB に達すると書き込みを拒否し（NOSPACE アラーム）、marmot が起動できなくなります。これを防ぐため、パッケージのインストール・更新時に次を設定します。

| 項目 | 内容 |
|------|------|
| 自動コンパクション | `/etc/systemd/system/etcd.service.d/marmot-compaction.conf` で `ETCD_AUTO_COMPACTION_MODE=revision`、`ETCD_AUTO_COMPACTION_RETENTION=30`（直近 30 リビジョンを保持）を指定 |
| 自動 defrag | `marmot-etcd-defrag.timer` が週 1 回、ローカルの etcd（`http://127.0.0.1:2379`）に `etcdctl defrag` を実行し、続けて、アラームが NOSPACE のみの場合に限り `etcdctl alarm disarm` を実行（CORRUPT など他のアラームがある場合は解除しない。ローカルで etcd が稼働していないノードでは何もしない） |
| スナップショット | etcd の既定値のまま |
| 起動順序 | `/etc/systemd/system/etcd.service.d/marmot-ordering.conf` で `After=qemu-kvm.service` を指定し、etcd を KVM の準備（`qemu-kvm.service`）の後に起動する（`qemu-kvm.service` がある環境のみ。次回ブートから有効） |

- 自動コンパクションを有効にするため、初回の設定時に `etcd.service` を再起動します。再起動中は数秒間 etcd に接続できません。
- `/etc/default/etcd` や既存の drop-in に `auto-compaction` の設定がある場合、および上記のファイルが既にある場合は、上書きしません。
- defrag の実行は `systemctl list-timers marmot-etcd-defrag.timer` で確認できます。実行中は、そのノードの etcd が数秒間ブロックされます。

すでに上限に達して marmot が起動できない場合は、手動で回復します。

```bash
export ETCDCTL_API=3
EP=http://127.0.0.1:2379
rev=$(etcdctl --endpoints=$EP endpoint status -w json | python3 -c 'import sys,json;print(json.load(sys.stdin)[0]["Status"]["header"]["revision"])')
etcdctl --endpoints=$EP compact $((rev-30))
etcdctl --endpoints=$EP defrag
etcdctl --endpoints=$EP alarm disarm
```

---

## アンインストール

```bash
sudo apt remove marmot

# 設定ファイルも削除する場合
sudo apt purge marmot
```

アンインストール時の注意: 
- `purge` を実行すると `/usr/local/marmot` と `/etc/marmot` が削除されます。  
- LVM ボリュームグループは削除されません。必要に応じて `vgremove` で手動削除してください。
- /etc/netplan/下のファイルは、復元されません。 .bakファイルが作成されているので、これを利用して設定を復旧してください。
- `session_idle_timeout`: セッション無通信タイムアウト（例: `30m`, `2h`, `1d`）。
  - 指定可能範囲は **1m〜7d（最大7日）** です。
  - `7d` を超える値（例: `10d`）は起動時に設定エラーになります。
