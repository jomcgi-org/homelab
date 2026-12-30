package discord

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// replyImages collects the pictures that the tools of one turn made, until
// Bridge.Turn posts them with the answer:
//
//	render_image            -> factory-discord-render -> PNG -> replyImages
//	code_run, emit(...)     -> factory-discord-render -> PNG -> replyImages
//	image_generate          -> OpenRouter /images     -> picture -> replyImages
//	Bridge.Turn: answer + replyImages -> one Discord message, at most maxImages files
//
// A turn that fails posts none of them. The tools of a turn run one after the
// other, so it has no lock.
type replyImages struct{ files []File }

type replyImagesKey struct{}

// withReplyImages lets the OpenRouter turn of ctx attach pictures. A nil g takes that
// away from a call inside an outer turn.
func withReplyImages(ctx context.Context, g *replyImages) context.Context {
	return context.WithValue(ctx, replyImagesKey{}, g)
}

func replyImagesOf(ctx context.Context) *replyImages {
	g, _ := ctx.Value(replyImagesKey{}).(*replyImages)
	return g
}

func (g *replyImages) any() bool { return g != nil && len(g.files) > 0 }

func (g *replyImages) full() bool { return len(g.files) >= maxImages }

// add names a picture after what made it, such as mermaid-1.png.
func (g *replyImages) add(source, extension string, data []byte) (name string) {
	name = fmt.Sprintf("%s-%d.%s", source, len(g.files)+1, extension)
	g.files = append(g.files, File{Name: name, Data: data})
	return name
}

// place puts the pictures after the text, the memo and the files of Visuals. The
// memo names each picture and holds no prompt and no source.
func (g *replyImages) place(text, memo string, files []File) (string, string, []File) {
	if !g.any() {
		return text, memo, files
	}
	if text == svgOnly {
		text = svgNote // There is a picture after all.
	}
	text += "\n\n"
	for _, f := range g.files {
		text += imageMark
		memo += "\n[image: " + f.Name + "]"
	}
	return strings.TrimSpace(text), strings.TrimSpace(memo), append(files, g.files...)
}

var (
	errReplyFull = errors.New("discord: the answer has all its pictures")
	// errRenderSource is a kind or a source that no renderer takes.
	errRenderSource = fmt.Errorf("%w: wrong kind or source", ErrRenderRefused)
)

// render draws source and attaches the picture. An error attaches nothing.
// invariant: HOME-2832-1
func (g *replyImages) render(ctx context.Context, r Renderer, kind, source string) (renderChecked, error) {
	switch {
	case g == nil || r == nil:
		return renderChecked{}, errRenderDown
	case g.full():
		return renderChecked{}, errReplyFull
	case renderAdvice[kind] == "" || !renderSource(source):
		return renderChecked{}, errRenderSource
	}
	ctx, cancel := context.WithTimeout(ctx, renderTimeout)
	defer cancel()
	data, out, err := drawPicture(ctx, r, kind, source)
	if err != nil {
		return renderChecked{}, err
	}
	out.Filename = g.add(kind, "png", data)
	out.Note = strings.TrimSpace(renderImageNote + " " + out.Note)
	return out, nil
}
