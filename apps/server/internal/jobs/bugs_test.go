package jobs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

func TestRecover(t *testing.T) {
	work := func(f func()) (err error) {
		defer Recover(&err)
		f()
		return errors.New("returned")
	}
	if err := work(func() { panic("nil map") }); err == nil || err.Error() != "a bug stopped it (nil map)" {
		t.Errorf("after a panic: err = %v", err)
	}
	if err := work(func() {}); err == nil || err.Error() != "returned" {
		t.Errorf("without one: err = %v", err)
	}
}

func TestGroup(t *testing.T) {
	var g Group
	var finished atomic.Int32
	for i := range 3 {
		g.Go(func() {
			if i == 1 {
				panic("node 1")
			}
			finished.Add(1)
		})
	}
	// Wait returns the panic, once the others have finished
	err := g.Wait()
	if err == nil || err.Error() != "a bug stopped it (node 1)" || finished.Load() != 2 {
		t.Errorf("err = %v, %d goroutines finished", err, finished.Load())
	}
	// Raised in the job's goroutine, Recover gives it back as it is
	if got := func() (got error) {
		defer Recover(&got)
		panic(err)
	}(); got != err {
		t.Errorf("Recover gave %v", got)
	}

	var calm Group
	calm.Go(func() {})
	if err := calm.Wait(); err != nil {
		t.Errorf("err = %v", err)
	}
}

func TestTogether(t *testing.T) {
	waits := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	why := errors.New("the disk is full")
	if err := Together(t.Context(), waits, func(context.Context) error { return why }, waits); err != why {
		t.Errorf("the first that failed is %v", err)
	}
	// One that panics ends the others too
	if err := Together(t.Context(), waits, func(context.Context) error { panic("nil map") }); err == nil || err.Error() != "a bug stopped it (nil map)" {
		t.Errorf("after a panic: %v", err)
	}
	stopped, stop := context.WithCancelCause(t.Context())
	stop(why)
	if err := Together(stopped, waits); err != why {
		t.Errorf("once stopped: %v", err)
	}
	if err := Together(t.Context(), func(context.Context) error { return nil }); err != nil {
		t.Errorf("err = %v", err)
	}
}
