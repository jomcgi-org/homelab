package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	// meshStartTimeout is how long a turn waits for session-mesh before its CLI
	// starts, for all calls together.
	meshStartTimeout = 5 * time.Second
	// maxMeshTopics and maxMeshTopicsBytes bound SESSION_MESH_TOPICS.
	maxMeshTopics      = 16
	maxMeshTopicsBytes = 4 * 1024
	maxMeshRespBytes   = 64 * 1024
)

// meshTopic is one advisory topic of the set_topics tool.
type meshTopic struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

// startMeshSession attaches the turn to session-mesh before its CLI starts, so
// that peers can find it although the model calls no mesh tool. It is best
// effort: a failure is a log line, and the turn goes on.
func startMeshSession(ctx context.Context, meshURL string, assignment *Assignment, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := callMeshTool(ctx, meshURL, "attach", map[string]any{}); err != nil {
		log.Printf("turn-agent: session-mesh attach failed, the turn goes on without it: %v", err)
		return
	}
	log.Print("turn-agent: attached to session-mesh")

	topics, err := initialMeshTopics(assignment)
	if err != nil {
		log.Printf("turn-agent: SESSION_MESH_TOPICS ignored: %v", err)
		return
	}
	if len(topics) == 0 {
		return
	}
	if err := callMeshTool(ctx, meshURL, "set_topics", map[string]any{"topics": topics}); err != nil {
		log.Printf("turn-agent: session-mesh set_topics failed, the turn goes on without topics: %v", err)
	}
}

// initialMeshTopics reads SESSION_MESH_TOPICS from the assignment or the process
// environment: a JSON array such as [{"kind":"task","key":"HOME-1"}], in the
// form that set_topics takes.
func initialMeshTopics(a *Assignment) ([]meshTopic, error) {
	raw := ""
	if a != nil {
		raw = strings.TrimSpace(a.Env["SESSION_MESH_TOPICS"])
	}
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("SESSION_MESH_TOPICS"))
	}
	if raw == "" {
		return nil, nil
	}
	if len(raw) > maxMeshTopicsBytes {
		return nil, fmt.Errorf("%d bytes is over %d", len(raw), maxMeshTopicsBytes)
	}
	var topics []meshTopic
	if err := json.Unmarshal([]byte(raw), &topics); err != nil {
		return nil, fmt.Errorf("not a JSON array of topics: %w", err)
	}
	if len(topics) > maxMeshTopics {
		return nil, fmt.Errorf("%d topics is over %d", len(topics), maxMeshTopics)
	}
	for i, topic := range topics {
		if strings.TrimSpace(topic.Kind) == "" || strings.TrimSpace(topic.Key) == "" {
			return nil, fmt.Errorf("topic %d has no kind or no key", i)
		}
	}
	return topics, nil
}

// callMeshTool makes one tools/call and drops its result.
func callMeshTool(ctx context.Context, meshURL, tool string, arguments map[string]any) error {
	return callMeshToolInto(ctx, meshURL, tool, arguments, maxMeshRespBytes, nil)
}

// callMeshToolInto makes one JSON-RPC tools/call and decodes its structured
// result into out, unless out is nil. The server is stateless, so no initialize
// comes first. Substrate's atenet-egress puts the actor JWT in place of the
// x-mesh-authorization placeholder (never Authorization).
func callMeshToolInto(ctx context.Context, meshURL, tool string, arguments map[string]any, maxBytes int64, out any) error {
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": tool, "arguments": arguments},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, meshURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("x-mesh-authorization", actorJWTPlaceholder)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBytes))

	var answer struct {
		Result *struct {
			IsError    bool            `json:"isError"`
			Structured json.RawMessage `json:"structuredContent"`
		} `json:"result"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	decodeErr := json.Unmarshal(body, &answer)
	switch {
	case decodeErr == nil && answer.Error != nil:
		return fmt.Errorf("HTTP %d: JSON-RPC error %d %.200q", resp.StatusCode, answer.Error.Code, answer.Error.Message)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	case readErr != nil:
		return fmt.Errorf("read the answer: %w", readErr)
	case decodeErr != nil:
		return fmt.Errorf("decode the answer: %w", decodeErr)
	case answer.Result == nil:
		return errors.New("the answer has no result")
	case answer.Result.IsError:
		return errors.New("the tool reported an error")
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(answer.Result.Structured, out); err != nil {
		return fmt.Errorf("decode the structured result: %w", err)
	}
	return nil
}
