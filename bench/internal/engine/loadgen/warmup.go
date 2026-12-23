package loadgen

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/servtuner/servtuner/bench/internal/engine"
)

const (
	// minimumWarmupVerdict is the fewest failed warmup requests that say the
	// target answers nothing: a handful could be a blip.
	minimumWarmupVerdict = 10
	// warmupVerdictGrace is how long the run waits, when everything finished so
	// far failed, for the warmup requests still in flight. The last one is sent
	// just before warmup ends, so even an instant refusal may still be due.
	warmupVerdictGrace = 2 * time.Second
	warmupVerdictPoll  = 10 * time.Millisecond
)

// unreachableClasses are the error classes of a target that never sent a response.
var unreachableClasses = []string{ErrorTimeout, ErrorConnectionRefused, ErrorTLS, ErrorDNS, ErrorConnection}

// warmupOutcome is what the warmup requests said about the target.
type warmupOutcome struct {
	// pending counts the warmup requests sent or due and not yet recorded.
	pending atomic.Int64
	// answered: some request got a 2xx response.
	answered atomic.Bool
	mutex    sync.Mutex
	classes  map[string]int
	detail   string // the first message the target gave
}

func (w *warmupOutcome) failed(result outcome) {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	if w.classes == nil {
		w.classes = map[string]int{}
	}
	w.classes[result.errorClass]++
	if w.detail == "" {
		w.detail = result.errorDetail
	}
}

// checkWarmup ends the run before its ladder when every warmup request failed:
// the ladder would measure nothing. It returns when the next phase starts,
// which is end unless it had to wait for requests in flight. A target that
// answered any request, or that still owes an answer, gets its ladder. So does
// a shard of a sharded run, which sees only its share of the requests.
func (r *runState) checkWarmup(end time.Time) (time.Time, error) {
	if r.engine.options.ShardCount > 1 || r.engine.counters.warmupErrors.Load() == 0 || r.warmup.answered.Load() {
		return end, nil
	}
	deadline := r.engine.now().Add(warmupVerdictGrace)
	for r.warmup.pending.Load() > 0 && !r.warmup.answered.Load() && r.engine.now().Before(deadline) {
		if err := sleepUntil(r.pacingCtx, r.engine.now, r.engine.now().Add(warmupVerdictPoll)); err != nil {
			return end, err
		}
	}
	if now := r.engine.now(); now.After(end) {
		end = now
	}
	requests := r.engine.counters.warmupRequests.Load()
	if r.warmup.pending.Load() > 0 || r.warmup.answered.Load() || requests < minimumWarmupVerdict {
		return end, nil
	}
	return end, r.warmup.failure(requests)
}

// failure says that every warmup request failed, and how. It wraps
// engine.ErrTargetUnreachable when no request got any response.
func (w *warmupOutcome) failure(requests int64) error {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	names := make([]string, 0, len(w.classes))
	isUnreachable := true
	for name := range w.classes {
		names = append(names, name)
		isUnreachable = isUnreachable && slices.Contains(unreachableClasses, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		if w.classes[a] != w.classes[b] {
			return w.classes[b] - w.classes[a]
		}
		return strings.Compare(a, b)
	})
	for i, name := range names {
		names[i] = fmt.Sprintf("%s %d", name, w.classes[name])
	}
	reason := fmt.Sprintf("all %d warmup requests failed (%s), so the run stopped before its first stage", requests, strings.Join(names, ", "))
	if w.detail != "" {
		reason += fmt.Sprintf("; the target said %q", w.detail)
	}
	if isUnreachable {
		return fmt.Errorf("%w: %s", engine.ErrTargetUnreachable, reason)
	}
	return fmt.Errorf("%s", reason)
}
