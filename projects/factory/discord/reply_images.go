package discord

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// replyImages collects the pictures that the tools of one turn made, until
// Bridge.Turn posts them with the answer:
//
//	render_image            -> factory-discord-render -> PNG or GIF -> replyImages
//	code_run, emit(...)     -> factory-discord-render -> PNG or GIF -> replyImages
//	image_generate          -> OpenRouter /images     -> picture -> replyImages
//	render_image, replace   -> PNG or GIF in the place of an earlier one
//	Bridge.Turn: answer + replyImages -> one Discord message, at most maxImages files
//
// A turn that fails posts none of them. The tools of a turn run one after the
// other, so it has no lock.
type replyImages struct {
	files []File
	// drawn holds the name of each picture of the renderer, and true until takeUnseen
	// returns it. Only these pictures can be replaced: a generated one cost money.
	drawn map[string]bool
}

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

// newPicture is the slot of render for a picture that replaces none.
const newPicture = -1

// slot is the place of a picture of the renderer, or newPicture when there is none with
// this name.
func (g *replyImages) slot(name string) int {
	if _, ok := g.drawn[name]; !ok {
		return newPicture
	}
	return slices.IndexFunc(g.files, func(f File) bool { return f.Name == name })
}

// drawnNames are the names of the pictures of the renderer, in their order.
func (g *replyImages) drawnNames() (names []string) {
	for _, f := range g.files {
		if _, ok := g.drawn[f.Name]; ok {
			names = append(names, f.Name)
		}
	}
	return names
}

// takeUnseen returns the pictures that the renderer drew since the last call.
func (g *replyImages) takeUnseen() (files []File) {
	if g == nil {
		return nil
	}
	for _, f := range g.files {
		if g.drawn[f.Name] {
			g.drawn[f.Name] = false
			files = append(files, f)
		}
	}
	return files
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

// render draws source and attaches the picture: after the others for newPicture, else in
// place of the one at slot, whose name it keeps. Between a PNG and a GIF, only the
// extension of the name changes. An error changes nothing.
// invariant: HOME-2832-1
func (g *replyImages) render(ctx context.Context, r Renderer, kind, source string, slot int) (renderChecked, error) {
	switch {
	case g == nil || r == nil:
		return renderChecked{}, errRenderDown
	case slot == newPicture && g.full():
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
	note, extension := renderImageNote, pictureExtension(kind)
	if slot == newPicture {
		out.Filename = g.add(kind, extension, data)
	} else {
		// The number in a name is unique, so the new name is too.
		old := g.files[slot].Name
		out.Filename = strings.TrimSuffix(old, path.Ext(old)) + "." + extension
		g.files[slot] = File{Name: out.Filename, Data: data}
		if out.Filename == old {
			note = renderReplaceNote + " " + note
		} else {
			delete(g.drawn, old)
			note = "This picture replaced " + old + ". " + note
		}
	}
	if g.drawn == nil {
		g.drawn = map[string]bool{}
	}
	g.drawn[out.Filename] = true
	out.Note = strings.TrimSpace(note + " " + out.Note)
	return out, nil
}
