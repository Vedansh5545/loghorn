package duckstore

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
)

// modelNamed is a model whose view memory.main.which holds name.
func modelNamed(name string) []string {
	return []string{"CREATE OR REPLACE VIEW memory.main.which AS SELECT '" + name + "' AS name"}
}

func whichModel(ctx context.Context, e *Engine) (string, error) {
	var name string
	err := e.DB().QueryRowContext(ctx, "SELECT name FROM memory.main.which").Scan(&name)
	return name, err
}

func memoryEngine(t *testing.T) *Engine {
	t.Helper()
	e, err := OpenMemory(config.Input{}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}

// holdModel runs a WithModel call on the model name that stays in its fn
// until release is called.
func holdModel(t *testing.T, e *Engine, name string) (release func()) {
	t.Helper()
	in, out, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- e.WithModel(context.Background(), modelNamed(name), nil, func() error {
			close(in)
			<-out
			return nil
		})
	}()
	select {
	case <-in:
	case err := <-done:
		t.Fatalf("the holding call ended: %v", err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			close(out)
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(release)
	return release
}

// TestWithModelSameModelTogether: a call on the model in place doesn't wait
// for the one running.
func TestWithModelSameModelTogether(t *testing.T) {
	e := memoryEngine(t)
	release := holdModel(t, e, "a")
	done := make(chan error, 1)
	go func() {
		done <- e.WithModel(context.Background(), modelNamed("a"), nil, func() error { return nil })
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		release() // else Cleanup's Close waits for it
		t.Fatal("a call on the same model waited for the one running")
	}
}

// TestWithModelWaitEnds: a call that needs another model waits for the one
// running no longer than its context, and leaves the lock usable.
func TestWithModelWaitEnds(t *testing.T) {
	e := memoryEngine(t)
	release := holdModel(t, e, "a")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- e.WithModel(ctx, modelNamed("b"), nil, func() error {
			t.Error("fn ran on a model it had to wait for")
			return nil
		})
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrModelBusy) {
			t.Fatalf("got %v, want ErrModelBusy and the deadline", err)
		}
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("the wait outlived its deadline")
	}
	release()
	err := e.WithModel(context.Background(), modelNamed("b"), nil, func() error {
		if name, err := whichModel(context.Background(), e); name != "b" || err != nil {
			t.Errorf("model %q (%v), want b", name, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestWithModelKeepsItsModel: calls on different models at once each see
// their own model all through fn.
func TestWithModelKeepsItsModel(t *testing.T) {
	e := memoryEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := range 8 {
		want := fmt.Sprintf("m%d", i%3)
		wg.Go(func() {
			for range 40 {
				err := e.WithModel(ctx, modelNamed(want), nil, func() error {
					for range 2 {
						if name, err := whichModel(ctx, e); err != nil || name != want {
							return fmt.Errorf("model %q (%v), want %s", name, err, want)
						}
					}
					return nil
				})
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
}

// TestWithModelPastDeadline: a call whose time ran out before it came to the
// lock blames no other call when none is running.
func TestWithModelPastDeadline(t *testing.T) {
	e := memoryEngine(t)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for _, name := range []string{"a", "b"} {
		err := e.WithModel(ctx, modelNamed(name), nil, func() error { return ctx.Err() })
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrModelBusy) {
			t.Fatalf("got %v, want only the deadline", err)
		}
	}
}
