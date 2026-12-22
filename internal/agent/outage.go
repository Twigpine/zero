package agent

import (
	"context"
	"fmt"
	"math/rand"
	"time"

	"github.com/Twigpine/zero/internal/trace"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// A network drop in the middle of a run (Wi-Fi roaming, a VPN reconnecting, a
// laptop waking up) lasts longer than the provider's own quick connect retries.
// The failed request never left this host, so sending it again once the network
// is back costs nothing, while ending the run throws away all the work so far.
//
// Vars, not consts, so tests can shrink them.
var (
	// outageWaitBase is the first wait, doubled on every further attempt.
	outageWaitBase = 5 * time.Second
	// outageWaitMax caps one wait, so the run resumes within about a minute of
	// the network coming back.
	outageWaitMax = time.Minute
	// outageWaitTotal bounds the sum of the waits for one request. The time spent
	// trying to connect is not counted, so that a machine that slept through the
	// limit still gets another try when it wakes up.
	outageWaitTotal = 30 * time.Minute
)

// ShrinkOutageWaitsForTest makes the waits a few milliseconds long and returns a
// function that restores them.
func ShrinkOutageWaitsForTest() func() {
	base, limit, total := outageWaitBase, outageWaitMax, outageWaitTotal
	outageWaitBase, outageWaitMax, outageWaitTotal = time.Millisecond, 2*time.Millisecond, 5*time.Second
	return func() { outageWaitBase, outageWaitMax, outageWaitTotal = base, limit, total }
}

// outageWaiter collects model streams and waits out a network outage when the
// request provably never reached the provider.
type outageWaiter struct {
	options Options
	// reached records that a request in this run got through to the current
	// provider. Until then a failed connection is more likely a wrong host or a
	// server that is not running, and the run fails right away.
	reached bool
}

// collect drains stream. If the request behind it was never sent and an earlier
// one got through, it waits and sends the same request again until it goes
// through, the context is cancelled, or outageWaitTotal is used up. In the last
// two cases it returns the failure that started the outage; callers check ctx
// themselves.
func (w *outageWaiter) collect(ctx context.Context, provider Provider, request zeroruntime.CompletionRequest, stream <-chan zeroruntime.StreamEvent, opts zeroruntime.CollectOptions) zeroruntime.CollectedStream {
	collected := w.collectOnce(ctx, stream, opts)
	first := collected
	var waited time.Duration
	for attempt := 1; collected.ErrorNotSent && w.reached; attempt++ {
		wait := outageWaitFor(attempt)
		if ctx.Err() != nil || waited+wait > outageWaitTotal {
			return first
		}
		waited += wait
		w.options.Trace.Counter(trace.CounterReconnectCount, 1)
		w.notify(fmt.Sprintf("cannot reach the model provider, trying again in %s", wait.Round(time.Second)))
		if sleepWithContext(ctx, wait) != nil {
			return first
		}
		retryStream, err := streamWithReconnect(ctx, provider, request, reconnectNoticeFor(w.options))
		if err != nil {
			return zeroruntime.CollectedStream{Error: err.Error()}
		}
		collected = w.collectOnce(ctx, retryStream, opts)
	}
	return collected
}

func (w *outageWaiter) notify(message string) {
	if w.options.OnNotice != nil {
		w.options.OnNotice(message)
	} else if w.options.OnReasoning != nil {
		w.options.OnReasoning("\n[" + message + "]\n")
	}
}

func (w *outageWaiter) collectOnce(ctx context.Context, stream <-chan zeroruntime.StreamEvent, opts zeroruntime.CollectOptions) zeroruntime.CollectedStream {
	span := w.options.Trace.Span(trace.SpanGeneration)
	defer span.End()
	collected := zeroruntime.CollectStreamWithOptions(ctx, stream, opts)
	if !collected.ErrorNotSent {
		w.reached = true
	}
	return collected
}

// outageWaitFor is the wait before a 1-based attempt: exponential, capped, plus
// up to 25% jitter so runs that lost the same network do not all come back at
// the same moment.
func outageWaitFor(attempt int) time.Duration {
	wait := outageWaitBase
	for i := 1; i < attempt && wait < outageWaitMax; i++ {
		wait *= 2
	}
	wait = min(wait, outageWaitMax)
	return wait + time.Duration(rand.Int63n(int64(wait/4)+1))
}
