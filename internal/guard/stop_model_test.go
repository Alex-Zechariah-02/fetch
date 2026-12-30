// Random stops, with requests, an archiver and a disk that take their time and
// callers that come at any moment, compared with what the stop's rules say.

package guard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
	"pgregory.net/rapid"
)

// stopPlan is one stop: how long after its start each worker still works, and when
// each caller asks. The first caller starts the stop.
type stopPlan struct {
	requests []time.Duration
	refusals int
	archiver time.Duration
	disk     time.Duration
	callers  []time.Duration
}

func (p stopPlan) end() time.Duration {
	end := p.archiver
	for _, one := range p.requests {
		end = max(end, one)
	}
	if len(p.requests)+p.refusals > 0 {
		end = max(end, p.disk)
	}
	return end
}

// run performs the plan and returns each rule that it broke.
func (p stopPlan) run(t *testing.T) (broken error) {
	var mu sync.Mutex
	check := func(holds bool, format string, values ...any) {
		if !holds {
			mu.Lock()
			defer mu.Unlock()
			broken = errors.Join(broken, fmt.Errorf(format, values...))
		}
	}
	dir := t.TempDir()
	cfg := logSettings(Storage{})
	started := time.Now()
	cfg.syncFile = afterOpening(func(file *os.File) error {
		<-time.After(time.Until(started.Add(p.disk)))
		return syncActive(file)
	})
	l, err := openLog(t.Context(), filepath.Join(dir, LogFile("orders")), cfg)
	if err != nil {
		t.Fatal(err)
	}
	l.archive = newArchiver(l, Storage{Archive: filepath.Join(dir, "archive")})
	l.archive.cancel = func() { time.AfterFunc(p.archiver, func() { close(l.archive.done) }) }
	g := &Guard{api: "orders", log: l}
	g.start()
	var workers sync.WaitGroup
	for _, lasts := range p.requests {
		check(l.producers.enter(), "a request was refused before the stop")
		workers.Go(func() {
			<-time.After(lasts)
			l.note(&record{Kind: kindHandled})
			l.producers.leave()
		})
	}
	for range p.refusals {
		g.refusals.count("ingress", "192.0.2.7")
	}
	end, late := p.end(), p.end() > CloseWait
	for i, delay := range p.callers {
		workers.Go(func() {
			<-time.After(delay)
			err := g.Close()
			at := time.Since(started)
			check(at == max(delay, min(end, CloseWait)), "caller %d came at %v and returned at %v, the stop ended at %v", i, delay, at, end)
			check((err == nil) == !late, "caller %d got %v at %v from a stop that ended at %v", i, err, at, end)
			if at < end {
				other, err := securitylog.Own(l.path)
				check(errors.Is(err, securitylog.ErrHeld), "a second open at %v = %v, the stop ended at %v", at, err, end)
				if other != nil {
					check(other.Close() == nil, "the second owner did not close")
				}
			}
			check(!l.producers.enter(), "a producer entered during the stop")
		})
	}
	workers.Wait()
	<-l.ended
	first, second := l.result(), g.Close()
	check((first == nil) == !late && errors.Is(second, first), "the final result is %v, then %v", first, second)
	rs := records(t, dir)
	summaries := min(p.refusals, 1)
	check(count(rs, kindHandled) == len(p.requests) && count(rs, kindSummary) == summaries && len(rs) == len(p.requests)+summaries, "the log holds %v", rs)
	return broken
}

func TestStopModel(t *testing.T) {
	t.Parallel()
	moments := rapid.SampledFrom([]time.Duration{0, time.Second, CloseWait - time.Millisecond, CloseWait + time.Millisecond, 2 * CloseWait})
	rapid.Check(t, func(r *rapid.T) {
		p := stopPlan{
			requests: rapid.SliceOfN(moments, 0, 4).Draw(r, "requests"),
			refusals: rapid.IntRange(0, 3).Draw(r, "refusals"),
			archiver: moments.Draw(r, "archiver"),
			disk:     moments.Draw(r, "disk"),
			callers:  append([]time.Duration{0}, rapid.SliceOfN(moments, 0, 3).Draw(r, "callers")...),
		}
		var broken error
		synctest.Test(t, func(t *testing.T) { broken = p.run(t) })
		if broken != nil {
			r.Fatal(broken)
		}
	})
}
