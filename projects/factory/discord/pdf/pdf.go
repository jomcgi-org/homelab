// Package pdf reads the text of one PDF for Bosun (HOME-2799). A PDF is hostile
// until proven otherwise, and its parser is the weakest part, so each PDF gets a
// process of its own:
//
//	POST /extract -> NewHandler -> Runner -> child process: --extract-stdin
//	                                           memory limit -> parse.Extract -> JSON
//	              <- Document or a fixed word <-
//
// A PDF that loops, panics or fills the memory ends only its child. The server
// runs in the program bosun-pdf, which has no credential and no network. The
// bridge imports this package for its types, so it must not import the parser:
// only the program does (projects/factory/discord/pdf/parse).
package pdf

import (
	"github.com/jomcgi/homelab/projects/factory/discord/fetch"
)

const (
	// MaxPDFBytes bounds a PDF.
	MaxPDFBytes = fetch.MaxPDFBytes
	// MaxPDFPages bounds the pages that are read, from the first one.
	MaxPDFPages = 25
)

// The reasons of an Error.
const (
	ReasonTooLarge   = fetch.ReasonTooLarge
	ReasonNotPDF     = fetch.ReasonNotPDF
	ReasonUnreadable = fetch.ReasonUnreadable
	ReasonNoText     = fetch.ReasonNoText
	ReasonTimeout    = fetch.ReasonTimeout
	ReasonBusy       = fetch.ReasonBusy
	ReasonEncrypted  = "encrypted"
	reasonBadRequest = "bad_request"
)

// Error says with a fixed word why a PDF was not read. It holds no text of the PDF.
type Error struct{ Reason string }

func (e *Error) Error() string { return "pdf: " + e.Reason }

// Document is the text of one PDF. All its text is untrusted.
type Document struct {
	Title string `json:"title"`
	Text  string `json:"text"`
	// Pages is the number of pages that the PDF claims to have.
	Pages     int `json:"pages"`
	PagesRead int `json:"pages_read"`
	// Truncated says that Text is not all the text of the PDF.
	Truncated         bool `json:"truncated"`
	InvisibleStripped int  `json:"invisible_stripped"`
}

// valid reports whether d is what parse.Extract can return.
func (d *Document) valid() bool {
	return d != nil && d.Text != "" && len(d.Text) <= fetch.DefaultMaxText && len([]rune(d.Title)) <= fetch.MaxTitle &&
		d.PagesRead >= 1 && d.PagesRead <= MaxPDFPages && d.Pages >= d.PagesRead && d.InvisibleStripped >= 0
}
