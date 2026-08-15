package monitor

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amirrezakm/zeroone/internal/system"
)

// resetJournalState clears the package-level cache so each test starts cold.
// Without it a repeat run (go test -count=2) is served from the previous
// run's cache and the runner is never invoked.
func resetJournalState() {
	journalMu.Lock()
	journalCache = map[string]journalResult{}
	journalInFlight = map[string]*journalCall{}
	journalMu.Unlock()
}

// countingRunner records how many journalctl executions actually happened and
// the peak number running at once.
type countingRunner struct {
	mu      sync.Mutex
	calls   int32
	current int32
	peak    int32
	delay   time.Duration
}

func (r *countingRunner) Run(ctx context.Context, name string, args ...string) (system.Result, error) {
	atomic.AddInt32(&r.calls, 1)
	cur := atomic.AddInt32(&r.current, 1)
	r.mu.Lock()
	if cur > r.peak {
		r.peak = cur
	}
	r.mu.Unlock()
	time.Sleep(r.delay)
	atomic.AddInt32(&r.current, -1)
	return system.Result{Stdout: "ok"}, nil
}

// Concurrent callers asking for the same window must share one scan instead
// of each spawning their own journalctl.
func TestReadJournalCoalescesConcurrentCallers(t *testing.T) {
	resetJournalState()
	r := &countingRunner{delay: 40 * time.Millisecond}
	args := []string{"-u", "xray", "--since", "coalesce-test"}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := readJournal(context.Background(), r, args...)
			if err != nil {
				t.Errorf("readJournal: %v", err)
			}
			if out != "ok" {
				t.Errorf("out = %q, want %q", out, "ok")
			}
		}()
	}
	wg.Wait()
	if got := atomic.LoadInt32(&r.calls); got != 1 {
		t.Fatalf("journalctl ran %d times, want 1", got)
	}
}

// A repeat within JournalTTL is served from cache rather than rescanning.
func TestReadJournalReusesRecentResult(t *testing.T) {
	resetJournalState()
	r := &countingRunner{}
	args := []string{"-u", "xray", "--since", "ttl-test"}
	for i := 0; i < 3; i++ {
		if _, err := readJournal(context.Background(), r, args...); err != nil {
			t.Fatalf("readJournal: %v", err)
		}
	}
	if got := atomic.LoadInt32(&r.calls); got != 1 {
		t.Fatalf("journalctl ran %d times, want 1", got)
	}
}

// Different windows cannot be coalesced, but they must still not run
// concurrently: overlapping scans are what saturated the disk in production.
func TestReadJournalSerializesDistinctWindows(t *testing.T) {
	resetJournalState()
	r := &countingRunner{delay: 25 * time.Millisecond}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := readJournal(context.Background(), r, "-u", "xray", "--since", fmt.Sprintf("serialize-test-%d", i)); err != nil {
				t.Errorf("readJournal: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if got := atomic.LoadInt32(&r.calls); got != 6 {
		t.Fatalf("journalctl ran %d times, want 6 (distinct windows)", got)
	}
	r.mu.Lock()
	peak := r.peak
	r.mu.Unlock()
	if peak != 1 {
		t.Fatalf("peak concurrent journalctl = %d, want 1", peak)
	}
}

// A cancelled context must not leave followers blocked forever.
func TestReadJournalCancelledContext(t *testing.T) {
	resetJournalState()
	r := &countingRunner{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := readJournal(ctx, r, "-u", "xray", "--since", "cancel-test"); err == nil {
		t.Fatal("want error from cancelled context, got nil")
	}
}
