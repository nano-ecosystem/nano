---
title: Clúster distribuido
description: "Escala Nano con la Unified Node Architecture mediante nodos Unified, Seed, Edge y Domain con enrutamiento gRPC, Session.Call, Session.Sync, particionamiento personalizado y Discovery intercambiable."
group: production
order: 10
---

# Clúster distribuido y Unified Node Architecture

Unified ejecuta los componentes en un proceso. En un clúster, Seed gestiona los miembros, Edge acepta conexiones y Domain ejecuta servicios. Volver a registrarse tras reiniciar Seed no equivale a sustituirlo automáticamente. Replicar el ID de sesión y el UID no conserva las salas ni el estado del juego.

![Unified Node Architecture de Nano](../../media/architecture.svg)

## Roles de nodo

| Rol | Configuración | Responsabilidad |
| --- | --- | --- |
| **Unified** | `nano.Listen(addr, nano.WithRegistry(...))` / `nano.WithComponent(...)` (o añade `nano.WithSeed()` + `nano.WithClientAddr(...)` para escalado elástico) | Ejecuta la entrada de clientes y todos los componentes de dominio dentro de un solo proceso. En el modo predeterminado, no se inicia ningún servidor gRPC y `s.Call` despacha localmente al carril del planificador del componente de destino sin sobrecarga RPC. |
| **Seed** | `nano.WithSeed()` | Plano de control de clúster integrado: mantiene la membresía del clúster, difunde actualizaciones `NewMember` / `DelMember`, supervisa los heartbeats de los pares (expulsión tras `4 * Heartbeat`, hook opcional `nano.WithOnMemberRemoved`) y autorrecupera los pares tras un reinicio del Seed. No transporta tráfico de negocio y puede sustituirse por completo mediante `nano.WithDiscovery`. |
| **Edge** | `nano.WithSeedAddr(seed)` (o `nano.WithDiscovery`) + `nano.WithClientAddr(addr)` | Entrada de transporte con estado orientada a clientes que termina conexiones TCP, TLS, WebSocket, WSS, híbridas o `cluster.Transport` personalizadas. Gestiona handshakes y heartbeats, asigna IDs de sesión Snowflake, reenvía rutas remotas por gRPC y distribuye difusiones `HandleBatchPush`. |
| **Domain** | `nano.WithSeedAddr(seed)` (o `nano.WithDiscovery`) + `nano.WithRegistry(...)` / `nano.WithComponent(...)` (sin `ClientAddr`) | Nodo interno del clúster que aloja componentes de dominio con o sin estado (`Room`, `Match`, `Inventory`, `Chat`) que responden, envían eventos push y colaboran de forma transparente a través de los nodos Edge de origen. |

> [!IMPORTANT]
> Al ejecutar múltiples nodos Edge, asigna a cada Edge un ID de nodo Snowflake único mediante `nano.WithNodeID(id)` para garantizar IDs de sesión globalmente únicos en todo el clúster.

## Topologías de despliegue admitidas

1. **Unified (pila completa en un solo proceso)**: Un único proceso atiende tanto las conexiones de clientes como todos los componentes de dominio sin sobrecarga de gRPC. Ideal para desarrollo local, juegos independientes o despliegues particionados de un reino por proceso.
2. **Elastic Unified (inicio en un solo proceso, listo para escalar)**: Combina `nano.WithSeed()` + `nano.WithClientAddr(addr)` + `nano.WithRegistry(...)` (o `nano.WithComponent(...)`) en un solo proceso. Ejecuta inicialmente un único binario y acopla después nodos `Edge` o `Domain` adicionales apuntando a su `ServiceAddr` en cuanto crezca el tráfico.
3. **Seed Cluster (clúster de tres capas sin dependencias externas)**: Plano de control `Seed` dedicado + entrada `Edge` escalada horizontalmente + nodos `Domain` particionados horizontalmente que se comunican directamente sobre una malla gRPC.
4. **Discovery Mesh (clúster nativo en la nube / sin Seed)**: Omite por completo el nodo `Seed` integrado y configura `nano.WithDiscovery(d)` (etcd, Consul, NATS o endpoints de Kubernetes) en todos los nodos `Edge` y `Domain`.

## Configuración mínima de clúster

> [!TIP]
> Puedes generar la estructura completa de un clúster Seed + Edge + Room con `nano.yaml` y Docker Compose mediante [`nano init --template cluster`](./cli.md) y ejecutar todos los nodos localmente con `nano dev`.

```go
// 1. Nodo Seed
nano.Listen("seed:24560",
	nano.WithSeed(),
	nano.WithLabel("seed"),
	nano.WithHealthAddr(":28080"),
)

// 2. Nodo Domain (aloja el componente "room")
nano.Listen("room-1:24562",
	nano.WithSeedAddr("seed:24560", 500*time.Millisecond),
	nano.WithLabel("room-1"),
	nano.WithComponent(&Room{}),
	nano.WithHealthAddr(":28082"),
)

// 3. Nodo Edge (termina conexiones de clientes en :24590)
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

## Espejo auténtico de sesión y `Session.Sync()` automático

Cuando un nodo Edge reenvía una solicitud o notificación de cliente a un nodo Domain, Nano refleja la identidad auténtica del cliente en el `*session.Session` del nodo Domain:

- `s.ID()` coincide con el ID de sesión Snowflake del nodo Edge.
- `s.UID()` refleja el ID de usuario vinculado.
- `s.RemoteAddr()` devuelve la dirección de red real del cliente (no `0.0.0.0:0`).

Cada vez que un manejador de un nodo Domain vincula un UID (`s.Bind(uid)`) o actualiza el estado clave-valor de la sesión (`s.Set`, `s.Delete`, `s.Restore`, `s.Clear`), la sesión se marca como modificada (*dirty*) y Nano invoca automáticamente **`s.SyncIfDirty()`** al finalizar el manejador para persistir esos cambios de vuelta en el nodo Edge de origen. Solo necesitas llamar manualmente a **`s.Sync()`** si deseas sincronizar cambios de inmediato a mitad del manejador (por ejemplo, antes de una llamada aguas abajo) o desde un temporizador o callback asíncrono:

```go
func (r *Room) Join(ctx context.Context, s *session.Session, req *JoinReq) (*JoinResp, error) {
	if err := s.Bind(req.UID); err != nil {
		return nil, err
	}
	s.Set("room", req.Room)
	// Nano invoca s.SyncIfDirty() automáticamente cuando termina este manejador.
	return &JoinResp{UID: s.UID()}, nil
}
```

El espejo del Domain comienza con la identidad, no con una copia de las claves del Edge. Sync compara los valores JSON con la última confirmación del espejo y envía solo los cambios y eliminaciones explícitas. Un null no elimina la clave. Clear solo elimina claves sincronizadas por ese espejo; UID 0 no desvincula al Edge. Por clave gana la última actualización aplicada, sin transacciones entre claves. Reintenta si falla o se solapa una sincronización. Guarda aparte las salas y los datos de recuperación.

**Actualización gradual:** actualiza todos los Edge antes que los Domain; revierte primero los Domain. Los Domain antiguos aún envían instantáneas completas. Los nuevos devuelven un error si un Edge antiguo no confirma los cambios.

## Llamadas y notificaciones transparentes a la ubicación: `Session.Call` frente a `Session.Notify`

Todas las llamadas entre servicios en Nano permanecen vinculadas a un `*session.Session`, conservando la propiedad del usuario, la afinidad de enrutamiento y la limpieza del ciclo de vida —tanto si el componente de destino se ejecuta en el mismo proceso como en un nodo Domain remoto:

### Solicitud-respuesta síncrona (`s.Call`)

Utiliza `s.Call(ctx, route, req, &resp)` cuando necesites una respuesta tipada o un error estructurado desde otro componente (en proceso Unified, Edge -> Domain o Domain -> Domain):

- **Destino local**: Despacha al carril del planificador configurado del componente de destino (ejecutándose en línea si ya está en el mismo carril para evitar auto-interbloqueos), conservando exactamente el mismo aislamiento serie que las llamadas remotas.
- **Destino remoto**: Reenvía sobre gRPC anclado a la identidad de esta sesión, su UID vinculado y su enrutador persistente.

```go
var resp ComputeResp
err := s.Call(ctx, "room.Compute", &ComputeReq{Text: "ping"}, &resp)
if err != nil {
	return err // expone errores de enrutamiento, timeouts RPC y errores del manejador remoto
}
```

### Notificación de disparo y olvido (`s.Notify`)

Utiliza `s.Notify(route, payload)` para notificaciones asíncronas que no devuelven una carga útil de respuesta. Los errores de enrutamiento y transporte se devuelven directamente al invocador:

```go
if err := s.Notify("audit.RecordLogin", &LoginEvent{UID: s.UID()}); err != nil {
	log.Printf("audit notify failed: %v", err)
}
```

Todas las llamadas gRPC entre nodos respetan el tiempo límite configurado mediante `nano.WithRPCTimeout` (`10s` por defecto).

## Enrutamiento persistente y particionamiento personalizado

Una vez que una sesión se comunica con una instancia de Domain para un nombre de servicio determinado, Nano registra esa asociación en `s.Router()` para que las solicitudes posteriores sigan dirigiéndose a la misma instancia con estado.

Para implementar un particionamiento (sharding) determinista —por ejemplo, distribuyendo por `s.UID()` o por ID de partida entre varios fragmentos `room`—, registra `nano.WithRemoteServiceRoute`:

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

Para migrar una sesión activa a otro fragmento (por ejemplo, al cambiar de sala), elimina su entrada persistente con `s.Router().Delete("room")`.

## Difusión por lotes entre nodos Edge

Cuando un componente Domain llama a `group.Broadcast(route, v)` o `group.Multicast(route, v, filter)`:

1. Nano serializa `v` una sola vez.
2. Las sesiones se agrupan según su `edgeAddr` de origen (`session.BatchPusher`).
3. Nano envía **una única llamada gRPC `HandleBatchPush` por cada nodo Edge** en lugar de una llamada RPC por jugador, reduciendo drásticamente el tráfico interno durante difusiones masivas en salas o mundos grandes.

## Recuperación ante fallos y limpieza ordenada

- **Conmutación por error ante caída de un nodo Domain**: Cuando un nodo Domain deja de enviar heartbeats durante `4 * Heartbeat`, el nodo Seed lo expulsa (invocando cualquier hook configurado mediante `nano.WithOnMemberRemoved`) y difunde `DelMember` a todos los pares. Cada Edge invalida automáticamente las asociaciones persistentes obsoletas en `s.Router()` que apunten a la dirección caída, permitiendo que las sesiones activas se reenruten de forma transparente a los nodos Domain operativos.
- **Autorrecuperación ante reinicio del Seed**: Los nodos Edge y Domain existentes siguen enviando heartbeats periódicos y se registran automáticamente de nuevo cuando el nodo Seed se reinicia, sin cortar las conexiones activas de los clientes.
- **Propagación en cascada de `SessionClosed` y limpieza en el mismo carril**: Cuando un cliente se desconecta —o cuando un Edge recibe `SIGTERM` y ejecuta `Node.Shutdown()`—, Nano entrega `SessionClosed` únicamente a los nodos Domain visitados por esa sesión, y los nodos Domain propagan `SessionClosed` a cualquier par aguas abajo en `s.Router()`, garantizando cero fugas de sesiones en cadenas de llamadas de varios saltos. En cada nodo, los componentes que implementan `component.SessionCloser` reciben `OnSessionClosed(s *session.Session)` exactamente en el mismo carril serie del planificador que sus manejadores de mensajes, permitiendo una limpieza de estado por sesión libre de condiciones de carrera.

## Descubrimiento de servicios intercambiable (`cluster.Discovery`)

Para sustituir el nodo Seed integrado de Nano por un registro externo como etcd, Consul, NATS o endpoints de Kubernetes, implementa `cluster.Discovery` y pásalo con `nano.WithDiscovery(d)`:

```go
type Discovery interface {
	Register(ctx context.Context, self *clusterpb.MemberInfo) ([]*clusterpb.MemberInfo, error)
	Unregister(ctx context.Context, serviceAddr string) error
	Watch(onAdd func(*clusterpb.MemberInfo), onRemove func(serviceAddr string))
	Close() error
}
```

Cuando se configura `WithDiscovery`, los nodos se registran directamente en tu implementación de descubrimiento y reaccionan dinámicamente a los callbacks `onAdd` y `onRemove` con invalidación automática de rutas persistentes.

El núcleo define `cluster.Discovery`. Debes aportar un adaptador para el registro. El descubrimiento identifica nodos; no instala un Operator ni gestiona las cargas de Kubernetes.

El [ejemplo con OpenKruise](./observability_and_operations.md) gestiona Pods, no sesiones de Nano. Asigna un Service y un certificado a cada rol y una sola réplica por nombre anunciado. Cada Edge adicional requiere otro Service, otra identidad y un ID de nodo único.

## Vista previa: alta disponibilidad de Seed con almacenamiento propio

Un único Seed no requiere base de datos. No pongas Seed independientes detrás de un balanceador. La HA es opcional en v0.13 y no está disponible en v0.12.0. Empieza por la [práctica con la CLI](./cli.md).

Para SQL usa una base de datos dedicada y un único destino de escritura duradero. Desactiva las lecturas obsoletas, el reparto de lecturas y las marcas de tiempo de baja resolución de TiDB. No promociones una réplica que pueda perder escrituras confirmadas. Aplica `Schema` una vez con la cuenta de migración. Concede a la cuenta de ejecución solo `SELECT`, `INSERT` y `UPDATE` sobre `nano_seed_v1`. Para etcd autoriza lectura y escritura en el prefijo siguiente y operaciones de arrendamiento. Codifica el ID en UTF-8 y después en base64url sin relleno. Las claves separan clústeres, no permisos: aísla las credenciales y el almacenamiento por dominio de confianza. Verifica TLS hacia el almacén por separado; el mTLS del clúster no cubre esa conexión.

`/nano/seed/v1/<base64url(cluster_id)>/`

Usa el mismo ID de clúster, 2–32 direcciones de Seed distintas y una CA dedicada. Todos los Seed deben compartir un almacén persistente. Cada proceso requiere un ID único y un certificado para su host. No combines esta opción con `WithDiscovery`, `WithSeedAddr` ni `WithOnMemberRemoved`. Solo los Seed dedicados reciben credenciales del almacén. El fragmento ilustra la configuración, no implementa el proveedor.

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

En Edge o Domain, consulta `seed` en `/stats` para ver el líder, mandato, revisión, roles y vigencia. Sin líder confirmado, se indica `stale: true`, se omite leader y `/readyz` devuelve 503. Se rechazan clientes nuevos y se mantienen las rutas directas existentes. No se replica el estado del juego. Migra a otro clúster y drena las conexiones. Para revertir, vuelve a la configuración anterior aislada.

Compara `seed.membershipDigest` solo entre nodos con datos vigentes, el mismo mandato y la misma revisión. Si los valores difieren, las listas de miembros no coinciden. En modo HA, cada Domain registra la réplica de sesión por mTLS directamente en el Edge de origen. Se añade una RPC por réplica, no por mensaje. Al desconectar al cliente, la limpieza no depende del Domain intermedio, pero el Edge debe poder contactar con todos los Domain visitados.

## Contrato de almacenamiento de Seed para adaptadores

El nuevo contrato `cluster.SeedStore` es para adaptadores; no configura Edge ni Domain. La aplicación gestiona el cliente de almacenamiento y solo los Seed necesitan credenciales. El núcleo no incorpora controladores de bases de datos. No basta con admitir transacciones:

1. `Read` debe realizar una lectura linealizable por ID exacto de clúster y devolver una copia independiente de `cluster.SeedRecord`. Solo si falta el registro se devuelve la versión inicial a cero con ese ID. Un tiempo de espera agotado no implica ausencia.
2. `CompareAndSwap` debe comprobar toda la `cluster.SeedVersion` (clúster, titular, ID de arranque, mandato, renovación y revisión) y la vigencia del arrendamiento, si existe, en la misma operación atómica que sustituye el registro y la instantánea. Solo se confirma un cambio persistido. Una discrepancia inequívoca es un conflicto; un resultado incierto es un error.
3. Al liberar el liderazgo o vencer el arrendamiento, conserva el mandato, la revisión y la instantánea de miembros. La instantánea no restaura el estado del juego.
