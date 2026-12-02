package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"
)

type plannerThread struct {
	ID     string
	Parent string `json:"parent_id"`
	Type   int
}

// PlannerAdapter is scoped to one configured parent and operator. The caller
// supplies planner content, never a Discord destination.
type PlannerAdapter struct {
	rest             *REST
	parent, operator string
	stateFile        string
	mu               sync.Mutex
	threads          map[string]string // run -> Discord private thread
}

func NewPlannerAdapter(rest *REST, parent, operator, stateDir string) (*PlannerAdapter, error) {
	if stateDir == "" || rest == nil || !channelID.MatchString(parent) || !channelID.MatchString(operator) {
		return nil, errors.New("invalid planner configuration")
	}
	// One bridge writer owns this directory on persistent storage.
	info, err := os.Stat(stateDir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("planner state path must be a directory")
	}
	a := &PlannerAdapter{rest: rest, parent: parent, operator: operator, stateFile: filepath.Join(stateDir, parent+"-"+operator+".json"), threads: make(map[string]string)}
	data, err := os.ReadFile(a.stateFile)
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &a.threads); err != nil {
		return nil, err
	}
	if a.threads == nil {
		return nil, errors.New("invalid planner thread bindings")
	}
	seen := map[string]bool{}
	for run, id := range a.threads {
		if strings.TrimSpace(run) == "" || !channelID.MatchString(id) || seen[id] {
			return nil, errors.New("invalid planner thread binding")
		}
		seen[id] = true
	}
	return a, nil
}

func (a *PlannerAdapter) Post(ctx context.Context, run string, items, questions []string) (string, error) {
	if strings.TrimSpace(run) == "" || len(items) > 5 || len(questions) > 2 || len(items)+len(questions) == 0 {
		return "", errors.New("invalid planner discussion")
	}
	lines := []string{"<@" + a.operator + ">"}
	for i, item := range items {
		lines = append(lines, fmt.Sprintf("%d. %s", i+1, item))
	}
	lines = append(lines, questions...)
	content := strings.Join(lines, "\n")
	if utf8.RuneCountInString(content) > 2000 {
		return "", errors.New("planner message too long")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	id := a.threads[run]
	var thread plannerThread
	var err error
	if id == "" {
		err = a.rest.do(ctx, "POST", "/channels/"+a.parent+"/threads", map[string]any{"type": 12, "name": "Planner discussion", "invitable": false}, &thread)
	} else {
		err = a.rest.do(ctx, "GET", "/channels/"+id, nil, &thread)
	}
	if err != nil {
		return "", err
	}
	if thread.Type != 12 || thread.Parent != a.parent || !channelID.MatchString(thread.ID) || (id != "" && thread.ID != id) {
		return "", errors.New("unexpected planner destination")
	}
	if id == "" {
		for _, existing := range a.threads {
			if existing == thread.ID {
				return "", errors.New("planner thread already bound")
			}
		}
		a.threads[run] = thread.ID
		if err := a.saveBindings(); err != nil {
			delete(a.threads, run)
			return "", err
		}
	}
	// A previous rename may have succeeded even if syncing its directory failed.
	// Retry the sync before delivering to an existing binding as well.
	if err := a.syncBindingDirectory(); err != nil {
		return "", err
	}
	path := "/channels/" + thread.ID
	if err := a.rest.do(ctx, "PUT", path+"/thread-members/"+a.operator, nil, nil); err != nil {
		return "", err
	}
	err = a.rest.do(ctx, "POST", path+"/messages", map[string]any{"content": content, "allowed_mentions": map[string]any{"parse": []string{}, "users": []string{a.operator}}}, nil)
	return thread.ID, err
}

func (a *PlannerAdapter) saveBindings() error {
	f, err := os.CreateTemp(filepath.Dir(a.stateFile), ".bindings-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(a.threads)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), a.stateFile)
}

func (a *PlannerAdapter) syncBindingDirectory() error {
	dir, err := os.Open(filepath.Dir(a.stateFile))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

type PlannerContinuation struct{ ID, Run, Text string }

// Reply consumes an authenticated Discord gateway MESSAGE_CREATE.
func (a *PlannerAdapter) Reply(m Message) (PlannerContinuation, bool) {
	if m.Author.ID != a.operator || m.Author.Bot || m.WebhookID != "" || !channelID.MatchString(m.ID) || (m.Type != 0 && m.Type != 19) || strings.TrimSpace(m.Content) == "" {
		return PlannerContinuation{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for run, id := range a.threads {
		if id == m.ChannelID {
			return PlannerContinuation{"discord:" + m.ID, run, m.Content}, true
		}
	}
	return PlannerContinuation{}, false
}
