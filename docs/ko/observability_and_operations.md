---
title: "관측 가능성 및 운영"
description: "Metrics 훅, /healthz /readyz /stats 상태 점검 프로브, Kubernetes 매니페스트, 우아한 종료 및 컨테이너 기반 E2E 테스트로 프로덕션 환경에서 Nano를 운영합니다."
group: production
order: 30
---

# 관측 가능성 및 운영

프로브뿐 아니라 실제 요청으로도 배포를 확인하세요. Go 1.26 이상, Make, Docker, Compose v2를 준비하고 새로 내려받은 Nano 저장소 루트에서 아래 [클러스터 예제](https://github.com/nano-ecosystem/nano/tree/v0.12.0/examples/cluster) 스모크 테스트를 실행하세요. Seed, Edge, 채팅 Domain을 시작하고 클라이언트 통신을 확인한 뒤 테스트 환경을 정리합니다. 예제 포트를 사용할 수 있는 격리된 환경에서 실행하세요.

```bash
make e2e-examples-cluster
```

| 상태 | 기능 및 근거 |
| --- | --- |
| 기본 제공 | [클라이언트 TLS](./transports_and_security.md) · [Seed / Edge / Domain](./clustering.md) · [`/readyz`](./configuration_reference.md) |
| 생태계 출시 버전 | [Go SDK v0.1.0](https://github.com/nano-ecosystem/nano-client-go/releases/tag/v0.1.0) |
| 어댑터 필요 | [외부 레지스트리 (`cluster.Discovery`)](./clustering.md) |
| 검증한 예제 | [OpenKruise 1.9.3](https://github.com/openkruise/kruise/releases/tag/v1.9.3) · [#275](https://github.com/nano-ecosystem/nano/issues/275) |
| 계획 단계 | [KCP / QUIC](https://github.com/nano-ecosystem/nano/issues/280) |

**[미리 보기: 자체 저장소를 이용한 Seed 고가용성](./clustering.md)** — 미리 보기: mTLS와 Seed 저장소 어댑터가 필요합니다. Edge 또는 Domain의 `/stats`에서 `seed` 항목으로 리더, 임기, 리비전, 역할과 최신 여부를 확인합니다. 리더를 확인하지 못하면 `stale: true`이고 leader 필드가 없으며 `/readyz`는 503을 반환합니다. 새 클라이언트는 거부하고 기존 직접 경로는 유지합니다. 게임 상태는 복제하지 않습니다. 별도 클러스터로 이전하고 연결을 비우세요. 롤백 시 격리한 이전 구성으로 돌아갑니다. [#277](https://github.com/nano-ecosystem/nano/issues/277)

상태가 최신이고 임기와 리비전이 같은 노드끼리만 `seed.membershipDigest`를 비교하세요. 값이 다르면 멤버 목록이 일치하지 않습니다. HA 모드에서는 Domain이 세션 미러를 처음 만들 때 mTLS로 최초 접속을 담당한 Edge에 직접 등록합니다. 추가 RPC는 메시지마다가 아니라 미러마다 한 번 발생합니다. 연결 종료 시 중간 Domain이 없어도 정리할 수 있지만 Edge에서 방문한 모든 Domain에 직접 연결할 수 있어야 합니다.

### 장애 조치 확인

[CLI 프로젝트](./cli.md)에서 다른 터미널을 열어 Seed뿐 아니라 Edge에서도 확인하세요. 아래는 일부 필드의 예시입니다. 진단 포트를 외부에 공개하지 마세요.

```sh
nano stats --json | jq '.nodes[] | {node, status, seed}'
curl -fsS http://127.0.0.1:28081/stats | jq '.seed | {leader, epoch, revision, stale}'
```

```json
{"leader":"seed-b","epoch":1,"revision":2,"stale":false}
```

생존 확인에는 `/healthz`를 사용하세요. 대기 노드의 `/readyz`는 정상이어도 503을 반환합니다. `expected one mTLS leader`가 나오면 CA, 주소, 스키마, 권한과 쓰기 지연(저장소 호출당 750ms)을 확인하세요. `Room routes did not converge`라면 최신 스냅샷을 비교하고 양방향 RPC를 확인하세요. 시간 초과가 쓰기 실패를 의미하지는 않습니다. 무조건 재전송하거나 상태를 되돌리지 말고 원래 저장소를 복구하세요.

격리된 Nano 저장소에서 `make chaos-smoke`로 제어 가능한 저장소를 사용해 리더 중단, 정족수 상실, 이전 리더의 쓰기 및 복구를 시험합니다. Docker와 OpenSSL이 있는 임시 Linux 환경에서 `bash .github/coverage/seed.sh`를 실행하면 실제 엔진 네 가지와 생성된 앱을 검증할 수 있습니다. 별도 로컬 실험에서 엔진별로 리더를 종료한 후 두 노드가 새 임기를 확인하기까지 5.91–7.84초가 걸렸으며 전후 요청과 푸시 모두 성공했습니다. 시험 목표는 8초 내 감지, 장애 발생 또는 정족수 복구 후 12초 내 선출, 선출 후 10초 내 수렴입니다. SLA나 데이터베이스 복제 시험은 아닙니다.

업그레이드 시 새 ID, CA, 네임스페이스로 별도 클러스터를 구축하세요. 참가, 요청, 푸시를 검증한 뒤 트래픽을 전환하고 기존 세션을 비우세요. 롤백하려면 새 연결을 중단하고 격리한 이전 환경으로 전환하세요. 기존 노드와 섞거나 운영 중 저장소를 교체하지 마세요. [설계 글은 v0.14에서 공개할 예정입니다](https://github.com/nano-ecosystem/nano/issues/337).

노드 간 gRPC는 기본적으로 평문입니다. **모든** Seed, Edge, Domain에서 `WithClusterMTLS`를 설정하면 서비스 검색으로 찾은 노드, 역방향 푸시와 노드 간 호출에 TLS 1.3 상호 인증을 적용합니다. `WithTLS`는 클라이언트 진입점만 보호합니다. `WithGRPCOptions`와 함께 사용할 수 없습니다.

`/stats`에서 `clusterMTLS: true`와 실제 요청 및 푸시를 확인하세요. 평문과 혼용할 수 없습니다. 별도 보안 클러스터를 검증한 후 기존 연결을 정리하고 트래픽을 전환하세요. 롤백하려면 기존 클러스터로 되돌리세요. 교체 시 두 루트를 함께 배포하고 리프를 바꾼 후 기존 루트를 제거하세요. 단계마다 노드를 다시 시작해 재연결하세요.

## 상태 점검, 준비 상태 및 런타임 통계 (`WithHealthAddr`)

`nano.WithHealthAddr(":18080")` 옵션으로 Nano의 내장 HTTP 진단 서버를 활성화합니다.

| 엔드포인트 | 목적 | 응답 |
| --- | --- | --- |
| `GET /healthz` | 활성 프로브 (Liveness Probe) | 프로세스가 실행 중인 동안 항상 `200 OK` (`{"status":"ok"}`)를 반환합니다. |
| `GET /readyz` | 준비 프로브 (Readiness Probe) | 서버가 시작되면 `200 OK` (`{"status":"ready"}`)를 반환하며, `Node.Shutdown()`이 호출되는 즉시 `503 Service Unavailable` (`{"status":"not_ready"}`)로 전환됩니다. |
| `GET /stats` | 실시간 JSON 스냅샷 | 대시보드, 알림, 누수 검증에 활용할 수 있는 직렬화된 `cluster.StatsSnapshot`을 반환합니다. |

`/stats` 응답 예시:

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

[`nano stats`](./cli.md#실시간-토폴로지-진단-nano-stats)(`nano stats --watch 2s` 또는 `nano stats --json`)를 사용하면 `nano.yaml` 토폴로지의 모든 노드에서 `/healthz`, `/readyz`, `/stats`를 한 번에 폴링할 수 있습니다.

## 메트릭 연동 (`WithMetrics`)

Nano에 서드파티 의존성을 추가하지 않고도 `nano.WithMetrics(&cluster.MetricsHooks{...})`를 연결하여 Prometheus, OpenTelemetry, StatsD 등으로 카운터와 지연 시간 히스토그램을 내보낼 수 있습니다.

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

또한 언제든지 `scheduler.QueueLen()`으로 전역 스케줄러 백프레셔를 확인하고, `session.Connections.Count()`로 실시간 연결 수를 조회할 수 있습니다. 재사용 가능한 Prometheus 및 OpenTelemetry 익스포터 플러그인은 [Nano Ecosystem](https://github.com/nano-ecosystem) 조직에서 관리됩니다.

## 우아한 종료 절차

Nano 프로세스가 `SIGINT`, `SIGQUIT`, `SIGTERM` 시그널을 수신하거나 `nano.Shutdown()`이 호출되면, `Node.Shutdown()`은 다음 순서에 따라 결정론적으로 종료를 수행합니다.

1. `ready = false`로 설정하여 `/readyz`가 즉시 `503 Service Unavailable`을 반환하게 하고 로드 밸런서가 신규 트래픽 유입을 중단하도록 합니다.
2. 컴포넌트의 `BeforeShutdown()` 및 `Shutdown()` 훅을 등록된 역순으로 실행합니다.
3. 클러스터 하트비트 고루틴을 중지합니다.
4. Edge/Unified 노드에서 활성 클라이언트 세션을 정리하고, 세션이 방문한 모든 Domain 노드에 `SessionClosed`를 전달(동일 레인의 `component.SessionCloser` 정리 트리거)한 뒤 클라이언트 연결을 닫습니다.
5. Seed 노드(또는 외부 `cluster.Discovery`)에서 노드 등록을 해제합니다.
6. 아웃바운드 gRPC 연결 풀, 클라이언트 리스너, HTTP 상태 점검 서버를 닫고 `grpc.Server.GracefulStop()`을 호출하며, `scheduler.Close()`와 함께 컴포넌트 스케줄러 레인들을 드레이닝합니다.

## Operator로 데모 두 개 배포하기

임시 Linux amd64 호스트에서 깨끗한 체크아웃과 Docker, Go 1.26 이상, C 컴파일러, Bash, curl, Git, jq, tar, sha256sum, OpenSSL 3 이상을 준비하세요. Nano 자체 CRD가 아닌 외부 컨트롤러입니다. CLI는 `nano.yaml`을 읽고 Kubernetes는 아래의 Service와 CloneSet 매니페스트를 읽습니다. 일반 Deployment는 Operator가 아닙니다.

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

스크립트가 도구를 검증하고 현재 커밋에서 두 실행 파일을 빌드한 다음 고유 태그가 붙은 이미지를 새 kind 클러스터에 로드합니다. 이 클러스터에만 고정 버전 Chart, CRD, 웹훅, 클러스터 범위 RBAC를 설치하며 Kruise 데몬은 끕니다. `nano-demo` Pod에는 리소스 제한을 적용하고 API 토큰을 마운트하지 않습니다. 각 역할은 노드 간 mTLS를 위해 별도 임시 Secret을 마운트합니다. 클라이언트와 프로브 포트는 보호되지 않으므로 루프백으로만 포트를 전달하세요.

| [YAML](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator) | Service | HTTP |
| --- | --- | --- |
| [WebSocket](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/lobby.yaml) | `lobby:3250/nano` | `:3250/web/` |
| [Seed](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/seed.yaml) | `seed:34567` | `:18080/readyz` · `:12345/web/` |
| [Domain](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/domain.yaml) | `domain:34580` | `:18082/readyz` |
| [Edge](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/edge.yaml) | `edge:34570` · TCP/WS `:24590` · ID 2 | `:18081/readyz` |

서버가 매니페스트를 엄격하게 검증한 뒤 각 CloneSet이 최신 세대를 반영하고 새 복제본이 준비될 때까지 기다립니다. `replicas: invalid`는 거부되어야 합니다. 이벤트와 `/stats`에서 `clusterMTLS`, 세 멤버, Edge의 원격 서비스를 확인하세요. WebSocket 클라이언트 두 개로 참가 및 방송을 확인하고 연결을 닫은 다음 단독 채팅 Pod를 교체합니다. UID가 바뀌었는지 확인하고 다시 송수신합니다. 클러스터 테스트는 TCP와 WebSocket으로 로그인, 푸시, 잔액과 세션 정리를 검증합니다.

조정이 멈추면 컨트롤러 배포 상태, 이미지 태그, Secret 마운트, 인증서 SAN과 DNS 이름의 일치 여부를 확인하세요. ReCreate는 일시 중단이 발생할 수 있으며 방이나 세션을 복구하지 않습니다. 정상 종료에 30초를 허용하세요. 종료 시 이번 임시 클러스터와 파일, 고유 태그가 붙은 이미지만 삭제합니다. 단독 채팅 프로브는 `/web/`입니다. Tadpole과 사용자 정의 라우팅은 아직 로컬 예제로 Operator 매니페스트가 없습니다.

[Dockerfile](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/Dockerfile) · [Secrets](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/certs.sh) · [CI](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/smoke.sh) · [Compose](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/cluster)

## Kubernetes 배포 예시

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

## 컨테이너 기반 E2E, 카오스 및 동시성 테스트

Nano는 [`tests/e2e`](../../tests/e2e/README.md) 아래에 5개의 Docker Compose 토폴로지와 4개의 병렬 GitHub Actions 워크플로로 구성된 완전한 컨테이너 기반 E2E 테스트 프레임워크를 제공합니다.

```bash
# Unified TCP, TLS 1.2+, IPFilter, MaxConnections, HandshakeTimeout, SingleSession, 하이브리드 TCP+WS
make e2e-unified-tcp-tls
make e2e-unified-hybrid

# 멀티 노드 클러스터 라우팅, Session.Sync, Session.Call, Edge 간 일괄 푸시, KeyedQueue
make e2e-cluster-minimal
make e2e-cluster-sharded
make e2e-examples-cluster

# 실시간 컨테이너 장애 주입(docker kill, seed 재시작, edge SIGTERM) 및 48-클라이언트 스트레스/누수 검증
make e2e-chaos
make e2e-stress
```
