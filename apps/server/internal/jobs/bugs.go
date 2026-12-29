package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
)

// BugError is a panic a job recovered from, with where it happened logged already.
type BugError struct{ Value any }

func (e *BugError) Error() string { return fmt.Sprintf("a bug stopped it (%v)", e.Value) }

func bug(p any) *BugError {
	slog.Error("job hit a bug", "panic", p, "stack", string(debug.Stack()))
	return &BugError{p}
}

// Recover, deferred in a job's Work, turns a panic into *err, so a job that hits a bug fails as one that errs does:
// River tries it again, and its last try marks its run failed. Unrecovered, the panic would leave the run waiting or
// running for good.
func Recover(err *error) {
	p := recover()
	if p == nil {
		return
	}
	// Raised again from a Group, which logged where it happened
	if e, ok := p.(error); ok {
		if b, ok := errors.AsType[*BugError](e); ok {
			*err = b
			return
		}
	}
	*err = bug(p)
}

// Group runs a job's work on each node in goroutines of its own. A panic in one would crash the whole worker, as
// River recovers only the job's own goroutine, so Group catches it and Wait returns it, once the others are done.
type Group struct {
	wg  sync.WaitGroup
	mu  sync.Mutex
	err *BugError
}

// Go runs f in a goroutine of its own.
func (g *Group) Go(f func()) {
	g.wg.Go(func() {
		defer func() {
			if p := recover(); p != nil {
				b := bug(p)
				g.mu.Lock()
				defer g.mu.Unlock()
				if g.err == nil {
					g.err = b
				}
			}
		}()
		f()
	})
}

// Wait waits for every goroutine to return, and returns the first one's panic as a *BugError, if one panicked.
func (g *Group) Wait() error {
	g.wg.Wait()
	if g.err != nil {
		return g.err
	}
	return nil
}

// Together runs each of the functions in a goroutine of its own, and returns once all are done. The first that fails ends the
// others, through their context, and is what it returns.
func Together(ctx context.Context, each ...func(context.Context) error) error {
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	var g Group
	for _, f := range each {
		g.Go(func() {
			// Of one that panics, which Wait returns
			failed := errors.New("a bug stopped another")
			defer func() {
				if failed != nil {
					end(failed)
				}
			}()
			failed = f(ctx)
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	return context.Cause(ctx)
}
