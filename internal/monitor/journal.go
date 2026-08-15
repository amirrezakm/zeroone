package monitor

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/amirrezakm/zeroone/internal/system"
)

// JournalTTL is how long one journalctl result is reused before a fresh scan
// is allowed. The presence tracker, the session enforcer and every panel
// request ask for overlapping windows within seconds of each other, so
// serving those from a single scan is what keeps journalctl off the disk.
const JournalTTL = 15 * time.Second

// journalCacheKeep bounds the result cache. Window sizes come from a handful
// of call sites plus a caller-supplied "seconds", so without pruning a client
// could grow the map by passing arbitrary windows.
const journalCacheKeep = 4 * JournalTTL

type journalResult struct {
	out string
	err error
	at  time.Time
}

type journalCall struct {
	done chan struct{}
	res  journalResult
}

var (
	journalMu       sync.Mutex
	journalCache    = map[string]journalResult{}
	journalInFlight = map[string]*journalCall{}

	// journalSem allows a single journalctl process at a time across the
	// whole daemon, regardless of which window each caller wants.
	journalSem = make(chan struct{}, 1)
)

// readJournal runs journalctl under two guards:
//
//   - per-argument single flight plus a JournalTTL cache, so duplicate
//     requests share one scan instead of each spawning their own;
//   - a process-wide semaphore, so scans for *different* windows queue rather
//     than run concurrently.
//
// Both matter because journalctl mmaps the journal. On a host with slow
// storage a scan can outlive the interval that scheduled it; without these
// guards the analytics loop, the presence tracker and panel requests stack
// scans on top of each other until the disk saturates and xray starves.
func readJournal(ctx context.Context, runner system.Runner, args ...string) (string, error) {
	// Bail before registering any work: an abandoned panel request must
	// never be the reason a new journal scan starts.
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if runner == nil {
		runner = system.ExecRunner{Timeout: 6 * time.Second}
	}
	key := strings.Join(args, "\x00")

	journalMu.Lock()
	if r, ok := journalCache[key]; ok && time.Since(r.at) < JournalTTL {
		journalMu.Unlock()
		return r.out, r.err
	}
	if c, ok := journalInFlight[key]; ok {
		journalMu.Unlock()
		select {
		case <-c.done:
			return c.res.out, c.res.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	c := &journalCall{done: make(chan struct{})}
	journalInFlight[key] = c
	journalMu.Unlock()

	// Always publish the result and wake followers, even on early return.
	defer func() {
		journalMu.Lock()
		journalCache[key] = c.res
		delete(journalInFlight, key)
		for k, r := range journalCache {
			if time.Since(r.at) > journalCacheKeep {
				delete(journalCache, k)
			}
		}
		journalMu.Unlock()
		close(c.done)
	}()

	select {
	case journalSem <- struct{}{}:
		defer func() { <-journalSem }()
	case <-ctx.Done():
		c.res = journalResult{err: ctx.Err(), at: time.Now()}
		return "", ctx.Err()
	}

	// A scan may have completed while this caller waited for the semaphore.
	journalMu.Lock()
	cached, ok := journalCache[key]
	journalMu.Unlock()
	if ok && time.Since(cached.at) < JournalTTL {
		c.res = cached
		return cached.out, cached.err
	}

	res, err := runner.Run(ctx, "journalctl", args...)
	c.res = journalResult{out: res.Stdout, err: err, at: time.Now()}
	return c.res.out, c.res.err
}
