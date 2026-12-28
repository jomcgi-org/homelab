package syncer

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// turnBridge has one factory actor. The bridge describes the actor of a turn
// after it is gone.
type turnBridge struct {
	stubBridge
	history []protocol.HistoryMessage
	histErr error
}

func (b *turnBridge) GetActor(_ context.Context, atespace, name string) (*protocol.ActorDetailResponse, error) {
	row := actorRow(atespace, name, acp.ActorStateDeleted)
	row.TurnID, row.TurnState = "t-1", "committed"
	return &protocol.ActorDetailResponse{ActorSummary: row}, nil
}

func (b *turnBridge) GetActorHistory(context.Context, string, string) (*protocol.HistoryResponse, error) {
	return &protocol.HistoryResponse{SessionID: "t-1", Messages: b.history}, b.histErr
}

func TestForkSeedsGetNoThread(t *testing.T) {
	bridge := &stubBridge{actors: []protocol.ActorSummary{
		actorRow("factory-r-homelab", "seed-0", "RUNNING"),
		actorRow("factory-r-homelab-review", "seed-1", "SUSPENDED"),
		actorRow("factory-r-homelab", "turn-1-g1", "RUNNING"),
	}}
	imp := &recordingImporter{}
	if stats := syncOnce(t, newTestSyncer(t, bridge, imp, nil)); stats.Considered != 1 {
		t.Errorf("stats = %+v, want one candidate", stats)
	}
	if len(imp.calls) != 1 || imp.calls[0].SessionID != "actor:factory-r-homelab/turn-1-g1" {
		t.Errorf("imports = %+v, want only the actor of the turn", imp.calls)
	}
}

func TestThreadGetsTheTranscriptOfAGoneActor(t *testing.T) {
	for _, last := range []string{"RUNNING", "DELETING"} {
		t.Run(last, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { testTranscriptOfAGoneActor(t, last) })
		})
	}
}

func testTranscriptOfAGoneActor(t *testing.T, last string) {
	mgr := newFakeThreadManager("project", "ate")
	bridge := &turnBridge{history: []protocol.HistoryMessage{{Role: "user", Text: `Issue HOME-7 "Fix the probe"`}}}
	row := actorRow("space", "turn-1-g1", "RUNNING")
	row.TurnID = "t-1"
	bridge.actors = []protocol.ActorSummary{row}
	refuse := false
	refreshes := 0
	t3 := &hookedT3{fakeThreadManager: mgr, onChange: func() error { return nil }}
	t3.onImport = func(in ImportSessionInput) error {
		if in.Refresh {
			refreshes++
			if refuse {
				return errors.New("T3 is busy")
			}
		}
		return nil
	}
	s := newTestSyncer(t, bridge, t3, func(cfg *Config) { cfg.SmartTitles, cfg.LiveHistorySync = true, true })
	pass := func(title string, wantRefreshes int) {
		t.Helper()
		syncOnce(t, s)
		for _, th := range mgr.threads {
			if th.Title != title {
				t.Errorf("title = %q, want %q", th.Title, title)
			}
		}
		if len(mgr.threads) != 1 || refreshes != wantRefreshes {
			t.Errorf("%d threads and %d refreshes, want 1 and %d", len(mgr.threads), refreshes, wantRefreshes)
		}
		time.Sleep(15 * time.Second)
	}
	const label = "HOME-7 - Fix the probe"
	pass("🟢 "+label, 0)
	pass("🟢 "+label, 0)

	// The turn commits. The list no longer names it, and the actor lives on for a while.
	row.TurnID, row.State = "", last
	bridge.actors = []protocol.ActorSummary{row}
	icon := map[string]string{"RUNNING": "🟢", "DELETING": "⚪"}[last]
	pass(icon+" "+label, 0)

	bridge.actors = nil
	bridge.histErr = &acp.BridgeError{StatusCode: 503, Code: "unavailable"}
	pass("⚫ "+label, 0)
	time.Sleep(maxRetry)
	bridge.histErr, refuse = nil, true
	bridge.history = append(bridge.history, protocol.HistoryMessage{Role: "agent", Text: "Done."})
	pass("⚫ "+label, 1)
	time.Sleep(maxRetry)
	refuse = false
	pass("⚫ "+label, 2)
	time.Sleep(maxRetry)
	pass("⚫ "+label, 2)
}
