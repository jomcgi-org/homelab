// Package artifacts is Bosun's artifact store (HOME-909): an MCP server whose
// tools put, list and delete files in the bosun-artifacts Garage bucket.
// Garage's website endpoint serves the bucket at https://artifact.jomcgi.dev
// behind Authentik; the edge adds a CSP sandbox to every response, because
// the content is untrusted.
package artifacts

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

// MaxBytes caps one artifact after decoding.
const MaxBytes = 2 << 20

// maxList caps one list answer.
const maxList = 200

const svgType = "image/svg+xml"

// contentTypes maps each allowed extension to the type the object is stored
// with. The type comes from the extension only, never from the caller.
// Markdown is stored as plain text: every browser shows it, none renders it.
// put stores no new SVG file. The type is here so that a call can still name an
// old one.
var contentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".md":   "text/plain; charset=utf-8",
	".txt":  "text/plain; charset=utf-8",
	".csv":  "text/csv; charset=utf-8",
	".json": "application/json",
	".svg":  svgType,
	".png":  "image/png",
}

var (
	snowflake = regexp.MustCompile(`^[0-9]{15,21}$`)
	segment   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
)

// pngMagic is the start of each PNG file.
var pngMagic = []byte("\x89PNG\r\n\x1a\n")

// ParamError is a bad argument; its message goes back to the model.
type ParamError struct{ Param, Message string }

func (e *ParamError) Error() string { return e.Param + ": " + e.Message }

// Store holds artifacts for the allowed servers.
type Store struct {
	S3      *S3
	BaseURL string // https://artifact.jomcgi.dev, no trailing slash
	// Servers lists the Discord guild IDs an artifact may be filed under.
	Servers map[string]bool
	// Lint says what put does with an HTML page that has a fault.
	Lint LintMode
	// Gate measures a kit page before it is stored. With nil, put skips it.
	Gate *Gate
	// Limits are the limits of each server. Without them, put stores nothing.
	Limits Limits

	// locks has one lock for each folder (Store.lock).
	mu    sync.Mutex
	locks map[string]chan struct{}
}

// serves reports whether files may go in a place: its server must be allowed,
// also for a private place. The edge serves /<server>/ to that server's
// Authentik group and authentik Admins, and every other path, private/<server>/
// included, to authentik Admins only.
func (s *Store) serves(p turnplace.Place) bool { return s.Servers[p.Server] }

// prefix is the start of each key in a place. The place comes from the caller's
// token (Handler.place), never from an argument, so a bad one is a fault of
// this service and not of the model.
func (s *Store) prefix(p turnplace.Place) (string, error) {
	if _, err := p.Audience(); err != nil {
		return "", err
	}
	if !s.serves(p) {
		return "", errors.New("the server of the place is not allowed")
	}
	return p.Prefix(), nil
}

// errExtension refuses a path with an extension that put does not store.
var errExtension = &ParamError{"path", "extension must be one of .html .md .txt .csv .json .png"}

// CleanPath validates a relative artifact path and returns its content type.
func CleanPath(p string) (string, error) {
	if len(p) == 0 || len(p) > 200 {
		return "", &ParamError{"path", "must be 1 to 200 characters"}
	}
	parts := strings.Split(p, "/")
	if len(parts) > 5 {
		return "", &ParamError{"path", "may have at most 5 segments"}
	}
	for _, part := range parts {
		if !segment.MatchString(part) {
			return "", &ParamError{"path", "segments use letters, digits, '.', '_' and '-', and start with a letter or digit"}
		}
	}
	ct, ok := contentTypes[strings.ToLower(path.Ext(p))]
	if !ok {
		return "", errExtension
	}
	return ct, nil
}

// Visibility is the one choice that a call has about its place.
type Visibility struct {
	// Private works in the private folder of the token's server and channel. From a place
	// that every member can read it only adds a file (onlyAdds). False keeps the
	// folder that the token names, so it opens nothing.
	Private bool `json:"private"`
}

// onlyAdds reports whether a call may only add a file. Text of every member can
// reach a turn in an open channel, so such a turn gets no name of a private file
// and changes none.
func (v Visibility) onlyAdds(p turnplace.Place) bool { return v.Private && !p.Private }

// errPrivateFile refuses a call that onlyAdds does not permit.
var errPrivateFile = &ParamError{"private", "a private file cannot be listed, deleted or replaced from a channel that every member can read. Use a new path."}

// The answers of delete when no file is at the path. The store reports success
// for such a key, and the model would then say that a file is gone.
var (
	errNoOpenFile    = &ParamError{"path", "no file is at this path. From this channel, a call without private reaches only the files that every member can open."}
	errNoPrivateFile = &ParamError{"path", "no file is at this path in the private files of this channel. A file that was made while every member could read the channel can still be open to them, and this channel cannot reach it."}
)

// in returns the place that a call works in.
func (v Visibility) in(p turnplace.Place) turnplace.Place {
	p.Private = p.Private || v.Private
	return p
}

// PutArgs are the put tool's arguments.
type PutArgs struct {
	Visibility
	Path     string `json:"path"`
	Content  string `json:"content"`
	Encoding string `json:"encoding"`
}

// PutResult is what put returns.
type PutResult struct {
	URL         string `json:"url"`
	Path        string `json:"path"`
	Bytes       int    `json:"bytes"`
	ContentType string `json:"contentType"`
	// Warnings name house design problems in an HTML page that LintWarn
	// stored all the same; fix the page and put it again.
	Warnings []string `json:"warnings,omitempty"`

	// report is the answer of the render gate, for a page that it measured. A
	// page that it refused is not stored.
	report *gateReport
	// usage is what the folder holds after the call, for a file that was stored.
	usage *usage
}

func (s *Store) Put(ctx context.Context, p turnplace.Place, a PutArgs) (PutResult, error) {
	if s.Gate != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, putTimeout)
		defer cancel()
	}
	in := a.in(p)
	prefix, err := s.prefix(in)
	if err != nil {
		return PutResult{}, err
	}
	ct, err := CleanPath(a.Path)
	if err != nil {
		return PutResult{}, err
	}
	if ct == svgType {
		return PutResult{}, errExtension
	}
	var body []byte
	switch a.Encoding {
	case "", "utf-8":
		body = []byte(a.Content)
	case "base64":
		if body, err = base64.StdEncoding.DecodeString(a.Content); err != nil {
			return PutResult{}, &ParamError{"content", "is not valid base64"}
		}
	default:
		return PutResult{}, &ParamError{"encoding", "must be utf-8 or base64"}
	}
	if len(body) == 0 || len(body) > MaxBytes {
		return PutResult{}, &ParamError{"content", fmt.Sprintf("must be 1 to %d bytes", MaxBytes)}
	}
	if ct == "image/png" {
		if !bytes.HasPrefix(body, pngMagic) {
			return PutResult{}, &ParamError{"content", "is not a PNG image; send PNG bytes with encoding base64"}
		}
	} else if !utf8.Valid(body) {
		return PutResult{}, &ParamError{"content", "must be UTF-8 text for this extension"}
	}
	// The lint runs before the storage call in each mode, so a page that breaks
	// the lint is never stored with no answer.
	var faults lintError
	var kit bool
	if strings.HasPrefix(ct, "text/html") {
		faults, kit = lint(string(body))
	}
	if s.Lint == LintBlock && len(faults) > 0 {
		return PutResult{}, faults
	}
	var report *gateReport
	if s.Gate != nil && kit && len(faults) == 0 {
		if report, err = s.Gate.check(ctx, body); err != nil {
			return PutResult{}, err
		}
		if report.refused() {
			return PutResult{Path: a.Path, report: report}, nil
		}
	}
	key := prefix + a.Path
	// The lock starts after the gate, which can take 45 seconds.
	unlock, err := s.lock(ctx, in)
	if err != nil {
		return PutResult{}, err
	}
	defer unlock()
	if a.onlyAdds(p) {
		// The check and the write are two steps, so calls in two pods at the same
		// moment can both pass. That is acceptable: both come from the same channel,
		// and the later one wins, as with any two puts at one path.
		old, err := s.stored(ctx, key)
		if err != nil {
			return PutResult{}, err
		}
		if old.found {
			return PutResult{}, errPrivateFile
		}
	}
	// invariant: HOME-2678-1
	use, old, err := s.count(ctx, in, key)
	if err != nil {
		return PutResult{}, err
	}
	size := int64(len(body))
	if !use.admits(old, size) {
		return PutResult{}, folderFull(p, use)
	}
	if err := s.S3.Put(ctx, key, body, ct); errors.Is(err, ErrFull) {
		return PutResult{}, bucketFull(err)
	} else if err != nil {
		return PutResult{}, err
	}
	use = use.after(old, size)
	return PutResult{URL: s.BaseURL + "/" + key, Path: a.Path, Bytes: len(body), ContentType: ct, Warnings: faults.texts(), report: report, usage: &use}, nil
}

// stored returns the file at key. In key order, key itself comes before each longer
// key that starts with it.
func (s *Store) stored(ctx context.Context, key string) (file, error) {
	objects, _, err := s.S3.List(ctx, key, 1)
	if err != nil || len(objects) == 0 || objects[0].Key != key {
		return file{}, err
	}
	return file{size: objects[0].Size, found: true}, nil
}

// Listed is one artifact in a list answer.
type Listed struct {
	Path  string `json:"path"`
	URL   string `json:"url"`
	Bytes int64  `json:"bytes"`
}

// ListResult is what list returns.
type ListResult struct {
	Artifacts []Listed `json:"artifacts"`
	Truncated bool     `json:"truncated"`
}

func (s *Store) List(ctx context.Context, p turnplace.Place, v Visibility) (ListResult, error) {
	prefix, err := s.prefix(v.in(p))
	if err != nil {
		return ListResult{}, err
	}
	if v.onlyAdds(p) {
		return ListResult{}, errPrivateFile
	}
	objects, truncated, err := s.S3.List(ctx, prefix, maxList)
	if err != nil {
		return ListResult{}, err
	}
	out := ListResult{Artifacts: []Listed{}, Truncated: truncated}
	for _, o := range objects {
		if !strings.HasPrefix(o.Key, prefix) {
			return ListResult{}, errors.New("s3 listed a key outside the prefix")
		}
		out.Artifacts = append(out.Artifacts, Listed{Path: strings.TrimPrefix(o.Key, prefix), URL: s.BaseURL + "/" + o.Key, Bytes: o.Size})
	}
	return out, nil
}

// DeleteArgs are the delete tool's arguments.
type DeleteArgs struct {
	Visibility
	Path string `json:"path"`
}

func (s *Store) Delete(ctx context.Context, p turnplace.Place, a DeleteArgs) (map[string]string, error) {
	prefix, err := s.prefix(a.in(p))
	if err != nil {
		return nil, err
	}
	if _, err := CleanPath(a.Path); err != nil {
		return nil, err
	}
	if a.onlyAdds(p) {
		return nil, errPrivateFile
	}
	old, err := s.stored(ctx, prefix+a.Path)
	if err != nil {
		return nil, err
	}
	if !old.found {
		if p.Private {
			return nil, errNoPrivateFile
		}
		return nil, errNoOpenFile
	}
	if err := s.S3.Delete(ctx, prefix+a.Path); err != nil {
		return nil, err
	}
	return map[string]string{"deleted": s.BaseURL + "/" + prefix + a.Path}, nil
}
