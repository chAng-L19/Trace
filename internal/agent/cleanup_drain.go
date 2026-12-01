package agent

import (
	"context"
	"errors"
	"time"
)

type cleanupAttempt struct {
	done chan struct{}
	err  error // Published by closing done.
}

// CloseAfterDrain shares the worker shutdown allowance with the caller's
// pre-wait. drained closes when producers have actually exited; nil means
// there are no external producers. Expiry is not a cleanup receipt.
func (a *Agent) CloseAfterDrain(parent context.Context, drained <-chan struct{}) error {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if drained != nil {
		select {
		case <-drained:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for ctx.Err() == nil {
		state := a.mcpState
		state.closeMu.Lock()
		attempt := state.closing
		owner := attempt == nil
		if owner {
			attempt = &cleanupAttempt{done: make(chan struct{})}
			state.closing = attempt
			go func() {
				attempt.err = a.closeDrained(ctx)
				state.closeMu.Lock()
				state.closing = nil
				close(attempt.done)
				state.closeMu.Unlock()
			}()
		}
		state.closeMu.Unlock()
		select {
		case <-attempt.done:
			if !owner && (errors.Is(attempt.err, context.DeadlineExceeded) || errors.Is(attempt.err, context.Canceled)) {
				continue
			}
			return attempt.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return ctx.Err()
}

func (a *Agent) closeDrained(ctx context.Context) error {
	a.mcpState.mu.Lock()
	a.mcpState.closed = true
	a.mcpState.mu.Unlock()
	stopErr := a.StopWorkers(ctx)
	if ctx.Err() != nil {
		return errors.Join(ctx.Err(), stopErr)
	}
	if stopErr != nil && a.HasActiveWorkers() {
		return stopErr
	}
	// Descendant cleanup errors can converge; cache only our transport result.
	a.mcpState.mu.Lock()
	defer a.mcpState.mu.Unlock()
	if !a.mcpState.finished {
		for _, client := range a.mcpClients {
			a.mcpState.err = errors.Join(a.mcpState.err, client.Close())
		}
		a.mcpClients = nil
		a.mcpState.finished = true
	}
	return errors.Join(stopErr, a.mcpState.err)
}
