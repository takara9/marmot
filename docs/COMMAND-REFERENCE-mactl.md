# mactl コマンドリファレンス

このドキュメントは、mactl で利用できる主要コマンドを用途別に整理したリファレンスです。

## 共通オプション

- --api: API Endpoint URL または設定ファイルパスを指定
- -o, --output: 出力形式を指定 (text/json/yaml)
- -w, --watch: 変化があった時に表示を更新
- --watch-interval: watch の更新間隔(秒)

## 認証とセッション

- mactl login USER-ID
  - パスワードでログインし、アクセストークンを保存
  - 既存トークンがある場合は、新しいログイン成功後に旧セッションを logout
- mactl logout [USER-ID]
  - 現在セッションを logout
  - 現在トークンに一致するセッション API キーを削除
- mactl passwd
  - ログイン中ユーザーのパスワードを変更
- mactl role
  - 自分のユーザーIDとロールを表示
- mactl whoami
  - mactl role のエイリアス
- mactl role list
  - 組み込みロールの一覧を表示

## ユーザー管理

- mactl user add USER-ID
- mactl user delete USER-ID
- mactl user list
  - USER-ID / ENABLED / ROLE / AGE を表示
- mactl user lock USER-ID
- mactl user unlock USER-ID
- mactl user set-passwd USER-ID

ロール割り当て:

- mactl user add-role USER-ID ROLE-NAME
- mactl user del-role USER-ID ROLE-NAME
- mactl user list-role USER-ID

API キー:

- mactl user generate-apikey
- mactl user list-apikey
- mactl user delete-apikey API-KEY-ID

セッション一覧:

- mactl user session
  - Administrator: 全ユーザーの login セッションを表示
  - Administrator 以外: 自ユーザーの login セッションのみ表示

## エンドポイント管理

- mactl ep list
- mactl ep add <URL>
- mactl ep set <番号>
- mactl ep delete <番号>

## サーバー操作

- mactl server create
- mactl server list
- mactl server detail [server-id]
- mactl server update [server-id]
- mactl server delete [server-id...]
- mactl server start [server-id...]
- mactl server stop [server-id...]
- mactl server createimage server-id image-name

## ネットワーク操作

- mactl network create
- mactl network list
- mactl network detail [network id]
- mactl network delete [network-id...]
- mactl network ipn
- mactl network ipn-by-vn [network id]
- mactl network ips [ip network id]

## ボリューム操作

- mactl volume create -f FILE.yaml
- mactl volume list
- mactl volume detail [volume id]
- mactl volume delete [volume id]
- mactl volume rename [volume id] [new name]

## イメージ操作

- mactl image create -f FILE.yaml
- mactl image list
- mactl image detail [image-id]
- mactl image update [image-id]
- mactl image delete [image-id...]
- mactl image import [filename.tgz]
- mactl image export [image-name]

## クラスタ状態

- mactl status
- mactl cluster
  - CLUSTER-ID（`ID:`）とクラスタメンバーを表示
  - `LEADER` 列にスケジューラーリーダーのノードを `*` で表示（etcd の選挙で選ばれたノード）
  - `STATE` 列にノードの判定結果（`ACTIVE` / `SUSPECT` / `DOWN`）を表示。クラスタコントローラー（スケジューラーリーダーで動作）が、ハートビートの新しさから判定する。`SUSPECT` は30秒、`DOWN` は90秒を超えて更新がない場合。未判定の場合、または最終判定時刻（`JUDGED`）が30秒より古い場合（クラスタコントローラーが動いていない可能性がある）は `N/A`。`-o json` / `-o yaml` の `healthState` は、`Active` / `Suspect` / `Down`
  - `CORDON` 列に、新規サーバーの配置対象から外れているノードの設定者を表示。`controller` はクラスタコントローラーによる自動 cordon（ノードの復帰時に自動で解除）、`operator` は `maadm cluster leave` などの運用者の操作。配置対象のノードは `-`、設定者が不明な場合は `N/A`
  - `JUDGED` 列に、最後に判定してからの経過時間を表示。未判定の場合は `N/A`
  - `Down` のノードに割り当てられたサーバー（RUNNING / STARTING / STOPPING）は `UNKNOWN` になる。VM は動作を続けている可能性があり、別ノードでの起動は二重起動（Split Brain）の危険がある。`UNKNOWN` のサーバーの起動・停止・削除は、API が HTTP 409 で拒否する（割当ノードがクラスタから取り除かれている場合の削除を除く）。ノードの復帰後は、自動で実際の状態に戻る
  - `Down` のノードに割り当てられたボリュームのうち、実体がノードのローカルにあるもの（`qcow2`、`lvm`）の `AVAILABLE` は、`UNKNOWN` になる（`ceph` は対象外）。`UNKNOWN` のボリュームの更新・削除は、API が HTTP 409 で拒否する（割当ノードがクラスタから取り除かれている場合の削除を除く）。ノードの復帰後は、実体を確認して、`AVAILABLE`（実体あり）または `UNAVAILABLE`（実体なし）に戻る
  - `Down` のノードに割り当てられたフォロワーのイメージ（同期で作られたもの。ヘッドは対象外）の `AVAILABLE` は、`UNKNOWN` になる。`UNKNOWN` のイメージの更新・削除は、API が HTTP 409 で拒否する。イメージの削除は、同じ名前の全イメージが対象のため、`UNKNOWN` のイメージが1つでもあると、削除全体が拒否される（割当ノードがクラスタから取り除かれている場合を除く）。ノードの復帰後は、実体を確認して、`AVAILABLE`（実体あり）または `DELETED`（実体なし）に戻る
  - `Down` のノードに割り当てられたネットワークのうち、フォロワー（同期で作られたもの）と、他のノードにフォロワーを持たないヘッド（ノード専用の `host-bridge` など）の `ACTIVE` は、`UNKNOWN` になる（フォロワーを持つヘッドは対象外）。`UNKNOWN` のネットワークの更新・削除は、API が HTTP 409 で拒否する（割当ノードがクラスタから取り除かれている場合の削除を除く）。ノードの復帰後は、libvirt の定義とオーバーレイを照合して、成功すれば `ACTIVE`、失敗すれば `ERROR`（その後は、既存の自動復旧）に戻る
  - NLB（ネットワークロードバランサー）の状態にも `UNKNOWN` がある。ALB と同じ方針で、`ACTIVE` と `DEGRADED` が `UNKNOWN` になり、復帰すると、いったん `ACTIVE` に戻る。復帰と、`UNKNOWN` の更新・削除の拒否（HTTP 409）は、ゲートウェイと同じ
  - ALB（アプリケーションロードバランサー）の状態にも `UNKNOWN` がある。ゲートウェイと同じ方針だが、`ACTIVE` に加えて `DEGRADED` も、`UNKNOWN` になる。復帰すると、いったん `ACTIVE` に戻り、既存の照合が、`DEGRADED` などの状態を、改めて判断する。復帰と、`UNKNOWN` の更新・削除の拒否（HTTP 409）は、ゲートウェイと同じ
  - VPN ゲートウェイの状態にも `UNKNOWN` がある。ゲートウェイと同じ方針で、所有ノードが `Down` の場合は、クラスタコントローラーが `ACTIVE` を `UNKNOWN` にし、所有ノードが稼働中で、バックエンドのサーバーが `UNKNOWN` の場合は、所有ノードのコントローラーが `UNKNOWN` にする。復帰と、`UNKNOWN` の更新・削除の拒否（HTTP 409）も、ゲートウェイと同じ
  - ゲートウェイ（`mactl get gateway`）の状態にも `UNKNOWN` がある。所有ノード（`metadata.nodeName`。API を受け付けたノードで、コントローラーを動かすノード）が `Down` の場合は、ゲートウェイコントローラーが動かないため、クラスタコントローラーが、`ACTIVE` を `UNKNOWN` にする。所有ノードが稼働中で、バックエンドのサーバーが `UNKNOWN`（サーバーのノードが `Down`）の場合は、所有ノードのコントローラーが、`ACTIVE` を `UNKNOWN` にする。所有ノードが `ACTIVE` で、バックエンドのサーバーが `UNKNOWN` でなくなると、`ACTIVE` に戻り、その後の状態（`CONFIGURING`、`FAILED` など）は、既存の照合が判断する。`UNKNOWN` のゲートウェイの更新・削除は、API が HTTP 409 で拒否する（所有ノードがクラスタから取り除かれている場合の削除を除く）
  - クラスタが有効でない場合（`maadm cluster init` 未実行）はエラー
  - `-o json` / `-o yaml` 指定時は、メンバーの一覧だけを出力
  - クラスタの構成は `maadm cluster init` / `join` / `leave` で行う（[HOWTO-install-marmot-cluster.md](HOWTO-install-marmot-cluster.md) を参照）

## 汎用操作

- mactl get [RESOURCE [NAME]]
  - `mactl get all [-l key=value]` で server / network / volume / image / gateway / vpngateway / alb / nlb / mke を種別ごとの表で一覧表示（text 出力のみ。該当なしの種別は省略）
  - `mactl get cpu-model`（`cpumodel` も可）で、各ノードの CPU モデルを `MODEL` / `NODE` で一覧表示。`-o wide` で `MAX(MHz)` / `MIN(MHz)` / `BOGOMIPS` も表示（`-o json` / `-o yaml` 対応）。値は marmotd が起動後に `/proc/cpuinfo` と cpufreq から取得し、etcd のホストステータスに保存する。取得できない項目は `-`
  - Server マニフェストの `spec.cpuModel` に CPU モデル名（大文字小文字を無視した完全一致）を指定すると、一致するノードだけに配置する。一致するアクティブなノードが無い間、サーバーは PENDING のまま待機する。`metadata.nodeName` も指定した場合に、そのノードのモデルが一致しないと ERROR になる。`mactl apply` で既存サーバーの `spec.cpuModel` を変更しても、変更は無視される（警告を表示）
  - `mactl get storageclass`（短縮形 `sc`）で、有効なストレージクラスを `NAME` / `TYPE` / `VOLUME-GROUP` / `POOL` で一覧表示（`-o json` / `-o yaml` 対応）。LVM のクラスは `storage_classes_enabled` が `true` のとき（`VOLUME-GROUP` を表示）、Ceph のクラスは `ceph_enabled` が `true` のとき（`ceph_pool_by_class` のプールを `POOL` に表示）だけ含まれる。該当しない列は `-`
- mactl describe RESOURCE NAME
- mactl create [RESOURCE]
- mactl apply [RESOURCE]
- mactl del [RESOURCE NAME]
  - 例: `mactl delete server biz,rest1,rest2,rest3,db`
  - `server`/`srv` 指定時は NAME をカンマ区切りで複数指定可能
- mactl console [--graphical|-g] SERVER-NAME
  - 既定ではシリアルコンソールに接続
  - `--graphical` / `-g` 指定時は接続せず、グラフィカルコンソール（SPICE）の接続情報を表示（`remote-viewer spice://HOST:PORT`）
- mactl [mactlのフラグ] ssh [USER@]SERVER-NAME -- [SSH引数...]
  - Marmot が管理する SERVER-NAME の host-bridge IP を解決し、USER@IP で ssh 接続
  - USER を省略した場合は、サーバーの `spec.auth.user`（無ければ `spec.auth.users` の先頭）のユーザーで接続。`-l` / `-o User=` を指定した場合、または `spec.auth` にユーザーが無い場合は、ユーザーを補わない
  - USER を指定した場合は、そのユーザーを使用
  - host-bridge 未接続、または host-bridge address 未設定の場合はエラー
- mactl version

## 運用メモ

- 認証情報はホームディレクトリ配下のトークンファイルに保存されます。
- 認証エラー時は、まず mactl logout の実行後に再度 mactl login を実施してください。
- user session は login セッションのみ対象で、生成 API キーは対象外です。
