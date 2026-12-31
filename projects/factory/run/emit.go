package run

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/factory/run/evalapi"
)

// emit(kind, source) lets a script of /eval give back the source of a picture. The
// child has one way out, its printed text, so emit prints a frame there:
//
//	<mark> <kind> <bytes>\n<source>\n
//
// The mark is random for each run. Only the closure of the preamble holds it, and no
// function shows it, so a script cannot print a frame of its own. takeArtifacts
// removes the frames before anything reads the output.

// emitErrors are the errors that emit throws. They hold no text of the script, so
// they reach the caller also when the turn has files.
var emitErrors = []string{
	"emit: kind must be figure, svg, mermaid, vega-lite, table, html or gif.",
	"emit: source must be text without a NUL character, or an object for figure, vega-lite and table.",
	fmt.Sprintf("emit: at most %d pictures in one run.", evalapi.MaxArtifacts),
	fmt.Sprintf("emit: the sources of one run are over %d bytes together.", evalapi.MaxArtifactBytes),
}

// emitScript runs before the script. It reads builtins from globalThis and keeps
// its own references, because the script shares its block scope and can declare
// or replace them.
const emitScript = `((mark, maxCount, maxBytes, errors) => {
  const { print: send, TypeError: Fault, Reflect: { apply }, JSON: { stringify }, String: Str, Object: Obj } = globalThis;
  const codeAt = Str.prototype.charCodeAt;
  let count = 0, total = 0;
  const emit = (kind, source) => {
    const spec = kind === "figure" || kind === "vega-lite" || kind === "table";
    if (!spec && kind !== "svg" && kind !== "mermaid" && kind !== "html" && kind !== "gif") throw new Fault(errors[0]);
    if (spec && typeof source === "object" && source !== null) source = stringify(source);
    if (typeof source !== "string" || source === "") throw new Fault(errors[1]);
    if (count >= maxCount) throw new Fault(errors[2]);
    let bytes = 0;
    for (let i = 0; i < source.length && total + bytes <= maxBytes; i++) {
      const c = apply(codeAt, source, [i]);
      if (c === 0) throw new Fault(errors[1]);
      if (c >= 0xd800 && c <= 0xdfff) {
        const low = ++i < source.length ? apply(codeAt, source, [i]) : 0;
        if (c >= 0xdc00 || low < 0xdc00 || low > 0xdfff) throw new Fault(errors[1]);
        bytes += 4;
      } else {
        bytes += c < 0x80 ? 1 : c < 0x800 ? 2 : 3;
      }
    }
    if (total + bytes > maxBytes) throw new Fault(errors[3]);
    count++;
    total += bytes;
    send(mark + " " + kind + " " + bytes + "\n" + source);
  };
  Obj.defineProperty(globalThis, "emit", { value: Obj.freeze(emit) });
})(%q, %d, %d, %s);
`

// emitPreamble defines emit for a script whose frames start with mark.
func emitPreamble(mark string) string {
	faults, _ := json.Marshal(emitErrors)
	return fmt.Sprintf(emitScript, mark, evalapi.MaxArtifacts, evalapi.MaxArtifactBytes, faults)
}

// emitError is the error of emit in message, or "" when it holds none.
func emitError(message string) string {
	for _, e := range emitErrors {
		if strings.Contains(message, e) {
			return e
		}
	}
	return ""
}

var errEmitFrame = errors.New("eval: the output holds a broken frame")

// takeArtifacts returns the output without its frames, and what the frames hold. It
// checks the bounds of emit again. Its error holds no text of the output.
// invariant: HOME-928-2
func takeArtifacts(output, mark string) (string, []evalapi.Artifact, error) {
	var text strings.Builder
	var artifacts []evalapi.Artifact
	total := 0
	for {
		before, rest, found := strings.Cut(output, mark)
		text.WriteString(before)
		if !found {
			return text.String(), artifacts, nil
		}
		header, body, _ := strings.Cut(rest, "\n")
		kind, size, _ := strings.Cut(strings.TrimPrefix(header, " "), " ")
		n, err := strconv.Atoi(size)
		if err != nil || n < 1 || n >= len(body) || body[n] != '\n' || !utf8.ValidString(body[:n]) {
			return "", nil, errEmitFrame
		}
		if total += n; total > evalapi.MaxArtifactBytes || len(artifacts) == evalapi.MaxArtifacts {
			return "", nil, errEmitFrame
		}
		artifacts = append(artifacts, evalapi.Artifact{Kind: kind, Source: body[:n]})
		output = body[n+1:]
	}
}
