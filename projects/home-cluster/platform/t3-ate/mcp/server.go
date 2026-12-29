// Package mcp serves local T3 tools over newline-delimited JSON-RPC.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
)

type object = map[string]any

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// Serve processes one request per line until EOF. Only replies go to out.
func Serve(ctx context.Context, client *acp.HTTPClient, in io.Reader, out io.Writer) error {
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, 4<<20)
	enc := json.NewEncoder(out)
	for lines.Scan() {
		reply := handle(ctx, client, lines.Bytes())
		if reply != nil {
			if err := enc.Encode(reply); err != nil {
				return err
			}
		}
	}
	return lines.Err()
}

func handle(ctx context.Context, c *acp.HTTPClient, line []byte) object {
	var req request
	reply := object{"jsonrpc": "2.0", "id": nil}
	fail := func(code int, message string) object {
		reply["error"] = object{"code": code, "message": message}
		return reply
	}
	if !json.Valid(line) {
		return fail(-32700, "Parse error")
	}
	if json.Unmarshal(line, &req) != nil || req.JSONRPC != "2.0" || req.Method == "" {
		return fail(-32600, "Invalid request")
	}
	// Notifications, including notifications/initialized, have no reply.
	if req.ID == nil {
		return nil
	}
	if b := req.ID[0]; b != '"' && b != '-' && (b < '0' || b > '9') {
		return fail(-32600, "Invalid request ID")
	}
	reply["id"] = req.ID
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			return fail(-32602, "Invalid initialize parameters")
		}
		if p.ProtocolVersion != "2024-11-05" {
			p.ProtocolVersion = "2025-03-26"
		}
		reply["result"] = object{
			"protocolVersion": p.ProtocolVersion,
			"capabilities":    object{"tools": object{}},
			"serverInfo":      object{"name": "t3-ate-mcp", "version": "0.1.0"},
		}
	case "ping":
		reply["result"] = object{}
	case "tools/list":
		reply["result"] = object{"tools": tools}
	case "tools/call":
		var p struct {
			Name      string                     `json:"name"`
			Arguments map[string]json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			return fail(-32602, "Invalid tool parameters")
		}
		args, err := validate(p.Name, p.Arguments)
		if err != nil {
			return fail(-32602, err.Error())
		}
		value, err := call(ctx, c, p.Name, args)
		if err != nil {
			value = object{"error": err.Error()}
		}
		data, marshalErr := json.MarshalIndent(value, "", "  ")
		if marshalErr != nil {
			return fail(-32603, marshalErr.Error())
		}
		reply["result"] = object{"content": []object{{"type": "text", "text": string(data)}}, "isError": err != nil}
	default:
		return fail(-32601, "Method not found")
	}
	return reply
}
