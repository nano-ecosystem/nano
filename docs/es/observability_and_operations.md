---
title: Observabilidad y operaciones
description: "Supervisa Nano en producción con hooks de métricas, sondas /healthz /readyz /stats, manifiestos de Kubernetes, cierre ordenado y pruebas E2E en contenedores."
group: production
order: 30
---

# Observabilidad y operaciones

Comprueba el despliegue con solicitudes reales, además de las sondas. Con Go 1.26 o posterior, Make, Docker y Compose v2, ejecuta la prueba del [ejemplo de clúster](https://github.com/nano-ecosystem/nano/tree/v0.12.0/examples/cluster) desde la raíz de una copia limpia del repositorio. Inicia Seed, Edge y un Domain de chat, prueba la comunicación y elimina el entorno de prueba. Utiliza un entorno aislado con los puertos del ejemplo libres.

```bash
make e2e-examples-cluster
```

| Estado | Capacidad y referencia |
| --- | --- |
| Integrado | [TLS de cliente](./transports_and_security.md) · [Seed / Edge / Domain](./clustering.md) · [`/readyz`](./configuration_reference.md) |
| Versión del ecosistema | [Go SDK v0.1.0](https://github.com/nano-ecosystem/nano-client-go/releases/tag/v0.1.0) |
| Requiere adaptador | [Registro externo (`cluster.Discovery`)](./clustering.md) |
| Ejemplo verificado | [OpenKruise 1.9.3](https://github.com/openkruise/kruise/releases/tag/v1.9.3) · [#275](https://github.com/nano-ecosystem/nano/issues/275) |
| En proyecto | [KCP / QUIC](https://github.com/nano-ecosystem/nano/issues/280) |

**[Vista previa: alta disponibilidad de Seed con almacenamiento propio](./clustering.md)** — Vista previa: requiere mTLS y un adaptador en los Seed. En Edge o Domain, consulta `seed` en `/stats` para ver el líder, mandato, revisión, roles y vigencia. Sin líder confirmado, se indica `stale: true`, se omite leader y `/readyz` devuelve 503. Se rechazan clientes nuevos y se mantienen las rutas directas existentes. No se replica el estado del juego. Migra a otro clúster y drena las conexiones. Para revertir, vuelve a la configuración anterior aislada. [#277](https://github.com/nano-ecosystem/nano/issues/277)

Compara `seed.membershipDigest` solo entre nodos con datos vigentes, el mismo mandato y la misma revisión. Si los valores difieren, las listas de miembros no coinciden. En modo HA, cada Domain registra la réplica de sesión por mTLS directamente en el Edge de origen. Se añade una RPC por réplica, no por mensaje. Al desconectar al cliente, la limpieza no depende del Domain intermedio, pero el Edge debe poder contactar con todos los Domain visitados.

### Verificar una conmutación

Abre otro terminal en el [proyecto de la CLI](./cli.md) y comprueba la vista del Edge, no solo la del Seed. Los campos siguientes son ilustrativos. No publiques el puerto de diagnóstico.

```sh
nano stats --json | jq '.nodes[] | {node, status, seed}'
curl -fsS http://127.0.0.1:28081/stats | jq '.seed | {leader, epoch, revision, stale}'
```

```json
{"leader":"seed-b","epoch":1,"revision":2,"stale":false}
```

Usa `/healthz` para comprobar la vitalidad. Es normal que `/readyz` devuelva 503 en los suplentes. Ante `expected one mTLS leader`, revisa la CA, las direcciones, el esquema, los permisos y la latencia de escritura (750 ms por operación). Ante `Room routes did not converge`, compara instantáneas recientes y revisa el RPC bidireccional. Un tiempo de espera agotado no prueba que la escritura haya fallado: recupera la misma autoridad, sin repetir a ciegas ni restaurar un estado anterior.

En una copia aislada de Nano, ejecuta `make chaos-smoke` para simular con almacenamiento controlado la caída del líder, la pérdida de cuórum, las escrituras del líder anterior y la recuperación. En Linux desechable con Docker y OpenSSL, `bash .github/coverage/seed.sh` prueba los cuatro motores reales y las aplicaciones generadas. En otra prueba local con cada motor, ambos nodos observaron el nuevo mandato entre 5.91 y 7.84 s tras detener al líder. Las solicitudes y los envíos push funcionaron antes y después. Objetivos: detectar en 8 s, elegir en 12 s desde la caída o recuperación del cuórum y converger en 10 s desde la elección. No son garantías de servicio ni pruebas de replicación de datos.

Actualiza todos los roles en otro clúster con ID, CA y espacio de nombres nuevos. Verifica la entrada, una solicitud y un push antes de cambiar el tráfico y drenar las sesiones antiguas. Para revertir, detén las nuevas admisiones y vuelve al grupo anterior aislado. No mezcles nodos antiguos ni cambies el almacén en caliente. [Artículo previsto para v0.14](https://github.com/nano-ecosystem/nano/issues/337).

gRPC entre nodos usa texto plano por defecto. Activa `WithClusterMTLS` en **todos** los Seed, Edge y Domain para usar TLS 1.3 mutuo en el descubrimiento de pares, los envíos inversos y las llamadas entre nodos. `WithTLS` solo protege la entrada de clientes. No combines mTLS con `WithGRPCOptions`.

Comprueba `clusterMTLS: true` en `/stats` y prueba una solicitud y un envío inverso. No se permite mezclar modos. Valida un clúster seguro aparte antes de drenar el anterior y cambiar el tráfico. Para revertir, vuelve al anterior. Para rotar certificados, distribuye ambas raíces, cambia las hojas y retira la raíz antigua. Reinicia los nodos en cada fase para renovar las conexiones.

## Salud, disponibilidad y estadísticas en tiempo real (`WithHealthAddr`)

Activa el servidor HTTP de diagnóstico integrado de Nano con `nano.WithHealthAddr(":18080")`:

| Endpoint | Propósito | Respuesta |
| --- | --- | --- |
| `GET /healthz` | Sonda de actividad (liveness) | Siempre devuelve `200 OK` (`{"status":"ok"}`) mientras el proceso está en ejecución. |
| `GET /readyz` | Sonda de disponibilidad (readiness) | Devuelve `200 OK` (`{"status":"ready"}`) una vez iniciado; cambia de inmediato a `503 Service Unavailable` (`{"status":"not_ready"}`) al invocar `Node.Shutdown()`. |
| `GET /stats` | Instantánea JSON en vivo | Objeto `cluster.StatsSnapshot` serializado para paneles, alertas y verificación de fugas. |

Ejemplo de respuesta de `/stats`:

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

Utiliza [`nano stats`](./cli.md) (`nano stats --watch 2s` o `nano stats --json`) para consultar `/healthz`, `/readyz` y `/stats` simultáneamente en todos los nodos de tu topología `nano.yaml`.

## Integración de métricas (`WithMetrics`)

Adjunta `nano.WithMetrics(&cluster.MetricsHooks{...})` para exportar contadores e histogramas de latencia a Prometheus, OpenTelemetry o StatsD sin añadir dependencias de terceros a Nano:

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

También puedes consultar la contrapresión global del planificador en cualquier momento con `scheduler.QueueLen()` y el recuento de conexiones activas con `session.Connections.Count()`. Los exportadores reutilizables para Prometheus y OpenTelemetry se alojan en la organización [Nano Ecosystem](https://github.com/nano-ecosystem).

## Secuencia de cierre ordenado

Cuando un proceso Nano recibe `SIGINT`, `SIGQUIT` o `SIGTERM` (o cuando se llama a `nano.Shutdown()`), `Node.Shutdown()` ejecuta una secuencia determinista de apagado:

1. Establece `ready = false` para que `/readyz` devuelva inmediatamente `503 Service Unavailable` y los balanceadores de carga dejen de enviar tráfico nuevo.
2. Ejecuta los hooks `BeforeShutdown()` y `Shutdown()` de los componentes en orden inverso al de registro.
3. Detiene las goroutines de heartbeat del clúster.
4. En los nodos Edge y Unified, drena las sesiones activas de clientes, entrega `SessionClosed` a todos los nodos Domain visitados (activando la limpieza `component.SessionCloser` en el mismo carril) y cierra las conexiones de cliente.
5. Da de baja el nodo en el nodo Seed (o en el proveedor externo `cluster.Discovery`).
6. Cierra los pools de conexiones gRPC salientes, los listeners de clientes, el servidor HTTP de sondas de salud, llama a `grpc.Server.GracefulStop()` y drena los carriles del planificador de componentes junto con `scheduler.Close()`.

## Despliega las dos demos con un Operator

Usa una copia limpia en un equipo Linux amd64 desechable con Docker, Go 1.26+, compilador de C, Bash, curl, Git, jq, tar, sha256sum y OpenSSL 3+. Se trata de un controlador externo, no de una CRD propia de Nano. La CLI lee `nano.yaml`; Kubernetes interpreta los manifiestos de Service y CloneSet enlazados abajo. Un Deployment normal no es un Operator.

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

El script verifica las herramientas, compila los dos programas desde el commit actual y carga una imagen con etiqueta única en un clúster kind nuevo. Instala solo allí el chart fijado, las CRD, los webhooks y el RBAC de ámbito de clúster, sin el demonio de Kruise. Los Pods de `nano-demo` tienen límites de recursos y no montan tokens de la API. Cada rol monta un Secret temporal distinto para el mTLS entre nodos. Los puertos de cliente y de sondeo no quedan protegidos: reenvíalos solo por la interfaz de bucle local.

| [YAML](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator) | Service | HTTP |
| --- | --- | --- |
| [WebSocket](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/lobby.yaml) | `lobby:3250/nano` | `:3250/web/` |
| [Seed](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/seed.yaml) | `seed:34567` | `:18080/readyz` · `:12345/web/` |
| [Domain](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/domain.yaml) | `domain:34580` | `:18082/readyz` |
| [Edge](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/edge.yaml) | `edge:34570` · TCP/WS `:24590` · ID 2 | `:18081/readyz` |

Tras la validación estricta del servidor, espera a que cada CloneSet observe la última generación y tenga lista la nueva réplica. El caso `replicas: invalid` debe rechazarse. Comprueba en los eventos y `/stats` el valor de `clusterMTLS`, los tres miembros y los servicios remotos del Edge. Dos clientes WebSocket entran en el chat y reciben un mensaje. Tras desconectarlos, se sustituye el Pod independiente, se comprueba el nuevo UID y se repite el intercambio. El clúster prueba acceso, push, saldo y limpieza de sesiones con TCP y WebSocket.

Si no hay reconciliación, revisa el despliegue del controlador, la etiqueta de la imagen, los Secrets montados y la correspondencia entre el SAN del certificado y el nombre DNS. ReCreate puede interrumpir el servicio y no restaura salas ni sesiones. Reserva 30 s para el cierre. Al salir solo se eliminan el clúster temporal, los archivos creados y la imagen con su etiqueta única. El chat independiente usa `/web/` como sonda. Tadpole y las rutas personalizadas siguen siendo ejemplos locales sin manifiesto de Operator.

[Dockerfile](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/Dockerfile) · [Secrets](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/certs.sh) · [CI](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/smoke.sh) · [Compose](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/cluster)

## Ejemplo de despliegue en Kubernetes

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

## Pruebas E2E, caos y concurrencia en contenedores

Nano incluye un completo framework de pruebas de extremo a extremo contenerizadas en [`tests/e2e`](../../tests/e2e/README.md) con 5 topologías de Docker Compose y 4 flujos de trabajo paralelos en GitHub Actions:

```bash
# Unified TCP, TLS 1.2+, IPFilter, MaxConnections, HandshakeTimeout, SingleSession, híbrido TCP+WS
make e2e-unified-tcp-tls
make e2e-unified-hybrid

# Enrutamiento en clúster multinodo, Session.Sync, Session.Call, envío por lotes entre nodos Edge, KeyedQueue
make e2e-cluster-minimal
make e2e-cluster-sharded
make e2e-examples-cluster

# Inyección de fallos en contenedores en vivo (docker kill, reinicio de Seed, SIGTERM a Edge) y pruebas de estrés/fugas con 48 clientes
make e2e-chaos
make e2e-stress
```
