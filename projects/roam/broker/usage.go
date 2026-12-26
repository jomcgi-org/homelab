package broker

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
)

const (
	maxUsageJSON  = 2 << 20   // 2 MiB
	maxUsageLine  = 256 << 10 // 256 KiB
	maxUsageEvent = 256 << 10 // 256 KiB
)

type usageJSON struct {
	Input         *int64 `json:"input_tokens"`
	Output        *int64 `json:"output_tokens"`
	CacheRead     *int64 `json:"cache_read_input_tokens"`
	CacheWrite    *int64 `json:"cache_creation_input_tokens"`
	CacheCreation struct {
		OneHour *int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
}

func derefZero(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func (u usageJSON) tokens() tokenUsage {
	return tokenUsage{
		input:        derefZero(u.Input),
		output:       derefZero(u.Output),
		cacheRead:    derefZero(u.CacheRead),
		cacheWrite:   derefZero(u.CacheWrite),
		cacheWrite1h: derefZero(u.CacheCreation.OneHour),
	}
}

func (u usageJSON) hasNegative() bool {
	for _, p := range []*int64{u.Input, u.Output, u.CacheRead, u.CacheWrite, u.CacheCreation.OneHour} {
		if p != nil && *p < 0 {
			return true
		}
	}
	return false
}

// usageReader passes a Messages answer on unchanged and reads its token usage.
// It keeps a bounded part of the answer and refuses to treat partial usage as
// complete.
type usageReader struct {
	src     io.Reader
	sse     bool
	buf     []byte
	dropped bool // the JSON answer, or the current SSE line, is over its bound

	eventData    []byte // SSE: accumulated data: lines for the current event
	eventDropped bool   // SSE: current event overflowed maxUsageEvent
	hasData      bool   // SSE: current event had at least one data: line

	seen        tokenUsage // SSE: the largest count of each kind
	started     bool       // SSE: message_start had input_tokens
	counted     bool       // SSE: message_delta had output_tokens
	finished    bool       // SSE: message_delta stop_reason or message_stop
	parseFailed bool       // SSE: a message_* event overflowed or failed to parse
}

func newUsageReader(src io.Reader, contentType string) *usageReader {
	media, _, _ := mime.ParseMediaType(contentType)
	return &usageReader{src: src, sse: media == "text/event-stream"}
}

func (u *usageReader) Read(p []byte) (int, error) {
	n, err := u.src.Read(p)
	if u.sse {
		if n > 0 {
			u.lines(p[:n])
		}
		if err == io.EOF {
			u.flushEOF()
		}
	} else if n > 0 {
		u.keep(p[:n], maxUsageJSON)
	}
	return n, err
}

func (u *usageReader) keep(p []byte, limit int) {
	if u.dropped || len(u.buf)+len(p) > limit {
		u.buf, u.dropped = u.buf[:0], true
		return
	}
	u.buf = append(u.buf, p...)
}

func (u *usageReader) lines(p []byte) {
	for {
		line, rest, found := bytes.Cut(p, []byte("\n"))
		u.keep(line, maxUsageLine)
		if !found {
			return
		}
		u.consumeLine(u.buf, u.dropped)
		u.buf, u.dropped, p = u.buf[:0], false, rest
	}
}

func (u *usageReader) flushEOF() {
	if len(u.buf) > 0 || u.dropped {
		u.consumeLine(u.buf, u.dropped)
		u.buf, u.dropped = u.buf[:0], false
	}
	u.dispatchEvent()
}

func (u *usageReader) consumeLine(line []byte, overflowed bool) {
	line = bytes.TrimSuffix(line, []byte("\r"))
	if !overflowed && len(line) == 0 {
		u.dispatchEvent()
		return
	}
	if overflowed {
		if u.hasData {
			u.eventDropped = true
		}
		return
	}
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return
	}
	data = bytes.TrimPrefix(data, []byte(" "))
	if u.eventDropped {
		return
	}
	extra := len(data)
	if u.hasData {
		extra++ // joining '\n'
	}
	if len(u.eventData)+extra > maxUsageEvent {
		// Text deltas can be huge; only fail closed if the event looked like a
		// message_* lifecycle payload.
		if bytes.Contains(u.eventData, []byte("message_")) || bytes.Contains(data, []byte("message_")) {
			u.parseFailed = true
		}
		u.eventData = u.eventData[:0]
		u.eventDropped = true
		u.hasData = true
		return
	}
	if u.hasData {
		u.eventData = append(u.eventData, '\n')
	}
	u.eventData = append(u.eventData, data...)
	u.hasData = true
}

func (u *usageReader) dispatchEvent() {
	if !u.hasData {
		return
	}
	data := u.eventData
	dropped := u.eventDropped
	u.eventData = u.eventData[:0]
	u.eventDropped = false
	u.hasData = false
	if dropped {
		return
	}
	u.event(data)
}

func (u *usageReader) event(data []byte) {
	// Skip the parse of non-lifecycle text deltas.
	if !bytes.Contains(data, []byte("message_")) {
		return
	}
	var event struct {
		Type    string `json:"type"`
		Message *struct {
			Usage *usageJSON `json:"usage"`
		} `json:"message"`
		Delta struct {
			StopReason string `json:"stop_reason"`
		} `json:"delta"`
		Usage *usageJSON `json:"usage"`
	}
	if json.Unmarshal(data, &event) != nil {
		// A malformed payload mentioning a message lifecycle event cannot be
		// trusted to have left input/output counts intact.
		if bytes.Contains(data, []byte(`"message_start"`)) || bytes.Contains(data, []byte(`"message_delta"`)) {
			u.parseFailed = true
		}
		return
	}
	switch event.Type {
	case "message_start":
		if event.Message == nil || event.Message.Usage == nil || event.Message.Usage.Input == nil || event.Message.Usage.hasNegative() {
			u.parseFailed = true
			return
		}
		u.raise(event.Message.Usage.tokens())
		u.started = true
	case "message_delta":
		if event.Usage != nil {
			if event.Usage.hasNegative() {
				u.parseFailed = true
				return
			}
			u.raise(event.Usage.tokens())
			if event.Usage.Output != nil {
				u.counted = true
			}
		}
		u.finished = u.finished || event.Delta.StopReason != ""
	case "message_stop":
		u.finished = true
	}
}

// raise keeps the largest counts, because each event has cumulative ones.
func (u *usageReader) raise(t tokenUsage) {
	u.seen.input = max(u.seen.input, t.input)
	u.seen.output = max(u.seen.output, t.output)
	u.seen.cacheRead = max(u.seen.cacheRead, t.cacheRead)
	u.seen.cacheWrite = max(u.seen.cacheWrite, t.cacheWrite)
	u.seen.cacheWrite1h = max(u.seen.cacheWrite1h, t.cacheWrite1h)
}

// usage returns the final counts, or false for an answer without complete
// required token counts.
func (u *usageReader) usage() (tokenUsage, bool) {
	if u.sse {
		return u.seen, u.started && u.counted && u.finished && !u.parseFailed && u.seen.valid()
	}
	var answer struct {
		Usage *usageJSON `json:"usage"`
	}
	if u.dropped || json.Unmarshal(u.buf, &answer) != nil || answer.Usage == nil {
		return tokenUsage{}, false
	}
	if answer.Usage.Input == nil || answer.Usage.Output == nil || answer.Usage.hasNegative() {
		return tokenUsage{}, false
	}
	t := answer.Usage.tokens()
	return t, t.valid()
}
