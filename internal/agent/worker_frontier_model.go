package agent

import (
	"context"
	"errors"
)

// Only the conversation loop advances business dispatch. Evidence review,
// compaction and report-only calls share the Provider but not that lifecycle.
// A dispatch diagnostic is archived separately from the Provider outcome.
func (a *Agent) completeConversation(ctx context.Context, id string, request ModelRequest) (ModelResponse, error, error) {
	var stop func() error
	var dispatchErr error
	if request.Purpose == "" && !reportResumeOnly(ctx) {
		stop, dispatchErr = a.startContinuedDispatch(ctx, id)
	}
	response, callErr := a.complete(ctx, id, request)
	if stop != nil {
		dispatchErr = errors.Join(dispatchErr, stop())
	}
	if ctx.Err() != nil && piCancellationOnly(dispatchErr, ctx) {
		dispatchErr = nil
	}
	return response, callErr, dispatchErr
}
