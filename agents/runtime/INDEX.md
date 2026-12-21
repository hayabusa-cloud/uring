# Runtime Roles

<a id="caller-runtime-packages"></a>

`uring` uses `iox` directly. Choose the other packages by the decisions your caller makes. The caller supplies the adapters, schedules submissions, dispatches CQEs and owns cancellation and resource release.

| Caller decision | Package | Next action |
|-----------------|---------|-------------|
| What did this call commit? | [iox](iox.md) | Account for the count in its own units. Classify the error and identify what remains pending. |
| How do I continue from one matched reply? | [kont](kont.md) | Resume the pending suspension once and drive its successor, if any. |
| Which action follows from events so far? | [tempo](tempo.md) | Keep each `Step(event)` successor. Read `Observe()` before publishing a receipt or deciding which terminal reply is still due. |
| May I submit or deliver now? | [cove](cove.md) | Check the original route and current grant at each guarded offer. Recheck a pending delivery after a wait. |
| Which request or route owns this reply? | [takt](takt.md) | Match one-shot tokens with `Loop`. Route repeated events with `SubscriptionLoop` using the original token and generation. |
| Can this endpoint take its next action? | [sess](sess.md) | Try the send, receive or choice. On `iox.ErrWouldBlock`, keep its suspension for retry after peer progress. |

Give each pending action one owner. When a turn ends, schedule unfinished runnable work again. For blocked work, arrange a wake on the event or deadline that can unblock it. Recheck the condition after registering the wake if the event can race with registration. Let the [idle runner](../boundary/integration.md#waiting-and-backoff) handle waiting.

[Follow a socket write through receipt delivery](../recipes/protocol.md#deliver-a-write-receipt). Check each contract at the module revision your caller uses. [Package ownership](../boundary/integration.md) · [Source requirements](../verify.md#read-sources)
