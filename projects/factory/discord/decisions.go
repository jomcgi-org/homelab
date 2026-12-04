package discord

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type Decisions struct {
	edits          atomic.Uint64
	REST           *REST
	Base, Operator string
	Token          func() (string, error)
}
type escalation struct {
	HandoffID                  int64
	Key, Title, ChoiceRevision string
	Choices                    []string
}
type interaction struct {
	ApplicationID string `json:"application_id"`
	Type          int
	ID, Token     string
	Channel       string `json:"channel_id"`
	User          User
	Data          struct {
		CustomID string `json:"custom_id"`
	}
	Message struct {
		ID         string
		Components []ReplyComponent
	}
}

var pickID = regexp.MustCompile(`^pick:([A-Za-z0-9_-]+-[0-9]+):([1-9][0-9]*):([A-Za-z0-9_-]{43}):([1-4])$`)

func (d *Decisions) Run(ctx context.Context, log *slog.Logger) {
	seen := map[string]string{}
	var generation uint64
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		if current := d.edits.Load(); current != generation {
			clear(seen)
			generation = current
		}
		if err := d.poll(ctx, seen); err != nil && ctx.Err() == nil {
			log.Warn("escalation DM refresh failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (d *Decisions) poll(ctx context.Context, seen map[string]string) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", d.Base+"/status", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("status HTTP %d", resp.StatusCode)
	}
	var snapshot struct{ NeedsYou []escalation }
	if err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&snapshot); err != nil {
		return err
	}
	var deliveryErr error
	for _, e := range snapshot.NeedsYou {
		if e.HandoffID <= 0 || len(e.Choices) == 0 {
			continue
		}
		ref := fmt.Sprintf("-# ref %x", sha256.Sum256([]byte(fmt.Sprintf("%s:%d", e.Key, e.HandoffID))))
		if seen[ref] == e.ChoiceRevision && e.ChoiceRevision != "" {
			continue
		}
		if err := d.deliver(ctx, e, ref); err != nil {
			deliveryErr = errors.Join(deliveryErr, err)
			continue
		}
		seen[ref] = e.ChoiceRevision
	}
	return deliveryErr
}

func (d *Decisions) deliver(ctx context.Context, e escalation, ref string) error {
	var dm struct{ ID string }
	if err := d.REST.do(ctx, "POST", "/users/@me/channels", map[string]string{"recipient_id": d.Operator}, &dm); err != nil {
		return err
	}
	me, err := d.REST.Me(ctx)
	if err != nil {
		return err
	}
	reply := NewReply(clipRunes(e.Key+" "+e.Title, 400), "")
	row := ReplyComponent{Type: 1}
	revision, err := hex.DecodeString(e.ChoiceRevision)
	if err != nil || len(revision) != sha256.Size {
		return fmt.Errorf("invalid revision")
	}
	for i, label := range e.Choices {
		style := 2
		if i == 0 {
			style = 1
		}
		id := fmt.Sprintf("pick:%s:%d:%s:%d", e.Key, e.HandoffID, base64.RawURLEncoding.EncodeToString(revision), i+1)
		if len(id) > 100 || !pickID.MatchString(id) {
			return fmt.Errorf("invalid choice identifier")
		}
		if len(label) > 80 {
			reply.Components = append(reply.Components, ReplyComponent{Type: componentText, Content: fmt.Sprintf("%d. %s [Full choice](https://factory-plan.jomcgi.dev/factory/issue/%s)", i+1, clipRunes(label, 260), e.Key)})
			label = fmt.Sprintf("Choice %d", i+1)
		}
		row.Components = append(row.Components, ReplyComponent{Type: 2, Style: style, Label: label, CustomID: id})
	}
	reply.Components = append(reply.Components, row, ReplyComponent{Type: componentText, Content: ref})
	before := ""
	for {
		page, err := d.REST.MessagesBefore(ctx, dm.ID, before)
		if err != nil {
			return err
		}
		for _, m := range page {
			if m.Author.ID == me.ID {
				for i, c := range m.Components {
					if c.Content == ref {
						// A successful interaction appends its confirmation after the ref.
						// Status can still contain this handoff until the next refresh.
						if i+1 < len(m.Components) && strings.HasPrefix(m.Components[i+1].Content, recordedChoicePrefix) {
							return nil
						}
						for _, component := range m.Components {
							if currentChoiceRow(component, row) {
								return nil
							}
						}
						return d.REST.Edit(ctx, dm.ID, m.ID, reply)
					}
				}
			}
		}
		if len(page) < 100 {
			break
		}
		before = page[len(page)-1].ID
	}
	reply.Nonce = strings.TrimPrefix(ref, "-# ref ")[:24]
	reply.EnforceNonce = true
	return d.REST.Send(ctx, dm.ID, reply)
}

func currentChoiceRow(actual Component, expected ReplyComponent) bool {
	if actual.Type != expected.Type || len(actual.Components) != len(expected.Components) {
		return false
	}
	for i, button := range actual.Components {
		if button.Disabled || button.CustomID != expected.Components[i].CustomID {
			return false
		}
	}
	return true
}

const recordedChoicePrefix = "Recorded choice "

func (d *Decisions) handle(ctx context.Context, t interaction) error {
	callback := func(body any) error {
		return d.REST.do(ctx, "POST", "/interactions/"+t.ID+"/"+t.Token+"/callback", body, nil)
	}
	if d.Operator == "" || t.User.ID != d.Operator {
		return callback(map[string]any{"type": 4, "data": map[string]any{"flags": 64, "content": "Only the operator can choose."}})
	}
	parts := pickID.FindStringSubmatch(t.Data.CustomID)
	if parts == nil {
		return nil
	}
	if err := callback(map[string]int{"type": 6}); err != nil {
		return err
	}
	retry := func() error {
		return d.REST.do(ctx, "POST", "/webhooks/"+t.ApplicationID+"/"+t.Token, map[string]any{"flags": 64, "content": "Could not confirm your decision. Please try again."}, nil)
	}
	handoff, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return err
	}
	revision, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil {
		return err
	}
	choice, _ := strconv.Atoi(parts[4])
	requestCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	body, _ := json.Marshal(map[string]any{"key": parts[1], "choice": choice, "handoffId": handoff})
	req, err := http.NewRequestWithContext(requestCtx, "POST", d.Base+"/decide", strings.NewReader(string(body)))
	if err != nil {
		return retry()
	}
	token, err := d.Token()
	if err != nil {
		return retry()
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("If-Match", strconv.Quote(hex.EncodeToString(revision)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return retry()
	}
	defer resp.Body.Close()
	msg := "This escalation is no longer available."
	switch resp.StatusCode {
	case 204:
		msg = fmt.Sprintf("%s%d.", recordedChoicePrefix, choice)
	case 404, 409:
	default:
		return retry()
	}
	reply := NewReply(msg, "")
	reply.Components = append(t.Message.Components, reply.Components...)
	for i := range reply.Components {
		for j := range reply.Components[i].Components {
			reply.Components[i].Components[j].Disabled = true
		}
	}
	defer d.edits.Add(1)
	return d.REST.Edit(ctx, t.Channel, t.Message.ID, reply)
}
