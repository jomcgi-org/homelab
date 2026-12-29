package bridge

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

func (s *Service) message(w http.ResponseWriter, r *http.Request) {
	var req protocol.ActorMessage
	if err := decodeJSONBody(w, r, maxControlBodyBytes, false, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if strings.TrimSpace(req.Message) == "" || (req.Mode != "ask" && req.Mode != "notify") || req.TimeoutMS < 0 || req.TimeoutMS > 3600000 {
		writeServiceError(s.logger, w, ErrInvalidInput)
		return
	}
	if req.TimeoutMS == 0 {
		req.TimeoutMS = 60000
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(req.TimeoutMS)*time.Millisecond)
	defer cancel()
	space, name := r.PathValue("atespace"), r.PathValue("name")
	id, err := s.sendMeshMessage(ctx, space, name, req)
	if err != nil {
		writeServiceError(s.logger, w, err)
		return
	}
	serveSSEStream(w, r, s.logger, space+"/"+name, "message", func(emit func(protocol.TurnEvent) error) error {
		return s.streamMessage(ctx, space, name, id, emit)
	})
}

// The artifact stream and the mesh reply can finish in either order.
// Only this goroutine writes SSE. Ending the request cancels the watcher.
func (s *Service) streamMessage(ctx context.Context, space, name, id string, emit func(protocol.TurnEvent) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	events := make(chan protocol.TurnEvent)
	if s.artifacts != nil {
		go func() {
			defer close(events)
			s.followMessageTurn(ctx, space, name, events)
		}()
	} else {
		close(events)
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-events:
			if !ok {
				if id == "" {
					return emit(protocol.TurnEvent{Type: protocol.EventDone, StopReason: protocol.StopEndTurn})
				}
				events = nil
				continue
			}
			if ev.Type == protocol.EventDone {
				if id == "" {
					return emit(ev)
				}
				continue
			}
			if err := emit(ev); err != nil {
				return err
			}
		case <-tick.C:
			if id == "" {
				continue
			}
			text, err := s.Mesh.reply(ctx, id)
			if err != nil {
				return err
			}
			if text == "" {
				continue
			}
			if err := emit(protocol.TurnEvent{Type: protocol.EventText, Text: text}); err != nil {
				return err
			}
			_, _ = s.Mesh.call(ctx, "ack", map[string]any{"msg_ids": []string{id}})
			return emit(protocol.TurnEvent{Type: protocol.EventDone, StopReason: protocol.StopEndTurn})
		}
	}
}

func (s *Service) followMessageTurn(ctx context.Context, space, name string, events chan<- protocol.TurnEvent) {
	// Give a parked actor time to acquire its grant.
	lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		turn, err := s.findTurn(lookup, space, name)
		if err == nil && !turn.ended() {
			err = s.watchTurn(ctx, turn, func(ev protocol.TurnEvent) error {
				select {
				case events <- ev:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			if err != nil && ctx.Err() == nil {
				s.logger.Warn("mesh turn watch failed", "error", err)
			}
			return
		}
		select {
		case <-lookup.Done():
			return
		case <-tick.C:
		}
	}
}
