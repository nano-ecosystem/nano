---
title: "可观测性与运维"
description: "通过 Metrics 钩子、/healthz /readyz /stats 探针、Kubernetes 部署清单、优雅退出与容器化 E2E 测试保障 Nano 生产稳定运行。"
group: production
order: 30
---

# 可观测性与运维

检查部署时，除了看探针，还要验证真实请求。准备 Go 1.26+、Make、Docker 和 Compose v2，在全新检出的 Nano 仓库根目录运行下面的[集群示例](https://github.com/nano-ecosystem/nano/tree/v0.12.0/examples/cluster)冒烟测试。它会启动 Seed、Edge 和聊天 Domain，验证客户端通信后清理测试环境。请使用示例端口空闲的隔离环境。

```bash
make e2e-examples-cluster
```

| 状态 | 能力与依据 |
| --- | --- |
| 内置 | [客户端 TLS](./transports_and_security.md) · [Seed / Edge / Domain](./clustering.md) · [`/readyz`](./configuration_reference.md) |
| 生态已发布 | [Go SDK v0.1.0](https://github.com/nano-ecosystem/nano-client-go/releases/tag/v0.1.0) |
| 需要适配器 | [外部注册中心 (`cluster.Discovery`)](./clustering.md) |
| 规划中 | [Operator](https://github.com/nano-ecosystem/nano/issues/275) · [KCP / QUIC](https://github.com/nano-ecosystem/nano/issues/280) |

**[预览：使用自有存储实现 Seed 高可用](./clustering.md)** — 预览：需要 mTLS 和 Seed 存储适配器。 在 Edge 或 Domain 的 `/stats` 中查看 `seed` 下的主节点、任期、修订号、节点角色和新鲜度。无法确认主节点时，`stale: true`，不返回 leader 字段，`/readyz` 返回 503，拒绝新客户端，已有节点间的直连路由保留。游戏状态不会自动复制。迁移时另建集群并排空旧连接，回滚时切回隔离的旧配置。 [#277](https://github.com/nano-ecosystem/nano/issues/277)

只有在节点状态新鲜、任期和修订号相同时，才比较 `seed.membershipDigest`。值不同说明成员列表不一致。在 HA 模式下，Domain 首次创建会话镜像时通过 mTLS 直接向最初接入的 Edge 登记。每个镜像只增加一次 RPC，不是每条消息都要登记。客户端断开时，清理不再依赖中间 Domain 在线，但 Edge 必须能直连所有访问过的 Domain。

### 验证切主

在 [CLI 项目](./cli.md)另开终端，从 Edge 观察，而不只看 Seed。下面只摘录示例字段，具体值会变化。不要公开诊断端口。

```sh
nano stats --json | jq '.nodes[] | {node, status, seed}'
curl -fsS http://127.0.0.1:28081/stats | jq '.seed | {leader, epoch, revision, stale}'
```

```json
{"leader":"seed-b","epoch":1,"revision":2,"stale":false}
```

存活探针用 `/healthz`，备节点的 `/readyz` 返回 503 是预期行为。遇到 `expected one mTLS leader` 时，检查 CA、地址、表结构、权限和写入端延迟（每次存储调用预算 750 毫秒）。遇到 `Room routes did not converge`，比对最新快照并检查双向 RPC。超时不代表写入失败，应恢复原仲裁存储，不要盲目重放或回退存储状态。

在隔离的 Nano 仓库中运行 `make chaos-smoke`，用可控存储演练停主、丢失仲裁、旧主写入和恢复。在装有 Docker 与 OpenSSL 的临时 Linux 环境还可运行 `bash .github/coverage/seed.sh`，验证四种真实引擎及生成的应用。另一次本地实测中，分别终止四种后端的主 Seed，两个业务节点在 5.91–7.84 秒内均观察到新任期，切主前后请求和推送成功。测试预算是 8 秒内检测、失主或恢复仲裁后 12 秒内选主、选主后 10 秒内收敛。这不是 SLA，也不验证数据库复制。

升级时使用新的 ID、CA 和命名空间另建完整集群。验证加入、请求和推送后再切流并排空旧会话。回滚时先停止新集群接入，再切回隔离的旧集群。禁止新旧协议混布或在线更换存储。[设计博客计划于 v0.14 发布](https://github.com/nano-ecosystem/nano/issues/337)。

节点间 gRPC 默认明文。请在**所有** Seed、Edge、Domain 启用 `WithClusterMTLS`，用双向 TLS 1.3 保护服务发现返回的节点、反向推送及跨节点调用。`WithTLS` 只保护客户端入口。集群 mTLS 不可与 `WithGRPCOptions` 混用。

确认 `/stats` 显示 `clusterMTLS: true`，并验证实际请求和回推。明文节点与 mTLS 节点不能混用。迁移时另建加密集群，验证后排空旧集群并切流；回滚时切回旧集群。轮换时先同时下发新旧根证书，再更换节点证书，最后移除旧根。每个阶段均须重启节点以重载证书并重连。

## 健康检查、就绪探针与运行态快照（`WithHealthAddr`）

通过 `nano.WithHealthAddr(":18080")` 即可启用内置 HTTP 诊断服务：

| 端点 | 用途 | 响应说明 |
| --- | --- | --- |
| `GET /healthz` | 存活探针（Liveness） | 进程存活期间始终返回 `200 OK`（`{"status":"ok"}`）。 |
| `GET /readyz` | 就绪探针（Readiness） | 节点就绪后返回 `200 OK`（`{"status":"ready"}`）；调用 `Node.Shutdown()` 后立即切换为 `503 Service Unavailable`（`{"status":"not_ready"}`）。 |
| `GET /stats` | 实时运行态 JSON 快照 | 序列化输出 `cluster.StatsSnapshot`，便于接入监控看板、告警及泄漏巡检。 |

`/stats` 返回示例：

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

使用 [`nano stats`](./cli.md)（`nano stats --watch 2s` 或 `nano stats --json`），即可一次性并发轮询 `nano.yaml` 拓扑中所有节点的 `/healthz`、`/readyz` 与 `/stats` 端点。

## 监控指标接入（`WithMetrics`）

通过 `nano.WithMetrics(&cluster.MetricsHooks{...})` 可将连接数计数器与请求耗时直方图无缝对接至 Prometheus、OpenTelemetry 或 StatsD，同时保持 Nano 框架零第三方依赖：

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

此外，你可以随时通过 `scheduler.QueueLen()` 观测全局调度队列背压深度，或通过 `session.Connections.Count()` 获取当前活跃连接数。可复用的 Prometheus / OpenTelemetry 指标导出器插件统一归属 [Nano Ecosystem](https://github.com/nano-ecosystem) 组织。

## 优雅退出流程

当 Nano 进程收到 `SIGINT`、`SIGQUIT` 或 `SIGTERM` 信号（或主动调用 `nano.Shutdown()`）时，`Node.Shutdown()` 会严格按以下顺序执行优雅退出：

1. 将节点状态置为 `ready = false`，`/readyz` 立即返回 `503 Service Unavailable`，通知负载均衡摘除新流量。
2. 按注册顺序的逆序依次执行所有组件的 `BeforeShutdown()` 与 `Shutdown()` 钩子。
3. 停止集群心跳保活协程。
4. 在 Edge/Unified 节点上排空活跃客户端会话，向各会话访问过的所有 Domain 节点投递 `SessionClosed` 通知（触发同车道的 `component.SessionCloser` 清理），并关闭客户端连接。
5. 向 Seed 节点（或外部 `cluster.Discovery`）注销当前节点。
6. 关闭出向 gRPC 连接池、客户端监听器与 HTTP 健康检查服务，调用 `grpc.Server.GracefulStop()`，并排空组件调度车道与 `scheduler.Close()`。

## Kubernetes 部署示例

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

## 容器化 E2E、混沌与高并发测试

Nano 在 [`tests/e2e`](../../tests/e2e/README.md) 中内置了一套完整的容器化端到端测试框架，包含 5 套 Docker Compose 拓扑与 4 条并行 GitHub Actions 流水线：

```bash
# Unified 节点 TCP、TLS 1.2+、IPFilter、MaxConnections、HandshakeTimeout、SingleSession、Hybrid TCP+WS
make e2e-unified-tcp-tls
make e2e-unified-hybrid

# 多节点集群路由、Session.Sync、Session.Call、跨 Edge 批量推送、KeyedQueue
make e2e-cluster-minimal
make e2e-cluster-sharded
make e2e-examples-cluster

# 容器实时故障注入（docker kill、Seed 重启、Edge SIGTERM）及 48 并发客户端压测与泄漏检测
make e2e-chaos
make e2e-stress
```
