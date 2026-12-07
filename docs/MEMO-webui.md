# Marmot WebUI 設計メモ

> **ステータス: 検討中（ドラフト）**
> 本メモの「未決定事項」は、いずれも**まだ決定していない**。決定済みの内容は「前提」と「現行APIの調査結果」のみである。
> 「実装方針案」は検討用の叩き台であり、確定事項ではない。

## 目的
- Marmot のユーザーが、YAML を書かずに、Web 操作で仮想ネットワークと仮想マシンの起動、停止、変更、削除をできるようにする。

## 前提（決定済み）
- 現行の REST API（`api/marmot-api-v1.yaml`）を利用する。
- JavaScript をベースとする REST API の Web クライアントとして実現する。

## スコープ外（現時点）
- 監視ダッシュボード。Grafana を利用する方針が [MEMO-observability.md](MEMO-observability.md) にある。
- ブラウザ内コンソール。noVNC / spice-html5 は [MEMO-windows-vm-support.md](MEMO-windows-vm-support.md) で不採用が決定している。

## 現行APIの調査結果

### 利用できるもの
| 区分 | 内容 |
|---|---|
| 認証 | `/auth/login`、`/auth/logout`、`/auth/me`、Bearer(JWT) 認証 |
| 認可 | RBAC、`/authz/check`。ロールは Administrator / Network-Administrator / Compute-Operator / Viewer（[MEMO-mactl-authenticvation.md](MEMO-mactl-authenticvation.md)） |
| サーバー | `/server`（作成、一覧）、`/server/{id}`（参照、更新、削除）、`/server/{id}/start`、`/server/{id}/stop` |
| ネットワーク | `/network`、`/network/{id}`、`/ipnetwork`、`/ipnetwork/{id}/addresses` |
| その他 | `/volume`、`/image`、`/storage-class`、`/gateway`、`/marmot/status`、`/marmot/cluster` |
| 仕様 | OpenAPI 定義があり、JS/TS 用クライアントと型を自動生成できる |

### 不足、または要確認のもの
| 項目 | 現状 |
|---|---|
| CORS | marmotd に CORS 用のミドルウェアは見当たらない |
| TLS | 既定は HTTP（`0.0.0.0:8750`）。`tls_cert_file` と `tls_key_file` を設定した場合のみ HTTPS |
| トークン更新 | ログイン応答に `expiresIn` と `refreshToken` の項目はあるが、更新用エンドポイントが無い |
| 状態通知 | プッシュ通知（SSE / WebSocket）は無い。`status.statusCode` の状態遷移をポーリングで確認する必要がある |
| 変更時の検証 | 予約NIC `mgmt` の扱い、省略した既存NICの拒否、NIC最大6枚などの検証は `mactl` 側にある。サーバー側にあるか未確認 |
| コンソール | `/server/{id}/console` はテキストストリーム、`/console/graphical` は SPICE 接続情報のみ。ブラウザ向けのプロキシは無い |

## 実装方針案（未確定・叩き台）

### 構成
1. **同一オリジン構成案**
   - nginx などで静的ファイルと `/` 配下の API を束ねる。
   - marmotd の変更が不要で、CORS を考慮しなくてよい。
2. **別オリジン構成案**
   - marmotd に CORS 許可の設定を追加する。
   - 許可オリジンは `marmotd.json` で設定する。

### クライアント
- OpenAPI 定義から型付きクライアントを生成する。
- フォーム入力から `Server` / `Network` の JSON を組み立てる。
- 選択肢（OS イメージ、ネットワーク、ストレージクラス）は API から取得する。
- 一覧画面は定期ポーリングで更新し、`ERROR` 時は `status.message` を表示する。
- `/auth/me` のロールに応じてボタンの表示を切り替える。最終的な認可判断はサーバーの RBAC に任せる。
- 削除は確認ダイアログを入れる。

### 段階導入案
1. ログインと一覧表示のみ（Server / Network）
2. 起動、停止
3. 作成、変更、削除
4. Volume、Image など対象の拡大

## 未決定事項

| # | 項目 | 選択肢 | 状態 |
|---|---|---|---|
| 1 | UIの配信方法 | marmotd 同梱 / nginx など別プロセス / 別ホスト | **未決定** |
| 2 | CORS 対応 | 同一オリジンで回避 / marmotd に CORS 設定を追加 | **未決定** |
| 3 | TLS の扱い | WebUI 利用時は HTTPS を必須にするか。証明書の配布方法 | **未決定** |
| 4 | トークンの失効 | 失効時に再ログイン / リフレッシュ API を追加 | **未決定** |
| 5 | トークンの保管場所 | メモリのみ / sessionStorage / localStorage / Cookie | **未決定** |
| 6 | 対象リソースの範囲 | 初期は Server / Network / Volume のみか。Gateway、LB、MKE を含めるか | **未決定** |
| 7 | 変更時の検証の置き場所 | UI に重複実装 / サーバー API 側へ移す | **未決定** |
| 8 | 状態の追従方式 | ポーリングのみ / SSE または WebSocket を追加 | **未決定** |
| 9 | 初回ログイン時のパスワード変更、パスワード再設定の画面 | 含める / 含めない | **未決定** |
| 10 | フロントエンドのフレームワークとビルド環境 | 未選定 | **未決定** |
| 11 | パッケージ（deb）への同梱方法 | 未検討 | **未決定** |

## 次のステップ
1. 未決定事項に回答し、本メモを更新する。
2. 各決定事項が API 変更を伴う場合は、`api/marmot-api-v1.yaml` を先に変更してコード生成する（`api/marmot-api-v1.go` は直接編集しない）。
3. 「段階導入案」の 1 から着手する。
