---
title: "분산 클러스터링"
description: "gRPC 라우팅, Session.Call, Session.Sync, 사용자 정의 샤딩 및 확장 가능한 Discovery를 갖춘 Unified Node Architecture로 Unified, Seed, Edge, Domain 노드로 Nano를 확장합니다."
group: production
order: 10
---

# 분산 클러스터링 및 Unified Node Architecture

Unified는 한 프로세스에서 컴포넌트를 실행합니다. 클러스터에서는 Seed가 멤버를 관리하고 Edge가 연결을 받으며 Domain이 서비스를 실행합니다. Seed 재시작 후 재등록은 자동 장애 조치와 다릅니다. 세션 ID와 UID를 미러링해도 방 참여 정보나 게임 상태가 영구 저장되지는 않습니다.

![Nano Unified Node Architecture](../../media/architecture.svg)

## 노드 역할

| 역할 | 설정 | 책임 |
| --- | --- | --- |
| **Unified** | `nano.Listen(addr, nano.WithRegistry(...))` / `nano.WithComponent(...)` (탄력적 수평 확장을 위해 `nano.WithSeed()` + `nano.WithClientAddr(...)` 추가 가능) | 단일 프로세스 안에서 클라이언트 인그레스와 모든 도메인 컴포넌트를 실행합니다. 기본 모드에서는 gRPC 서버를 시작하지 않으며 `s.Call`이 RPC 오버헤드 없이 대상 컴포넌트의 스케줄러 레인으로 로컬 디스패치됩니다. |
| **Seed** | `nano.WithSeed()` | 내장 클러스터 컨트롤 플레인: 클러스터 멤버십을 유지하고 `NewMember` / `DelMember` 업데이트를 브로드캐스트하며, 피어 하트비트를 모니터링(`4 * Heartbeat` 초과 시 제거, 선택적 `nano.WithOnMemberRemoved` 훅 호출)하고 Seed 재시작 후 피어를 자가 복구합니다. 비즈니스 트래픽을 전혀 처리하지 않으며 `nano.WithDiscovery`로 완전히 대체할 수 있습니다. |
| **Edge** | `nano.WithSeedAddr(seed)` (또는 `nano.WithDiscovery`) + `nano.WithClientAddr(addr)` | TCP, TLS, WebSocket, WSS, 하이브리드 또는 사용자 정의 `cluster.Transport` 클라이언트 연결을 종단하는 상태 저장 전송 인그레스입니다. 핸드셰이크/하트비트를 처리하고, Snowflake 세션 ID를 할당하며, 원격 라우트를 gRPC로 포워딩하고 `HandleBatchPush` 브로드캐스트를 팬아웃합니다. |
| **Domain** | `nano.WithSeedAddr(seed)` (또는 `nano.WithDiscovery`) + `nano.WithRegistry(...)` / `nano.WithComponent(...)` (`ClientAddr` 미설정) | 상태 저장 또는 무상태 도메인 컴포넌트(`Room`, `Match`, `Inventory`, `Chat`)를 호스팅하며 원본 Edge 노드를 통해 클라이언트에게 투명하게 응답, 푸시 및 협업하는 내부 클러스터 노드입니다. |

> [!IMPORTANT]
> 여러 Edge 노드를 운영하는 경우 클러스터 전역에서 고유한 세션 ID를 보장하기 위해 각 Edge마다 `nano.WithNodeID(id)`로 고유한 Snowflake 노드 ID를 할당해야 합니다.

## 지원되는 배포 토폴로지

1. **Unified (단일 프로세스 풀스택)**: 하나의 프로세스가 gRPC 오버헤드 없이 클라이언트 연결과 모든 도메인 컴포넌트를 처리합니다. 로컬 개발, 인디 게임, 프로세스 단위 샤딩 렐름(realm-per-process) 배포에 적합합니다.
2. **Elastic Unified (단일 프로세스 시작, 스케일 아웃 준비)**: 하나의 프로세스에 `nano.WithSeed()` + `nano.WithClientAddr(addr)` + `nano.WithRegistry(...)`(또는 `nano.WithComponent(...)`)를 조합합니다. 초기에는 단일 바이너리로 실행하다가 트래픽이 증가하면 해당 프로세스의 `ServiceAddr`를 가리키는 추가 `Edge` 또는 `Domain` 노드를 연결하여 확장할 수 있습니다.
3. **Seed Cluster (외부 의존성 없는 3계층 클러스터)**: 전용 `Seed` 컨트롤 플레인 + 수평 확장되는 `Edge` 인그레스 + 수평 샤딩되는 `Domain` 노드가 gRPC 메시로 직접 통신합니다.
4. **Discovery Mesh (클라우드 네이티브 / Seed 없는 클러스터)**: 내장 `Seed`를 완전히 제외하고 모든 `Edge` 및 `Domain` 노드에 `nano.WithDiscovery(d)`(etcd, Consul, NATS 또는 Kubernetes Endpoints)를 구성합니다.

## 최소 클러스터 구성

> [!TIP]
> [`nano init --template cluster`](./cli.md)를 사용하면 `nano.yaml`과 Docker Compose가 포함된 완전한 Seed + Edge + Room 클러스터를 스캐폴딩하고 `nano dev`로 모든 노드를 로컬에서 실행할 수 있습니다.

```go
// 1. Seed 노드
nano.Listen("seed:24560",
	nano.WithSeed(),
	nano.WithLabel("seed"),
	nano.WithHealthAddr(":28080"),
)

// 2. Domain 노드 ("room" 컴포넌트 호스팅)
nano.Listen("room-1:24562",
	nano.WithSeedAddr("seed:24560", 500*time.Millisecond),
	nano.WithLabel("room-1"),
	nano.WithComponent(&Room{}),
	nano.WithHealthAddr(":28082"),
)

// 3. Edge 노드 (:24590에서 클라이언트 연결 종단)
nano.Listen("edge-1:24561",
	nano.WithSeedAddr("seed:24560", 500*time.Millisecond),
	nano.WithClientAddr(":24590"),
	nano.WithHybridTransport(),
	nano.WithNodeID(1),
	nano.WithLabel("edge-1"),
	nano.WithRegistry(edgeRegistry),
	nano.WithHealthAddr(":28081"),
)
```

## 실제 세션 미러링 및 자동 `Session.Sync()`

Edge 노드가 클라이언트 요청 또는 알림을 Domain 노드로 포워딩하면, Nano는 Domain의 `*session.Session`에 클라이언트의 실제 식별 정보를 미러링합니다.

- `s.ID()`는 Edge 노드의 Snowflake 세션 ID와 일치합니다.
- `s.UID()`는 바인딩된 사용자 ID를 반영합니다.
- `s.RemoteAddr()`은 (`0.0.0.0:0`이 아닌) 실제 클라이언트 네트워크 주소를 반환합니다.

Domain 핸들러가 UID를 바인딩(`s.Bind(uid)`)하거나 세션 키-값 상태(`s.Set`, `s.Delete`, `s.Restore`, `s.Clear`)를 수정할 때마다 세션은 자동으로 더티 상태로 표시되며, 핸들러가 완료된 후 Nano가 자동으로 **`s.SyncIfDirty()`**를 호출해 변경 사항을 원본 Edge 노드에 반영합니다. 핸들러 실행 도중에 즉시 동기화가 필요하거나(예: 하위 서비스 호출 전) 타이머/비동기 콜백 내부에서 상태를 변경한 경우에만 **`s.Sync()`**를 직접 호출하면 됩니다.

```go
func (r *Room) Join(ctx context.Context, s *session.Session, req *JoinReq) (*JoinResp, error) {
	if err := s.Bind(req.UID); err != nil {
		return nil, err
	}
	s.Set("room", req.Room)
	// 이 핸들러가 완료되면 Nano가 자동으로 s.SyncIfDirty()를 호출합니다.
	return &JoinResp{UID: s.UID()}, nil
}
```

Domain 미러는 식별 정보로 시작하며 Edge의 키와 값을 복사하지 않습니다. Sync는 마지막으로 확인된 JSON 값과 비교해 변경 및 삭제된 키만 전송합니다. JSON null은 삭제가 아닙니다. Clear는 해당 미러가 동기화했던 키만 지우며 UID 0은 Edge 바인딩을 해제하지 않습니다. 키별로 마지막에 적용된 변경이 우선하며 여러 키의 원자성은 보장하지 않습니다. 동기화가 실패하거나 겹치면 재시도하세요. 방 참여 정보와 복구 데이터는 별도로 저장하세요.

**롤링 업데이트:** 모든 Edge를 먼저 업그레이드하고 그다음 Domain을 업그레이드하세요. 롤백은 Domain부터 시작합니다. 이전 Domain은 전체 스냅샷을 전송합니다. 이전 Edge가 변경 사항을 확인하지 않으면 새 Domain은 오류를 반환합니다.

## 위치 투명한 호출 및 알림: `Session.Call` vs `Session.Notify`

Nano의 모든 서비스 간 호출은 `*session.Session`에 고정되어, 대상 컴포넌트가 같은 프로세스에서 실행되든 원격 Domain 노드에서 실행되든 사용자 소유권, 라우팅 친화도(affinity), 라이프사이클 정리가 그대로 유지됩니다.

### 동기식 요청-응답 (`s.Call`)

다른 컴포넌트(Unified 프로세스 내부, Edge → Domain, 또는 Domain → Domain)로부터 타입이 지정된 응답이나 구조화된 오류가 필요한 경우 `s.Call(ctx, route, req, &resp)`를 사용합니다.

- **로컬 대상**: 대상 컴포넌트에 설정된 스케줄러 레인으로 디스패치하여(이미 같은 레인이라면 자기 데드락을 피하기 위해 인라인 실행) 원격 호출과 동일한 순차 격리를 유지합니다.
- **원격 대상**: 이 세션의 ID, 바인딩된 UID, 고정 라우터에 연결하여 gRPC로 포워딩합니다.

```go
var resp ComputeResp
err := s.Call(ctx, "room.Compute", &ComputeReq{Text: "ping"}, &resp)
if err != nil {
	return err // 라우팅 오류, RPC 타임아웃, 원격 핸들러 오류를 모두 전달
}
```

### 단방향 알림 (`s.Notify`)

응답 페이로드가 필요 없는 비동기 알림에는 `s.Notify(route, payload)`를 사용합니다. 라우팅 및 전송 오류는 호출자에게 직접 반환됩니다.

```go
if err := s.Notify("audit.RecordLogin", &LoginEvent{UID: s.UID()}); err != nil {
	log.Printf("audit notify failed: %v", err)
}
```

모든 노드 간 gRPC 호출은 `nano.WithRPCTimeout`(기본값 `10s`)으로 설정된 데드라인을 준수합니다.

## 고정 라우팅(Sticky Routing)과 사용자 정의 샤딩

세션이 특정 서비스 이름의 Domain 인스턴스와 한 번 통신하면 Nano는 해당 바인딩을 `s.Router()`에 기록하여 이후 요청도 동일한 상태 저장 인스턴스로 고정(sticky) 라우팅합니다.

결정론적 샤딩(예: `s.UID()` 또는 매치 ID를 해싱하여 여러 `room` 샤드로 분배)을 구현하려면 `nano.WithRemoteServiceRoute`를 등록하십시오.

```go
nano.WithRemoteServiceRoute(func(
	service string,
	s *session.Session,
	members []*clusterpb.MemberInfo,
) *clusterpb.MemberInfo {
	if len(members) == 0 {
		return nil
	}
	sorted := append([]*clusterpb.MemberInfo(nil), members...)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].ServiceAddr < sorted[j].ServiceAddr
	})
	key := s.UID()
	if key <= 0 {
		key = s.ID()
	}
	return sorted[key%int64(len(sorted))]
})
```

활성 세션을 다른 샤드로 이전해야 하는 경우(예: 방 이동)에는 `s.Router().Delete("room")`으로 기존 고정 라우팅 항목을 삭제하십시오.

## Edge 간 일괄 팬아웃

Domain 컴포넌트가 `group.Broadcast(route, v)` 또는 `group.Multicast(route, v, filter)`를 호출하면 다음 순서로 동작합니다.

1. Nano가 `v`를 한 번만 직렬화합니다.
2. 세션들을 각자의 원본 `edgeAddr` 기준으로 그룹화합니다(`session.BatchPusher`).
3. 플레이어당 하나씩 RPC를 보내는 대신 **Edge 노드당 하나의 `HandleBatchPush` gRPC 호출**을 전송하여 대규모 방이나 월드 브로드캐스트 시 노드 간 트래픽을 대폭 절감합니다.

## 장애 복구 및 우아한 정리

- **Domain 장애 조치(Failover)**: Domain 노드가 `4 * Heartbeat` 동안 하트비트를 보내지 않으면 Seed 노드가 해당 노드를 제거하고(설정된 경우 `nano.WithOnMemberRemoved` 훅 호출) 모든 피어에 `DelMember`를 브로드캐스트합니다. 모든 Edge는 `s.Router()`에서 장애 노드를 가리키는 만료된 고정 바인딩을 자동으로 무효화하여 활성 클라이언트 세션이 정상 Domain 노드로 투명하게 재라우팅되도록 합니다.
- **Seed 재시작 자가 복구**: 기존 Edge 및 Domain 피어들은 주기적 하트비트를 계속 전송하며, Seed 노드가 재시작되면 활성 클라이언트 연결을 끊지 않고 자동으로 재등록합니다.
- **연쇄 `SessionClosed` 전파 및 동일 레인 정리**: 클라이언트 연결이 끊어지거나 Edge가 `SIGTERM`을 수신해 `Node.Shutdown()`을 실행하면, Nano는 해당 세션이 실제로 방문했던 Domain 노드에 대해서만 `SessionClosed`를 전달합니다. Domain 노드 역시 `s.Router()`에 기록된 하위 피어들로 `SessionClosed`를 연쇄 전파하여 다중 홉 호출 체인 전반에서 세션 누수가 전혀 발생하지 않도록 보장합니다. 각 노드에서는 `component.SessionCloser`를 구현한 컴포넌트가 메시지 핸들러와 정확히 동일한 순차 스케줄러 레인에서 `OnSessionClosed(s *session.Session)`를 수신하므로 세션별 상태를 레이스 프리로 안전하게 정리할 수 있습니다.

## 확장 가능한 서비스 디스커버리 (`cluster.Discovery`)

Nano의 내장 Seed 노드 대신 etcd, Consul, NATS, Kubernetes Endpoints 같은 외부 레지스트리를 사용하려면 `cluster.Discovery`를 구현하고 `nano.WithDiscovery(d)`로 전달하십시오.

```go
type Discovery interface {
	Register(ctx context.Context, self *clusterpb.MemberInfo) ([]*clusterpb.MemberInfo, error)
	Unregister(ctx context.Context, serviceAddr string) error
	Watch(onAdd func(*clusterpb.MemberInfo), onRemove func(serviceAddr string))
	Close() error
}
```

`WithDiscovery`가 설정되면 각 노드는 사용자 정의 디스커버리 구현체에 직접 등록하며, 고정 라우트 자동 무효화 기능과 함께 `onAdd` 및 `onRemove` 콜백에 동적으로 반응합니다.

코어는 `cluster.Discovery` 인터페이스를 제공합니다. 레지스트리 어댑터는 직접 준비하세요. 서비스 검색은 노드를 추적하지만 Operator를 설치하거나 Kubernetes 워크로드를 관리하지는 않습니다.

[OpenKruise 예제](./observability_and_operations.md)는 Nano 세션이 아니라 Pod를 관리합니다. 각 역할에 별도 Service와 인증서를 사용하고 공지 주소당 복제본을 하나만 유지하세요. Edge를 추가할 때는 새 Service, 인증서와 고유한 노드 ID가 필요합니다.

## 미리 보기: 자체 저장소를 이용한 Seed 고가용성

기본 단일 Seed에는 데이터베이스가 필요 없습니다. 독립적인 Seed 여러 개를 로드 밸런서로 묶지 마세요. HA는 v0.13에서 선택할 수 있으며 v0.12.0에서는 지원하지 않습니다. 먼저 [CLI로 로컬에서 실습](./cli.md)하세요.

SQL은 전용 데이터베이스와 쓰기를 영구 보존하는 단일 쓰기 엔드포인트를 사용하세요. 오래된 읽기, 읽기 분산, TiDB 저해상도 타임스탬프를 끄고, 승인된 쓰기를 잃을 수 있는 복제본은 승격하지 마세요. 마이그레이션 계정으로 `Schema`를 한 번 실행하고 실행 계정에는 `nano_seed_v1` 테이블의 `SELECT`, `INSERT`, `UPDATE`만 허용하세요. etcd에는 아래 접두사의 읽기·쓰기 권한과 리스 작업 권한이 필요합니다. ID는 UTF-8 바이트를 패딩 없는 base64url로 인코딩합니다. 키 분리는 접근 제어가 아닙니다. 신뢰 영역마다 자격 증명과 저장소를 분리하세요. 클러스터 mTLS는 저장소 연결을 보호하지 않으므로 별도로 TLS를 검증하세요.

`/nano/seed/v1/<base64url(cluster_id)>/`

모든 노드에 같은 클러스터 ID, 서로 다른 Seed 주소 2–32개와 전용 CA를 설정하고 모든 Seed에서 영구 저장소 하나를 공유하세요. 프로세스마다 고유 노드 ID와 호스트 이름에 맞는 인증서를 사용하세요. `WithDiscovery`, `WithSeedAddr`, `WithOnMemberRemoved`와 함께 쓸 수 없습니다. 전용 Seed에만 저장소 자격 증명을 제공합니다. 다음 예시는 설정 조각이며 백엔드 구현은 포함하지 않습니다.

```go
seeds := map[string]string{
    "a": "seed-a:4000", "b": "seed-b:4000", "c": "seed-c:4000",
}
mtls := nano.WithClusterMTLS(caFile, certFile, keyFile)
if id == "a" || id == "b" || id == "c" {
    nano.Listen(seeds[id], mtls, nano.WithSeed(), nano.WithSeedHA(cluster.SeedHA{
        ClusterID: "arena", NodeID: id, Seeds: seeds, Store: store,
    }))
} else {
    nano.Listen(addr, mtls, nano.WithRegistry(components), nano.WithSeedHA(cluster.SeedHA{
        ClusterID: "arena", NodeID: id, Seeds: seeds,
    }))
}
```

Edge 또는 Domain의 `/stats`에서 `seed` 항목으로 리더, 임기, 리비전, 역할과 최신 여부를 확인합니다. 리더를 확인하지 못하면 `stale: true`이고 leader 필드가 없으며 `/readyz`는 503을 반환합니다. 새 클라이언트는 거부하고 기존 직접 경로는 유지합니다. 게임 상태는 복제하지 않습니다. 별도 클러스터로 이전하고 연결을 비우세요. 롤백 시 격리한 이전 구성으로 돌아갑니다.

상태가 최신이고 임기와 리비전이 같은 노드끼리만 `seed.membershipDigest`를 비교하세요. 값이 다르면 멤버 목록이 일치하지 않습니다. HA 모드에서는 Domain이 세션 미러를 처음 만들 때 mTLS로 최초 접속을 담당한 Edge에 직접 등록합니다. 추가 RPC는 메시지마다가 아니라 미러마다 한 번 발생합니다. 연결 종료 시 중간 Domain이 없어도 정리할 수 있지만 Edge에서 방문한 모든 Domain에 직접 연결할 수 있어야 합니다.

## 어댑터 개발자를 위한 Seed 저장소 규약

새 `cluster.SeedStore`는 어댑터 규약이며 Edge나 Domain 설정이 아닙니다. 애플리케이션이 저장소 클라이언트를 관리하며 Seed만 저장소 자격 증명이 필요합니다. 코어에는 데이터베이스 드라이버 의존성이 없습니다. 트랜잭션 지원만으로는 충분하지 않습니다.

1. `Read`는 클러스터 ID가 정확히 일치하는 데이터를 선형화 가능한 방식으로 읽고 독립적인 `cluster.SeedRecord`를 반환합니다. 레코드가 없는 경우에만 해당 ID를 담은 초기 버전(0)을 반환합니다. 시간 초과를 부재로 처리하지 마세요.
2. `CompareAndSwap`은 전체 `cluster.SeedVersion`(클러스터, 소유자, 부팅 ID, 임기, 갱신 번호, 리비전)과 해당 임대의 유효성을 확인하고 같은 원자적 연산으로 레코드와 스냅샷을 교체합니다. 영구 저장된 커밋만 성공으로 처리하고, 명확한 불일치는 충돌로, 결과 미확정은 오류로 반환합니다.
3. 해제 또는 임대 만료 시에도 임기, 리비전, 구성원 스냅샷을 보존합니다. 이 스냅샷으로 게임 상태를 복원할 수 없습니다.
