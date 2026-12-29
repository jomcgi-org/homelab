package mcp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

type field struct {
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Default     any      `json:"default,omitempty"`
	Minimum     int64    `json:"minimum,omitempty"`
	Maximum     int64    `json:"maximum,omitempty"`
}
type schema struct {
	Type                 string           `json:"type"`
	Properties           map[string]field `json:"properties"`
	Required             []string         `json:"required,omitempty"`
	AdditionalProperties bool             `json:"additionalProperties"`
}
type tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema schema `json:"inputSchema"`
}

func define(name, description string, properties map[string]field, required ...string) tool {
	return tool{name, description, schema{Type: "object", Properties: properties, Required: required}}
}

var (
	str   = field{Type: "string"}
	tools = []tool{
		define("ate_list_agents", "List agents allowed by the bridge.", map[string]field{}),
		define("ate_list_actors", "List live and parked actors. Match atespace and feature key exactly. Hide seed-* actors by default.", map[string]field{
			"atespace": str, "feature_key": str, "include_seeds": {Type: "boolean", Default: false},
		}),
		define("ate_inspect_actor", "Read actor metadata, turn details and egress policy.", map[string]field{"atespace": str, "name": str}, "atespace", "name"),
		define("ate_actor_history", "Read committed or live transcript messages in order.", map[string]field{"atespace": str, "name": str, "limit": {Type: "integer", Minimum: 1, Description: "Return only the most recent N messages."}}, "atespace", "name"),
		define("ate_message_actor", "Send a session-mesh message as t3_operator. Ask waits for a reply. Notify needs no reply.", map[string]field{
			"atespace": str, "name": str, "message": str, "mode": {Type: "string", Enum: []string{"ask", "notify"}, Default: "ask"},
			"timeout_ms": {Type: "integer", Minimum: 1, Maximum: 3600000, Default: int64(60000)},
		}, "atespace", "name", "message"),
		define("ate_control_actor", "Suspend an actor or revert a crashed actor to its snapshot.", map[string]field{
			"atespace": str, "name": str, "action": {Type: "string", Enum: []string{"suspend", "revert"}}, "sync": {Type: "boolean", Default: false, Description: "Wait for the suspend snapshot."},
		}, "atespace", "name", "action"),
		define("ate_workflow_status", "Read Factory v2 Temporal workflow status. Omit run_id for the latest run.", map[string]field{"workflow_id": str, "run_id": str}, "workflow_id"),
		define("ate_workflow_steer", "Send instructions to a running Factory v2 workflow. Supply a head SHA or revision to guard against stale updates.", map[string]field{
			"workflow_id": str, "instructions": str, "expected_head_sha": str, "expected_revision": {Type: "integer", Minimum: 1},
		}, "workflow_id", "instructions"),
	}
)

// Use the advertised schema for both defaults and validation before any side effect.
func validate(name string, raw map[string]json.RawMessage) (object, error) {
	i := slices.IndexFunc(tools, func(t tool) bool { return t.Name == name })
	if i < 0 {
		return nil, fmt.Errorf("unknown tool %q", name)
	}
	s := tools[i].InputSchema
	for k := range raw {
		if _, ok := s.Properties[k]; !ok {
			return nil, fmt.Errorf("unknown argument %q", k)
		}
	}
	args := object{}
	for key, f := range s.Properties {
		data, ok := raw[key]
		if !ok {
			if slices.Contains(s.Required, key) {
				return nil, fmt.Errorf("missing %s", key)
			}
			args[key] = f.Default
			continue
		}
		invalid := fmt.Errorf("invalid %s", key)
		if string(data) == "null" {
			return nil, invalid
		}
		switch f.Type {
		case "string":
			var v string
			if json.Unmarshal(data, &v) != nil || strings.TrimSpace(v) == "" || (len(f.Enum) > 0 && !slices.Contains(f.Enum, v)) {
				return nil, invalid
			}
			args[key] = v
		case "boolean":
			var v bool
			if json.Unmarshal(data, &v) != nil {
				return nil, invalid
			}
			args[key] = v
		case "integer":
			var v int64
			if json.Unmarshal(data, &v) != nil || v < f.Minimum || (f.Maximum > 0 && v > f.Maximum) {
				return nil, invalid
			}
			args[key] = v
		}
	}
	return args, nil
}

func call(ctx context.Context, c *acp.HTTPClient, tool string, a object) (any, error) {
	space, _ := a["atespace"].(string)
	name, _ := a["name"].(string)
	workflow, _ := a["workflow_id"].(string)
	switch tool {
	case "ate_list_agents":
		return c.Agents(ctx)
	case "ate_list_actors":
		out, err := c.ListActors(ctx, "")
		if err != nil {
			return nil, err
		}
		feature, _ := a["feature_key"].(string)
		out.Actors = slices.DeleteFunc(out.Actors, func(actor protocol.ActorSummary) bool {
			return (!a["include_seeds"].(bool) && strings.HasPrefix(actor.Name, "seed-")) ||
				(space != "" && space != actor.Atespace) ||
				(feature != "" && feature != actor.FeatureKey)
		})
		return out, nil
	case "ate_inspect_actor":
		return c.GetActor(ctx, space, name)
	case "ate_actor_history":
		out, err := c.GetActorHistory(ctx, space, name)
		if err != nil {
			return nil, err
		}
		if limit, ok := a["limit"].(int64); ok && limit < int64(len(out.Messages)) {
			out.Messages = out.Messages[len(out.Messages)-int(limit):]
		}
		return out, nil
	case "ate_message_actor":
		req := protocol.ActorMessage{Mode: a["mode"].(string), Message: a["message"].(string), TimeoutMS: int(a["timeout_ms"].(int64))}
		return message(ctx, c, space, name, req)
	case "ate_control_actor":
		if a["action"] == "revert" {
			return c.RevertActor(ctx, space, name)
		}
		mode := protocol.SuspendAsync
		if a["sync"].(bool) {
			mode = protocol.SuspendSync
		}
		return c.SuspendActor(ctx, space, name, mode)
	case "ate_workflow_status":
		run, _ := a["run_id"].(string)
		return c.DescribeWorkflowRun(ctx, workflow, run)
	case "ate_workflow_steer":
		head, _ := a["expected_head_sha"].(string)
		revision, _ := a["expected_revision"].(int64)
		return c.SteerWorkflow(ctx, protocol.WorkflowSteerRequest{
			WorkflowID:       workflow,
			Operator:         protocol.DefaultOperator,
			Action:           "steer",
			IdempotencyKey:   rand.Text(),
			Instructions:     a["instructions"].(string),
			ExpectedHeadSHA:  head,
			ExpectedRevision: revision,
		})
	}
	return nil, errors.New("unknown tool")
}

func message(ctx context.Context, c *acp.HTTPClient, space, name string, req protocol.ActorMessage) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(req.TimeoutMS)*time.Millisecond)
	defer cancel()
	var text strings.Builder
	done, watching := false, false
	err := c.MessageActor(ctx, space, name, req, func(ev protocol.TurnEvent) error {
		if ev.Error != "" {
			return errors.New(ev.Error)
		}
		switch ev.Type {
		case protocol.EventStarted:
			watching = ev.Phase == "watching"
		case protocol.EventText:
			// During a turn watch, the bridge sends transcript text before
			// the final mesh reply. The reply arrives as one complete event.
			if watching && req.Mode == "ask" {
				text.Reset()
			}
			text.WriteString(ev.Text)
		case protocol.EventDone:
			if ev.StopReason != "" && ev.StopReason != protocol.StopEndTurn {
				return fmt.Errorf("message stopped: %s", ev.StopReason)
			}
			done = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !done {
		return nil, errors.New("message stream ended before done")
	}
	return object{"mode": req.Mode, "reply": text.String()}, nil
}
