package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
)

// workerTreeSubscribers shares only registration and commit publication with
// scheduling. Neither a display read nor an SSE reconnect moves a model cursor.
type workerTreeSubscribers struct {
	through int
	readers map[chan struct{}]struct{}
}

// Called after commit under eventViewMu. Never read the Store on this path.
func (d *workerTreeSubscribers) notify(events []Event, through int) {
	previous := d.through
	d.through = through
	// A change without an event (e.g. ownership or deletion) also matters.
	// Stream fragments, on the other hand, do not move an activity clock.
	changed := through <= previous || len(events) == 0
	// The JSON append path can publish the input batch without assigned
	// sequences. Limit by the committed high-water delta, not the input IDs.
	for i := len(events) - 1; !changed && i >= 0 && len(events)-i <= through-previous; i-- {
		switch events[i].Type {
		case "model_stream", "tool_output", "tool_progress", "mcp_progress":
		default:
			changed = true
		}
	}
	if !changed {
		return
	}
	for signal := range d.readers {
		select {
		case signal <- struct{}{}:
		default:
		}
	}
}

// WorkerTreeWatch coalesces post-commit hints for one expanded SSE connection.
// Its owner calls Refresh and Close serially. It pins no descendant event view.
type WorkerTreeWatch struct {
	store   *Store
	root    string
	changed chan struct{}
	members map[string]bool
	stamp   [sha256.Size]byte
}

// WatchWorkerTree installs subscriptions before the initial SSE handshake.
func (s *Store) WatchWorkerTree(ctx context.Context, root string) (*WorkerTreeWatch, error) {
	w := &WorkerTreeWatch{store: s, root: root, changed: make(chan struct{}, 1), members: make(map[string]bool)}
	w.subscribe(root)
	if _, err := w.Refresh(ctx); err != nil {
		w.Close()
		return nil, err
	}
	return w, nil
}

// Changes signals that the visible projection may have changed.
func (w *WorkerTreeWatch) Changes() <-chan struct{} { return w.changed }

func (w *WorkerTreeWatch) subscribe(id string) {
	if _, bound := w.members[id]; bound {
		return
	}
	s := w.store
	s.eventViewMu.Lock()
	defer s.eventViewMu.Unlock()
	d := &s.schedulingEntryLocked(id).display
	if d.readers == nil {
		d.readers = make(map[chan struct{}]struct{})
	}
	d.readers[w.changed] = struct{}{}
	w.members[id] = len(d.readers) == 1
}

// Only the first display reader seeds the display cursor. A reconnect may
// not advance it past a commit that another connection has not seen yet.
func (w *WorkerTreeWatch) seed(id string, through int) {
	if !w.members[id] {
		return
	}
	w.members[id] = false
	s := w.store
	s.eventViewMu.Lock()
	defer s.eventViewMu.Unlock()
	d := &s.scheduling[id].display
	d.through = max(d.through, through)
}

func (w *WorkerTreeWatch) prune(keep map[string]bool) {
	s := w.store
	for id := range w.members {
		if keep[id] {
			continue
		}
		s.eventViewMu.Lock()
		entry := s.scheduling[id]
		delete(entry.display.readers, w.changed)
		if len(entry.display.readers) == 0 {
			entry.display = workerTreeSubscribers{}
			if len(entry.readers) == 0 {
				delete(s.scheduling, id)
			}
		}
		s.eventViewMu.Unlock()
		delete(w.members, id)
	}
}

// Close releases only this display reader, including after a cancelled read.
func (w *WorkerTreeWatch) Close() { w.prune(nil) }

// Refresh follows current ownership before emitting an anonymous hint. A
// heartbeat can run the same comparison for writers from a different Store.
func (w *WorkerTreeWatch) Refresh(ctx context.Context) (bool, error) {
	p, err := w.store.ActivityWorkspaceContext(ctx, w.root)
	if err != nil {
		return false, err
	}
	walk := workerTreeWalk{store: w.store, beforeRead: w.subscribe}
	nodes, err := walk.project(ctx, p)
	if err != nil {
		return false, err
	}
	w.prune(walk.seen)
	w.seed(w.root, p.Snapshot.Run.EventSeq)
	for _, node := range nodes {
		if node.Available {
			w.seed(node.SourceRunID, node.SourceEventSequence)
		}
	}
	raw, err := json.Marshal(nodes)
	if err != nil {
		return false, err
	}
	stamp := sha256.Sum256(raw)
	changed := stamp != w.stamp
	w.stamp = stamp
	return changed, nil
}
