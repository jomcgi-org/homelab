package requests

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// TestDecisionToolsRecordJoesTurn covers Joe's triage decision tools
// (HOME-386): each records one joe_decision row from Joe's turn through the
// bosun-requests login, with the bridge's origin; another author, a missing
// rationale, a wrong argument, a past defer date and an In Progress issue
// are refused; decision_status reads them back.
func TestDecisionToolsRecordJoesTurn(t *testing.T) {
	h, admin := handler(t, joe)
	h.Now = func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }
	if _, err := admin.Exec(`INSERT INTO triage_index(issue_key,issue_id,title,status,description_sha256)
		VALUES ('HOME-7',7,'Seven','Todo','h'),('HOME-8',8,'Eight','In Progress','h')`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ tool, args, field, value string }{
		{"set_priority", `{"issue":"home-7","priority":"high","rationale":"Blocks the release."}`, "priority", "high"},
		{"pin_rank", `{"issue":"HOME-7","position":"top","rationale":"Next."}`, "rank", "top"},
		{"defer_issue", `{"issue":"HOME-7","until":"2026-12-05","rationale":"After the RAM upgrade."}`, "defer", "2026-12-05"},
		{"cancel_issue", `{"issue":"HOME-9","rationale":"Superseded."}`, "cancel", "canceled"},
		{"add_note", `{"issue":"HOME-7","note":"Pairs with HOME-9.","rationale":"Context."}`, "note", "Pairs with HOME-9."},
	} {
		_, out := call(t, h, "good", tool(c.tool, c.args))
		isErr, text, sc := result(t, out)
		if isErr || sc["state"] != "pending" || sc["field"] != c.field || sc["value"] != c.value {
			t.Fatalf("%s: %v %s %v", c.tool, isErr, text, sc)
		}
	}
	var g, m, a string
	if err := admin.QueryRow(`SELECT guild_id, message_id, author_id FROM joe_decision WHERE field='priority'`).Scan(&g, &m, &a); err != nil ||
		g != guild || m != "1600000000000000001" || a != joe {
		t.Fatalf("origin = %s %s %s %v", g, m, a, err)
	}
	// The same turn records a decision once.
	_, out := call(t, h, "good", tool("set_priority", `{"issue":"HOME-7","priority":"low","rationale":"Again."}`))
	if isErr, _, sc := result(t, out); isErr || sc["value"] != "high" {
		t.Fatalf("repeat = %v", out)
	}
	for name, body := range map[string]string{
		"no rationale":      tool("set_priority", `{"issue":"HOME-7","priority":"low","rationale":" "}`),
		"missing rationale": tool("cancel_issue", `{"issue":"HOME-7"}`),
		"wrong argument":    tool("cancel_issue", `{"issue":"HOME-7","priority":"low","rationale":"r"}`),
		"missing value":     tool("pin_rank", `{"issue":"HOME-7","rationale":"r"}`),
		"bad position":      tool("pin_rank", `{"issue":"HOME-7","position":"0","rationale":"r"}`),
		"past defer":        tool("defer_issue", `{"issue":"HOME-7","until":"2026-11-30","rationale":"r"}`),
		"other project":     tool("cancel_issue", `{"issue":"SCOT-1","rationale":"r"}`),
		"in progress":       tool("set_priority", `{"issue":"HOME-8","priority":"low","rationale":"r"}`),
		"origin argument":   tool("add_note", `{"issue":"HOME-7","note":"n","rationale":"r","author_id":"1"}`),
		"unknown decision":  tool("decision_status", `{"decision_id":999}`),
	} {
		_, out := call(t, h, "good", body)
		if isErr, _, _ := result(t, out); !isErr {
			t.Errorf("%s: accepted", name)
		}
	}
	_, out = call(t, h, "good", tool("set_priority", `{"issue":"HOME-8","priority":"low","rationale":"r"}`))
	if _, text, _ := result(t, out); text != "That issue is In Progress: stop the run first, then decide again." {
		t.Errorf("in progress text = %q", text)
	}
	_, out = call(t, h, "good", tool("decision_status", `{}`))
	_, _, sc := result(t, out)
	if list, _ := sc["decisions"].([]any); len(list) != 5 || list[0].(map[string]any)["field"] != "note" {
		t.Fatalf("status = %v", sc)
	}
	_, out = call(t, h, "good", tool("decision_status", `{"decision_id":1}`))
	_, _, sc = result(t, out)
	if list, _ := sc["decisions"].([]any); len(list) != 1 || list[0].(map[string]any)["issue_url"] != "https://factory-plan.jomcgi.dev/factory/issue/HOME-7" {
		t.Fatalf("one = %v", sc)
	}

	// Another author can neither decide nor read decisions.
	other, _ := handler(t, "222222222222222222")
	for _, body := range []string{
		tool("set_priority", `{"issue":"HOME-7","priority":"low","rationale":"r"}`),
		tool("decision_status", `{}`),
	} {
		if _, out := call(t, other, "good", body); func() bool { e, _, _ := result(t, out); return !e }() {
			t.Errorf("another author: %s", body)
		}
	}
	var n int
	if err := admin.QueryRow(`SELECT count(*) FROM joe_decision`).Scan(&n); err != nil || n != 5 {
		t.Fatalf("rows = %d, %v", n, fmt.Sprint(err))
	}
	// The bridge lists the proposals to post and marks each posted, through
	// the same login (HOME-963).
	store := h.Store.(*Store)
	props, err := store.Unproposed(context.Background(), []string{guild})
	if err != nil || len(props) != 5 || props[0].Issue != "HOME-7" || props[0].Field != "priority" || props[0].Value != "high" ||
		props[0].Message != "1600000000000000001" || props[0].Channel != channel {
		t.Fatalf("proposals = %+v %v", props, err)
	}
	if err := store.MarkProposed(context.Background(), props[0].ID); err != nil {
		t.Fatal(err)
	}
	if props, err := store.Unproposed(context.Background(), []string{guild}); err != nil || len(props) != 4 {
		t.Fatalf("after posting: %d %v", len(props), err)
	}
	if props, err := store.Unproposed(context.Background(), []string{"1"}); err != nil || len(props) != 0 {
		t.Fatalf("other server: %d %v", len(props), err)
	}
}
