// Package pool is a fixed-size instance pool that discards an instance after
// any call error (trap, timeout, memory exhaustion) and lazily replaces it,
// as docs/design/runtime.md §3.12 proposes.
package pool

import (
	"context"
	"sync/atomic"
)

// Pool hands each instance to one goroutine at a time.
type Pool[T any] struct {
	slots     chan *T // nil entry = discarded instance, rebuilt on borrow
	factory   func(context.Context) (T, error)
	closer    func(T)
	Discarded atomic.Int64
}

// New pre-warms size instances.
func New[T any](ctx context.Context, size int, factory func(context.Context) (T, error), closer func(T)) (*Pool[T], error) {
	p := &Pool[T]{slots: make(chan *T, size), factory: factory, closer: closer}
	for range size {
		inst, err := factory(ctx)
		if err != nil {
			p.Close()
			return nil, err
		}
		p.slots <- &inst
	}
	return p, nil
}

// Do borrows an instance, runs fn and returns it. An error from fn discards
// the instance.
func (p *Pool[T]) Do(ctx context.Context, fn func(T) error) error {
	var slot *T
	select {
	case slot = <-p.slots:
	case <-ctx.Done():
		return ctx.Err()
	}
	if slot == nil {
		inst, err := p.factory(ctx)
		if err != nil {
			p.slots <- nil
			return err
		}
		slot = &inst
	}
	if err := fn(*slot); err != nil {
		p.closer(*slot)
		p.Discarded.Add(1)
		p.slots <- nil
		return err
	}
	p.slots <- slot
	return nil
}

// Close closes idle instances. Callers must have returned every instance.
func (p *Pool[T]) Close() {
	for {
		select {
		case slot := <-p.slots:
			if slot != nil {
				p.closer(*slot)
			}
		default:
			return
		}
	}
}
