# uring

[![Go Reference](https://pkg.go.dev/badge/code.hybscloud.com/uring.svg)](https://pkg.go.dev/code.hybscloud.com/uring)
[![Benchmarks](https://github.com/hayabusa-cloud/uring/actions/workflows/benchmarks.yml/badge.svg)](https://github.com/hayabusa-cloud/uring/actions/workflows/benchmarks.yml)
[![Codecov](https://codecov.io/gh/hayabusa-cloud/uring/graph/badge.svg)](https://codecov.io/gh/hayabusa-cloud/uring)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)

E/S asíncrona de archivos y sockets en Go con `io_uring` en Linux 6.18 o posterior.

Idioma: [English](./README.md) | [简体中文](./README.zh-CN.md) | **Español** | [日本語](./README.ja.md) | [Français](./README.fr.md)

## Descripción general

El paquete `uring` permite a los programas en Go enviar solicitudes de E/S asíncrona mediante `io_uring` de Linux y asociar cada finalización con la solicitud correspondiente.

En el modelo Proactor, el programa solicita una operación y recoge el resultado más tarde. Cuando `Read` devuelve `nil`, el ring ya ha publicado la solicitud como una entrada de la cola de envío (SQE). Linux realiza la lectura y registra el resultado en una entrada de la cola de finalización (CQE). `Wait` copia las CQE disponibles en un slice de valores `CQEView`.

Dos lecturas independientes pueden completarse en cualquier orden. Linux devuelve el valor de `user_data` de cada SQE en la CQE correspondiente. Elija los valores de `SQEContext` de modo que los de `user_data` sigan siendo distintos después de que `Read` fije el código de operación. Así podrá identificar el búfer correcto con `cqe.Context()`. Si ambos valores coinciden, procese la primera CQE antes de enviar la segunda lectura.

El tipo `Uring` también permite registrar búferes, usar grupos de búferes de distintos tamaños, configurar sockets de escucha y realizar operaciones multishot que pueden generar varias finalizaciones con una sola solicitud.

## Instalación

Para compilar `uring` se necesita Go 1.27 o posterior. Para usar `io_uring` en el kernel se necesita Linux 6.18 o posterior. Compruebe primero la versión del kernel en ejecución.

```bash
uname -r
```

`uring` asume la línea base 6.18+ y no incluye ramas de reserva para kernels anteriores. Arranque un kernel compatible en lugar de esperar ramas de compatibilidad dentro del paquete.

En Debian 13, la rama estable del kernel puede estar aún por debajo de 6.18. Consulte [Actualización del kernel en Debian 13](#actualización-del-kernel-en-debian-13) para obtener un kernel empaquetado por Debian que cumpla el requisito.

```bash
go get code.hybscloud.com/uring
```

### Actualización del kernel en Debian 13

La rama estable de Debian 13 incluye el kernel 6.12. La suite `trixie-backports` proporciona un kernel 6.18+ empaquetado por Debian. Consulte [SETUP.md](./SETUP.md) para las instrucciones paso a paso.

### Resolución de problemas

La creación del ring puede devolver `ENOMEM`, `EPERM` o `ENOSYS` según los límites de memlock, la configuración de sysctl o el soporte del kernel. [El perfil seccomp predeterminado de Docker](https://docs.docker.com/engine/security/seccomp/) bloquea las llamadas al sistema de `io_uring`. Consulte [SETUP.md](./SETUP.md) para el diagnóstico y la resolución.

## Guía para el código que usa uring

El [ejemplo de E/S de archivos](./examples/file_io_test.go#L30) muestra cómo gestionar un ring desde `Start` hasta `Stop`. En el [ejemplo de un lote con resultados mixtos](./examples/completion_test.go#L22), `Read` devuelve `nil` para un archivo abierto solo para escritura. La CQE correspondiente indica `-EBADF` en `Res`. `Wait` cuenta todas las CQE que copia, incluidas las de las solicitudes fallidas. Revise cada entrada.

En [`code.hybscloud.com/iox`](./AGENTS.md#outcome-discipline), `iox.ErrWouldBlock` indica que para avanzar hay que esperar a que el recurso esté listo o tenga capacidad disponible. Compruebe primero la cantidad devuelta. Si `Multicast` devuelve `(k, iox.ErrWouldBlock)`, el ring ha aceptado los envíos a los primeros `k` destinos. Cuando haya espacio, vuelva a intentarlo solo con los destinos restantes.

En una solicitud multishot, `IORING_CQE_F_MORE` indica que pueden llegar más CQE. El protocolo de la aplicación determina si debe usar `iox.ErrMore` para señalar que la operación lógica sigue en curso. La suscripción conserva su contexto del pool hasta que se hayan procesado la CQE final de la solicitud original y cualquier CQE de cancelación encolada.

Antes de reintentar una operación, compruebe qué efectos ha tenido ya. Por ejemplo, `MsgRingFD` puede indicar `-EOVERFLOW` en el ring de origen después de instalar el archivo en el ring de destino. Consulte la [recuperación tras una transferencia de archivo](./agents/boundary/resources.md#inter-ring-file-transfers).

[Guía por operación](./agents/INDEX.md) · [Propiedad y verificación](./AGENTS.md)

## Ciclo de vida del ring

`New` crea un ring sin iniciar y sus pools de contextos. Con `MultiIssuers=false`, el valor predeterminado, mantenga la goroutine propietaria fijada a un hilo del sistema operativo desde antes de `Start` hasta que termine `Stop`. Llame a `Start` para registrar recursos y habilitar los envíos.

En este ejemplo, `file` está abierto para lectura. El búfer registrado pertenece al ring y su dirección permanece estable hasta `Stop`. Si la lectura se completa con éxito, `handle` procesa los bytes leídos antes de que se reutilice el búfer.

Si `Wait` devuelve `(0, iox.ErrWouldBlock)`, aún no hay ninguna finalización disponible. Mantenga el archivo abierto y conserve el búfer. Haga una pausa con `iox.Backoff` y vuelva a llamar a `Wait` sin repetir la solicitud de lectura.

Este ejemplo termina el proceso con `log.Fatal` ante errores irrecuperables. Un servicio debe conservar las solicitudes pendientes y procesar todas sus finalizaciones antes de liberar el ring.

```go
runtime.LockOSThread()
defer runtime.UnlockOSThread()

ring, err := uring.New(func(o *uring.Options) {
	o.Entries = uring.EntriesMedium
	o.NotifySucceed = true
})
if err != nil {
	log.Fatal(err)
}

if err := ring.Start(); err != nil {
	log.Fatal(err)
}

fd := iofd.FD(file.Fd()) // Prestado; file conserva la responsabilidad de Close.
buf := ring.RegisteredBuffer(0)
ctx := uring.PackDirect(uring.IORING_OP_READ, 0, 0, 0).WithFD(fd)
if err := ring.Read(ctx, buf); err != nil {
	log.Fatal(err)
}

var cqes [1]uring.CQEView // Only one request is outstanding.
var backoff iox.Backoff
for {
	n, err := ring.Wait(cqes[:])
	if err != nil && !iox.IsWouldBlock(err) {
		log.Fatal(err)
	}
	if n == 0 {
		backoff.Wait()
		continue
	}

	backoff.Reset()
	break
}

cqe := cqes[0]
if cqe.Op() != uring.IORING_OP_READ || cqe.FD() != fd {
	log.Fatalf("unexpected completion: op=%d fd=%d", cqe.Op(), cqe.FD())
}
runtime.KeepAlive(file) // Mantenga vivo al propietario del FD hasta que termine la lectura.
completionErr := cqe.Err()
if completionErr == nil {
	handle(buf[:int(cqe.Res)])
}
if err := ring.Stop(); err != nil {
	log.Fatal(err)
}
if completionErr != nil {
	log.Fatal(completionErr)
}
```

`Wait` envía las solicitudes pendientes antes de recoger las finalizaciones. Con la configuración predeterminada, también llama a `io_uring_enter` para que avance el trabajo diferido, aunque la cola de envío esté vacía. En un ring de un solo emisor, serialice `Wait`, `WaitDirect` y `WaitExtended` con las demás operaciones que acceden al estado de envío.

Antes de llamar a `Stop`, finalice todas las suscripciones multishot, espere a que terminen las operaciones en curso y procese todas las CQE pendientes. `Stop` es idempotente y cierra el ring de forma permanente.

## Tipos y operaciones

| Tipo                  | Papel                                                                                                             |
|-----------------------|-------------------------------------------------------------------------------------------------------------------|
| `Uring`               | Inicialización del anillo, envío, recolección de completados y métodos de operación                               |
| `Features` | Ancho de los SQE y capacidad de las colas del ring. Consulte `Uring.SupportsOpcode` para saber si el kernel admite un opcode. |
| `Options`             | Entradas del anillo, presupuesto de búferes registrados, escala de grupos de búferes y visibilidad de completados |
| `SQEContext` | Contexto de envío codificado en `user_data` |
| `CQEView`             | Descriptor copiado de completado con accesores decodificados y objetivos prestados según el modo                  |
| `ListenerOp`          | Manejador de una operación de creación de escucha con FD y auxiliares de accept                                   |
| `BundleIterator`      | Itera sobre búferes consumidos en una recepción agrupada                                                          |
| `BufferRing`          | Ring opaco de búferes provistos registrado explícitamente; `Add` prepara y `Advance` publica                     |
| `IncrementalReceiver` | Gestiona recepciones incrementales de buffer-ring (`IOU_PBUF_RING_INC`)                                           |
| `ZCTracker`           | Rastrea el ciclo de vida de notificación y fallback del envío de copia cero                                      |
| `ContextPools`        | Pools para contextos de envío indirectos y extendidos                                                             |
| `ZCRXReceiver`        | Ciclo de vida de recepción de copia cero sobre una cola RX de NIC                                                 |
| `ZCRXConfig`          | Configuración de una instancia de recepción ZCRX                                                                  |
| `ZCRXHandler`         | Interfaz de devolución de llamada para datos, errores y cierre ZCRX                                               |
| `ZCRXBuffer`          | Vista de recepción de copia cero con devolución gestionada por el llamador mediante la cola de reposición          |

Operaciones:

| Área | Métodos |
|------|---------|
| Socket | `TCP4Socket`, `TCP6Socket`, `UDP4Socket`, `UDP6Socket`, `UDPLITE4Socket`, `UDPLITE6Socket`, `SCTP4Socket`, `SCTP6Socket`, `UnixSocket`, `SocketRaw`, más variantes `*Direct` |
| Conexión | `Bind`, `Listen`, `Accept`, `AcceptDirect`, `Connect`, `Shutdown` |
| Socket I/O | `Receive`, `Send`, `ReceiveFixedFD`, `SendFixedFD`, `RecvMsg`, `SendMsg`, `SendMsgHeader`, `ReceiveBundle`, `ReceiveZeroCopy`, `Multicast`, `MulticastZeroCopy` |
| Multishot | `AcceptMultishot`, `ReceiveMultishot`, `SubmitAcceptMultishot`, `SubmitAcceptDirectMultishot`, `SubmitReceiveMultishot`, `SubmitReceiveBundleMultishot` |
| Archivo I/O | `Read`, `Write`, `ReadV`, `WriteV`, `ReadFixed`, `WriteFixed`, `ReadvFixed`, `WritevFixed` |
| Gestión arch. | `OpenAt`, `Close`, `Sync`, `Fallocate`, `FTruncate`, `Statx`, `RenameAt`, `UnlinkAt`, `MkdirAt`, `SymlinkAt`, `LinkAt` |
| Xattr | `FGetXattr`, `FSetXattr`, `GetXattr`, `SetXattr` |
| Transferencia | `Splice`, `Tee`, `Pipe`, `SyncFileRange`, `FileAdvise` |
| Timeout | `Timeout`, `TimeoutRemove`, `TimeoutUpdate`, `LinkTimeout` |
| Cancelación | `AsyncCancel`, `AsyncCancelFD`, `AsyncCancelOpcode`, `AsyncCancelAny`, `AsyncCancelAll` |
| Poll | `PollAdd`, `PollRemove`, `PollUpdate`, `PollAddLevel`, `PollAddMultishot`, `PollAddMultishotLevel` |
| Async | `EpollWait`, `FutexWait`, `FutexWake`, `FutexWaitV`, `Waitid` |
| Ring msg | `MsgRing`, `MsgRingFD`, `FixedFdInstall`, `FilesUpdate` |
| Cmd | `UringCmd`, `UringCmdInline`, `UringCmd128`, `Nop`, `Nop128` |

`UringCmdInline` copia hasta 80 bytes en una SQE ordinaria `IORING_OP_URING_CMD` y requiere `Options.SQE128`; no requiere compatibilidad con el opcode separado `IORING_OP_URING_CMD128`.

`WithUringCmdFlags` escribe la unión `uring_cmd_flags`. Para `IORING_URING_CMD_FIXED`, establezca el índice del búfer registrado con `sqeCtx.WithBufGroup`; para `IORING_URING_CMD_MULTISHOT`, establezca también `IOSQE_BUFFER_SELECT` y use el mismo campo de contexto como grupo de búferes proporcionados. Los dos flags son mutuamente excluyentes.

`Nop128` y `UringCmd128` requieren un ring creado con `Options.SQE128` y soporte del kernel para los opcodes correspondientes. Sin ambos, devuelven `ErrNotSupported`.

`PollAddLevel` y `PollAddMultishotLevel` siempre devuelven `ErrNotSupported`; io_uring de Linux no admite el indicador de nivel para `IORING_OP_POLL_ADD`.

`Uring.Close` envía `IORING_OP_CLOSE` sobre un descriptor de archivo destino. No es un método de desmontaje del ring.

### Elección del comando tras el arranque

Después de `Start`, `ring.SupportsOpcode(op)` consulta el resultado del sondeo inicial. `QueryOpcodes` indica los límites de los opcodes y las máscaras de flags. Un opcode por debajo del límite puede no estar admitido. Ambos comandos del ejemplo consultan los bytes sin leer en el socket TCP `fd`. Para usar el formato ampliado, compruebe el ancho de la entrada y el soporte del opcode antes del envío.

```go
useWide := wantWide && ring.Features.SQEBytes == 128 &&
	ring.SupportsOpcode(uring.IORING_OP_URING_CMD128)

ctx := uring.ForFD(int32(fd))
if useWide {
	return ring.UringCmd128(ctx, uring.SOCKET_URING_OP_SIOCINQ, nil)
}
return ring.UringCmd(ctx, uring.SOCKET_URING_OP_SIOCINQ, nil)
```

Si la llamada devuelve `nil`, la solicitud está en la cola. Lea el número de bytes o el error en la CQE correspondiente. Un fallo del comando no cambia el resultado del sondeo inicial.

Algunas opciones reutilizan opcodes existentes. Compruebe por separado la compatibilidad con los [búferes registrados para sockets](agents/recipes/buffers.md#registered-socket-buffers), los [argumentos inmediatos de los temporizadores](agents/recipes/lifecycle.md#timers-and-linked-deadlines) y [`RegisterBufRingWithMinLeft`](agents/recipes/buffers.md#incremental-receive).

## Transporte de contexto

`Multicast` selecciona automáticamente envíos ordinarios o de copia cero según el tamaño del mensaje y el número de destinos; `MulticastZeroCopy` usa umbrales menores para favorecer la copia cero. Ambos requieren un contexto Direct y devuelven `(submitted, error)`: `submitted` cuenta el prefijo de destinos aceptado. Ante contrapresión, continúe con los destinos restantes. Examine el código de operación y los indicadores de cada CQE, ya que una llamada reanudada puede seleccionar otra operación. Los envíos ordinarios de `Multicast` siguen `NotifySucceed`; los envíos de copia cero seleccionados y ambas rutas de `MulticastZeroCopy` conservan la evidencia de finalización y rechazan `IOSQE_CQE_SKIP_SUCCESS` explícito.

Si un envío de flujo es parcial, reintente solo los bytes pendientes de ese envío. Habilite las CQE de éxito para conocer el número de bytes de los envíos ordinarios. Mantenga los datos compartidos sin cambios hasta que todos los envíos aceptados los liberen. Un envío ordinario los libera al completarse. `SEND_ZC` requiere una CQE de datos final sin `IORING_CQE_F_MORE`, o bien la CQE de datos y su notificación correspondiente. [Ejemplo de envío a varios destinos](./examples/zerocopy_test.go)

En modo Direct, `SQEContext` codifica el código de operación, los indicadores de la SQE, el ID del grupo de búferes y el descriptor de archivo en 64 bits. Dos envíos pendientes con los mismos campos tienen el mismo `user_data`. Para atribuir cada resultado a un envío concreto, serialice esos envíos o envíelos por separado con contextos distintos que sigan vigentes.

```go
sqeCtx := uring.ForFD(int32(fd)).
	WithOp(uring.IORING_OP_RECV).
	WithBufGroup(groupID)
```

Los tres modos de contexto son:

| Modo | Representación | Uso típico |
|------|----------------|-----------|
| Direct | Carga inline de 64 bits | Ruta común de envío y recolección, sin asignaciones |
| Indirect | Puntero a `IndirectSQE` | Cuando 64 bits no bastan para el SQE completo |
| Extended | Puntero a `ExtSQE` | SQE completo más 64 bytes de datos de usuario |

En la ruta habitual, parta de `ForFD` o `PackDirect` y añada solo los bits que desee volver a observar tras el completado. `WithFlags` reemplaza el conjunto completo de marcas, por lo que conviene calcular la unión antes de invocarlo.

Cuando se necesiten metadatos del llamador que no caben en el layout directo de 64 bits, tome prestado un `ExtSQE`, escriba en su `UserData` mediante `Ctx*Of` o `ViewCtx*` y vuelva a empaquetarlo como `SQEContext`. Es preferible usar cargas escalares. Si una superposición sin procesar o una vista tipada almacena punteros de Go, interfaces, valores de función, slices, strings, maps, chans o structs que los contengan, mantenga las raíces vivas fuera de `UserData`, ya que el GC no rastrea esos bytes sin procesar.

```go
ext := ring.ExtSQE()
if ext == nil {
	return iox.ErrWouldBlock
}
meta := uring.CtxV1Of(ext)
meta.Val1 = requestSeq

sqeCtx := uring.PackExtended(ext)
fmt.Printf("sqe context mode=%d seq=%d\n", sqeCtx.Mode(), meta.Val1)
ring.PutExtSQE(ext)
```

`NewContextPools` devuelve pools listos para usar. El agotamiento del pool de contextos es independiente de la capacidad de la cola de envío. Devuelva cada contexto a su pool de origen cuando hayan terminado todas las finalizaciones de la solicitud y todos los accesos al contexto prestado. `Reset` limpia ambos pools e invalida los préstamos pendientes; llámelo solo tras detener todo acceso a los pools y completar las operaciones que usan sus contextos. Después de `Reset`, no acceda a los préstamos anteriores ni los devuelva.

### Despacho de completados con `CQEView`

Si `Wait` devuelve `iox.ErrWouldBlock`, no hay ninguna CQE lista. Si tiene éxito, despache las `n` CQE, incluidas las de solicitudes fallidas. En una solicitud local, `cqe.Context()` devuelve su token de envío. Use `cqe.Err()` para interpretar el resultado de una operación. En una notificación de envío sin copia, `Res` puede contener indicadores de uso. Los indicadores de la CQE describen la vida útil de la solicitud y de los búferes.

El emisor y el receptor reservan `messageID` para `MsgRing`. En el anillo de este ejemplo, todos los demás identificadores corresponden a solicitudes locales. Compruebe primero `messageID` y pase al manejador de mensajes el valor con signo de `Res` que envió el emisor, incluso si es negativo.

```go
var cqes [64]uring.CQEView
n, err := ring.Wait(cqes[:])
if err != nil {
	return err
}

for i := range n {
	cqe := cqes[i]
	if cqe.Context().Raw() == uint64(messageID) {
		handleMessage(cqe.Res)
		continue
	}
	if !cqe.IsNotification() && cqe.Res < 0 {
		fmt.Printf("completion failed: op=%d fd=%d: %v\n", cqe.Op(), cqe.FD(), cqe.Err())
	}
	if cqe.HasBuffer() {
		fmt.Printf("buffer id=%d\n", cqe.BufID())
	}
	// Route every CQE, including failures, so its owner can release resources.
	dispatch(ring, cqe)
}
```

Al completarse la operación, `CQEView` decodifica el modo de contexto correspondiente bajo demanda. Su descriptor escalar es una copia; los objetivos de los modos Indirect/Extended y los búferes prestados no deben sobrevivir más allá de su tiempo de vida documentado.

## Provisión de búferes

`uring` ofrece tres rutas prácticas para búferes. `Start` registra búferes fijos para la E/S de archivos y, cuando el kernel lo admite, de sockets. Los anillos de búferes provistos permiten que el kernel elija un búfer de recepción y devuelva su ID en el CQE. Las recepciones agrupadas siguen el orden de publicación, que puede diferir del orden numérico de los ID después del reciclaje. `Uring.BundleIterator` conserva ese orden. El constructor independiente `NewBundleIterator` requiere ID consecutivos módulo el tamaño del ring.

- búferes provistos de tamaño fijo mediante `ReadBufferSize` y `ReadBufferNum`
- grupos de búferes de varios tamaños mediante `MultiSizeBuffer`
- búferes registrados mediante `LockedBufferMem` y `RegisteredBuffer` para `ReadFixed`, `WriteFixed`, `ReceiveFixedFD` y `SendFixedFD`

En la mayoría de los sistemas, las funciones auxiliares de configuración ofrecen un punto de partida directo:

```go
opts := uring.OptionsForSystem(uring.MachineMemory4GB)
runtime.LockOSThread()
defer runtime.UnlockOSThread()

ring, err := uring.New(func(o *uring.Options) {
	*o = opts
})
if err != nil {
	return err
}
defer ring.Stop()
```

Utilice `OptionsForBudget` para partir de un presupuesto de memoria explícito, y `BufferConfigForBudget` para inspeccionar la distribución por niveles elegida para dicho presupuesto:

```go
cfg, scale := uring.BufferConfigForBudget(256 * uring.MiB)
fmt.Printf("buffer tiers=%+v scale=%d\n", cfg, scale)
```

Los rings incrementales explícitos se inicializan vacíos. Después de `Start`, elija un ID de grupo que no usen los grupos de búferes provistos configurados, prepare cada slice del almacenamiento y publique el lote:

```go
const (
	groupID = 60000
	entries = 8
	bufSize = 4096
)

backing := make([]byte, entries*bufSize)
bufRing, err := ring.RegisterBufRingIncremental(entries, groupID)
if err != nil {
	return err
}
for i := range entries {
	buf := backing[i*bufSize : (i+1)*bufSize]
	if err := bufRing.Add(buf, uint16(i), i); err != nil {
		return err
	}
}
if err := bufRing.Advance(entries); err != nil {
	return err
}

pool := uring.NewContextPools(entries)
receiver := uring.NewIncrementalReceiver(ring, pool, groupID, bufSize, backing, entries)
```

Si el kernel lo admite, sustituya la llamada de registro por `ring.RegisterBufRingWithMinLeft(entries, groupID, uring.IOU_PBUF_RING_INC, 64)` para retirar el búfer cuando queden menos de 64 bytes. Si quedan exactamente 64 bytes, siguen disponibles.

`BufferRing.Add` prepara las entradas; `BufferRing.Advance` las publica y transfiere su propiedad al kernel. Mantenga `backing` accesible. Procese las CQE de este receptor una sola vez y de forma serializada, en el orden de la CQ; el receptor mantiene un desplazamiento independiente para cada ID de búfer.

`IORING_CQE_F_BUF_MORE` indica que el kernel retiene el búfer seleccionado incluso después de completar la solicitud. Recíclelo solo cuando una CQE indique `IORING_CQE_F_BUFFER` sin `IORING_CQE_F_BUF_MORE` y haya terminado el acceso prestado. Un resultado cero o negativo también puede devolver un búfer. `Uring.Stop` es responsable de desmontar el buffer-ring.

`WriteFixed` escribe los bytes de un búfer registrado que se selecciona por su índice. Mantenga el archivo abierto y los bytes sin cambios hasta que se complete la operación. Si la CQE determina cuándo puede reutilizar el búfer, active `NotifySucceed` y deje `IOSQE_CQE_SKIP_SUCCESS` desactivado.

```go
buf := ring.RegisteredBuffer(0)
copy(buf, payload)

fd := iofd.FD(file.Fd()) // Prestado; file conserva la responsabilidad de Close.
ctx := uring.PackDirect(uring.IORING_OP_WRITE_FIXED, 0, 0, 0).WithFD(fd)
if err := ring.WriteFixed(ctx, 0, len(payload)); err != nil {
	return err
}
```

Para recibir en socket con selección de búfer por el kernel, pase `nil` como búfer de recepción y solicite la clase de tamaño deseada. La finalización indica qué búfer fue elegido:

```go
recvCtx := uring.PackDirect(uring.IORING_OP_RECV, 0, 0, 0)

if err := ring.Receive(recvCtx, &socketFD, nil, uring.WithReadBufferSize(uring.BufferSizeSmall)); err != nil {
	return err
}

// Más tarde, cuando Wait devuelva el CQE correspondiente:
if cqe.HasBuffer() {
	fmt.Printf("kernel selected group=%d id=%d\n", cqe.BufGroup(), cqe.BufID())
}
```

Una recepción agrupada puede consumir varios búferes provistos en una sola CQE. En un socket de flujo como el de este ejemplo, el kernel puede devolver un slot sin datos al llegar a EOF o producirse un error. Termine de leer la carga útil y llame a `Recycle` una sola vez entre todas las copias del iterador para devolver los slots consumidos.

```go
if err := ring.ReceiveBundle(recvCtx, &socketFD, uring.WithReadBufferSize(uring.BufferSizeSmall)); err != nil {
	return err
}

if it, ok := ring.BundleIterator(cqe, cqe.BufGroup()); ok {
	if it.TotalBytes() > 0 {
		for buf := range it.All() {
			handle(buf)
		}
	}
	if err := it.Recycle(ring); err != nil {
		return err
	}
}
```

Los búferes registrados requieren memoria fijada. Si el registro de búferes grandes falla, aumente `RLIMIT_MEMLOCK` o reduzca el presupuesto.

## Operaciones multishot y de escucha

`AcceptMultishot`, `ReceiveMultishot`, `SubmitAcceptMultishot`, `SubmitAcceptDirectMultishot`, `SubmitReceiveMultishot` y `SubmitReceiveBundleMultishot` envían operaciones de socket multishot.

El enrutamiento de CQE sigue a cargo del llamador. `ListenerOp.HandleCQE` avanza SOCKET → BIND → LISTEN e invoca los callbacks de configuración. `DecodeListenerCQE`, `PrepareListenerBind`, `PrepareListenerListen` y `SetListenerReady` siguen disponibles para el avance manual. Consulte la [guía del listener](agents/recipes/listener.md).

## Arquitectura de implementación

La frontera de implementación se define así:

1. `New` construye un ring del kernel deshabilitado, crea los pools de contexto y elige la estrategia de búferes.
2. `Start` registra los búferes y habilita el ring para la línea base fija de Linux 6.18+.
3. Las operaciones encoladas reservan una entrada en la SQ, rellenan la SQE y la publican.
4. `Wait` impulsa los envíos pendientes y copia las CQE antes de liberar sus entradas en la cola.
5. El llamador despacha esas finalizaciones, gestiona los reintentos y drena las operaciones en curso antes de llamar a `Stop`.

Las llamadas de registro síncronas devuelven el resultado al terminar. Por ejemplo, `RegisterFilesUpdate` puede devolver un recuento inferior al solicitado con un error `nil`.

## Frontera de ejecución

En una cola de finalización con eventos de distintos orígenes, use `Wait` e identifique el origen mediante `cqe.Context().Raw()` antes de interpretar `Res` o leer el contexto de una solicitud local. Una CQE de `MsgRing` en el ring de destino puede contener un valor negativo de la aplicación. En una cola reservada al modo Extended, `WaitExtended` devuelve el resultado, los indicadores y un `ExtSQE` prestado. Copie los campos del contexto que necesite más tarde antes de que se reutilice. [Contratos de finalización](agents/boundary/sqe-cqe.md#observation)

## Patrones para la capa de aplicación

`code.hybscloud.com/uring` expone los mecanismos orientados al kernel; la planificación, los reintentos, el seguimiento de conexiones y la interpretación del protocolo corresponden a las capas del llamador por encima de él. Los patrones siguientes describen la frontera que debe preservar un entorno de ejecución del llamador.

### Bucle de eventos propietario del ring

Fije la goroutine propietaria del ring predeterminado a un hilo del sistema antes de `Start` y manténgala en ese hilo hasta que termine `Stop`. Una vez enviadas las solicitudes, el propietario llama a `Wait` para recoger sus resultados.

```go
cqes := make([]uring.CQEView, 64)
var backoff iox.Backoff
for {
	select {
	case <-stop:
		// El llamador cancela y drena las solicitudes activas antes de detener el ring.
		return nil
	default:
	}

	n, err := ring.Wait(cqes)
	switch iox.Classify(err) {
	case iox.OutcomeOK:
		backoff.Reset()
		for i := range n {
			dispatch(ring, cqes[i])
		}
	case iox.OutcomeWouldBlock:
		backoff.Wait()
	case iox.OutcomeFailure:
		return err
	}
}
```

Aunque `Wait` tenga éxito, el lote puede contener un CQE de una operación fallida. Despache los `n` CQE. Si hay solicitudes que reintentar, revíselas entre sondeos, incluso cuando la CQ esté vacía. [Reintentar un accept gestionado](agents/recipes/stream.md#rearm-a-managed-accept)

### Ciclo de vida de suscripciones multishot

Una operación multishot genera un flujo de CQEs hasta que el kernel envía uno final (sin `IORING_CQE_F_MORE`). El código de ejecución del llamador encamina cada CQE por la suscripción devuelta antes de pasar al resto del despachador:

```go
accepting := true
handler := uring.NewMultishotSubscriber().
	OnStep(func(step uring.MultishotStep) uring.MultishotAction {
		if step.Err != nil {
			return uring.MultishotStop
		}
		connFD := iofd.FD(step.CQE.Res)
		if accepting {
			registerConnection(connFD)
		} else if err := connFD.Close(); err != nil {
			log.Print(err)
		}
		return uring.MultishotContinue
	}).
	OnStop(func(err error, cancelled bool) {
		if accepting && !cancelled {
			queueAcceptRetry(err)
		}
	})

sub, err := ring.AcceptMultishot(acceptCtx, handler.Handler())
if err != nil {
	return err
}

// Despacho en el mismo bucle de finalización serializado. Si el código llamador
// conserva CQE copiadas más allá de ese bucle, debe mantener su propio estado de ruta.
for i := range n {
	if sub.HandleCQE(cqes[i]) {
		continue
	}
	dispatch(ring, cqes[i])
}
```

`queueAcceptRetry` registra el resultado final para el propietario del ring. Durante `OnStop`, la suscripción anterior aún puede retener el último contexto Extended. Tras procesar el lote de CQE, el propietario decide si el resultado y el estado del listener justifican otro accept. Si `AcceptMultishot` devuelve `iox.ErrWouldBlock`, el reintento queda pendiente. [Reactivar un accept gestionado](agents/recipes/stream.md#rearm-a-managed-accept)

Cada llamada a `OnStep` observa un `MultishotStep`: devuelva `MultishotContinue` para mantener el flujo activo o `MultishotStop` para solicitar la cancelación. Si las devoluciones de llamada permanecen habilitadas hasta la observación terminal, `OnStop` se ejecuta como máximo una vez con el error final y la bandera `cancelled`; en el propio paso, `step.Cancelled` distingue en el límite el veredicto específico `-ECANCELED` del kernel del resto de fallos. Estas funciones corresponden a `MultishotHandler.OnMultishotStep` y `MultishotHandler.OnMultishotStop`; también puede implementar esa interfaz directamente. `HandleCQE` sirve para el despacho inmediato en el bucle de finalización serializado del llamador; si el código llamador conserva CQE copiadas más allá de ese bucle, debe mantener su propio estado de ruta y rechazar observaciones de suscripciones ya retiradas. En los rings predeterminados de emisor único (`MultiIssuers=false`), llame a `Cancel` / `Unsubscribe` desde el propietario fijado a un hilo del sistema operativo y serialícelos con envío, `Wait`, `WaitDirect`, `WaitExtended`, `Stop` y `ResizeRings`. Los rings con `MultiIssuers=true` serializan los SQE de cancelación mediante la ruta de envío compartida.

Dirija cada CQE de cancelación encolada al `HandleCQE` de la misma suscripción o a su manejador extendido, incluso después de `SubscriptionStopped` o `OnStop`. Un fallo de envío o una llamada sin efecto no crea una nueva obligación de CQE de cancelación. La suscripción posee ambos contextos y devuelve el original a su pool solo tras procesar la CQE terminal original, despachar la cancelación y finalizar su envío. No devuelva estos contextos manualmente. El [ejemplo de recepción](./examples/multishot_test.go) muestra la finalización natural y la cancelación solicitada por el manejador.

Para dejar de admitir conexiones, el propietario del bucle establece `accepting = false` antes de llamar a `sub.Cancel()`. El manejador de pasos cierra los sockets que se acepten después. Tras `Unsubscribe`, el despachador se hace cargo de cada socket aceptado cuya devolución de llamada se haya suprimido. [Sockets aceptados](agents/boundary/resources.md#accepted-sockets)

### Estado por conexión con contextos tipados

Un contexto Extended puede conservar una referencia al estado de la conexión durante un envío. Este ejemplo requiere `NotifySucceed` activado e `IOSQE_CQE_SKIP_SUCCESS` desactivado para que un `Send` exitoso produzca la CQE que permite devolver el contexto al pool.

```go
type ConnState struct {
	Addr    netip.AddrPort
	Created int64
}

ext := ring.ExtSQE()
if ext == nil {
	return iox.ErrWouldBlock
}
ctx := uring.Ctx1V1Of[ConnState](ext)
ctx.Ref1 = connState
ctx.Val1 = sequenceNumber

sqeCtx := uring.PackExtended(ext)
if err := ring.Send(sqeCtx, &fd, payload); err != nil {
	ring.PutExtSQE(ext)
	return err
}
```

Al recibir la CQE de `SEND` correspondiente, copie la referencia a la conexión y el número de secuencia antes de devolver el contexto al pool.

```go
ext := cqe.ExtSQE()
ctx := uring.Ctx1V1Of[ConnState](ext)
conn := ctx.Ref1
seq := ctx.Val1
ring.PutExtSQE(ext)
```

Mantenga las raíces de punteros Go activas accesibles fuera de `UserData`. El GC no rastrea esos bytes crudos. El conjunto de raíces sidecar adjunto a cada slot `ExtSQE` se encarga de esto para los protocolos internos multishot y de escucha, pero el código de ejecución del llamador que coloca refs tipados debe mantenerlos accesibles de forma independiente.

### Composición de plazos

Para que un temporizador independiente solo termine al vencer el plazo, use `ring.Timeout(ctx, d, uring.WithCount(0))`. El contador predeterminado es uno, por lo que otra operación que se complete puede hacer que el temporizador devuelva cero antes de vencer. Al expirar, devuelve `-ETIME`. [Temporizadores y plazos enlazados](./agents/recipes/lifecycle.md#timers-and-linked-deadlines)

Si el kernel admite el valor en nanosegundos directamente en la SQE, use `ring.Timeout(ctx, d, uring.WithTimeoutFlags(uring.IORING_TIMEOUT_IMMEDIATE_ARG), uring.WithCount(0))`. Cambia la codificación de la duración y se conserva el resultado al vencer el plazo.

`LinkTimeout` aplica un plazo a la SQE anterior marcada con `IOSQE_IO_LINK`. Con un ring ya iniciado y un único propietario, compruebe la capacidad y encole ambas SQE seguidas, antes de cualquier otro envío o llamada a `Wait`. El recuento devuelto indica cuántas solicitudes siguen pendientes de recogida. Use un búfer de recepción no vacío y mantenga estable su dirección hasta recibir la CQE de recepción. Asigne un `pairID` distinto a cada par pendiente. Reutilícelo después de procesar ambas CQE y las respuestas a las operaciones de control que hagan referencia al par.

```go
func queueReceiveWithTimeout(ring *uring.Uring, pairID uint16, fd iofd.FD, buf []byte, d time.Duration) (int, error) {
	if ring.SQAvailable() < 2 {
		return 0, iox.ErrWouldBlock
	}
	recvCtx := uring.PackDirect(uring.IORING_OP_RECV, uring.IOSQE_IO_LINK, pairID, int32(fd))
	if err := ring.ReceiveFD(recvCtx, fd, buf); err != nil {
		return 0, err
	}
	timeoutCtx := uring.PackDirect(uring.IORING_OP_LINK_TIMEOUT, 0, pairID, 0)
	if err := ring.LinkTimeout(timeoutCtx, d); err != nil {
		return 1, err
	}
	return 2, nil
}
```

Si recibe `iox.ErrWouldBlock` y no se encoló ninguna solicitud, haga avanzar el ring antes de reintentar el par. Si solo se encoló la recepción, envíela al kernel antes de añadir otro trabajo y conserve `buf` hasta que termine. Si ambas se encolaron, recoja las dos CQE. Al vencer el plazo se intenta cancelar la recepción. El resultado de la recepción consta en su propia CQE. [Dos plazos de recepción en el mismo socket](./examples/receive_deadline_linux_test.go)

## Patrones de uso en TCP

Los siguientes son los flujos más cortos, pensados para leerse junto con las pruebas:

| Escenario     | API principales                                                  | Referencia                                                                        |
|---------------|------------------------------------------------------------------|-----------------------------------------------------------------------------------|
| Servidor echo | `ListenerManager`, `AcceptMultishot`, `ReceiveMultishot`, `Send` | `listener_example_test.go`, `examples/multishot_test.go`, `examples/echo_test.go` |
| Cliente       | `TCP4Socket`, `Connect`, `Send`, `Receive`                       | `socket_integration_linux_test.go`                                                |

### Servidor echo TCP

`ListenerManager` envía la solicitud SOCKET inicial. Pase cada CQE de configuración a `listenerOp.HandleCQE` para invocar los callbacks y enviar BIND y LISTEN automáticamente. Si devuelve `iox.ErrWouldBlock`, procese el anillo y reintente el SQE preparado con `ring.SubmitExtended(uring.PackExtended(listenerOp.Ext()))`; no vuelva a procesar el CQE. Empiece a aceptar conexiones cuando `OnListening` confirme el éxito.

```go
acceptSub, err := listenerOp.AcceptMultishot(acceptHandler)
if err != nil {
	return err
}
```

Conserve `acceptSub` en el bucle que despacha las CQE del listener. Por cada conexión aceptada, su propietario guarda `iofd.FD(step.CQE.Res)` como `clientFD`. Si el envío de la solicitud de recepción devuelve `iox.ErrWouldBlock`, conserve ese FD y reintente solo la recepción. Ciérrelo si abandona la conexión.

```go
recvCtx := uring.ForFD(int32(clientFD)).WithBufGroup(readGroup)
recvSub, err := ring.ReceiveMultishot(recvCtx, recvHandler)
if err != nil {
	return err
}
```

Para detener una suscripción, llame a `Cancel` y siga despachando hasta procesar su CQE terminal y la CQE de cancelación, si se envió. Drene cada suscripción admitida antes de cerrar su descriptor o detener el ring. [El ejemplo de escucha](./listener_example_test.go) muestra la configuración y el cierre completos; los [ejemplos multishot](./examples/multishot_test.go) y de [echo](./examples/echo_test.go) cubren el flujo de conexión.

### Cliente TCP

Cree el socket, espere el completado de `IORING_OP_SOCKET` y convierta el FD devuelto en un `iofd.FD` para usarlo con `Connect`, `Send` y `Receive`.

```go
clientCtx := uring.PackDirect(uring.IORING_OP_SOCKET, 0, 0, 0)
if err := ring.TCP4Socket(clientCtx); err != nil {
	return err
}

// After Wait returns the matching SOCKET CQE:
if err := socketCQE.Err(); err != nil {
	return err
}
clientFD := iofd.NewFD(int(socketCQE.Res))

connectCtx := uring.PackDirect(uring.IORING_OP_CONNECT, 0, 0, int32(clientFD))
if err := ring.Connect(connectCtx, remoteAddr); err != nil {
	return err
}

// Wait for a successful CONNECT CQE before sending.
sendCtx := uring.PackDirect(uring.IORING_OP_SEND, 0, 0, int32(clientFD))
if err := ring.Send(sendCtx, &clientFD, payload); err != nil {
	return err
}

// Check the SEND CQE and retry only any unsent suffix.
recvCtx := uring.PackDirect(uring.IORING_OP_RECV, 0, 0, int32(clientFD))
if err := ring.Receive(recvCtx, &clientFD, buf); err != nil {
	return err
}
// Wait for the RECV CQE before reading or reusing buf.
```

Para el `Send` de esta secuencia, active `NotifySucceed` y deje `IOSQE_CQE_SKIP_SUCCESS` desactivado. Use `Wait` para recoger cada CQE antes de la siguiente operación que dependa de ella. Conserve los datos hasta que termine el envío y reintente solo los bytes pendientes si el envío fue parcial. [Cliente TCP](./examples/socket_test.go) · [Ejemplos de eco](./examples/echo_test.go)

## Recepción de copia cero (ZCRX)

`ZCRXReceiver` gestiona la recepción de copia cero desde una cola RX de hardware de NIC mediante `io_uring`.

El receptor requiere un único emisor, ejecución diferida de tareas y CQE de 32 bytes (`IORING_SETUP_CQE32`). `Options` no expone esta opción. En los rings creados con `New`, `NewZCRXReceiver` devuelve `ErrInvalidParam` si falla la validación de `ZCRXConfig` y `ErrNotSupported` en caso contrario.

El despachador necesita el desplazamiento de los datos recibidos, situado en la segunda mitad de cada CQE. Las copias que devuelven `Wait` y `WaitExtended` lo omiten.

Deje `ChunkSize` en cero para solicitar el tamaño de página del sistema. Un tamaño explícito requiere `ZCRX_FEATURE_RX_PAGE_SIZE` y debe ser una potencia de dos igual o superior al tamaño de página del sistema.

Con `UseHugePages`, elija para `AreaSize` un múltiplo del tamaño de página grande predeterminado del sistema. Esta opción no modifica `ChunkSize`.

### Ciclo de vida

1. `NewZCRXReceiver` comprueba el soporte del kernel con `QueryZCRX`, mapea el área de recepción y el ring de reposición y luego registra la cola de la interfaz. Linux proporciona los búferes iniciales. El ring de reposición empieza vacío.
2. `Start` envía una operación multishot `RECV_ZC` con un contexto extendido. Mantenga el socket abierto hasta que el receptor termine de procesar sus CQE.
3. En la ruta de despacho de CQE, los completados ZCRX se enrutan al `ZCRXHandler`:
    - `OnData` entrega un `ZCRXBuffer` que apunta al área mapeada por la NIC. Llame a `Release` al terminar; la publicación correcta en la cola de reposición devuelve el slot al kernel. Si devuelve `iox.ErrWouldBlock`, conserve el búfer y reintente la liberación más tarde en la ruta de CQE. Un búfer EOF de longitud cero no tiene identidad de reposición y se libera sin publicar una entrada. Devuelva `false` para solicitar una parada de mejor esfuerzo.
    - `OnError` entrega errores de CQE. Devuelva `false` para solicitar una parada de mejor esfuerzo.
    - `OnStopped` se ejecuta una vez al procesar la CQE final de recepción. Puede quedar pendiente la CQE de cancelación.
4. Para terminar la recepción antes de tiempo, llame a `Stop`. Si devuelve `iox.ErrWouldBlock`, haga avanzar el ring y vuelva a llamar a `Stop` si `Active()` sigue devolviendo `true`. Siga despachando las CQE de recepción y la de cancelación, si la hay, a sus respectivos manejadores extendidos hasta que `Stopped()` devuelva `true`.
5. Termine de usar todos los búferes entregados. Drene y detenga el ring propietario y luego llame a `Close` para liberar ambos mapeos.

### Máquina de estados

```
Idle → Active → Retiring → Stopped
Idle → Active → Stopping → Retiring → Stopped
```

Si falla el envío de la cancelación, el receptor permanece en `Active` y ese intento no genera ninguna CQE. `Close` es idempotente.

### Contrato del manejador

- `OnData` y `OnError` se invocan en serie desde el goroutine de despacho de CQE.
- `Release` es de productor único; llámelo exclusivamente desde el goroutine de despacho.
- `Stop` solo debe llamarse cuando se garantice que no hay concurrencia con el despacho de CQE. Se trata de un contrato de serialización del lado del llamador.

## Ejemplos

Los tests ejecutables de `examples/` enseñan preparación → envío → finalización → liberación mediante llamadas directas a la API pública. Empiece por los contextos y la E/S de archivos; después estudie las reglas de propiedad en los ejemplos de sockets y multishot.

- [context_test.go](./examples/context_test.go): contextos Direct, Indirect y Extended; decodificación de finalizaciones y devolución de contextos prestados
- [completion_test.go](./examples/completion_test.go): errores de envío frente a errores de finalización, identidad de peticiones y recogida de lotes con resultados mixtos
- [file_io_test.go](./examples/file_io_test.go): lectura y escritura de archivos, lectura por bloques hasta EOF y envío por lotes
- [file_lifecycle_test.go](./examples/file_lifecycle_test.go): abrir, escribir, sincronizar y cerrar un archivo mediante completaciones
- [vectored_io_test.go](./examples/vectored_io_test.go): lectura y escritura scatter/gather
- [fixed_buffers_test.go](./examples/fixed_buffers_test.go): búferes registrados y E/S con búferes fijos
- [buffer_ring_test.go](./examples/buffer_ring_test.go): recepción agrupada e incremental y reciclaje de búferes
- [socket_test.go](./examples/socket_test.go): creación del socket cliente, finalización de la conexión y envío del sufijo pendiente
- [echo_test.go](./examples/echo_test.go): eco TCP, E/S parcial de streams y datagramas UDP
- [multishot_test.go](./examples/multishot_test.go): finalizaciones repetidas de accept/receive y recogida tras la cancelación
- [zerocopy_test.go](./examples/zerocopy_test.go): envíos zero-copy, selección automática de multicast y seguimiento separado del resultado y la liberación
- [poll_test.go](./examples/poll_test.go): observación de disponibilidad y cancelación de poll
- [timeout_linux_test.go](./examples/timeout_linux_test.go): expiración, cancelación y timeouts enlazados
- [splice_tee_test.go](./examples/splice_tee_test.go): transferencias splice y tee guiadas por finalizaciones

En la raíz del paquete, [listener_example_test.go](./listener_example_test.go) muestra la preparación automática SOCKET → BIND → LISTEN y multishot accept; [socket_integration_linux_test.go](./socket_integration_linux_test.go) cubre TCP connect/send.

## Notas operativas

- Active `NotifySucceed` para conservar por defecto los CQE de operaciones exitosas de tipo escritura. Los flags explícitos `IOSQE_CQE_SKIP_SUCCESS` siguen aplicándose.
- `ring.Features` informa de las entradas reales de SQ y CQ, el ancho de la ranura SQE y el orden de bytes que usa este paquete al interpretar `user_data`.
- La configuración predeterminada `MultiIssuers=false` solicita `SINGLE_ISSUER` + `DEFER_TASKRUN` y evita la sincronización de envíos compartidos. El propietario debe llamar a `runtime.LockOSThread` antes de `Start`, permanecer fijado al hilo hasta `Stop` y serializar los envíos, las esperas, el redimensionamiento y la liberación del ring. Seleccione `MultiIssuers=true` (`COOP_TASKRUN`) para compartir los envíos o permitir la migración entre hilos del sistema operativo.
- `EpollWait` requiere que `timeout` sea `0`; use `LinkTimeout` cuando necesite un plazo.
- Devuelva los contextos al pool solo cuando hayan terminado todas las finalizaciones de la petición y los accesos prestados.
- Tras llamar a `ListenerOp.Close`, `FD()` devuelve `-1`. Una operación `BIND` o `LISTEN` pendiente mantiene abierto el socket hasta que se decodifique su CQE. Procese con `HandleCQE` cualquier CQE de configuración pendiente y vuelva a llamar a `Close` para devolver el `ExtSQE` prestado al pool. [Despacho manual](agents/recipes/listener.md)

## Soporte de plataforma

La implementación que usa el kernel requiere Go 1.27+ y Linux 6.18+. La versión para Darwin incluye un simulador en espacio de usuario para parte de la API compartida. La integración continua compila los destinos Darwin y verifica el comportamiento del kernel en Linux nativo.

## Licencia

MIT, vea [LICENSE](./LICENSE).

©2026 [Hayabusa Cloud Co., Ltd.](https://code.hybscloud.com/)
