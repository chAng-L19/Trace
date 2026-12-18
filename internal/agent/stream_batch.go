package agent

import (
	"context"
	"strings"
	"sync"
	"time"
)

// Buffer payload rather than provider frame count: tiny token frames can coalesce
// while a commit is blocked. Backlog is 128 KiB/64 fragments, batches are 64 KiB;
// one indivisible provider frame may exceed the byte bound. Accepted data is never dropped.
func modelStreamBatch(ctx context.Context, cancel context.CancelFunc, persist func([]StreamDelta) error) (func(StreamDelta) error, func() error) {
	ticker := time.NewTicker(200 * time.Millisecond)
	return modelStreamBatchTicks(ctx, cancel, persist, ticker.C, ticker.Stop)
}

func modelStreamBatchTicks(ctx context.Context, cancel context.CancelFunc, persist func([]StreamDelta) error, ticks <-chan time.Time, stopTicks func()) (func(StreamDelta) error, func() error) {
	const batchBytes = 64 << 10
	const backlogBytes = 2 * batchBytes
	var mu sync.Mutex
	var backlog []*streamDeltaBuffer
	queuedBytes := 0
	closed := false
	ready := make(chan struct{}, 1)
	space := make(chan struct{}, 1)
	done := make(chan struct{})
	var persistErr error
	size := func(d StreamDelta) int { return len(d.Text) + len(d.ID) + len(d.Name) + len(d.Arguments) }
	appendDelta := func(deltas []*streamDeltaBuffer, delta StreamDelta) []*streamDeltaBuffer {
		if len(deltas) > 0 {
			last := deltas[len(deltas)-1]
			if last.kind == delta.Kind && last.index == delta.Index && last.size()+size(delta) <= batchBytes {
				last.append(delta)
				return deltas
			}
		}
		buffer := &streamDeltaBuffer{kind: delta.Kind, index: delta.Index}
		buffer.append(delta)
		return append(deltas, buffer)
	}

	take := func() ([]StreamDelta, bool) {
		mu.Lock()
		defer mu.Unlock()
		n, bytes := 0, 0
		for n < len(backlog) && (n == 0 || bytes+backlog[n].size() <= batchBytes) {
			bytes += backlog[n].size()
			n++
		}
		batch := make([]StreamDelta, n)
		for i, buffer := range backlog[:n] {
			batch[i] = buffer.delta()
		}
		copy(backlog, backlog[n:])
		clear(backlog[len(backlog)-n:])
		backlog = backlog[:len(backlog)-n]
		queuedBytes -= bytes
		if n > 0 {
			select {
			case space <- struct{}{}:
			default:
			}
		}
		return batch, closed && len(backlog) == 0
	}
	go func() {
		defer close(done)
		defer stopTicks()
		var pending []*streamDeltaBuffer
		bytes := 0
		flush := func() bool {
			if len(pending) == 0 {
				return true
			}
			batch := make([]StreamDelta, len(pending))
			for i, buffer := range pending {
				batch[i] = buffer.delta()
			}
			persistErr = persist(batch)
			if persistErr != nil {
				cancel()
				return false
			}
			pending, bytes = nil, 0
			return true
		}
		for {
			due := false
			select {
			case <-ready:
			case <-ticks:
				due = true
			}
			for {
				select {
				case <-ticks:
					due = true
				default:
				}
				batch, finished := take()
				for _, delta := range batch {
					if len(pending) > 0 && bytes+size(delta) > batchBytes && !flush() {
						return
					}
					pending = appendDelta(pending, delta)
					bytes += size(delta)
					if (bytes >= batchBytes || len(pending) >= 256) && !flush() {
						return
					}
				}
				if finished {
					flush()
					return
				}
				if due && !flush() {
					return
				}
				due = false
				if len(batch) == 0 {
					break
				}
			}
		}
	}()
	emit := func(delta StreamDelta) error {
		for {
			select {
			case <-done:
				return persistErr
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			mu.Lock()
			merging := len(backlog) > 0 && backlog[len(backlog)-1].kind == delta.Kind && backlog[len(backlog)-1].index == delta.Index && backlog[len(backlog)-1].size()+size(delta) <= batchBytes
			if !closed && (len(backlog) == 0 || queuedBytes+size(delta) <= backlogBytes && (len(backlog) < 64 || merging)) {
				backlog = appendDelta(backlog, delta)
				queuedBytes += size(delta)
				mu.Unlock()
				select {
				case ready <- struct{}{}:
				default:
				}
				return nil
			}
			mu.Unlock()
			select {
			case <-done:
				return persistErr
			case <-ctx.Done():
				return ctx.Err()
			case <-space:
			}
		}
	}
	return emit, func() error {
		mu.Lock()
		closed = true
		mu.Unlock()
		select {
		case ready <- struct{}{}:
		default:
		}
		<-done
		return persistErr
	}
}

// A buffer is owned by the backlog mutex until take removes it. Builders avoid
// copying the complete accumulated prefix for every tiny provider frame; no
// buffer is mutated after its strings are handed to the persistence goroutine.
type streamDeltaBuffer struct {
	kind                      string
	index                     int
	text, id, name, arguments strings.Builder
}

func (b *streamDeltaBuffer) append(d StreamDelta) {
	b.text.WriteString(d.Text)
	b.id.WriteString(d.ID)
	b.name.WriteString(d.Name)
	b.arguments.WriteString(d.Arguments)
}

func (b *streamDeltaBuffer) size() int {
	return b.text.Len() + b.id.Len() + b.name.Len() + b.arguments.Len()
}

func (b *streamDeltaBuffer) delta() StreamDelta {
	return StreamDelta{Kind: b.kind, Index: b.index, Text: b.text.String(), ID: b.id.String(), Name: b.name.String(), Arguments: b.arguments.String()}
}
