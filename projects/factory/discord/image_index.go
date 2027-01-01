package discord

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"slices"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// ImageStore tracks the lifetime of each display copy, including failed PUTs.
type ImageStore interface {
	ReconcileImages(context.Context, string, string, []archive.MessageImages) (int64, error)
	ReserveImage(context.Context, archive.ImageRecord) (bool, error)
	PublishImage(context.Context, archive.ImageRecord) (bool, error)
	ImageDeletes(context.Context) ([]string, error)
	ConfirmImageDelete(context.Context, string) error
}

// ImageBucket is the bridge's access to bosun-images.
type ImageBucket interface {
	Put(context.Context, string, []byte, string) error
	Get(context.Context, string) ([]byte, error)
	Delete(context.Context, string) error
}

// ImageIndex has one live worker so a slow CDN cannot delay message deletes.
// The backfill processes each page in place, before its signed URLs expire.
type ImageIndex struct {
	store   ImageStore
	bucket  ImageBucket
	fetcher *ImageFetcher
	live    chan archiveImage
	cleanup chan struct{}
}

func NewImageIndex(store ImageStore, bucket ImageBucket, fetcher *ImageFetcher) *ImageIndex {
	return &ImageIndex{
		store: store, bucket: bucket, fetcher: fetcher,
		live: make(chan archiveImage, defaultArchiveQueue), cleanup: make(chan struct{}, 1),
	}
}

type archiveImage struct {
	record archive.ImageRecord
	file   Attachment
}

// openForImages requires a current gateway snapshot even for REST history.
// Check the cached parent as well as the parent on the history page.
// invariant: HOME-2580-2
// invariant: HOME-2526-1
// invariant: HOME-2862-1
func (a *Archiver) openForImages(guildID, channelID string) bool {
	p := a.Places
	if p == nil {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return a.openForImagesLocked(guildID, channelID)
}

// allOpenForImages rechecks each channel that contributed to one request.
func (a *Archiver) allOpenForImages(guildID string, channels []string) bool {
	return !slices.ContainsFunc(channels, func(id string) bool { return !a.openForImages(guildID, id) })
}

func (a *Archiver) openForImagesLocked(guildID, channelID string) bool {
	p := a.Places
	pg := p.guilds[guildID]
	if !p.live || pg == nil {
		return false
	}
	c, ok := pg.channels[channelID]
	return ok && pg.open(guildID, c) && !p.hidden(c) && !a.Tickets.Hides(c.Channel) &&
		a.admit(guildID, channelID, c.ParentID, true)
}

// File names are untrusted and can repeat within one message.
func imageKey(guildID, channelID, messageID string, file Attachment) string {
	return strings.Join([]string{guildID, channelID, messageID, file.ID.String()}, "/") + ".jpg"
}

// Match retained files by ID even when Discord omits their media type.
func (a *Archiver) messageImages(guildID, channelID string, m HistoryMessage) archive.MessageImages {
	caption := a.Places.Resolve(guildID, m.Text(), m.Mentions)
	keys := make([]string, 0, len(m.Attachments))
	for _, file := range m.Attachments {
		keys = append(keys, imageKey(guildID, channelID, m.ID, file))
	}
	return archive.MessageImages{MessageID: m.ID, EditedAt: m.Edited, Caption: &caption, Keys: keys}
}

func (a *Archiver) reconcileImages(ctx context.Context, source, guildID, channelID string, messages []archive.MessageImages) {
	if len(messages) == 0 || !a.openForImages(guildID, channelID) {
		return
	}
	n, err := a.ImageIndex.store.ReconcileImages(ctx, guildID, channelID, messages)
	if err != nil {
		a.Metrics.imageFailed(source, "reconcile")
		a.warn("archive image reconcile failed", "guild", guildID, "channel", channelID, "source", source)
	} else if n > 0 {
		a.ImageIndex.wakeCleanup()
	}
}

func (a *Archiver) imageJobs(r archive.Row, m HistoryMessage) []archiveImage {
	if a.ImageIndex == nil || !hasImageAttachment(m.Attachments) || m.Forwarded() ||
		(m.ChannelID != "" && m.ChannelID != r.ChannelID) || (m.GuildID != "" && m.GuildID != r.GuildID) ||
		snowflakeID(r.AuthorID) == 0 || !a.openForImages(r.GuildID, r.ChannelID) {
		return nil
	}
	caption := a.Places.Resolve(r.GuildID, m.Text(), m.Mentions)
	var jobs []archiveImage
	for _, file := range m.Attachments {
		if id, err := file.ID.Int64(); err != nil || id <= 0 || !strings.HasPrefix(file.ContentType, "image/") {
			continue
		}
		key := imageKey(r.GuildID, r.ChannelID, r.ID, file)
		jobs = append(jobs, archiveImage{record: archive.ImageRecord{
			GuildID: r.GuildID, ChannelID: r.ChannelID, MessageID: r.ID,
			AuthorID: r.AuthorID, AuthorName: r.AuthorName, Caption: caption, ObjectKey: key,
			Status: "pending", MessageEditedAt: m.Edited,
		}, file: file})
	}
	return jobs
}

func (a *Archiver) runImages(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-a.ImageIndex.live:
			a.indexImage(ctx, job, "live")
		}
	}
}

func (a *Archiver) indexImage(ctx context.Context, job archiveImage, source string) {
	x, i := a.ImageIndex, job.record
	open := func() bool { return ctx.Err() == nil && a.openForImages(i.GuildID, i.ChannelID) }
	if !open() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	// Errors from the HTTP client can contain signed URLs. Log IDs and the stage only.
	fail := func(stage string) {
		a.Metrics.imageFailed(source, stage)
		a.warn("archive image failed", "stage", stage, "message", i.MessageID, "attachment", job.file.ID)
	}
	ok, err := x.store.ReserveImage(ctx, i)
	if err != nil {
		fail("reserve")
		return
	}
	if !ok {
		return
	}
	data, w, h := x.fetcher.displayCopy(ctx, job.file, open)
	if len(data) == 0 {
		fail("download")
		return
	}
	if !open() {
		return
	}
	if err := x.bucket.Put(ctx, i.ObjectKey, data, "image/jpeg"); err != nil {
		fail("upload")
		return
	}
	if !open() {
		return
	}
	i.Width, i.Height = w, h
	if added, err := x.store.PublishImage(ctx, i); err != nil {
		fail("publish")
	} else if added {
		a.Metrics.wrote(source, "image", 1)
	}
}

const (
	displayEdge = 1280
	// Bound the resampler's row and column buffers even for very thin images.
	maxDisplaySourceEdge = 16384
)

// Ask Discord to resize and convert (including WebP). Check the actual pixels
// and encode a still JPEG without the original metadata, even on CDN fallback.
func (f *ImageFetcher) displayCopy(ctx context.Context, file Attachment, open func() bool) ([]byte, int, int) {
	ctx, cancel := context.WithTimeout(ctx, attachmentFetchTimeout)
	defer cancel()
	for _, u := range imageURLs(file, displayEdge, "jpeg") {
		// Permissions can change while the proxy request is in flight.
		if !open() || ctx.Err() != nil {
			break
		}
		img, err := f.get(ctx, u)
		if err != nil {
			continue
		}
		if data, w, h := displayJPEG(img.Data); data != nil {
			return data, w, h
		}
	}
	return nil, 0, 0
}

func displayJPEG(data []byte) ([]byte, int, int) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 ||
		max(cfg.Width, cfg.Height) > maxDisplaySourceEdge || cfg.Height > maxPreviewPixels/cfg.Width {
		return nil, 0, 0
	}
	// Share the bridge's one decode slot and area resampler with picture previews.
	previewSlot.Lock()
	defer previewSlot.Unlock()
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil || src.Bounds().Empty() {
		return nil, 0, 0
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	if sw, sh := scaledSize(w, h, displayEdge); sw > 0 {
		w, h = sw, sh
	}
	var out bytes.Buffer
	if jpeg.Encode(&out, shrink(src, w, h), &jpeg.Options{Quality: previewQuality}) != nil || out.Len() > MaxImageBytes {
		return nil, 0, 0
	}
	return out.Bytes(), w, h
}

func (x *ImageIndex) wakeCleanup() {
	if x != nil {
		select {
		case x.cleanup <- struct{}{}:
		default:
		}
	}
}

// One worker drains the durable delete list on startup, after a tombstone,
// and once per minute for retries and interrupted uploads.
func (a *Archiver) runImageCleanup(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	x := a.ImageIndex
	for {
		keys, err := x.store.ImageDeletes(ctx)
		if err != nil {
			a.warn("archive image cleanup read failed", "error", err)
		}
		for _, key := range keys {
			if ctx.Err() != nil {
				return
			}
			if err = x.bucket.Delete(ctx, key); err == nil {
				err = x.store.ConfirmImageDelete(ctx, key)
			}
			if err != nil {
				a.warn("archive image cleanup failed", "key", key)
				break
			}
		}
		if err == nil && len(keys) > 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-x.cleanup:
		}
	}
}
