[![GitHub release](https://img.shields.io/github/v/release/takara9/marmot)](https://github.com/takara9/marmot/releases)
[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](https://www.gnu.org/licenses/gpl-3.0)
[![golangci-lint](https://github.com/takara9/marmot/actions/workflows/main.yml/badge.svg)](https://github.com/takara9/marmot/actions/workflows/main.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/takara9/marmot.svg)](https://pkg.go.dev/github.com/takara9/marmot)
[![GitHub stars](https://img.shields.io/github/stars/takara9/marmot?style=social)](https://github.com/takara9/marmot/stargazers)

# Marmot （1台のサーバーから始められ、Kubernetes対応のシンプルなプライベートクラウド）

Marmotは、個人や小規模組織が所有するコンピュータ資源を、自由に利用できるプライベートクラウドへ変えるソフトウェアです。
**YAML を書いて `mactl create -f` するだけで** 「仮想サーバー」、「仮想ネットワーク」、「ストレージ」、そして 「Kubernetes クラスタ」、「NLB/ALB」までが、数分で手元の Linux サーバー 上で手に入ります。


Marmot is software that transforms computing resources owned by individuals and small organizations into a fully usable private cloud.
Simply write a YAML file and run `mactl create -f`. Within minutes, you can have **virtual machines, virtual networks, storage, Kubernetes clusters, and NLBs/ALBs** up and running on your own Linux servers.


Marmot 是一款能够将个人或小型组织所拥有的计算资源，转变为可自由使用的私有云的软件。
**只需编写 YAML 文件并执行 `mactl create -f`，** 就能在几分钟内，在自己的 Linux 服务器上轻松获得「虚拟服务器」、「虚拟网络」、「存储」，甚至「Kubernetes 集群」以及「NLB/ALB」等资源。


> [!NOTE] 
> イベント<a href="https://jisaba.sh/">自鯖缶</a>に出展した際に、<a href="https://codezine.jp/article/detail/30513?p=3">CodeZine</a>に取材頂きました。

[![5分で作れる自分専用プライベートクラウド OSS Marmot の紹介](https://img.youtube.com/vi/_Tw939fc54M/hqdefault.jpg)](https://www.youtube.com/watch?v=_Tw939fc54M)

---

## 30秒でわかる Marmot

Kubernetes のマニフェストを書く感覚で、仮想マシンを作ります。

```yaml
# server-20.yaml
apiVersion: v1
kind: Server
metadata:
    name: server-20
spec:
    cpu: 1
    memory: 1024
    mmImage: ubuntu24.04
    auth:
        publicKey: "ssh-ed25519 AAAA... For marmot VMs"   # 自分の公開鍵
        users:
         - ubuntu
    networkInterface:
        - networkname: host-bridge
```

```console
$ mactl create -f server-20.yaml
$ mactl get server
NAME        NODE      STATUS    CPU  RAM(MB)  IP-ADDRESS     NETWORK       AGE
----        ----      ------    ---  -------  ----------     -------       ---
server-20   marmot3   RUNNING   1    1024     192.168.1.20   host-bridge   5s

$ mactl ssh -i vmkey ubuntu@server-20       # DNS 設定なしで、サーバー名のまま SSH
ubuntu@server-20:~$
```

さらに、Kubernetes クラスタも YAML 1枚です。

```console
$ mactl create -f mke0.yaml                    # 3ノードの Kubernetes クラスタを自動構築
$ mactl get mke mke0 --download                # kubeconfig を取得
$ kubectl get node
NAME              STATUS   ROLES    AGE     VERSION
mke-mke0-node-1   Ready    <none>   2m43s   v1.36.4
mke-mke0-node-2   Ready    <none>   113s    v1.36.4
mke-mke0-node-3   Ready    <none>   65s     v1.36.4
```

`kubectl` の `create` / `get` / `delete` に慣れた方なら、`mactl` はほぼ説明不要です。

---

## こんな方におすすめ

| あなたの状況 | Marmot でできること |
|---|---|
| 自宅ラボ・検証用に、複数の VM を手軽に立ち上げ直したい | YAML で定義し、作成・削除を何度でも再現できる |
| Kubernetes を学習・検証したいが、環境構築に時間を取られたくない | **MKE** で、YAML 1枚から Kubernetes クラスタを構築 |
| パブリッククラウドのコストや VMware ライセンスを見直したい | 手元のサーバーで動く OSS（GPL-3.0）のプライベートクラウド |
| OpenStack は重い、GUI 中心の運用は避けたい | 少数のコンポーネントと CLI / REST API による IaC 運用 |
| 小規模チームで、Ansible と組み合わせた構成管理をしたい | `mactl` が Ansible と連携して起動後の VM をセットアップ |

## なぜ Marmot？

インフラ運用は複雑になり続けています。Marmot は、その課題に対する次の答えです。

| 課題 | Marmot のアプローチ |
|---|---|
| パブリッククラウドのコスト増大 | 手元の **Linux 1台** から始められる |
| 高額な VMware ライセンス | **OSS (GPL-3.0)**。KVM / libvirt / OVN など実績ある OSS の組み合わせ |
| GUI 依存の運用 | **YAML による IaC**。変更履歴を Git で管理できる |
| OpenStack の重厚なアーキテクチャ | 本当に必要な機能に集中し、**学習コストを最小化** |

Kubernetes のコンテナ基盤は画期的ですが、導入や運用は複雑になりがちです。Marmot は **宣言型運用の良さだけを取り入れ**、「プライベートクラウドをもっとシンプルに」を目指しています。

### クラウドイメージで、OS インストールも cloud-init 設定も不要

Marmot の仮想サーバーは、Ubuntu・Debian・Rocky Linux・AlmaLinux・Alpine など、**各 Linux ディストリビューションが公開しているクラウドイメージ**をそのまま OS イメージとして利用します。

- **OS のインストール作業は不要**：ISO からのインストールやテンプレート VM の自作をせず、公開されているイメージを使うだけで VM を起動できます。
- **cloud-init の設定も不要**：ホスト名、ユーザー、SSH 公開鍵、ネットワークなどの cloud-init 設定は、YAML の記述内容に基づいて **Marmot のコントローラーが自動的に実施**します。cloud-init の user-data / meta-data を手書きする必要はありません。

そのため、公式クラウドイメージを使った VM を、YAML 1枚で簡単に作成できます。

---

## 主な機能

| 分野 | 機能 |
|---|---|
| **宣言的な運用** | YAML 宣言（サーバー・ネットワーク・ボリュームを1ファイルで定義） / リソースコントローラーによる自動実行（「あるべき姿」を書くだけ） / OpenAPI v3 REST API で完全制御 |
| **仮想マシン** | 各 Linux ディストリビューション公式のクラウドイメージをそのまま利用（OS インストール不要）/ cloud-init の設定は Marmot コントローラーが YAML から自動実施 / マルチホーム（1 VM に複数ネットワーク） / ノードセレクターによるクラスタ内の配置制御 |
| **ストレージ** | ローカル（LVM / QCOW2） / iSCSI ネットワークブロック（LVM を iSCSI ターゲット化） / Ceph RBD（`hdd` / `ssd` / `nvme` クラス別プール） |
| **ネットワーク** | ホストブリッジ / OVN・OVS・Geneve オーバーレイ / 内部 DNS（VM 名の自動解決） / OpenVPN ゲートウェイ（PC ⇔ VM 用プライベートネットワーク）/ GW (NATゲートウェイ) |
| **ロードバランサー** | Application LB（HAProxy ベース L7、VM として自動デプロイ） / Network LB（iptables ベース L4） |
| **Kubernetes** | **MKE (Marmot Kubernetes Engine)**：ノード数・CPU/メモリ・CNI（Cilium 選択可）・外部接続ネットワークを宣言するだけで、コントロールプレーン、ワーカー、専用 LB、Ceph ストレージ連携まで自動構築 |
| **運用・セキュリティ** | etcd によるクラスター状態管理 / RBAC（Administrator・Compute-Operator・Viewer など） / OpenTelemetry メトリクス（Prometheus エクスポーター）と Loki へのログ転送 |

**対応OS**

| 区分 | 対応 |
|---|---|
| ホスト OS | Ubuntu 24.04 |
| ゲスト OS | Ubuntu 22.04 / 24.04 / 26.04、Alpine 3.23、Rocky Linux 8 / 9 / 10、AlmaLinux 8 / 9 / 10、Debian 11 / 12 / 13, Windows Server 2022 / 2025  |

## アーキテクチャ

```mermaid
flowchart LR
    U["mactl (CLI) / REST API<br/>YAML マニフェスト"] --> D["marmotd<br/>(Linuxサーバーのデーモン)"]
    D --> E[("etcd<br/>クラスター状態")]
    D --> V["libvirt / KVM / QEMU<br/>仮想マシン"]
    D --> S["LVM / iSCSI / Ceph RBD<br/>ストレージ"]
    D --> N["OVN / Open vSwitch<br/>仮想ネットワーク"]
```

| コンポーネント | 説明 |
|---|---|
| `marmotd` | Linuxサーバーで動作するデーモン。libvirt / LVM / OVN(OVS) を操作して 仮想サーバーなど を管理する |
| `mactl` | CLI クライアント。YAML ファイルまたは URL を指定して、サーバー・ネットワーク・ボリュームなどを操作する |
| `maadm` | 管理者向け補助ツール（改修中のため使用は非推奨） |

---

## クイックスタート

Ubuntu 24.04 のサーバーが1台あれば、約4ステップで VM と Kubernetes クラスタまで体験できます。

専用の物理サーバーを用意するのは、お金も勇気もいります。まずは手元の Ubuntu Desktop 上の仮想マシン（ネステッドVM）で試して、必要性を確認してから物理サーバーを用意する、という進め方もできます。手順は [docs/HOWTO-install-nested-vm.md](docs/HOWTO-install-nested-vm.md) を参照してください。

## 0. 動作環境を確認する

- Ubuntu Linux 24.04 がインストールされていること
- ルート `/` に 3GB 程度の空きがあること（依存モジュール約 1.2GB をインストールします）
- `/var/lib/marmot` に 30GB 程度の空きがあること（OS イメージ取得に約 2GB、VM 1台の起動に 16GB を消費します）
- CPU の仮想化支援機能（Intel VT-x / AMD-V）が有効であること（ネステッドVMで試す場合は、ホスト側でネステッド仮想化の有効化が必要です）

※ Marmotは、仮想化環境を制御するソフトウェアです。QEMU/KVM 上のネステッドVM（Ubuntu Desktop の仮想マシンマネージャーなど）での動作は確認済みです（[手順](docs/HOWTO-install-nested-vm.md)）。Hyper-V や VirtualBox など、QEMU/KVM 以外の仮想化環境上での動作は未検証です。

## 1. インストールする


[![Marmotのインストール動画](https://img.youtube.com/vi/GoVrP9sq2tI/maxresdefault.jpg)](https://www.youtube.com/watch?v=GoVrP9sq2tI)

文字が潰れて見えない時は、歯車マークをクリックして、画質を高くしてご覧ください。



[Releases](https://github.com/takara9/marmot/releases) の最新版 `.deb` をインストールします。

```bash
cd /tmp
apt-get update
VERSION=0.39.0    # 最新バージョンは Releases で確認してください
curl -OL https://github.com/takara9/marmot/releases/download/v${VERSION}/marmot_v${VERSION}_amd64.deb
sudo apt install -y ./marmot_v${VERSION}_amd64.deb
```

サーバーと通信できているか確認します。Server と Client の両方のバージョンが表示されれば成功です。

```console
$ mactl version
Server version = 0.39.0
Client version = 0.39.0
```

設定は `/etc/marmot/marmotd.json-sample` と `/etc/marmot/mke.json-sample` を参考に行ってください。
詳しい手順： [シングル構成](docs/HOWTO-install-marmot.md) / [クラスタ構成](docs/HOWTO-install-marmot-cluster.md)

**クライアント（`mactl`）の対応 OS**: Linux、macOS、Windows に対応しています。`marmotd` を動かすサーバーは Linux（Ubuntu 24.04）ですが、`mactl` は手元の macOS や Windows のパソコンからも、サーバーの API へ接続して操作できます。Releases の `.deb` は Linux 用です。macOS と Windows では、ソースからビルドしてください（Windows 用のビルドは `cmd/mactl/Makefile.windows` を使用します）。

## 2. ログインする

初期管理者アカウントは `admin` です。初期パスワードは、初回インストール時にランダムな 8 文字で自動設定され、インストールの最後に画面へ表示されます（再表示されないため控えてください）。**初回ログイン時にパスワード変更が必要です。**

etcd のデータが残っている環境へ再インストールした場合や、アップグレードの場合は、既存の `admin` のパスワードは変更されません。

```console
$ mactl login admin
Password: ＜パスワードを入力＞
Successfully logged in as admin
⚠️  You must change your password before using other commands.
   Run: mactl passwd

$ mactl passwd
Current Password: ＜現在のパスワードを入力＞
New Password:     ＜新しいパスワードを入力（英数字 8 文字以上）＞

$ mactl whoami
User:  admin
Roles: [Administrator]
```

セッションを終了するときは `mactl logout` を実行します。

## 3. 仮想サーバーを作る

SSH 鍵ペアを作成し、公開鍵を埋め込んだマニフェストを生成します。そのままコピー＆ペーストで動きます。

```bash
ssh-keygen -t ed25519 -f ./vmkey -C "For marmot VMs" -N ""

cat > server-20.yaml <<EOF
apiVersion: v1
kind: Server
metadata:
    name: server-20
    comment: marmotホストが繋がるネットワークに接続する仮想サーバー
spec:
    cpu: 1
    memory: 1024
    mmImage: ubuntu24.04
    auth:
        publicKey: "$(cat ./vmkey.pub)"
        users:
         - ubuntu
    networkInterface:
        - networkname: host-bridge  # marmot のサーバーが接続されるネットワーク
EOF
```

> `networkname: host-bridge` を使う場合、デフォルト値を `/etc/marmot/marmotd.json` に設定しておく必要があります。

作成・確認・ログイン・削除は、次のとおりです。初回は OS イメージの取得のため、少し時間がかかることがあります。

```console
$ mactl create -f server-20.yaml                  # 作成

$ mactl get server                                # 確認
NAME        NODE      STATUS    CPU  RAM(MB)  IP-ADDRESS     NETWORK       AGE
----        ----      ------    ---  -------  ----------     -------       ---
server-20   marmot3   RUNNING   1    1024     192.168.1.20   host-bridge   5s

$ mactl ssh ubuntu@server-20 -- -i vmkey          # ログイン
ubuntu@server-20:~$ exit

$ mactl delete server server-20                   # 削除（server-20,server-21 のようにカンマ区切りで複数指定も可能）
```

**`mactl ssh` について**：DNS を設定せずに、サーバー名で SSH ログインできます。

```
mactl [mactlのフラグ] ssh [USER@]SERVER-NAME -- [SSH-ARGS...]
```

`USER@` を省略すると、サーバーの `spec.auth.user`（無ければ `spec.auth.users` の先頭）のユーザーでログインします。`USER@` を指定した場合はそのユーザーが優先されます。

```
$ mactl ssh server-20            # spec.auth.users[0] でログイン
$ mactl ssh takara@server-20     # takara でログイン
```

内部 DNS は `サーバー名.ネットワーク名` に加え、`marmotd` ごとのサブドメイン付き FQDN にも対応しています。

- 例1: `server1.host-bridge`
- 例2: `server1.host-bridge.marmot1.labo.local`

## 4. Kubernetes クラスタを作る（MKE）

[![MKEのデモ動画](https://img.youtube.com/vi/Ozy6E7W0pHA/hqdefault.jpg)](https://www.youtube.com/watch?v=Ozy6E7W0pHA)

MKE (Marmot Kubernetes Engine) なら、Kubernetes の詳しい知識がなくても、YAML 1枚でクラスタが手に入ります。

```bash
cat > mke0.yaml <<EOF
apiVersion: v1
kind: KubernetesEngine
metadata:
    name: mke0
    comment: 検証用K8sクラスタ
spec:
    version: "1.36"
    nodes: 3
    nodeSpec:
        cpu: 2
        memory: 4192
        auth:
            publicKey: "$(cat ./vmkey.pub)"
EOF
```

```console
$ mactl create -f mke0.yaml                       # クラスタの作成

$ mactl get mke                                   # 状態の確認
NAME   VERSION   NODES   STATUS    AGE
----   -------   -----   ------    ---
mke0   1.36      3       RUNNING   3m

$ mactl get mke mke0 --download                   # kubeconfig のダウンロード
kubeconfig downloaded: /home/ubuntu/.kube/config

$ kubectl get node                                # kubectl で操作
NAME              STATUS   ROLES    AGE     VERSION
mke-mke0-node-1   Ready    <none>   2m43s   v1.36.4
mke-mke0-node-2   Ready    <none>   113s    v1.36.4
mke-mke0-node-3   Ready    <none>   65s     v1.36.4

$ mactl delete mke mke0                           # クラスタの削除
```

Ceph CSI によるストレージ連携やロードバランサー連携など、詳細な設計は [docs/MEMO-marmot-kubernetes-engine.md](docs/MEMO-marmot-kubernetes-engine.md) を参照してください。

## （実験中）複数ノードでクラスタ構成にする

シングル構成の Marmot ノードを複数台つなげて、1 つのクラスタとして運用できます。`maadm cluster` コマンドで、ノードの編入（`init` / `join`）と離脱（`leave`）を行います。すべて root 権限で実行します。

```console
# マスターにするノードで実行（CLUSTER-ID が発行される）
$ sudo maadm cluster init --etcd-ip 10.1.0.13 --underlay-interface br0

# 追加するノードで実行（init が表示したコマンド）
$ sudo maadm cluster join <CLUSTER-ID> --master-node 10.1.0.13 --underlay-interface br0

# クラスタの確認
$ mactl cluster

# ノードの離脱（そのノード上の VM とボリュームは削除されます）
$ sudo maadm cluster leave <CLUSTER-ID>

# 応答しないノード（例: m1）が残した仮想ネットワークとホスト情報の除去（稼働中のノードで実行）
$ sudo maadm cluster prune-node <CLUSTER-ID> m1 --dry-run

# ホスト情報に存在しないノードの仮想ネットワークを、まとめて検出して除去
$ sudo maadm cluster prune-networks <CLUSTER-ID> --dry-run
```

`--dry-run` で変更内容だけを確認できます。`maadm` は改修中のため、最初に `--dry-run` で確認してから実行してください。

主な制限事項:

- etcd は単一構成で、マスターノードが単一障害点です。通信は平文 HTTP で認証もないため、信頼できる管理ネットワークで利用してください。
- マスターノードは離脱できません。
- `join` するノードには、VM などの管理対象が無いことが必要です。
- `/etc/hostid` は、クラスタ内の他のノードと重複しない値にしてください。大小は、スケジューラーリーダー（etcd の選挙で決まる）にも OVN central の接続先にも影響しません。

詳しい手順と現状の問題点は [docs/HOWTO-marmot-cluster.md](docs/HOWTO-marmot-cluster.md) を参照してください。

## （オプション）Ceph ボリュームを使う

Marmotの仮想サーバーとして シングル構成の Ceph サーバーを簡単に自動セットアップできます。詳しくは[こちら](https://github.com/takara9/marmot-manifests/tree/main/56-ceph-single-node) をご覧ください。

`type: ceph` の Volume を VM にアタッチできます。`storageClass`（`hdd` / `ssd` / `nvme`）に応じて、`marmotd` が Ceph プールを選択します。

**事前準備**

- [Ceph の仮想サーバー](https://github.com/takara9/marmot-manifests/tree/main/56-ceph-single-node)を Marmot 上に起動しておく（Ceph サーバーの準備）
- `marmotd` を実行するホストに `ceph-common` をインストールし、`ceph` / `rbd` コマンドが使えること
- `/etc/ceph/ceph.conf` と `/etc/ceph/ceph.client.admin.keyring` が配置済みで、`marmotd` の実行ユーザーから読み取れること
- Ceph 側で利用する pool を事前に作成しておくこと

**`/etc/marmot/marmotd.json` の設定例**

```json
{
    "ceph_enabled": true,
    "ceph_pool_by_class": [
        { "storageClass": "hdd",  "pool": "marmot-hdd" },
        { "storageClass": "ssd",  "pool": "marmot-ssd" },
        { "storageClass": "nvme", "pool": "marmot-nvme" }
    ]
}
```

`ceph_pool_by_class` は配列形式で指定します。`storageClass` と pool の対応が未設定の場合、Ceph Volume の作成は失敗します。

**Volume の作成**

```yaml
# volume-ceph.yaml
apiVersion: v1
kind: Volume
metadata:
    name: data-ceph-01
spec:
    kind: data
    type: ceph
    size: 20
    storageClass: ssd
```

```console
$ mactl create -f volume-ceph.yaml     # 作成
$ mactl get volume                     # 確認
$ mactl delete volume data-ceph-01     # 削除
```

---

## 次のステップ

| やりたいこと | リンク |
|---|---|
| 専用サーバーを用意せず、手元の仮想マシン上でまず評価したい | [仮想マシンへのインストール手順](docs/HOWTO-install-nested-vm.md) |
| まず手を動かして学びたい（30分コース / 2時間コース） | [Marmot Tutorial](https://github.com/takara9/marmot-manifests/blob/main/TUTORIAL.md) |
| 実用的なマニフェストを眺めて真似したい | [Marmot マニフェスト集](https://github.com/takara9/marmot-manifests) |
| コマンド・サブコマンド・オプションを調べたい | [Command Reference](https://github.com/takara9/marmot-manifests/blob/main/COMMAND_REFERENCE.md) |
| クラスタ構成で運用したい | [marmotd クラスタ構成](docs/HOWTO-install-marmot-cluster.md) / [maadm cluster の使い方](docs/HOWTO-marmot-cluster.md) |
| Kubernetes（MKE）の設計を知りたい | [MKE 設計メモ](docs/MEMO-marmot-kubernetes-engine.md) |
| 質問・相談・アイデアを共有したい | [GitHub Discussions](https://github.com/takara9/marmot/discussions) |

## プロジェクトの状況

- バージョンは **v0.x（開発中）** です。機能追加と改善を継続しています。
- ホスト OS は現在 **Ubuntu 24.04** に対応しています。
- `maadm` は改修中のため、使用は推奨しません。

不具合の報告や機能要望は [Issues](https://github.com/takara9/marmot/issues) へお寄せください。

## 主な利用技術

Marmot は、実績ある OSS の組み合わせで構成されています。

| 技術 | 用途 |
|---|---|
| [KVM / QEMU](https://www.linux-kvm.org/) | 仮想化 |
| [libvirt](https://libvirt.org/) | VM ライフサイクル管理 |
| [OVN](https://www.ovn.org/) / [Open vSwitch](https://www.openvswitch.org/) | 仮想ネットワークの制御プレーン / データプレーン |
| [Geneve](https://www.redhat.com/ja/blog/what-geneve) | クラスタ構成時のオーバーレイ・ネットワーク |
| [etcd](https://etcd.io/) | 分散 KV ストア（クラスター状態管理） |
| [LVM](https://sourceware.org/lvm2/) | 論理ボリューム管理 |
| [open-iscsi / targetcli](https://github.com/open-iscsi/open-iscsi) | iSCSI ネットワークブロックストレージ |
| [Ceph](https://ceph.io/) | RBD による分散ブロックストレージ |
| [OpenTelemetry](https://opentelemetry.io/ja/) | メトリクス公開・ログ送信による可観測性 |
| [OpenVPN](https://openvpn.net/) | プライベートネットワークへのセキュアな接続 |
| [Ansible](https://docs.ansible.com/) | `mactl` と連携した、起動後の仮想サーバーのセットアップ |
| [Go](https://go.dev/) | Marmot の実装言語 |

## 貢献

貢献を歓迎します。ガイドラインは [CONTRIBUTING.md](CONTRIBUTING.md) を参照してください。
Star ⭐ やフィードバックも、開発の大きな励みになります。

## ライセンス

GNU General Public License v3.0 — 詳細は [LICENSE](LICENSE) を参照してください。

## 開発者について

Marmot は、30年以上にわたりエンタープライズシステム、仮想化基盤、クラウド技術に携わってきたインフラエンジニアが開発しています。大規模システムの構築・運用を経験した後、クラウド基盤を利用した開発とテクニカルセールスに従事する中で、Kubernetes とコンテナが画期的である反面、導入や運用が複雑化し、多くの利用者にとって扱いにくくなっていると感じてきました。Marmot は、その課題に対する一つの答えとして生まれました。

> **「プライベートクラウドをもっとシンプルに。」**

メンテナー： [takara9](https://github.com/takara9)