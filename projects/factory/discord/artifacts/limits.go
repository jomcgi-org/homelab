package artifacts

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

// Each Discord server has two folders, <server>/ and private/<server>/, and each
// folder has its own limits (HOME-2678). A put lists the folder that its file goes
// to and counts it. No count is kept between two calls, so a crash, a file that an
// operator removes or a second pod leaves no wrong count.

// Limit is the most that one folder of one server may hold.
type Limit struct {
	Bytes int64
	Files int
}

// Limits are the limits of each server: Server for the folder that every member
// can open, and Private for the folder that only Joe can open. A zero limit admits
// no file.
type Limits struct{ Server, Private Limit }

func (l Limits) of(p turnplace.Place) Limit {
	if p.Private {
		return l.Private
	}
	return l.Server
}

// maxPage is the most keys that Garage returns in one page of a listing.
const maxPage = 1000

// usage is what a folder holds, for the log. No text for the model has it: a turn
// in an open channel must learn nothing about private files.
type usage struct {
	folder turnplace.Place
	limit  Limit
	bytes  int64
	files  int
	// more says that the folder has more files than its limit. The listing then
	// stopped, so bytes and files are those that it saw.
	more bool
}

// file is the file that a put replaces. With found false, there is none.
type file struct {
	size  int64
	found bool
}

// count lists the folder of p, and finds the file at key in it. The listing stops
// when it has seen more files than the limit.
func (s *Store) count(ctx context.Context, p turnplace.Place, key string) (usage, file, error) {
	u := usage{folder: p, limit: s.Limits.of(p)}
	var old file
	from := ""
	for {
		objects, next, err := s.S3.ListPage(ctx, p.Folder(), from, min(maxPage, u.limit.Files+1-u.files))
		if err != nil {
			return usage{}, file{}, err
		}
		for _, o := range objects {
			if !strings.HasPrefix(o.Key, p.Folder()) {
				return usage{}, file{}, errors.New("s3 listed a key outside the prefix")
			}
			u.files++
			u.bytes += o.Size
			if o.Key == key {
				old = file{size: o.Size, found: true}
			}
		}
		if u.files > u.limit.Files {
			u.more = true
			old, err = s.stored(ctx, key)
			return u, old, err
		}
		if next == "" {
			return u, old, nil
		}
		if len(objects) == 0 {
			return usage{}, file{}, errors.New("s3 list: an empty page that is not the last")
		}
		from = next
	}
}

// admits reports whether a file of size bytes may take the place of old. Only a
// write that grows the folder over a limit is refused, so a folder over its limit
// can still get smaller. A folder with more files than its limit is full.
// invariant: HOME-2678-1
func (u usage) admits(old file, size int64) bool {
	if !old.found && u.files+1 > u.limit.Files {
		return false
	}
	return size <= old.size || !u.more && u.bytes-old.size+size <= u.limit.Bytes
}

// after returns the usage when a file of size bytes took the place of old.
func (u usage) after(old file, size int64) usage {
	if u.more {
		return u
	}
	if !old.found {
		u.files++
	}
	u.bytes += size - old.size
	return u
}

// attrs are the fields of the log line of a put.
func (u *usage) attrs() []any {
	if u == nil {
		return nil
	}
	kind := "server"
	if u.folder.Private {
		kind = "private"
	}
	return []any{
		"folder", kind, "server", u.folder.Server, "bytes", u.bytes, "files", u.files, "more", u.more,
		"maxBytes", u.limit.Bytes, "maxFiles", u.limit.Files,
	}
}

// lock waits until no other put works in the folder of p. The lock holds in this
// pod only: two pods in a rollout can each pass one write.
func (s *Store) lock(ctx context.Context, p turnplace.Place) (unlock func(), err error) {
	s.mu.Lock()
	l, ok := s.locks[p.Folder()]
	if !ok {
		if s.locks == nil {
			s.locks = map[string]chan struct{}{}
		}
		l = make(chan struct{}, 1)
		s.locks[p.Folder()] = l
	}
	s.mu.Unlock()
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// fullError refuses a put for which there is no room. Its text goes back to the
// model.
type fullError struct {
	reason string // A fixed word for the log.
	text   string
	usage  *usage // Of the folder, when its limit is the reason.
	err    error  // Of the store, when the bucket is full.
}

func (e *fullError) Error() string { return e.text }

// folderFull refuses a put from the place p in the folder of u. The texts name the
// limits and never the use.
func folderFull(p turnplace.Place, u usage) *fullError {
	kind, room := "The files of this server that every member can open", "To get room, delete a file of this channel or put a smaller file."
	if u.folder.Private {
		kind = "The private files of this server"
		if !p.Private {
			room = "No tool of this channel can give room. Tell Joe that Joe must remove private files. Do not put this file without private: every member could then open it."
		}
	}
	return &fullError{
		reason: "folder_full",
		text:   fmt.Sprintf("Not stored. %s are at their limit: %d MiB and %d files. %s", kind, u.limit.Bytes>>20, u.limit.Files, room),
		usage:  &u,
	}
}

// bucketFull refuses a put that Garage refused, because the bucket of all servers
// is at its quota.
func bucketFull(err error) *fullError {
	return &fullError{
		reason: "bucket_full",
		text:   "Not stored. The store of all servers is full, so another try does not help. Tell Joe that the store is full and that Joe must make room.",
		err:    err,
	}
}
