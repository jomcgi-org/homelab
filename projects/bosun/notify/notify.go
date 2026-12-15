// invariant: FACT-228
// invariant: HOME-228-1

// Package notify implements standalone Bosun's /notify endpoint with strict
// caller authentication, fixed-field validation, mention suppression, and
// channel-history UTC-day deduplication across caller and bridge restarts.
package notify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// MaxBodyBytes bounds incoming /notify JSON payloads.
	MaxBodyBytes = 4096
	// MaxDedupePages bounds same-day channel history scans to 1,000 messages.
	MaxDedupePages = 10
)

var (
	channelIDRe = regexp.MustCompile(`^[0-9]{1,20}$`)
	keyRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
)

// Request is the strict fixed-field payload accepted by POST /notify (FACT-228).
type Request struct {
	Channel string `json:"channel"`
	Level   string `json:"level"`
	Key     string `json:"key"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	Day     string `json:"day,omitempty"`
}

// AllowedMentions suppresses all Discord mentions on every notification (FACT-228).
type AllowedMentions struct {
	Parse []string `json:"parse"`
}

// Message is a Discord post created by the /notify handler.
type Message struct {
	Content         string          `json:"content"`
	Nonce           string          `json:"nonce"`
	EnforceNonce    bool            `json:"enforce_nonce"`
	AllowedMentions AllowedMentions `json:"allowed_mentions"`
}

// HistoryMessage is one prior channel message returned during deduplication.
type HistoryMessage struct {
	ID        string
	AuthorID  string
	Content   string
	Timestamp time.Time
}

// Poster abstracts Discord bot identity, history lookup, and message send.
type Poster interface {
	BotUserID(ctx context.Context) (string, error)
	MessagesBefore(ctx context.Context, channelID, beforeID string) ([]HistoryMessage, error)
	Send(ctx context.Context, channelID string, msg Message) error
}

// Config configures the /notify HTTP handler.
type Config struct {
	// Channels maps logical channel targets (e.g. "factory") to Discord snowflake IDs.
	Channels map[string]string
	// AllowedSubjects lists permitted Kubernetes ServiceAccount subjects
	// (defaults to ["system:serviceaccount:factory:author-apply"]).
	AllowedSubjects []string
	// Authenticate validates a caller's projected ServiceAccount JWT bearer token
	// (via Kubernetes TokenReview) and returns the authenticated subject.
	Authenticate func(ctx context.Context, token string) (string, error)
	// Poster delivers messages and reads Discord channel history.
	Poster Poster
	// Now overrides the UTC clock in tests.
	Now func() time.Time
}

// Nonce derives the deterministic 24-hex-character deduplication nonce for (channelID, key).
func Nonce(channelID, key string) string {
	sum := sha256.Sum256([]byte(channelID + "/" + key))
	return hex.EncodeToString(sum[:12])
}

// RefLine formats the channel-history deduplication marker appended to every post.
func RefLine(nonce string) string {
	return "-# ref " + nonce
}

// Handler returns an http.HandlerFunc implementing POST /notify with FACT-228
// and HOME-228-1 controls using projected ServiceAccount JWT caller auth.
func Handler(cfg Config) http.HandlerFunc {
	allowedSubjects := make(map[string]struct{}, len(cfg.AllowedSubjects))
	if len(cfg.AllowedSubjects) == 0 {
		allowedSubjects["system:serviceaccount:factory:author-apply"] = struct{}{}
	} else {
		for _, s := range cfg.AllowedSubjects {
			s = strings.TrimSpace(s)
			if s != "" {
				allowedSubjects[s] = struct{}{}
			}
		}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	var (
		mu    sync.Mutex
		botID string
	)

	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		token = strings.TrimSpace(token)
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || cfg.Authenticate == nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		subject, err := cfg.Authenticate(r.Context(), token)
		if err != nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if _, subjectOK := allowedSubjects[subject]; !subjectOK {
			w.WriteHeader(http.StatusForbidden)
			return
		}

		var req Request
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		channel := strings.TrimSpace(cfg.Channels[req.Channel])
		if !channelIDRe.MatchString(channel) {
			w.WriteHeader(http.StatusForbidden)
			return
		}

		if err := validateRequest(req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		now := nowFn().UTC()
		dayStart := now.Truncate(24 * time.Hour)
		pageLimit := MaxDedupePages
		if req.Day != "" {
			parsedDay, perr := time.Parse(time.DateOnly, req.Day)
			if perr != nil || parsedDay.After(now) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			dayStart = parsedDay.UTC()
			pageLimit = 0 // scan back to the explicit UTC day boundary
		}

		nonce := Nonce(channel, req.Key)
		ref := RefLine(nonce)
		content := fmt.Sprintf("%s: **%s**\n%s\n%s", req.Level, strings.TrimSpace(req.Title), strings.TrimSpace(req.Body), ref)
		msg := Message{
			Content:      content,
			Nonce:        nonce,
			EnforceNonce: true,
			// Suppress every Discord mention (FACT-228).
			AllowedMentions: AllowedMentions{Parse: []string{}},
		}

		if cfg.Poster == nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}

		// Serialize check-then-post so concurrent replays post at most once (HOME-228-1).
		mu.Lock()
		defer mu.Unlock()

		if botID == "" {
			id, err := cfg.Poster.BotUserID(r.Context())
			if err != nil || strings.TrimSpace(id) == "" {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			botID = id
		}

		posted, err := alreadyPosted(r.Context(), cfg.Poster, channel, botID, ref, dayStart, pageLimit)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if posted {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err := cfg.Poster.Send(r.Context(), channel, msg); err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func validateRequest(req Request) error {
	switch req.Level {
	case "info", "warn", "error":
	default:
		return errors.New("invalid level")
	}
	if !keyRe.MatchString(req.Key) {
		return errors.New("invalid key")
	}
	title := strings.TrimSpace(req.Title)
	body := strings.TrimSpace(req.Body)
	if title == "" || body == "" || len(title) > 200 || len(body) > 1500 {
		return errors.New("invalid title or body")
	}
	return nil
}

func alreadyPosted(ctx context.Context, poster Poster, channel, botID, ref string, dayStart time.Time, pageLimit int) (bool, error) {
	before := ""
	for page := 0; pageLimit == 0 || page < pageLimit; page++ {
		msgs, err := poster.MessagesBefore(ctx, channel, before)
		if err != nil {
			return false, err
		}
		for _, m := range msgs {
			if m.Timestamp.UTC().Before(dayStart) {
				return false, nil
			}
			if m.AuthorID != botID {
				continue
			}
			for _, line := range strings.Split(m.Content, "\n") {
				if strings.TrimSpace(line) == ref {
					return true, nil
				}
			}
		}
		if len(msgs) < 100 {
			return false, nil
		}
		next := msgs[len(msgs)-1].ID
		if next == "" || next == before {
			return false, errors.New("history cursor did not advance")
		}
		before = next
	}
	return false, nil
}
