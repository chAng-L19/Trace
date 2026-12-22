package web

import (
	"context"

	"trace/internal/agent"
)

// Only activity is a read-only projection. Verification/report/graph routes
// still use canonical source validation; no cached verified badge leaks here.
func (s *Server) activityWorkspace(projection agent.ActivityProjection, includeWorkers bool) (any, error) {
	return s.activityWorkspaceContext(context.Background(), projection, includeWorkers)
}

func (s *Server) activityWorkspaceContext(ctx context.Context, projection agent.ActivityProjection, includeWorkers bool) (any, error) {
	// Collapsed activity, events and message pages never touch child Runs.
	var activity []agent.WorkerActivity
	var tree *[]agent.WorkerTreeNode
	if includeWorkers {
		rows, nodes, err := s.store.ActivityWorkerTreeContext(ctx, projection)
		if err != nil {
			return nil, err
		}
		activity, tree = rows, &nodes
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	view := boundedWorkspace(projection, activity)
	view.CurrentPhase = projection.CurrentPhase
	view.WorkerTree = tree
	view.Totals = projection.Totals
	view.Projection = "activity"
	view.HelpRequests = projection.HelpRequests
	view.Evidence = nil
	view.EvidenceChains = nil
	view.EvidenceChainRefs = nil
	view.Assets = nil
	view.Relations = nil
	view.Checks = nil
	view.Findings = nil
	view.Compactions = nil
	view.WorkerContext = nil
	view.WorkerCheckpoint = nil
	view.WorkerSettlement = nil
	return view, nil
}

// The Store already resolved ownership, selected the page and trimmed all
// bodies before detaching this projection. Filter related records once, without
// rebuilding the page or copying tool payloads that are only read by JSON.
func boundedWorkspace(p agent.ActivityProjection, workers []agent.WorkerActivity) workspaceView {
	snap := p.Snapshot
	view := workspaceView{Snapshot: snap, MessagesPage: p.MessagesPage, EventTotal: snap.Run.EventSeq, WorkerActivity: workers}
	view.Prompt = ""
	view.Snapshot.Messages = nil
	view.Messages = make([]workspaceMessage, len(snap.Messages))
	pageRequests := make(map[string]bool, len(snap.Messages))
	for i, m := range snap.Messages {
		meta := p.MessagePreviews[m.ID]
		view.Messages[i] = workspaceMessage{Message: m, Preview: meta.Preview, ContentBytes: meta.ContentBytes, ThinkingBytes: meta.ThinkingBytes}
		if m.RequestID != "" {
			pageRequests[m.RequestID] = true
		}
	}
	view.Requests = make([]agent.ModelRequest, 0, min(len(snap.Requests), len(pageRequests)+1))
	for _, r := range snap.Requests {
		if pageRequests[r.ID] || r.ID == snap.Requests[len(snap.Requests)-1].ID {
			r.Messages, r.MessageRefs, r.Tools, r.ContextManifest = nil, nil, nil, nil
			view.Requests = append(view.Requests, r)
		}
	}
	view.Responses = make([]agent.ResponseRecord, 0, min(len(snap.Responses), len(pageRequests)+1))
	for i, r := range snap.Responses {
		if pageRequests[r.RequestID] || i == len(snap.Responses)-1 {
			view.Responses = append(view.Responses, r)
		}
	}
	view.Actions = make([]agent.Action, 0, len(snap.Actions))
	for _, a := range snap.Actions {
		if pageRequests[a.RequestID] || a.Result == nil || a.Status == "uncertain" {
			view.Actions = append(view.Actions, a)
		}
	}
	// Display pages carry a committed watermark, not the event ledger.
	view.Events = []agent.Event{}
	return view
}
