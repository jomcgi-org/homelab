package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"math/bits"
	"mime"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/detect"
	statuspb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/codes"
)

const (
	maxBody              = 512 << 10
	maxAddressAndHeaders = 64 << 10
	maxCheckMessage      = maxBody + 2*maxAddressAndHeaders
	maxScanTime          = 75 * time.Millisecond
)

type scanner struct {
	authv3.UnimplementedAuthorizationServer
	// host runs the one active detector under its limits, mode and failure mode.
	host    *detect.Host
	slots   chan struct{}
	metrics *detectorMetrics
	labels  *labeler
	// routeDeadlines replaces the detector deadline for the gateway routes it
	// names (the context.route of the gateway policy). An LLM call carries a
	// session of up to 512 KiB, and its scan takes longer than 75 ms.
	routeDeadlines map[string]time.Duration
}

// deadline is the scan time of one check: the route deadline of its gateway
// route, else the detector deadline. The gateway sets the route name, not the
// client (labels.go contextRoute).
func (s *scanner) deadline(check *authv3.CheckRequest) time.Duration {
	if d, ok := s.routeDeadlines[check.GetAttributes().GetContextExtensions()[contextRoute]]; ok {
		return d
	}
	return s.host.Config().Limits.Deadline
}

func (s *scanner) Check(ctx context.Context, check *authv3.CheckRequest) (*authv3.CheckResponse, error) {
	select {
	case s.slots <- struct{}{}:
	default:
		return deny(codes.ResourceExhausted, typev3.StatusCode_ServiceUnavailable, capacityReason), nil
	}
	defer func() { <-s.slots }()
	begin := time.Now()
	deadline := s.deadline(check)
	scanCtx := ctx
	if deadline > 0 {
		var cancel context.CancelFunc
		scanCtx, cancel = context.WithTimeout(ctx, deadline)
		defer cancel()
	}

	req := check.GetAttributes().GetRequest().GetHttp()
	if req == nil || req.GetMethod() == "" || req.GetSize() != int64(len(req.GetRawBody())) || req.GetBody() != "" {
		return deny(codes.InvalidArgument, typev3.StatusCode_BadRequest, "scan requires a complete request"), nil
	}
	if len(req.GetRawBody()) > maxBody {
		return deny(codes.InvalidArgument, typev3.StatusCode_PayloadTooLarge, "request exceeds scan limit"), nil
	}

	address, err := url.ParseRequestURI(req.GetPath())
	if err != nil || !strings.HasPrefix(req.GetPath(), "/") {
		return deny(codes.InvalidArgument, typev3.StatusCode_BadRequest, "invalid request target"), nil
	}
	query, err := url.ParseQuery(address.RawQuery)
	if err != nil {
		return deny(codes.InvalidArgument, typev3.StatusCode_BadRequest, "invalid query"), nil
	}

	// Agentgateway supplies lower-case headers and joins repeated values.
	// Reject alternate header representations so one input is authoritative.
	if req.GetHeaderMap() != nil {
		return deny(codes.InvalidArgument, typev3.StatusCode_BadRequest, "unsupported header representation"), nil
	}
	headers := req.GetHeaders()
	if count, ok := headers["content-length"]; ok {
		n, err := strconv.ParseInt(count, 10, 64)
		if err != nil || n != req.GetSize() {
			return deny(codes.InvalidArgument, typev3.StatusCode_BadRequest, "scan requires a complete request"), nil
		}
	}
	encoding := strings.TrimSpace(headers["content-encoding"])
	if encoding != "" && !strings.EqualFold(encoding, "identity") {
		return deny(codes.InvalidArgument, typev3.StatusCode_UnsupportedMediaType, "unsupported content encoding"), nil
	}

	var fields strings.Builder
	fields.WriteString(req.GetHost())
	fields.WriteByte('\n')
	fields.WriteString(address.Path)
	fields.WriteByte('\n')
	for name, values := range query {
		for _, value := range values {
			fields.WriteString(name)
			fields.WriteByte('=')
			fields.WriteString(value)
			fields.WriteByte('\n')
		}
	}
	for name, value := range headers {
		fields.WriteString(name)
		fields.WriteString(": ")
		fields.WriteString(value)
		fields.WriteByte('\n')
	}
	if fields.Len() > maxAddressAndHeaders {
		return deny(codes.InvalidArgument, typev3.StatusCode_PayloadTooLarge, "request target or headers exceed scan limit"), nil
	}
	if !utf8.ValidString(fields.String()) {
		return deny(codes.InvalidArgument, typev3.StatusCode_BadRequest, "invalid text in request target or headers"), nil
	}

	body := req.GetRawBody()
	var decoded []byte
	var scratch *jsonScratch
	if len(body) != 0 {
		media, params, err := mime.ParseMediaType(headers["content-type"])
		charset := params["charset"]
		if err != nil || (charset != "" && !strings.EqualFold(charset, "utf-8")) || !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0 {
			return deny(codes.InvalidArgument, typev3.StatusCode_UnsupportedMediaType, "scan requires UTF-8 text"), nil
		}
		switch {
		case media == "text/plain":
		case media == "application/json" || (strings.HasPrefix(media, "application/") && strings.HasSuffix(media, "+json")):
			var valid bool
			if bytes.IndexByte(body, '\\') < 0 {
				valid = json.Valid(body)
			} else {
				scratch = jsonBuffers.Get().(*jsonScratch)
				decoded, valid = scratch.decode(body)
			}
			if !valid {
				return deny(codes.InvalidArgument, typev3.StatusCode_BadRequest, "invalid JSON body"), nil
			}
			if scanCtx.Err() != nil {
				return scanBudgetResponse(ctx)
			}
		default:
			return deny(codes.InvalidArgument, typev3.StatusCode_UnsupportedMediaType, "unsupported content type"), nil
		}
	}
	inputs := []detect.Input{{Bytes: []byte(fields.String()), Source: "address"}}
	if len(body) != 0 {
		inputs = append(inputs, detect.Input{Bytes: body, Source: "body"})
	}
	if len(decoded) != 0 {
		inputs = append(inputs, detect.Input{Bytes: decoded, Source: "body", Via: []string{"json"}})
	}
	// The caller's context, not scanCtx: the host applies the detector deadline
	// itself and tells a caller that left (no verdict) from a deadline (a
	// failure). The budget is what the request has left of the one window that
	// the JSON decoding above shares with the detector.
	verdict := s.host.ScanWithin(ctx, deadline-time.Since(begin), inputs...)
	// On a timeout the detector may still read decoded. Only a completed
	// scan returns ownership of the buffer to this goroutine.
	if scratch != nil && verdict.Canceled == nil && verdict.Outcome != detect.OutcomeFailed {
		clear(scratch.text)
		clear(scratch.rest)
		jsonBuffers.Put(scratch)
	}
	route, source := s.labels.labels(check)
	s.metrics.record(s.host, verdict, route, source)
	if verdict.Canceled != nil {
		return nil, verdict.Canceled
	}
	switch {
	case verdict.Outcome == detect.OutcomeBlocked && verdict.Deny:
		return deny(codes.PermissionDenied, typev3.StatusCode_Forbidden, "request contains a credential pattern"), nil
	case verdict.Outcome == detect.OutcomeFailed && verdict.Deny:
		return scanBudgetResponse(ctx)
	}
	return &authv3.CheckResponse{Status: &statuspb.Status{}}, nil
}

func scanBudgetResponse(ctx context.Context) (*authv3.CheckResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return deny(codes.ResourceExhausted, typev3.StatusCode_ServiceUnavailable, "request exceeds scan work limit"), nil
}

// Reuse the decoded body and the JSON structure across completed scans.
type jsonScratch struct{ text, rest []byte }

var jsonBuffers = sync.Pool{New: func() any { return new(jsonScratch) }}

// decode returns the strings of a JSON text, each with a newline behind
// it, and says whether the text is valid JSON. The scanner reads them in addition
// to the original text. The body is valid UTF-8 and contains a backslash.
//
// This is one pass over the strings, which are almost all of a large request. A
// quote outside a string always starts one, so the pass needs no other knowledge
// of JSON: json.Valid gets the text with all strings empty and decides on the rest.
// The pass visits each occurrence of a key, including values under duplicate keys.
func (buf *jsonScratch) decode(body []byte) (decoded []byte, valid bool) {
	const word = 8
	// A string loses its quotes and gets a newline, and an escape is longer than
	// its character. So the result is not longer than body. copyPlain writes whole
	// words, which can go over the end.
	// Round up so that a slightly larger request can use the same storage.
	if cap(buf.text) < len(body)+word {
		buf.text = make([]byte, 1<<bits.Len(uint(len(body)-1))+word)
	}
	buf.text = buf.text[:len(body)+word]
	text := buf.text
	rest := buf.rest[:0] // body with all strings empty
	size := 0
	for at := 0; ; {
		quote := bytes.IndexByte(body[at:], '"')
		if quote < 0 {
			rest = append(rest, body[at:]...)
			break
		}
		rest = append(rest, body[at:at+quote+1]...)
		rest = append(rest, '"')
		at += quote + 1
		for {
			n := copyPlain(text[size:], body[at:])
			at, size = at+n, size+n
			if at == len(body) || body[at] < ' ' {
				return nil, false
			}
			if body[at] == '"' {
				at++
				break
			}
			char, n := jsonEscape(body[at:])
			if n == 0 {
				return nil, false
			}
			at += n
			if char < utf8.RuneSelf {
				text[size] = byte(char)
				size++
			} else {
				size += utf8.EncodeRune(text[size:], char)
			}
		}
		text[size] = '\n'
		size++
	}
	buf.rest = rest
	if !json.Valid(rest) {
		return nil, false
	}
	return text[:size], true
}

// copyPlain copies src to dst up to the first quote, backslash or control
// character, and returns the number of bytes before it. dst has room for eight
// bytes more than src.
func copyPlain(dst, src []byte) int {
	const (
		ones  = 0x0101010101010101
		highs = 0x80 * ones
	)
	n := 0
	for ; n+8 <= len(src); n += 8 {
		word := binary.LittleEndian.Uint64(src[n:])
		binary.LittleEndian.PutUint64(dst[n:], word)
		// The high bit of a byte is set for each byte that stops the copy. A borrow
		// can set more bits, but only above the first one.
		quote, backslash := word^'"'*ones, word^'\\'*ones
		stop := ((quote-ones)&^quote | (backslash-ones)&^backslash | (word-' '*ones)&^word) & highs
		if stop != 0 {
			return n + bits.TrailingZeros64(stop)/8
		}
	}
	for ; n < len(src) && src[n] >= ' ' && src[n] != '"' && src[n] != '\\'; n++ {
		dst[n] = src[n]
	}
	return n
}

// jsonEscape returns the character of the escape at the start of s and the length
// of the escape, or 0 when it is not valid. Half of a surrogate pair stands for
// U+FFFD, as in encoding/json.
func jsonEscape(s []byte) (char rune, size int) {
	if len(s) < 2 {
		return 0, 0
	}
	switch s[1] {
	case '"', '\\', '/':
		return rune(s[1]), 2
	case 'b':
		return '\b', 2
	case 'f':
		return '\f', 2
	case 'n':
		return '\n', 2
	case 'r':
		return '\r', 2
	case 't':
		return '\t', 2
	}
	char, ok := unicodeEscape(s)
	if !ok {
		return 0, 0
	}
	if !utf16.IsSurrogate(char) {
		return char, 6
	}
	if low, ok := unicodeEscape(s[6:]); ok {
		if pair := utf16.DecodeRune(char, low); pair != utf8.RuneError {
			return pair, 12
		}
	}
	return utf8.RuneError, 6
}

// unicodeEscape reads \uXXXX at the start of s.
func unicodeEscape(s []byte) (char rune, ok bool) {
	if len(s) < 6 || s[0] != '\\' || s[1] != 'u' {
		return 0, false
	}
	for _, c := range s[2:6] {
		switch {
		case '0' <= c && c <= '9':
			c -= '0'
		case 'a' <= c|0x20 && c|0x20 <= 'f':
			c = c | 0x20 - 'a' + 10
		default:
			return 0, false
		}
		char = char<<4 | rune(c)
	}
	return char, true
}

func deny(code codes.Code, status typev3.StatusCode, reason string) *authv3.CheckResponse {
	return &authv3.CheckResponse{
		Status: &statuspb.Status{Code: int32(code), Message: reason},
		HttpResponse: &authv3.CheckResponse_DeniedResponse{DeniedResponse: &authv3.DeniedHttpResponse{
			Status: &typev3.HttpStatus{Code: status},
			Body:   reason,
		}},
	}
}
