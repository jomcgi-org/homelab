// invariant: FACT-228
// invariant: HOME-228-1
package discord

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/notify"
)

var channelID = regexp.MustCompile(`^[0-9]{1,20}$`)

// maxDedupePages bounds the same-day history scan to 1,000 messages.
const maxDedupePages = 10

// NotificationHandler posts fixed-field notifications authenticated by a
// caller's projected Kubernetes ServiceAccount JWT (verified via TokenReview).
// Each post carries a "ref" line with its nonce. Before it posts, the handler
// reads the channel's messages from the start of the UTC day and skips a key
// that Bosun already posted. The record is the channel itself, so a same-day
// replay from a fresh caller or bridge process posts nothing (HOME-228-1).
func NotificationHandler(channels map[string]string, authenticate func(ctx context.Context, token string) (string, error), allowedSubjects []string, rest *REST) http.HandlerFunc {
	allowed := make(map[string]struct{}, len(allowedSubjects))
	if len(allowedSubjects) == 0 {
		allowed["system:serviceaccount:factory:author-apply"] = struct{}{}
	} else {
		for _, s := range allowedSubjects {
			s = strings.TrimSpace(s)
			if s != "" {
				allowed[s] = struct{}{}
			}
		}
	}
	var mu sync.Mutex
	var bot string
	return func(w http.ResponseWriter, r *http.Request) {
		scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		token = strings.TrimSpace(token)
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || authenticate == nil {
			w.WriteHeader(403)
			return
		}
		subject, err := authenticate(r.Context(), token)
		if err != nil {
			w.WriteHeader(403)
			return
		}
		if _, subjectOK := allowed[subject]; !subjectOK {
			w.WriteHeader(403)
			return
		}
		var n notify.Request
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&n) != nil || decoder.Decode(new(any)) != io.EOF {
			w.WriteHeader(400)
			return
		}
		channel := channels[n.Channel]
		if !channelID.MatchString(channel) {
			w.WriteHeader(403)
			return
		}
		text, err := n.Text.Render()
		if err != nil || (n.Level != "info" && n.Level != "warn" && n.Level != "error") {
			w.WriteHeader(400)
			return
		}
		hash := sha256.Sum256([]byte(channel + "/" + n.Text.Key))
		nonce := hex.EncodeToString(hash[:12])
		ref := "-# ref " + nonce
		reply := NewReply(n.Level+": "+text, "")
		if n.Text.Delivery != nil && n.Text.Delivery.Merges == 0 {
			// Keep the history marker on the same line as a quiet day.
			reply = NewReply(text+" · "+ref, "")
		} else {
			reply.Components = append(reply.Components, ReplyComponent{Type: componentText, Content: ref})
		}
		reply.Nonce = nonce
		reply.EnforceNonce = true

		// One check-then-post at a time, so concurrent replays post once.
		mu.Lock()
		defer mu.Unlock()
		if bot == "" {
			me, err := rest.Me(r.Context())
			if err != nil || me.ID == "" {
				w.WriteHeader(502)
				return
			}
			bot = me.ID
		}
		dayStart := time.Now().UTC().Truncate(24 * time.Hour)
		if n.Text.Triage != nil {
			parts := strings.Split(n.Text.Key, "/")
			if len(parts) != 3 || parts[0] != "factory" {
				w.WriteHeader(400)
				return
			}
			runDay, err := time.Parse(time.DateOnly, parts[1])
			if err != nil || runDay.After(dayStart) {
				w.WriteHeader(400)
				return
			}
			dayStart = runDay
		}
		var posted bool
		if d := n.Text.Delivery; d != nil {
			// Render validated Day. The key survives midnight and the bridge
			// can restart between the original send and its acknowledgement.
			start, parseErr := time.Parse(time.DateOnly, d.Day)
			if parseErr != nil || start.After(time.Now()) {
				w.WriteHeader(400)
				return
			}
			scan, cancel := context.WithTimeout(r.Context(), notify.Timeout)
			defer cancel()
			posted, err = postedSince(scan, rest, channel, bot, ref, start, 0)
		} else {
			posted, err = postedToday(r.Context(), rest, channel, bot, ref, dayStart)
		}
		if err != nil {
			w.WriteHeader(502)
			return
		}
		if posted {
			w.WriteHeader(204)
			return
		}
		if err := rest.Send(r.Context(), channel, reply); err != nil {
			w.WriteHeader(502)
			return
		}
		w.WriteHeader(204)
	}
}

// postedToday reports whether the bot posted ref in channel since dayStart.
func postedToday(ctx context.Context, rest *REST, channel, bot, ref string, dayStart time.Time) (bool, error) {
	return postedSince(ctx, rest, channel, bot, ref, dayStart, maxDedupePages)
}

// A zero page limit searches to the date boundary under the caller deadline.
func postedSince(ctx context.Context, rest *REST, channel, bot, ref string, dayStart time.Time, pageLimit int) (bool, error) {
	before := ""
	for page := 0; pageLimit == 0 || page < pageLimit; page++ {
		msgs, err := rest.MessagesBefore(ctx, channel, before)
		if err != nil {
			return false, err
		}
		for _, m := range msgs {
			if SentAt(m.Message).Before(dayStart) {
				return false, nil
			}
			if m.Author.ID != bot {
				continue
			}
			for _, c := range m.Components {
				if c.Type == componentText && (c.Content == ref || ((strings.HasPrefix(c.Content, "No PRs merged on ") || strings.HasPrefix(c.Content, "No PRs merged in the last 24 hours. ")) && strings.HasSuffix(c.Content, " · "+ref))) {
					return true, nil
				}
			}
		}
		if len(msgs) < 100 {
			return false, nil
		}
		next := msgs[len(msgs)-1].ID
		if next == "" || next == before {
			return false, errors.New("Discord history cursor did not advance")
		}
		before = next
	}
	return false, nil
}
