// Package featuretest has the outside world of a feature for the tests of the
// orchestrator intents and of FeatureWorkflow: an itsaplan HTTP API, the budget
// ledger and factory-artifacts, all in memory.
package featuretest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

type obj = map[string]any

// The columns, the labels and the members of the project HOME.
const (
	Todo     int64 = 1
	Doing    int64 = 2
	Done     int64 = 3
	Canceled int64 = 4
	Backlog  int64 = 5

	LabelHuman    int64 = 11
	LabelHold     int64 = 12
	LabelSecurity int64 = 13
	LabelDeferred int64 = 14

	Joe = "user-joe"
	Bot = "agent-bot"
)

// Issue is one issue of the tracker.
type Issue struct {
	ID          int64
	Title       string
	Description string
	Priority    string
	Column      int64
	Parent      int64
	Labels      []int64
	Assignee    string
	Blockers    []int64
	Comments    []string
	Archived    bool
}

// Key is the identifier of the issue.
func (i *Issue) Key() string { return fmt.Sprintf("HOME-%d", i.ID) }

// Tracker is itsaplan behind an HTTP server.
type Tracker struct {
	*httptest.Server
	mu     sync.Mutex
	issues map[int64]*Issue
	labels map[int64]string
	keyed  map[string]string // the first body of each keyed write
	made   map[string]int64  // the issue of each keyed create
	next   int64
	writes int
}

// NewTracker starts a tracker with one open feature.
func NewTracker(t testing.TB, feature Issue) *Tracker {
	tr := &Tracker{
		issues: map[int64]*Issue{}, keyed: map[string]string{}, made: map[string]int64{}, next: feature.ID,
		labels: map[int64]string{LabelHuman: "human", LabelHold: "hold", LabelSecurity: "security", LabelDeferred: "deferred"},
	}
	tr.Add(feature)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /projects/HOME", tr.project)
	mux.HandleFunc("GET /projects/HOME/issues", tr.list)
	mux.HandleFunc("GET /projects/HOME/issues/search", tr.search)
	mux.HandleFunc("POST /projects/HOME/labels", tr.createLabel)
	mux.HandleFunc("PUT /projects/HOME/factory-human-gates/{key}", tr.createIssue)
	mux.HandleFunc("GET /issues/{id}", tr.issue)
	mux.HandleFunc("GET /issues/{id}/feed", tr.feed)
	mux.HandleFunc("PATCH /issues/{id}", tr.patch)
	mux.HandleFunc("PUT /issues/{id}/factory-comments/{key}", tr.comment)
	mux.HandleFunc("POST /issues/{id}/links", tr.link)
	tr.Server = httptest.NewServer(mux)
	t.Cleanup(tr.Close)
	return tr
}

func reply(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

// Add files an issue. An issue without an ID gets the next one.
func (tr *Tracker) Add(issue Issue) *Issue {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.add(issue)
}

func (tr *Tracker) add(issue Issue) *Issue {
	if issue.ID == 0 {
		tr.next++
		issue.ID = tr.next
	}
	if issue.Column == 0 {
		issue.Column = Todo
	}
	tr.next = max(tr.next, issue.ID)
	tr.issues[issue.ID] = &issue
	return &issue
}

// Get returns a copy of an issue.
func (tr *Tracker) Get(id int64) Issue {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return *tr.issues[id]
}

// Edit changes an issue as a person or a merge does.
func (tr *Tracker) Edit(id int64, edit func(*Issue)) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	edit(tr.issues[id])
}

// Children has the sub-issues of an issue in the order of their IDs.
func (tr *Tracker) Children(id int64) []Issue {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.children(id)
}

func (tr *Tracker) children(id int64) []Issue {
	var out []Issue
	for _, i := range tr.issues {
		if i.Parent == id {
			out = append(out, *i)
		}
	}
	slices.SortFunc(out, func(a, b Issue) int { return int(a.ID - b.ID) })
	return out
}

// Writes is the number of writes that changed something.
func (tr *Tracker) Writes() int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.writes
}

func (tr *Tracker) project(w http.ResponseWriter, _ *http.Request) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var labels []obj
	for id, name := range tr.labels {
		labels = append(labels, obj{"id": id, "name": name})
	}
	reply(w, 200, obj{
		"columns": []obj{
			{"id": Todo, "name": "Todo", "stateType": "unstarted"},
			{"id": Doing, "name": "In progress", "stateType": "started"},
			{"id": Done, "name": "Done", "stateType": "completed"},
			{"id": Canceled, "name": "Canceled", "stateType": "canceled"},
			{"id": Backlog, "name": "Backlog", "stateType": "backlog"},
		},
		"labels": labels,
		"assignees": []obj{
			{"userId": Joe, "username": "joe", "kind": "member"}, {"userId": Bot, "username": "bot", "kind": "agent"},
		},
	})
}

func (tr *Tracker) ref(i *Issue) obj {
	return obj{"id": i.ID, "identifier": i.Key(), "title": i.Title, "columnId": i.Column, "archived": i.Archived}
}

// row is an issue in a list, which has no links and no sub-issues.
func (tr *Tracker) row(i *Issue) obj {
	out := tr.ref(i)
	out["description"], out["labelIds"], out["assigneeUserId"] = i.Description, append([]int64{}, i.Labels...), nil
	if i.Assignee != "" {
		out["assigneeUserId"] = i.Assignee
	}
	if i.Priority != "" {
		out["priority"] = i.Priority
	}
	if i.Parent != 0 {
		out["parentId"] = i.Parent
	}
	return out
}

func (tr *Tracker) list(w http.ResponseWriter, r *http.Request) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	column, _ := strconv.ParseInt(r.URL.Query().Get("columnId"), 10, 64)
	rows := []obj{}
	for id := int64(1); id <= tr.next; id++ {
		if i := tr.issues[id]; i != nil && i.Column == column {
			rows = append(rows, tr.row(i))
		}
	}
	reply(w, 200, rows)
}

// search finds text in the keys of all columns, as itsaplan does.
func (tr *Tracker) search(w http.ResponseWriter, r *http.Request) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	rows := []obj{}
	for id := int64(1); id <= tr.next; id++ {
		if i := tr.issues[id]; i != nil && strings.Contains(i.Key(), r.URL.Query().Get("q")) {
			rows = append(rows, tr.ref(i))
		}
	}
	reply(w, 200, rows)
}

func (tr *Tracker) find(w http.ResponseWriter, r *http.Request) *Issue {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	issue := tr.issues[id]
	if issue == nil {
		reply(w, 404, obj{"error": "no issue"})
	}
	return issue
}

func (tr *Tracker) issue(w http.ResponseWriter, r *http.Request) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	i := tr.find(w, r)
	if i == nil {
		return
	}
	out := tr.row(i)
	if p := tr.issues[i.Parent]; p != nil {
		out["parent"] = tr.ref(p)
	}
	var subtasks, links []obj
	for _, c := range tr.children(i.ID) {
		subtasks = append(subtasks, tr.ref(&c))
	}
	for _, b := range i.Blockers {
		links = append(links, obj{"kind": "blocks", "direction": "inward", "issue": tr.ref(tr.issues[b])})
	}
	for _, other := range tr.issues {
		if slices.Contains(other.Blockers, i.ID) {
			links = append(links, obj{"kind": "blocks", "direction": "outward", "issue": tr.ref(other)})
		}
	}
	out["subtasks"], out["links"] = subtasks, links
	reply(w, 200, out)
}

// feed has the comments of an issue, the newest first.
func (tr *Tracker) feed(w http.ResponseWriter, r *http.Request) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	issue := tr.find(w, r)
	if issue == nil {
		return
	}
	items := []obj{}
	for _, body := range slices.Backward(issue.Comments) {
		items = append(items, obj{"body": body, "author": obj{"name": "factory-coordinator"}})
	}
	reply(w, 200, obj{"items": items})
}

// AddLabel adds a label to the project.
func (tr *Tracker) AddLabel(name string) int64 {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	id := int64(20 + len(tr.labels))
	tr.labels[id] = name
	return id
}

func (tr *Tracker) createLabel(w http.ResponseWriter, r *http.Request) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var in struct{ Name string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	id := int64(20 + len(tr.labels))
	tr.labels[id] = in.Name
	tr.writes++
	reply(w, 201, obj{"id": id, "name": in.Name})
}

// once follows the keyed routes: the same key and body is a replay, and
// another body gets 409.
func (tr *Tracker) once(w http.ResponseWriter, r *http.Request, out any) (first, ok bool) {
	var raw bytes.Buffer
	_, _ = raw.ReadFrom(r.Body)
	_ = json.Unmarshal(raw.Bytes(), out)
	old, seen := tr.keyed[r.URL.Path]
	if seen && old != raw.String() {
		reply(w, 409, obj{"error": "Idempotency key already bound to different payload"})
		return false, false
	}
	if !seen {
		tr.keyed[r.URL.Path] = raw.String()
		tr.writes++
	}
	return !seen, true
}

func (tr *Tracker) createIssue(w http.ResponseWriter, r *http.Request) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var in struct {
		Title, Description string
		ColumnID, ParentID int64
	}
	first, ok := tr.once(w, r, &in)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if first {
		tr.made[key] = tr.add(Issue{Title: in.Title, Description: in.Description, Column: in.ColumnID, Parent: in.ParentID}).ID
	}
	reply(w, 201, obj{"id": tr.made[key], "gateKey": key, "revision": 1, "created": first})
}

func (tr *Tracker) comment(w http.ResponseWriter, r *http.Request) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	issue := tr.find(w, r)
	var in struct{ Body string }
	if issue == nil {
		return
	}
	first, ok := tr.once(w, r, &in)
	if !ok {
		return
	}
	if first {
		issue.Comments = append(issue.Comments, in.Body)
	}
	reply(w, 201, obj{"id": 1, "issueId": issue.ID, "revision": 1, "created": first})
}

func (tr *Tracker) patch(w http.ResponseWriter, r *http.Request) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	issue := tr.find(w, r)
	if issue == nil {
		return
	}
	var in map[string]json.RawMessage
	_ = json.NewDecoder(r.Body).Decode(&in)
	for field, raw := range in {
		switch field {
		case "title":
			_ = json.Unmarshal(raw, &issue.Title)
		case "description":
			_ = json.Unmarshal(raw, &issue.Description)
		case "columnId":
			_ = json.Unmarshal(raw, &issue.Column)
		case "priority":
			issue.Priority = ""
			_ = json.Unmarshal(raw, &issue.Priority)
		case "labelIds":
			issue.Labels = nil
			_ = json.Unmarshal(raw, &issue.Labels)
		case "assigneeUserId":
			issue.Assignee = ""
			_ = json.Unmarshal(raw, &issue.Assignee)
		}
	}
	tr.writes++
	reply(w, 200, tr.ref(issue))
}

func (tr *Tracker) link(w http.ResponseWriter, r *http.Request) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	blocker := tr.find(w, r)
	if blocker == nil {
		return
	}
	var in struct {
		TargetIssueID int64
		Kind          string
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	target := tr.issues[in.TargetIssueID]
	if target == nil || in.Kind != "blocks" {
		reply(w, 400, obj{"error": "bad link"})
		return
	}
	if slices.Contains(target.Blockers, blocker.ID) {
		reply(w, 409, obj{"error": "the link exists"})
		return
	}
	target.Blockers = append(target.Blockers, blocker.ID)
	tr.writes++
	reply(w, 201, obj{})
}

// --- The budget ledger. ------------------------------------------------------

// Pool is the root of the budget tree.
const Pool = "tenant=homelab/factory-pool"

// Meter follows mesh_meter_move_budget: it moves only free units, and the same
// request ID is a replay.
type Meter struct {
	mu       sync.Mutex
	accounts map[string]*meshv1.AccountBalance
	requests map[string]string

	// Read can fail a read of a balance.
	Read func(path string) error
}

// NewMeter opens a ledger with the units in the factory pool.
func NewMeter(units uint64) *Meter {
	return &Meter{requests: map[string]string{}, accounts: map[string]*meshv1.AccountBalance{Pool: {Path: Pool, Funded: units, Available: units}}}
}

// Balance reads an account. An account that does not exist is empty.
func (m *Meter) Balance(path string) (funded, used, allocated, available uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.accounts[path]
	return a.GetFunded(), a.GetUsed(), a.GetAllocated(), a.GetAvailable()
}

// Spend uses units of an account.
func (m *Meter) Spend(path string, units uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.accounts[path]
	a.Used += units
	a.Available -= units
}

func parentOf(path string) string { return path[:strings.LastIndex(path, "/")] }

func (m *Meter) move(id, from, to string, units uint64, all bool) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	request := fmt.Sprint(from, " ", to, " ", units, " ", all)
	if old, ok := m.requests[id]; ok {
		if old != request {
			return 0, status.Error(codes.AlreadyExists, "the request has other values")
		}
		return 0, nil
	}
	source, target := m.accounts[from], m.accounts[to]
	if source == nil || target == nil {
		return 0, status.Error(codes.NotFound, "no account")
	}
	if all {
		units = source.Available
	}
	if units > source.Available {
		return 0, status.Error(codes.ResourceExhausted, "not enough free units")
	}
	// Up from the source to the account that has both, and down to the target.
	source.Available -= units
	target.Available += units
	has := func(path, child string) bool { return path == child || strings.HasPrefix(child, path+"/") }
	for n := from; !has(n, to); n = parentOf(n) {
		m.accounts[n].Funded -= units
		m.accounts[parentOf(n)].Allocated -= units
	}
	for n := to; !has(n, from); n = parentOf(n) {
		m.accounts[n].Funded += units
		m.accounts[parentOf(n)].Allocated += units
	}
	m.requests[id] = request
	return units, nil
}

func (m *Meter) Allocate(_ context.Context, q *meshv1.AllocateRequest, _ ...grpc.CallOption) (*meshv1.AllocateResponse, error) {
	if parentOf(q.ChildPath) != q.ParentPath {
		return nil, status.Error(codes.InvalidArgument, "not a child")
	}
	m.mu.Lock()
	if m.accounts[q.ParentPath] != nil && m.accounts[q.ChildPath] == nil && m.accounts[q.ParentPath].Available >= q.AmountUnits {
		m.accounts[q.ChildPath] = &meshv1.AccountBalance{Path: q.ChildPath}
	}
	exists, parent := m.accounts[q.ChildPath] != nil, m.accounts[q.ParentPath] != nil
	m.mu.Unlock()
	if parent && !exists {
		return nil, status.Error(codes.ResourceExhausted, "not enough free units")
	}
	_, err := m.move(q.RequestId, q.ParentPath, q.ChildPath, q.AmountUnits, false)
	return &meshv1.AllocateResponse{}, err
}

func (m *Meter) Transfer(_ context.Context, q *meshv1.TransferRequest, _ ...grpc.CallOption) (*meshv1.TransferResponse, error) {
	_, err := m.move(q.RequestId, q.FromPath, q.ToPath, q.AmountUnits, false)
	return &meshv1.TransferResponse{}, err
}

func (m *Meter) Reclaim(_ context.Context, q *meshv1.ReclaimRequest, _ ...grpc.CallOption) (*meshv1.ReclaimResponse, error) {
	units, err := m.move(q.RequestId, q.ChildPath, q.ParentPath, 0, true)
	return &meshv1.ReclaimResponse{ReclaimedUnits: units}, err
}

func (m *Meter) GetBalance(_ context.Context, q *meshv1.GetBalanceRequest, _ ...grpc.CallOption) (*meshv1.GetBalanceResponse, error) {
	if m.Read != nil {
		if err := m.Read(q.Path); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.accounts[q.Path]
	if a == nil {
		return nil, status.Error(codes.NotFound, "no account")
	}
	return &meshv1.GetBalanceResponse{Balance: &meshv1.AccountBalance{
		Path: a.Path, Funded: a.Funded, Used: a.Used, Allocated: a.Allocated, Available: a.Available,
	}}, nil
}

// --- factory-artifacts. ------------------------------------------------------

// Artifacts keeps the inputs and the blobs of each turn by "<turn>/<name>".
type Artifacts struct {
	mu     sync.Mutex
	Inputs map[string][]byte
	Blobs  map[string][]byte
	Zones  map[string]string // the role in the grant of each turn
	Flows  map[string]string // the workflow ID in the grant of each turn
	spent  map[string]int64  // the settled spend in the grant of each turn

	// ReadGrant can change the grant that a reader of a turn gets.
	ReadGrant func(turnID string, grant *author.TurnGrant)

	Turns    map[string]author.ChildTurn // the active turn of each workflow
	OneShot  bool                        // the actors do not stay between turns
	LostAcks int                         // aborts that apply and whose answer is lost
}

func NewArtifacts() *Artifacts {
	return &Artifacts{Inputs: map[string][]byte{}, Blobs: map[string][]byte{}, Zones: map[string]string{}, Flows: map[string]string{}, Turns: map[string]author.ChildTurn{}, spent: map[string]int64{}}
}

// Settle adds the cost of a call to the grant of its turn.
func (a *Artifacts) Settle(turnID string, units uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.spent[turnID] += int64(units)
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (a *Artifacts) PutInput(_ context.Context, turnID, name string, data []byte, _ string) (activities.InputRef, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.Inputs[turnID+"/"+name] = data
	return activities.InputRef{Name: name, S3Key: "inputs/" + turnID + "/" + name, SHA256: digest(data)}, nil
}

func (a *Artifacts) PutBlob(_ context.Context, turnID, name string, data []byte, _ string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.Blobs[turnID+"/"+name] = data
	return digest(data), nil
}

func (a *Artifacts) GetBlob(_ context.Context, turnID, name string) ([]byte, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	data, ok := a.Blobs[turnID+"/"+name]
	if !ok {
		return nil, "", conflict.WrapHTTPStatus(http.StatusNotFound, "factory-artifacts", "blob_not_found")
	}
	return data, digest(data), nil
}

// TurnGrant reads the grant that the workflow reserved for a turn.
func (a *Artifacts) TurnGrant(_ context.Context, turnID string) (author.TurnGrant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	zone, ok := a.Zones[turnID]
	if !ok {
		return author.TurnGrant{}, conflict.WrapHTTPStatus(http.StatusNotFound, "factory-artifacts", "grant_not_found")
	}
	grant := author.TurnGrant{Role: zone, WorkflowID: a.Flows[turnID], SettledSpendMicros: a.spent[turnID]}
	for key, data := range a.Blobs {
		if name, ok := strings.CutPrefix(key, turnID+"/"); ok {
			grant.Blobs = append(grant.Blobs, activities.TurnBlob{Name: name, SHA256: digest(data)})
		}
	}
	if a.ReadGrant != nil {
		a.ReadGrant(turnID, &grant)
	}
	return grant, nil
}

func (a *Artifacts) ActiveTurn(_ context.Context, _, workflowID string) (*author.ChildTurn, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	turn, ok := a.Turns[workflowID]
	if !ok {
		return nil, false, nil
	}
	return &turn, !a.OneShot, nil
}

// AbortTurn raises the generation once for each target, as factory-artifacts.
func (a *Artifacts) AbortTurn(_ context.Context, turnID string, generation int64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for workflowID, turn := range a.Turns {
		if turn.TurnID == turnID && (turn.AbortGeneration == generation || turn.AbortGeneration == generation-1) {
			turn.AbortGeneration = generation
			a.Turns[workflowID] = turn
			if a.LostAcks > 0 {
				a.LostAcks--
				return conflict.WrapHTTPStatus(http.StatusBadGateway, "factory-artifacts", "lost")
			}
			return nil
		}
	}
	return conflict.WrapHTTPStatus(http.StatusConflict, "factory-artifacts", "grant_inactive")
}

func (*Artifacts) SaveReviewCandidate(context.Context, review.CandidateReview) error { return nil }

// Commit commits a turn with the last message of its model, and returns the
// digest of its manifest.
func (a *Artifacts) Commit(turnID, role, finalText string) string {
	return a.commit("", turnID, role, finalText)
}

// CommitWake commits one wake of a resident turn.
func (a *Artifacts) CommitWake(wake int, turnID, role, finalText string) string {
	return a.commit(fmt.Sprintf("wakes/%04d/", wake), turnID, role, finalText)
}

func (a *Artifacts) commit(dir, turnID, role, finalText string) string {
	result, _ := json.Marshal(review.TurnResult{TurnID: turnID, Role: role, FinalText: finalText})
	manifest, _ := json.Marshal(review.TurnManifest{
		TurnID: turnID, Role: role, Artifacts: []review.ArtifactEntry{{Name: dir + "result.json", SHA256: digest(result)}},
	})
	a.mu.Lock()
	defer a.mu.Unlock()
	a.Blobs[turnID+"/"+dir+"result.json"], a.Blobs[turnID+"/"+dir+"manifest.json"] = result, manifest
	a.Zones[turnID] = role
	return digest(manifest)
}
