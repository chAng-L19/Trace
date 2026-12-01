package agent

import (
	"context"
	"sync"
)

type mcpLifecycle struct {
	closeMu  sync.Mutex // Never held across I/O.
	closing  *cleanupAttempt
	mu       sync.Mutex
	closed   bool
	finished bool
	err      error
}

// CloseMCP first settles worker cleanup, then closes parent-owned transports.
// A timeout leaves transports available for a subsequent cleanup attempt.
func (a *Agent) CloseMCP() error {
	return a.CloseAfterDrain(context.Background(), nil)
}
