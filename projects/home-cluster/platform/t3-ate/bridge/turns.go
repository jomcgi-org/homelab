package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/ate"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

const (
	// promptInput is the prompt of a turn whose assignment has none.
	promptInput = "prompt.md"
	// transcriptBlob is the raw output of the agent CLI. turn-agent commits it
	// when the turn ends.
	transcriptBlob = "transcript.jsonl.gz"
)

// Overridable in tests.
var (
	// turnPollInterval bounds how long a watch runs on after its turn ended.
	// factory-artifacts closes the event stream of a revoked grant only.
	turnPollInterval = 10 * time.Second
	// An event stream first sends the events that it holds, and then waits for
	// new ones without a mark in between.
	replayIdle  = 500 * time.Millisecond
	replayLimit = 2 * time.Second
)

// ended reports whether no more events of the turn can come.
func (t *TurnStatus) ended() bool {
	g := &t.Grant
	return t.Committed || g.RevokedAt != nil || g.State != "reserved" && g.State != "active" ||
		!g.ExpiresAt.IsZero() && time.Now().After(g.ExpiresAt)
}

// sessionBlob is the CLI session that turn-agent archives for the next turn.
const sessionBlob = "session/cli_state.jsonl.gz"

// baseBlob is the git repository that a turn started from.
const baseBlob = "base.bundle"

// resumeState returns the CLI session of a committed turn and the inputs that
// continue it. Both are empty if turn-agent archived no valid session.
func (t *TurnStatus) resumeState() (cliSessionID string, inputs []InputRef) {
	if t.Commit == nil {
		return "", nil
	}
	var manifest struct {
		SessionID string `json:"session_id"`
		Archived  bool   `json:"session_archived"`
		BaseSHA   string `json:"base_sha"`
	}
	// The actor wrote the manifest, and the session ID becomes a CLI argument.
	if json.Unmarshal(t.Commit.Manifest, &manifest) != nil || !manifest.Archived || protocol.ValidateSessionID(manifest.SessionID) != nil {
		return "", nil
	}
	blobs := make(map[string]InputRef, len(t.Blobs))
	for _, blob := range t.Blobs {
		blobs[blob.Name] = blob
	}
	session, ok := blobs[sessionBlob]
	if !ok {
		return "", nil
	}
	inputs = []InputRef{session}
	// turn-agent makes the repository from the base bundle, and the other files
	// belong to that repository. Without it, a patch would stop the next turn
	// before its agent starts.
	if base, ok := blobs[baseBlob]; ok && manifest.BaseSHA != "" {
		inputs = append(inputs, base)
		for _, name := range []string{"patch.bundle", "wip.patch", "untracked.tar.gz"} {
			if blob, ok := blobs[name]; ok {
				inputs = append(inputs, blob)
			}
		}
	}
	return manifest.SessionID, inputs
}

// result is the outcome of a turn that ended.
func (t *TurnStatus) result() string {
	switch {
	case t.Outcome != "":
		return t.Outcome
	case t.Committed:
		return "succeeded"
	case t.Grant.RevokedAt != nil:
		return "revoked"
	}
	return "expired"
}

// mayRunTurn is false for an actor that has no turn grant: a KVM fork seed, and
// the session of a factory v1 agent.
func mayRunTurn(actorName string) bool {
	return !protocol.IsSeedActor(actorName) && !strings.HasPrefix(actorName, "session-")
}

// findTurn returns the turn of an actor, or ErrNotFound. The actor can be gone.
func (s *Service) findTurn(ctx context.Context, atespace, actorName string) (*TurnStatus, error) {
	if s.artifacts == nil || !mayRunTurn(actorName) {
		return nil, fmt.Errorf("%w: actor %s/%s has no turn", ErrNotFound, atespace, actorName)
	}
	grants, err := s.artifacts.ListGrants(ctx, atespace, actorName)
	if err != nil {
		return nil, err
	}
	for _, g := range grants {
		// An older factory-artifacts ignores the name and lists all active grants.
		if g.ActorName == actorName {
			return s.artifacts.GetTurn(ctx, g.TurnID)
		}
	}
	return nil, fmt.Errorf("%w: actor %s/%s has no turn", ErrNotFound, atespace, actorName)
}

// addTurns names the active turn of each listed actor.
func (s *Service) addTurns(ctx context.Context, atespace string, actors []protocol.ActorSummary) {
	missing := make(map[string]*protocol.ActorSummary)
	for i := range actors {
		if a := &actors[i]; !a.OwnedByBridge && mayRunTurn(a.Name) {
			missing[a.Name] = a
		}
	}
	if s.artifacts == nil || len(missing) == 0 {
		return
	}
	grants, err := s.artifacts.ListGrants(ctx, atespace, "")
	if err != nil {
		s.logger.Warn("list turns of actors failed", "atespace", atespace, "error", err)
		return
	}
	for _, g := range grants {
		if a := missing[g.ActorName]; a != nil {
			a.TurnID, a.TurnState, a.WorkflowID = g.TurnID, g.State, g.WorkflowID
		}
	}
}

func addTurn(sum *protocol.ActorSummary, turn *TurnStatus) {
	sum.TurnID, sum.TurnState = turn.Grant.TurnID, turn.Grant.State
	sum.WorkflowID, sum.Role = turn.Grant.WorkflowID, turn.Grant.Role
	if sum.FeatureKey == "" && protocol.MeshActor(sum.Atespace, sum.Name) {
		sum.FeatureKey = turnFeature(sum)
	}
}

// deletedActor describes an actor that Agent Substrate no longer has, from its
// turn. Factory v2 deletes an actor soon after its turn ends. Without a turn the
// actor is not found.
func (s *Service) deletedActor(ctx context.Context, atespace, name string, notFound error) (protocol.ActorDetailResponse, error) {
	turn, err := s.findTurn(ctx, atespace, name)
	if err != nil {
		if errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
			return protocol.ActorDetailResponse{}, err // the next try can find the turn
		}
		return protocol.ActorDetailResponse{}, notFound
	}
	out := protocol.ActorDetailResponse{ActorSummary: protocol.ActorSummary{ActorInfo: protocol.ActorInfo{
		Atespace: atespace,
		Name:     name,
		State:    protocol.ActorStateDeleted,
	}}}
	addTurn(&out.ActorSummary, turn)
	return out, nil
}

func isNotFound(err error) bool {
	return errors.Is(err, ErrNotFound) || errors.Is(err, ate.ErrNotFound)
}

// actorTurn checks an actor reference of a caller and finds its turn.
func (s *Service) actorTurn(ctx context.Context, atespace, name string) (*TurnStatus, error) {
	if err := validateActorRef(atespace, name); err != nil {
		return nil, err
	}
	if !s.cfg.AtespaceAllowed(atespace) {
		return nil, fmt.Errorf("%w: atespace %s", ErrAgentNotAllowed, atespace)
	}
	return s.findTurn(ctx, atespace, name)
}

// GetActorHistory returns the messages of the turn of an actor: its prompt, and
// then what the agent wrote. A later call returns the same messages first.
func (s *Service) GetActorHistory(ctx context.Context, atespace, name string) (protocol.HistoryResponse, error) {
	turn, err := s.actorTurn(ctx, atespace, name)
	if err != nil {
		return protocol.HistoryResponse{}, err
	}
	out := protocol.HistoryResponse{SessionID: turn.Grant.TurnID, Messages: []protocol.HistoryMessage{}}
	prompt, err := s.readPrompt(ctx, turn)
	if err != nil {
		return protocol.HistoryResponse{}, err
	}
	if prompt != "" {
		out.Messages = append(out.Messages, protocol.HistoryMessage{Role: "user", Text: prompt, TaskID: turn.Grant.TurnID})
	}
	last := ""
	add := func(ev protocol.TurnEvent) error {
		// The CLI repeats its last message as the result of the turn.
		if ev.Type == protocol.EventText && strings.TrimSpace(ev.Text) != "" && ev.Text != last {
			last = ev.Text
			out.Messages = append(out.Messages, protocol.HistoryMessage{Role: "agent", Text: ev.Text, TaskID: turn.Grant.TurnID})
		}
		return nil
	}
	if turn.ended() {
		err = s.readTranscript(ctx, turn.Grant.TurnID, add)
	} else if turn.Grant.Assignment.Interactive {
		err = s.replayEvents(ctx, turn.Grant.TurnID, add)
	}
	if err != nil {
		return protocol.HistoryResponse{}, err
	}
	return out, nil
}

func (s *Service) readPrompt(ctx context.Context, turn *TurnStatus) (string, error) {
	prompt := strings.TrimSpace(turn.Grant.Assignment.Prompt)
	if prompt == "" {
		input, err := s.artifacts.OpenInput(ctx, turn.Grant.TurnID, promptInput)
		if isNotFound(err) || errors.Is(err, ErrAgentNotAllowed) {
			return "", nil // the grant lists no such input
		}
		if err != nil {
			return "", err
		}
		defer input.Close()
		raw, err := io.ReadAll(io.LimitReader(input, maxPromptText+utf8.UTFMax))
		if err != nil {
			return "", fmt.Errorf("%w: read prompt: %v", ErrUnavailable, err)
		}
		prompt = strings.TrimSpace(string(raw))
	}
	return clip(prompt, maxPromptText), nil
}

// replayEvents reads the events that factory-artifacts holds for an active turn.
func (s *Service) replayEvents(ctx context.Context, turnID string, onEvent func(protocol.TurnEvent) error) error {
	replay, cancel := context.WithTimeout(ctx, replayLimit)
	defer cancel()
	idle := time.AfterFunc(replayIdle, cancel)
	defer idle.Stop()
	err := s.artifacts.StreamTurn(replay, turnID, 0, func(ev protocol.TurnEvent) error {
		idle.Reset(replayIdle)
		return onEvent(ev)
	})
	if ctx.Err() == nil && replay.Err() != nil {
		return nil // the replay is over
	}
	return err
}

// readTranscript reads the events of a turn that ended. A turn that failed early
// has no transcript.
func (s *Service) readTranscript(ctx context.Context, turnID string, onEvent func(protocol.TurnEvent) error) error {
	blob, err := s.artifacts.OpenBlob(ctx, turnID, transcriptBlob)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer blob.Close()
	return decodeTranscript(blob, turnID, onEvent)
}

// WatchActor streams the turn of an actor until it ends.
func (s *Service) WatchActor(ctx context.Context, atespace, name string, emit func(protocol.TurnEvent) error) error {
	turn, err := s.actorTurn(ctx, atespace, name)
	if err != nil {
		return err
	}
	return s.watchTurn(ctx, turn, emit)
}

// watchTurn sends the live events of a turn. If there were none, it sends the
// transcript when the turn ends.
func (s *Service) watchTurn(ctx context.Context, turn *TurnStatus, emit func(protocol.TurnEvent) error) error {
	turnID := turn.Grant.TurnID
	if err := emit(protocol.TurnEvent{Type: protocol.EventStarted, TaskID: turnID, Phase: "watching"}); err != nil {
		return err
	}
	live := false
	done := protocol.TurnEvent{Type: protocol.EventDone, TaskID: turnID, StopReason: protocol.StopEndTurn, TaskState: "COMPLETED"}
	if !turn.ended() && !turn.Grant.Assignment.Interactive {
		if err := emit(protocol.TurnEvent{
			Type: protocol.EventPhase, TaskID: turnID, Phase: "watching",
			Detail: "This turn sends no live events. Its transcript follows when it ends.",
		}); err != nil {
			return err
		}
	}
	for !turn.ended() {
		var err error
		if turn.Grant.Assignment.Interactive {
			var sawDone bool
			sawDone, err = s.streamUntilEnd(ctx, turnID, func(ev protocol.TurnEvent) error {
				if ev.Type == protocol.EventDone {
					done = ev
					return nil
				}
				live = true
				return emit(ev)
			})
			if sawDone && live {
				return emit(done)
			}
		}
		if err != nil {
			return err
		}
		if turn, err = s.artifacts.GetTurn(ctx, turnID); err != nil {
			return err
		}
		if turn.ended() {
			break
		}
		if live {
			return fmt.Errorf("%w: the event stream closed before the turn ended", ErrUnavailable)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(turnPollInterval):
		}
	}
	if !live {
		last := ""
		if err := s.readTranscript(ctx, turnID, func(ev protocol.TurnEvent) error {
			if ev.Type == protocol.EventText {
				if ev.Text == last {
					return nil
				}
				last = ev.Text
			}
			return emit(ev)
		}); err != nil {
			return err
		}
	}
	if err := emit(protocol.TurnEvent{Type: protocol.EventPhase, TaskID: turnID, Phase: "turn ended", Detail: turn.result()}); err != nil {
		return err
	}
	return emit(done)
}

// streamUntilEnd reads the event stream of a turn until it closes or the grant
// of the turn ends. sawDone says that the turn sent its last event.
func (s *Service) streamUntilEnd(ctx context.Context, turnID string, onEvent func(protocol.TurnEvent) error) (sawDone bool, err error) {
	stream, cancel := context.WithCancel(ctx)
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		tick := time.NewTicker(turnPollInterval)
		defer tick.Stop()
		for {
			select {
			case <-stream.Done():
				return
			case <-tick.C:
			}
			if turn, err := s.artifacts.GetTurn(stream, turnID); err == nil && turn.ended() {
				cancel()
				return
			}
		}
	}()
	err = s.artifacts.StreamTurn(stream, turnID, 0, dropMCPRequests(func(ev protocol.TurnEvent) error {
		sawDone = sawDone || ev.Type == protocol.EventDone
		return onEvent(ev)
	}))
	if ctx.Err() == nil && stream.Err() != nil {
		err = nil // the grant ended
	}
	cancel()
	<-polled
	return sawDone, err
}
