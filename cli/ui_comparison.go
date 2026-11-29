package cli

import (
	"context"
	"sync"
)

type comparisonRequest struct{ event ChangeEvent }
type comparisonResult struct {
	id    int64
	model Comparison
}

func (u *userInterface) startComparisonWorker(ctx context.Context, workers *sync.WaitGroup) {
	u.comparisonJobs = make(chan comparisonRequest, 1)
	workers.Add(1)
	go func() {
		defer workers.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case request := <-u.comparisonJobs:
				if ctx.Err() != nil {
					return
				}
				result := &comparisonResult{id: request.event.ID, model: BuildComparison(request.event, u.options.Settings)}
				if ctx.Err() != nil {
					return
				}
				u.inbox.Lock()
				u.inbox.comparison, u.inbox.dirty = result, true
				u.inbox.Unlock()
			}
		}
	}()
}

func (u *userInterface) requestComparison(event ChangeEvent) {
	if u.comparisonPendingID == event.ID {
		return
	}
	u.comparisonPendingID = event.ID
	u.comparisonModel = nil
	message := uiSafeLines("正在计算内容对比…\n" + event.Path)
	u.detail.SetText(message)
	u.comparison.SetText(message)
	request := comparisonRequest{event: event}
	select {
	case u.comparisonJobs <- request:
	default:
		select {
		case <-u.comparisonJobs:
		default:
		}
		select {
		case u.comparisonJobs <- request:
		default:
		}
	}
}

func (u *userInterface) applyComparison(result *comparisonResult) {
	if result == nil || result.id != u.selectedID {
		return
	}
	u.comparisonPendingID = 0
	u.comparisonModel, u.comparisonEventID = &result.model, result.id
	u.renderComparison(true)
}
