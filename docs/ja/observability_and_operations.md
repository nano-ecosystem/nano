---
title: オブザーバビリティと運用
description: "Metrics フック、/healthz・/readyz・/stats プローブ、Kubernetes マニフェスト、グレースフルシャットダウン、コンテナ化 E2E テストによる Nano の本番運用。"
group: production
order: 30
---

# オブザーバビリティと運用

デプロイの確認にはプローブだけでなく実際のリクエストも使います。Go 1.26 以上、Make、Docker、Compose v2 を用意し、新しく取得した Nano リポジトリのルートで以下の[クラスタ例](https://github.com/nano-ecosystem/nano/tree/v0.12.0/examples/cluster)のスモークテストを実行します。Seed、Edge、チャット用 Domain を起動し、通信を確認してからテスト環境を削除します。必要なポートが空いている隔離環境を使ってください。

```bash
make e2e-examples-cluster
```

| 状態 | 機能と参照先 |
| --- | --- |
| 組み込み | [クライアント TLS](./transports_and_security.md) · [Seed / Edge / Domain](./clustering.md) · [`/readyz`](./configuration_reference.md) |
| 公開済みの関連製品 | [Go SDK v0.1.0](https://github.com/nano-ecosystem/nano-client-go/releases/tag/v0.1.0) |
| 要アダプター | [外部レジストリ (`cluster.Discovery`)](./clustering.md) |
| 検証済みの例 | [OpenKruise 1.9.3](https://github.com/openkruise/kruise/releases/tag/v1.9.3) · [#275](https://github.com/nano-ecosystem/nano/issues/275) |
| 計画中 | [KCP / QUIC](https://github.com/nano-ecosystem/nano/issues/280) |

**[プレビュー：独自のストアを使う Seed の高可用性](./clustering.md)** — プレビュー：mTLS と Seed 用アダプターが必要です。 Edge または Domain の `/stats` の `seed` でリーダー、任期、リビジョン、各ノードの役割と鮮度を確認します。リーダー未確認時は `stale: true` となり、leader は省略され、`/readyz` は 503 を返します。新規クライアントは拒否し、既存の直接ルートは保持します。ゲーム状態は複製されません。別クラスターに移行して接続を排出し、ロールバック時は隔離した旧構成に戻します。 [#277](https://github.com/nano-ecosystem/nano/issues/277)

最新の状態で任期とリビジョンが同じノード間でのみ `seed.membershipDigest` を比較します。値が異なればメンバー一覧が一致していません。HA モードでは Domain がセッションのミラーを初めて作成するときに mTLS で接続元の Edge に直接登録します。追加の RPC はメッセージごとではなくミラーごとに 1 回です。切断時の処理は中継する Domain の稼働に依存しませんが、Edge から利用したすべての Domain に接続できる必要があります。

### フェイルオーバーの確認

[CLI プロジェクト](./cli.md)で別の端末を開き、Seed だけでなく Edge から確認します。以下はフィールドの抜粋例です。診断ポートを外部に公開しないでください。

```sh
nano stats --json | jq '.nodes[] | {node, status, seed}'
curl -fsS http://127.0.0.1:28081/stats | jq '.seed | {leader, epoch, revision, stale}'
```

```json
{"leader":"seed-b","epoch":1,"revision":2,"stale":false}
```

生存確認には `/healthz` を使います。待機系の `/readyz` は正常でも 503 です。`expected one mTLS leader` なら CA、アドレス、スキーマ、権限、書き込み先の遅延（ストア呼び出しごとに 750 ミリ秒）を、`Room routes did not converge` なら最新のスナップショットと双方向 RPC を確認します。タイムアウトは書き込み失敗の証明ではありません。無条件の再送や状態の巻き戻しは避け、元のストアを復旧します。

隔離した Nano のチェックアウトで `make chaos-smoke` を実行すると、制御可能なストアでリーダー停止、定足数喪失、旧リーダーの書き込み、復旧を試せます。Docker と OpenSSL のある一時的な Linux 環境では `bash .github/coverage/seed.sh` で実際の 4 種のエンジンと生成アプリも検証できます。別のローカル実験では、各エンジンでリーダーを停止してから両ノードが新しい任期を確認するまで 5.91–7.84 秒で、前後のリクエストとプッシュも成功しました。試験目標は 8 秒以内の検知、障害または定足数回復から 12 秒以内の選出、選出から 10 秒以内の収束です。SLA やデータベース複製の検証ではありません。

更新時は ID、CA、名前空間を新しくして別クラスターを構築します。参加、リクエスト、プッシュを確認後に流入先を切り替え、旧セッションを排出します。戻す場合は新規受付を止め、隔離した旧環境に切り替えます。旧ノードとの混在や稼働中のストア変更は避けてください。[設計記事は v0.14 で公開予定](https://github.com/nano-ecosystem/nano/issues/337)。

ノード間 gRPC は既定で平文です。**すべての** Seed、Edge、Domain で `WithClusterMTLS` を指定すると、サービス検出先、逆方向のプッシュ、ノード間呼び出しに TLS 1.3 の相互認証を適用します。`WithTLS` はクライアント入口専用です。`WithGRPCOptions` とは併用できません。

`/stats` の `clusterMTLS: true` と実際の要求・プッシュを確認します。平文との混在はできません。移行時は別に構築した安全なクラスタを検証し、旧クラスタを排出して切り替えます。復旧時は接続先を戻します。更新時は新旧両方のルートを配布し、リーフを交換してから旧ルートを削除します。各段階で再起動し、再接続します。

## ヘルス・レディネス・ランタイム統計（`WithHealthAddr`）

`nano.WithHealthAddr(":18080")` を指定すると、Nano 組み込みの HTTP 診断サーバーが有効になります。

| エンドポイント | 用途 | レスポンス |
| --- | --- | --- |
| `GET /healthz` | Liveness プローブ | プロセス稼働中は常に `200 OK`（`{"status":"ok"}`）。 |
| `GET /readyz` | Readiness プローブ | 起動完了後は `200 OK`（`{"status":"ready"}`）。`Node.Shutdown()` 開始と同時に `503 Service Unavailable`（`{"status":"not_ready"}`）へ切り替わります。 |
| `GET /stats` | リアルタイム JSON スナップショット | ダッシュボード、アラート、リーク検証用のシリアライズ済み `cluster.StatsSnapshot`。 |

`/stats` レスポンス例：

```json
{
  "serviceAddr": "edge-1:24561",
  "label": "edge-1",
  "role": "edge",
  "ready": true,
  "connections": 1420,
  "activeSessions": 1420,
  "schedulerQueueDepth": 0,
  "localServices": ["edge"],
  "remoteServices": ["chat", "room"],
  "clusterMembers": 5
}
```

[`nano stats`](./cli.md)（`nano stats --watch 2s` または `nano stats --json`）を使うと、`nano.yaml` トポロジー内のすべてのノードの `/healthz`・`/readyz`・`/stats` をまとめてポーリングできます。

## メトリクス連携（`WithMetrics`）

`nano.WithMetrics(&cluster.MetricsHooks{...})` を設定すると、Nano 本体にサードパーティ依存を追加することなく、Prometheus、OpenTelemetry、StatsD などへカウンターやレイテンシヒストグラムをエクスポートできます。

```go
nano.WithMetrics(&cluster.MetricsHooks{
	ConnectionOpened: func() { activeConnsGauge.Inc() },
	ConnectionClosed: func() { activeConnsGauge.Dec() },
	HandlerCompleted: func(route string, d time.Duration, err error) {
		status := "ok"
		if err != nil {
			status = "error"
		}
		handlerLatency.WithLabelValues(route, status).Observe(d.Seconds())
	},
	RPCCallCompleted: func(route string, d time.Duration, err error) {
		rpcLatency.WithLabelValues(route).Observe(d.Seconds())
	},
})
```

また、グローバルスケジューラーのバックプレッシャーは `scheduler.QueueLen()` で、現在の接続数は `session.Connections.Count()` でいつでも取得できます。再利用可能な Prometheus や OpenTelemetry のエクスポータープラグインは [Nano Ecosystem](https://github.com/nano-ecosystem) 組織で提供されます。

## グレースフルシャットダウンのシーケンス

Nano プロセスが `SIGINT`、`SIGQUIT`、`SIGTERM` を受信したとき（または `nano.Shutdown()` が呼び出されたとき）、`Node.Shutdown()` は以下の決定論的な終了シーケンスを実行します。

1. `ready = false` に設定し、`/readyz` が即座に `503 Service Unavailable` を返すようにして、ロードバランサーからの新規トラフィック流入を止めます。
2. 各コンポーネントの `BeforeShutdown()` および `Shutdown()` フックを登録の逆順で実行します。
3. クラスターのハートビート goroutine を停止します。
4. Edge／Unified ノードでは、アクティブなクライアントセッションをドレインし、経由済みのすべての Domain ノードへ `SessionClosed` を配信（同一レーンでの `component.SessionCloser` クリーンアップを発火）したうえでクライアント接続を閉じます。
5. Seed ノード（または外部の `cluster.Discovery`）から自ノードの登録を解除します。
6. アウトバウンド gRPC 接続プール、クライアントリスナー、HTTP ヘルスサーバーをクローズし、`grpc.Server.GracefulStop()` を呼び出し、`scheduler.Close()` と併せて各コンポーネントのスケジューラーレーンをドレインします。

## Operator で 2 つのデモをデプロイする

使い捨ての Linux amd64 ホストでクリーンなチェックアウトを用意し、Docker、Go 1.26 以降、C コンパイラー、Bash、curl、Git、jq、tar、sha256sum、OpenSSL 3 以降を使用します。これは外部コントローラーで、Nano 独自の CRD ではありません。CLI は `nano.yaml` を、Kubernetes は以下の Service と CloneSet マニフェストを読みます。通常の Deployment は Operator ではありません。

[OpenKruise 1.9.3](https://github.com/openkruise/kruise/releases/tag/v1.9.3) · [Chart 1.9.3](https://github.com/openkruise/charts/releases/tag/kruise-1.9.3) · `apps.kruise.io/v1alpha1` / `CloneSet` · kind 0.33.0 · Kubernetes 1.35.8 · Helm 3.22.2

```bash
(
  set -e
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  git clone https://github.com/nano-ecosystem/nano.git "$work/nano"
  cd "$work/nano"
  git checkout --detach 6aab2b0d524b461e4667b0c8133d4e5e28d95c19
  bash examples/operator/tools.sh "$work/bin"
  PATH="$work/bin:$PATH" bash examples/operator/smoke.sh
)
```

スクリプトはツールを検証し、現在のコミットから 2 つのバイナリをビルドして、固有のタグを付けたイメージを新しい kind クラスターに読み込みます。固定した Chart、CRD、Webhook とクラスター全体の RBAC はこの環境だけに導入し、Kruise デーモンは無効にします。`nano-demo` の Pod にはリソース上限を設け、API トークンはマウントしません。各ロールが専用の一時 Secret を使ってノード間 mTLS を行います。クライアントとプローブのポートは対象外です。ループバックでのみ転送してください。

| [YAML](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator) | Service | HTTP |
| --- | --- | --- |
| [WebSocket](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/lobby.yaml) | `lobby:3250/nano` | `:3250/web/` |
| [Seed](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/seed.yaml) | `seed:34567` | `:18080/readyz` · `:12345/web/` |
| [Domain](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/domain.yaml) | `domain:34580` | `:18082/readyz` |
| [Edge](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/edge.yaml) | `edge:34570` · TCP/WS `:24590` · ID 2 | `:18081/readyz` |

サーバーの厳密な検証後、各 CloneSet が最新の世代を認識し、更新したレプリカが準備完了になるまで待ちます。`replicas: invalid` は拒否される必要があります。イベントと `/stats` で `clusterMTLS`、3 メンバー、Edge のリモートサービスを確認します。WebSocket クライアント 2 台で参加と配信を確認後、切断して単体版の Pod を置き換えます。UID の変更を確認して再試行します。クラスターでは TCP と WebSocket でログイン、プッシュ、残高、セッションの解放を検証します。

反映が進まない場合は、コントローラーのデプロイ状況、イメージタグ、Secret のマウント、証明書 SAN と DNS 名の一致を確認してください。ReCreate では中断が発生し、ルームやセッションは復元されません。終了には 30 秒の猶予を設けます。終了時は作成したクラスター、一時ファイル、固有タグのイメージのみ削除します。単体チャットのプローブは `/web/` です。Tadpole とカスタムルーティングはローカル用で Operator マニフェストはありません。

[Dockerfile](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/Dockerfile) · [Secrets](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/certs.sh) · [CI](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/smoke.sh) · [Compose](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/cluster)

## Kubernetes デプロイメント例

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: nano-edge
spec:
  replicas: 2
  selector:
    matchLabels:
      app: nano-edge
  template:
    metadata:
      labels:
        app: nano-edge
    spec:
      terminationGracePeriodSeconds: 30
      containers:
        - name: edge
          image: ghcr.io/your-org/nano-game:latest
          args:
            - --role=edge
            - --seed=nano-seed:24560
            - --client-addr=:24590
            - --health-addr=:28081
          ports:
            - name: client
              containerPort: 24590
            - name: health
              containerPort: 28081
          livenessProbe:
            httpGet:
              path: /healthz
              port: health
            initialDelaySeconds: 5
            periodSeconds: 10
          readinessProbe:
            httpGet:
              path: /readyz
              port: health
            initialDelaySeconds: 2
            periodSeconds: 5
```

## コンテナ化 E2E・カオス・並行テスト

Nano には、5 つの Docker Compose トポロジーと 4 つの並列 GitHub Actions ワークフローを備えた完全なコンテナ化エンドツーエンドテストフレームワーク（[`tests/e2e`](../../tests/e2e/README.md)）が同梱されています。

```bash
# Unified TCP、TLS 1.2+、IPFilter、MaxConnections、HandshakeTimeout、SingleSession、Hybrid TCP+WS
make e2e-unified-tcp-tls
make e2e-unified-hybrid

# マルチノードクラスタールーティング、Session.Sync、Session.Call、クロスエッジ一括プッシュ、KeyedQueue
make e2e-cluster-minimal
make e2e-cluster-sharded
make e2e-examples-cluster

# 実コンテナ障害注入（docker kill、Seed 再起動、Edge SIGTERM）および 48 クライアント負荷・リーク検証
make e2e-chaos
make e2e-stress
```
