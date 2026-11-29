package cli

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUIComparisonWorkerPublishesOutsideDrawAndIgnoresStaleSelection(t *testing.T) {
	options := uiTestOptions()
	u, _ := uiTestScreen(t, options, 120, 24, nil)
	ctx, cancel := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	u.startComparisonWorker(ctx, &workers)
	t.Cleanup(func() { cancel(); workers.Wait() })
	before, after := "budget: 100\n", "budget: 200\n"
	event := ChangeEvent{ID: 1, Path: "/资料/config.yml", Kind: Modified,
		Before: &FileRecord{Path: "/资料/config.yml", Text: &before}, After: &FileRecord{Path: "/资料/config.yml", Text: &after}}
	u.history.add([]ChangeEvent{event})
	u.rebuildVisible()
	u.syncSelection()
	u.refreshDetail()
	if !strings.Contains(u.detail.GetText(true), "正在计算") || u.comparisonModel != nil {
		t.Fatal("UI must enqueue the diff instead of computing it on the draw thread")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		u.inbox.Lock()
		ready := u.inbox.comparison != nil
		u.inbox.Unlock()
		if ready {
			break
		}
		time.Sleep(time.Millisecond)
	}
	u.app.ForceDraw()
	if u.comparisonModel == nil || u.comparisonEventID != 1 || !strings.Contains(u.detail.GetText(true), "200") {
		t.Fatal("finished diff must be applied by the UI")
	}
	current := u.comparisonModel
	u.applyComparison(&comparisonResult{id: 999})
	if u.comparisonModel != current {
		t.Fatal("a stale asynchronous diff must not replace the selected file")
	}
}

func TestUIComparisonCanRetryAfterSelectionDisappears(t *testing.T) {
	u, _ := uiTestScreen(t, uiTestOptions(), 120, 24, nil)
	u.comparisonJobs = make(chan comparisonRequest, 1)
	event := uiTestEvent(1, "/资料/config.yml")
	u.requestComparison(event)
	<-u.comparisonJobs
	u.refreshDetail() // No visible file remains, for example after hiding it.
	u.applyComparison(&comparisonResult{id: event.ID})
	u.requestComparison(event)
	select {
	case request := <-u.comparisonJobs:
		if request.event.ID != event.ID {
			t.Fatal("wrong file requested")
		}
	default:
		t.Fatal("revealing the file must retry an earlier discarded comparison")
	}
}
