---
title: 可觀測性與維運
description: "透過 Metrics 掛鉤、/healthz /readyz /stats 探針、Kubernetes 部署清單、優雅關閉與容器化 E2E 測試，在正式環境穩健維運 Nano。"
group: production
order: 30
---

# 可觀測性與維運

檢查部署時，除了探針也要驗證實際請求。準備 Go 1.26 以上版本、Make、Docker 和 Compose v2，在全新簽出的 Nano 儲存庫根目錄執行下列[叢集範例](https://github.com/nano-ecosystem/nano/tree/v0.12.0/examples/cluster)冒煙測試。它會啟動 Seed、Edge 和聊天 Domain，驗證用戶端通訊後移除測試環境。請使用範例連接埠未被占用的隔離環境。

```bash
make e2e-examples-cluster
```

| 狀態 | 功能與依據 |
| --- | --- |
| 內建 | [用戶端 TLS](./transports_and_security.md) · [Seed / Edge / Domain](./clustering.md) · [`/readyz`](./configuration_reference.md) |
| 生態系已發布 | [Go SDK v0.1.0](https://github.com/nano-ecosystem/nano-client-go/releases/tag/v0.1.0) |
| 需要介接程式 | [外部登錄服務 (`cluster.Discovery`)](./clustering.md) |
| 已驗證範例 | [OpenKruise 1.9.3](https://github.com/openkruise/kruise/releases/tag/v1.9.3) · [#275](https://github.com/nano-ecosystem/nano/issues/275) |
| 規劃中 | [KCP / QUIC](https://github.com/nano-ecosystem/nano/issues/280) |

**[預覽：使用自有儲存實現 Seed 高可用性](./clustering.md)** — 預覽：需要 mTLS 與 Seed 儲存介接器。 在 Edge 或 Domain 的 `/stats` 中查看 `seed` 下的主節點、任期、修訂號、節點角色及資料時效。無法確認主節點時，`stale: true`，不回傳 leader 欄位，`/readyz` 回傳 503，拒絕新用戶端，保留既有的直接路由。遊戲狀態不會自動複寫。移轉時另建叢集並排空舊連線，回復時切回隔離的舊設定。 [#277](https://github.com/nano-ecosystem/nano/issues/277)

僅在節點狀態仍有效且任期和修訂號相同時，比較 `seed.membershipDigest`。值不同代表成員清單不一致。在 HA 模式下，Domain 初次建立工作階段鏡像時，透過 mTLS 直接向原始 Edge 登記。每個鏡像只多一次 RPC，不是每則訊息都要登記。用戶端中斷連線時，清理不再依賴中間 Domain 在線，但 Edge 必須能直連所有造訪過的 Domain。

### 驗證主節點切換

在 [CLI 專案](./cli.md)另開終端機，從 Edge 觀察，而非只看 Seed。下列欄位為範例，實際值會變動。請勿公開診斷連接埠。

```sh
nano stats --json | jq '.nodes[] | {node, status, seed}'
curl -fsS http://127.0.0.1:28081/stats | jq '.seed | {leader, epoch, revision, stale}'
```

```json
{"leader":"seed-b","epoch":1,"revision":2,"stale":false}
```

存活探針使用 `/healthz`，備援節點的 `/readyz` 回傳 503 屬正常現象。若出現 `expected one mTLS leader`，請檢查 CA、位址、資料表結構、權限及寫入端延遲（每次儲存呼叫限 750 毫秒）。若出現 `Room routes did not converge`，請比對最新快照並檢查雙向 RPC。逾時不代表寫入失敗，應恢復原仲裁儲存，不可盲目重送或倒回儲存狀態。

在隔離的 Nano 儲存庫執行 `make chaos-smoke`，以可控儲存演練停止主節點、失去仲裁、舊主寫入與恢復。在備有 Docker 與 OpenSSL 的暫用 Linux 主機上執行 `bash .github/coverage/seed.sh`，可驗證四種真實引擎及產生的應用程式。另一次本機實測中，分別終止四種後端的主 Seed，兩個業務節點均在 5.91–7.84 秒內觀察到新任期，切換前後的請求及推播都成功。測試目標為 8 秒內偵測、失去主節點或恢復仲裁後 12 秒內選主、選主後 10 秒內收斂。這並非 SLA，也未驗證資料庫複寫。

升級時請以新的 ID、CA 及命名空間另建完整叢集。驗證加入、請求及推播後再切換流量並排空舊連線。回復時停止新叢集接入，再切回隔離的舊叢集。請勿混用新舊節點或在線上變更儲存。[設計文章預計於 v0.14 發表](https://github.com/nano-ecosystem/nano/issues/337)。

節點間 gRPC 預設為明文。請在**所有** Seed、Edge、Domain 啟用 `WithClusterMTLS`，以雙向 TLS 1.3 保護服務探索回傳的節點、反向推播與跨節點呼叫。`WithTLS` 只保護用戶端入口。叢集 mTLS 不可與 `WithGRPCOptions` 混用。

確認 `/stats` 顯示 `clusterMTLS: true`，並驗證實際請求和推播。明文節點與 mTLS 節點無法混用。遷移時另建加密叢集，驗證後排空舊叢集再切換流量；復原時切回舊叢集。輪替時先部署新舊根憑證，再更換節點憑證，最後移除舊根。每個階段皆須重新啟動節點以重新載入憑證並連線。

## 健康檢查、就緒狀態與執行期統計（`WithHealthAddr`）

使用 `nano.WithHealthAddr(":18080")` 啟用 Nano 內建的 HTTP 診斷伺服器：

| 端點 | 用途 | 回應內容 |
| --- | --- | --- |
| `GET /healthz` | 存活探針（Liveness probe） | 行程執行期間一律回傳 `200 OK`（`{"status":"ok"}`）。 |
| `GET /readyz` | 就緒探針（Readiness probe） | 啟動完成後回傳 `200 OK`（`{"status":"ready"}`）；呼叫 `Node.Shutdown()` 時立即切換為 `503 Service Unavailable`（`{"status":"not_ready"}`）。 |
| `GET /stats` | 即時 JSON 快照 | 序列化後的 `cluster.StatsSnapshot`，供監控儀表板、告警與資源洩漏驗證使用。 |

`/stats` 回應範例：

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

使用 [`nano stats`](./cli.md)（`nano stats --watch 2s` 或 `nano stats --json`）即可一次同時輪詢 `nano.yaml` 拓撲中所有節點的 `/healthz`、`/readyz` 與 `/stats`。

## 計量指標整合（`WithMetrics`）

透過 `nano.WithMetrics(&cluster.MetricsHooks{...})` 可將計數器與延遲直方圖匯出至 Prometheus、OpenTelemetry 或 StatsD，且無須為 Nano 引入任何第三方相依套件：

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

你也可以隨時透過 `scheduler.QueueLen()` 檢視全域排程器的背壓深度，並以 `session.Connections.Count()` 查詢即時連線數。可重用的 Prometheus 與 OpenTelemetry 匯出器外掛統一維護於 [Nano Ecosystem](https://github.com/nano-ecosystem) 組織。

## 優雅關閉順序

當 Nano 行程收到 `SIGINT`、`SIGQUIT` 或 `SIGTERM`（或主動呼叫 `nano.Shutdown()`）時，`Node.Shutdown()` 會依確定性順序執行清理：

1. 將 `ready` 設為 `false`，使 `/readyz` 立即回傳 `503 Service Unavailable`，讓負載平衡器停止導引新流量。
2. 依註冊的相反順序執行元件的 `BeforeShutdown()` 與 `Shutdown()` 掛鉤。
3. 停止叢集心跳 goroutine。
4. 在 Edge／Unified 節點上排空所有作用中的用戶端 Session、向所有曾存取的 Domain 節點投遞 `SessionClosed`（觸發同車道的 `component.SessionCloser` 清理），並關閉用戶端連線。
5. 向 Seed 節點（或外部 `cluster.Discovery`）註銷目前節點。
6. 關閉對外 gRPC 連線池、用戶端監聽器、HTTP 健康診斷伺服器，呼叫 `grpc.Server.GracefulStop()`，並排空元件排程車道與 `scheduler.Close()`。

## 透過 Operator 部署兩個範例

請在暫用 Linux amd64 主機上使用乾淨的程式碼副本，準備 Docker、Go 1.26+、C 編譯器、Bash、curl、Git、jq、tar、sha256sum 及 OpenSSL 3+。這裡使用第三方控制器，並非 Nano 自有的 CRD。CLI 讀取 `nano.yaml`，Kubernetes 則讀取下方的 Service 與 CloneSet 資源清單。一般的 Deployment 不算 Operator 範例。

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

指令碼驗證工具，從目前提交建置兩支程式，將帶有唯一標籤的映像檔載入新建的 kind 叢集。僅在該叢集安裝固定版本的 Chart、CRD、Webhook 與叢集層級 RBAC，停用 Kruise 常駐程式。`nano-demo` 的 Pod 設有資源上限，不掛載 API 權杖。各叢集角色掛載獨立的暫用 Secret 用於節點間 mTLS。這不保護用戶端與探針的連接埠，請僅透過迴路位址轉送。

| [YAML](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator) | Service | HTTP |
| --- | --- | --- |
| [WebSocket](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/lobby.yaml) | `lobby:3250/nano` | `:3250/web/` |
| [Seed](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/seed.yaml) | `seed:34567` | `:18080/readyz` · `:12345/web/` |
| [Domain](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/domain.yaml) | `domain:34580` | `:18082/readyz` |
| [Edge](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/edge.yaml) | `edge:34570` · TCP/WS `:24590` · ID 2 | `:18081/readyz` |

伺服器嚴格驗證清單後，等待各 CloneSet 觀測到最新設定且新副本就緒。反例 `replicas: invalid` 必須遭到拒絕。查看事件及 `/stats`，確認 `clusterMTLS`、三個成員與 Edge 的遠端服務。測試讓兩個 WebSocket 用戶端加入聊天室並接收廣播，中斷連線後替換單機 Pod，確認 UID 已改變後再次收發。分散式測試透過 TCP 與 WebSocket 驗證登入、推播、餘額與工作階段清理。

若控制器未能完成協調，請檢查控制器部署、映像標籤、Secret 掛載以及憑證 SAN 與 DNS 名稱是否相符。ReCreate 可能短暫中斷服務，並不還原房間或工作階段。預留 30 秒正常關機。離開時只清理本次的暫用叢集、檔案和帶有唯一標籤的映像。單機聊天以 `/web/` 為探針。Tadpole 與自訂路由仍是本機範例，未提供 Operator 清單。

[Dockerfile](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/Dockerfile) · [Secrets](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/certs.sh) · [CI](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/smoke.sh) · [Compose](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/cluster)

## Kubernetes 部署範例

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

## 容器化 E2E、混沌與高並行測試

Nano 於 [`tests/e2e`](../../tests/e2e/README.md) 內建完整的容器化端對端測試框架，包含 5 種 Docker Compose 拓撲與 4 組並行 GitHub Actions 工作流程：

```bash
# Unified 節點 TCP、TLS 1.2+、IPFilter、MaxConnections、HandshakeTimeout、SingleSession、Hybrid TCP+WS
make e2e-unified-tcp-tls
make e2e-unified-hybrid

# 多節點叢集路由、Session.Sync、Session.Call、跨 Edge 批次推播、KeyedQueue
make e2e-cluster-minimal
make e2e-cluster-sharded
make e2e-examples-cluster

# 真實容器故障注入（docker kill、Seed 重啟、Edge SIGTERM）與 48 用戶端壓力／洩漏檢查
make e2e-chaos
make e2e-stress
```
