# HA（高可用性）機能の追加に必要な事項

Marmot に HA 機能を追加するために必要な事項をまとめる。
内容は現状のコードとドキュメントの読み取りに基づく整理であり、設計の確定ではない。
関連する資料は [MEMO-scheduler.md](MEMO-scheduler.md)、[MEMO-etcd-scalability.md](MEMO-etcd-scalability.md)、[HOWTO-install-marmot-cluster.md](HOWTO-install-marmot-cluster.md)、[MARMOT-CONTROLLER-ISSUES.md](MARMOT-CONTROLLER-ISSUES.md) を参照。

## 1. 現状

- **スケジューラーのリーダー選出**: 実装済み。[leader_election.go](../pkg/marmotd/leader_election.go) が etcd の `concurrency.Election` を使い、リース TTL は 15 秒である。
- **ホストのハートビート**: 実装済み。host-controller が 10 秒周期で `HostStatus.LastUpdated` を更新する。
- **etcd**: 単一構成である。「etcd クラスタ構成には対応していません」と [HOWTO-install-marmot-cluster.md](HOWTO-install-marmot-cluster.md) に明記されている。
- **ノード障害時の VM**: 割り当て済みの VM を別ノードへ移す仕組みはない（フェイルオーバーなし）。
- **フェンシング**: リーダーの古い操作を拒否するフェンシングトークンはない。

## 2. HA に必要な事項

### 2.1 制御プレーン（最優先）

1. **etcd の 3 台以上のクラスタ化**。全ノードの `marmotd` が 1 台の etcd を共有しており、ここが単一障害点になっている。
   - `maadm cluster init/join` を、メンバーの追加・削除とクォーラム管理に対応させる。
   - `etcd_url` を複数エンドポイントにできるようにする（[marmotd.json](../config-sample/marmotd.json) の設定と、[db-etcd.go](../pkg/db/db-etcd.go) のクライアント生成）。
   - etcd のバックアップと復旧手順を整備する。
2. **OVN central の冗長化**。[db-ovn-central.go](../pkg/db/db-ovn-central.go) は「明示的に変更されない限り同じノードを指し続ける」設計で、単一ノードである。
   - OVN の NB/SB DB を RAFT クラスタ化するか、central を別ノードへ移す手順と自動化が必要である。
3. **API 層の冗長化**。クライアント（`~/.marmot`）に複数エンドポイントの指定とリトライを持たせるか、前段に VIP や LB を置く。
4. **コントローラーのリーダーゲート**。リーダー判定を使っているのは scheduler と network などの一部だけである。
   - 他のコントローラーが全ノードで重複実行されても安全かを、コントローラーごとに確認する。対象は gateway、LB、MKE、vpn-gateway、image など。
   - 重複実行が危険なものは、リーダーのみ実行にするか、リソース単位のロックを入れる。
5. **フェンシングトークン**。旧リーダーによる古い操作を拒否するため、etcd の election revision を書き込みに付ける。

### 2.2 ノード障害の検知とワークロードの復旧

6. **障害検知の定義**。ハートビート途絶のしきい値（10 秒周期に対する猶予）、ネットワーク分断との区別、検知結果のステータス化（Ready/NotReady 相当）が必要である。
7. **フェイルオーバーコントローラーの新設**。リーダーが動かし、NotReady ノード上の Server を別ノードで再起動する。
   - `nodeName` の再割り当てと、スケジューラーによる再配置を使う。
   - HA 対象かどうかを指定する属性を追加する。変更は `api/marmot-api-v1.yaml` に対して行い、コード生成する（`marmot-api-v1.go` は直接編集しない）。
   - 再起動の優先度、容量予約（N+1 の空き）、再起動ストームの抑制も必要である。
8. **スプリットブレインの防止（フェンス）**。障害ノード上の VM が実は動いている場合に備え、二重起動を避ける仕組みが必要である。
   - 例: libvirt の停止確認、IPMI/BMC による電源断、ストレージ側のロック（RBD の exclusive lock／blocklist）。
9. **メンテナンス機能**。既存の `SetHostUnschedulable` を拡張し、cordon と drain（ライブマイグレーションまたは再起動による退避）を用意する。

### 2.3 ストレージ

10. **共有ストレージ前提の整理**。ノードローカルの LVM／qcow2 では、ノードが落ちるとディスクも失われ、HA にできない。
    - Ceph RBD の利用を HA 対象の前提にする（`ceph_enabled` と、クラス→プールの対応は既存）。
    - その場合、`ResolveAndAssignServerNodeByStorage` によるノード固定を、共有ストレージのボリュームでは外す必要がある。
11. **OS イメージの扱い**。LVM テンプレートはノードごとに作られるため、別ノードでの起動時にテンプレートが無い場合のフォールバックが必要である。
12. **iSCSI ターゲット担当ノード**（`IsIscsiServer`）の障害時の引き継ぎ。

### 2.4 ネットワーク

13. **仮想ネットワークの担当ノード移動**。[db-virtual_network_rehome.go](../pkg/db/db-virtual_network_rehome.go) があるので、ノード障害時に自動で rehome する条件を整備する。
14. **ゲートウェイ／VPN／LB の冗長化**。現状は 1 VM 構成である。
    - Active/Standby と VIP の移動（keepalived 相当）を入れる。
    - public IP の再バインドも必要である。
15. **内部 DNS の冗長化**。各ノードの DNS サーバーは同じ etcd を参照するため、クライアントに複数のネームサーバーを配布する。

### 2.5 Kubernetes Engine（MKE）

16. **コントロールプレーンの多重化**。クラスタ専用 etcd、kube-apiserver、control plane はホスト上の systemd ユニットとして 1 台で動いている。
    - 複数ノードへ分散し、LB（`control_plane_bind_address`）を冗長化する。
    - クラスタ専用 etcd も 3 台構成にする。
17. **ワーカーノード VM** は、項目 7 の Server 用フェイルオーバーに乗せる。

### 2.6 運用・テスト・文書

18. **設定**: HA の有効化、障害検知しきい値、フェンス方式、再起動の上限などを `marmotd.json` に追加する。
19. **可観測性**: リーダー交代、フェイルオーバー実行、フェンス結果のイベントとメトリクスを Loki などに出す。
20. **テスト**: 障害注入テストが必要である（ノード停止、ネットワーク分断、etcd メンバー喪失、リーダー切替中の操作）。既存の Ginkgo テストに加え、複数ノード用の E2E が要る。
21. **ドキュメント・デプロイ**: `maadm` の HA 構成手順、アップグレード手順（ローリング）、容量設計の指針（[INSTALL-PLANNING-GUIDE.md](INSTALL-PLANNING-GUIDE.md) への追記）。

## 3. 段階分けの案

| 段階 | 内容 |
|---|---|
| 1 | etcd クラスタ化、API の複数エンドポイント、OVN central の冗長化（項目 1〜3） |
| 2 | コントローラーの重複実行の安全性確認、フェンシングトークン（項目 4〜5） |
| 3 | 障害検知、Ceph 前提の Server フェイルオーバー、フェンス（項目 6〜8、10） |
| 4 | ネットワーク系（GW/LB/VPN/DNS）の冗長化、MKE の多重化（項目 13〜17） |

1 段階を 1 変更セットに分け、項目 1（etcd クラスタ化）から始める。

## 4. API の VIP（mactl のアクセス先の維持）

複数ノードでクラスタを構成しても、VIP がなければ、mactl は接続先のノードが停止した時点でアクセス先を失う。
marmotd 自身で VIP を作ることは可能である。

### 4.1 実現性

- marmotd は root で動作する（[marmot.service](../cmd/marmotd/marmot.service) の `User=root`）。
- `vishvananda/netlink` が `go.mod` に既にある。
- 既存の [leader_election.go](../pkg/marmotd/leader_election.go) の仕組みを流用できる。ただし、スケジューラーとは別のキー（例: `/marmot/election/api-vip`）で選出する。

### 4.2 方式の比較

| 方式 | 概要 | 長所 | 短所 |
|---|---|---|---|
| 1. marmotd 内蔵（推奨） | 選挙に勝ったノードが `netlink.AddrAdd` で VIP を underlay インターフェースに付け、GARP（IPv6 は unsolicited NA）を送る。リーダー喪失時は直ちに `AddrDel` する | 外部依存がなく、Marmot のリーダー判定と整合する | 自前実装になる。フェイルオーバーは TTL 依存で遅い |
| 2. keepalived（VRRP）を同梱 | パッケージに keepalived を含め、VRRP で VIP を移動する | 実績があり、フェイルオーバーが速い | marmotd の健全性と VRRP の状態が別管理になる |
| 3. mactl の複数エンドポイント | `~/.marmot` の `Endpoints`（配列）を使い、接続に失敗したら生きているノードへ順に切り替える | VIP が不要で、VIP がない環境でも動く | 試行の実装が必要。接続のたびに遅延が生じうる |

方式 1 を段階 1 の範囲で実装し、補完として方式 3 を入れる。
`~/.marmot` は `Endpoints`（配列）と `Current`（アクティブな 1 件）を持つが（[endpoint-config.go](../pkg/config/endpoint-config.go)）、接続先は `Current` の 1 件だけである。現状は、接続失敗時に他のエンドポイントへ切り替える処理はない。

### 4.3 方式 1 の設計上の考慮点

- 設定は `marmotd.json` に追加する（例: `api_vip`、`api_vip_interface`、`api_vip_prefix`）。
- **etcd との依存関係**: 選出に etcd を使うため、etcd がクォーラムを失うと VIP の管理も止まる。リース喪失時に VIP を外すか維持するかを、安全側で決める。etcd クラスタ化（項目 1）が前提である。
- **スプリットブレイン**: リース TTL（15 秒）の間は旧リーダーが VIP を持ち続ける。旧リーダーは、セッション失効を検知した時点で自分から VIP を外す。
- **フェイルオーバー時間**: TTL 15 秒に GARP の反映時間が加わる。TTL を短くする場合は、etcd の負荷とフラップのリスクとのバランスで決める。
- **L2 の制約**: VIP は同一の L2 セグメント上でしか移動できない。ノードが別サブネットにまたがる構成では使えない（BGP など別の方式になる）。
- **TLS**: VIP でアクセスする場合、証明書の SAN に VIP を含める。`tls_cert_file`／`tls_key_file` を設定済みの環境では特に注意する。
- **既存の VIP との区別**: MKE の LB VIP（[api-kubernetes-engine-loadbalancer-vip.go](../pkg/marmotd/api-kubernetes-engine-loadbalancer-vip.go)）は、IPAM から払い出す Service 用の VIP であり、API 用の VIP とは別物である。名前や設定項目を混同しない。
- **DNS**: 内部 DNS に API 用の名前を持たせると、クライアントが IP を直接意識せずに済む。

## 5. 未決事項

- 共有ストレージを Ceph 前提にしてよいか。
- フェンスにどの手段（BMC／Ceph blocklist など）を使えるか。
- 想定するノード数。
- API の VIP を方式 1（marmotd 内蔵）で実装するか。ノードが同一の L2 セグメントにあるか。
- API VIP のリース喪失時（etcd のクォーラム喪失を含む）に、VIP を外すか維持するか。
