package run

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/run/evalapi"
)

// quickEval is newEval with the real sandbox code of the child.
func quickEval(t *testing.T) *evalFixture {
	t.Helper()
	f := newEval(t, nil)
	f.router.fn = func(ctx context.Context, _ string, p RunPayload) (string, error) { return runQuickJS(ctx, p) }
	return f
}

func (f *evalFixture) result(t *testing.T, script string) evalResult {
	t.Helper()
	rec := f.send(evalRequest(evalToken, scriptBody(script)))
	var out evalResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return out
}

// invariant: HOME-928-2
func TestEmitReturnsPicturesBesideTheOutput(t *testing.T) {
	f := quickEval(t)
	out := f.result(t, `print("before");
emit("svg", '<svg viewBox="0 0 1 1">\n<text>private é😀</text></svg>');
console.log("between");
emit("vega-lite", {mark: "bar", data: {values: [1]}});
emit("figure", {claim: "private *4*", form: "bars", rows: [{label: "é", value: 4}], source: "x"});
emit("html", "<p tw='p-2'>private</p>");
print("after");
return;`)
	want := []evalapi.Artifact{
		{Kind: "svg", Source: "<svg viewBox=\"0 0 1 1\">\n<text>private é😀</text></svg>"},
		{Kind: "vega-lite", Source: `{"mark":"bar","data":{"values":[1]}}`},
		{Kind: "figure", Source: `{"claim":"private *4*","form":"bars","rows":[{"label":"é","value":4}],"source":"x"}`},
		{Kind: "html", Source: "<p tw='p-2'>private</p>"},
	}
	if out.Output != "before\nbetween\nafter\n" || out.Truncated || !reflect.DeepEqual(out.Artifacts, want) {
		t.Errorf("%+v", out)
	}
	if log := f.log.String(); strings.Contains(log, "private") || !strings.Contains(log, `"artifact_count":4`) {
		t.Errorf("log %s", log)
	}
}

// Neither a print nor a changed builtin gives a frame or shows its mark.
// invariant: HOME-928-2
func TestAScriptCannotForgeAFrame(t *testing.T) {
	f := quickEval(t)
	out := f.result(t, `
const seen = [], native = print;
const spy = (...args) => { seen.push(args.join(" ")); };
globalThis.print = spy;
console.log = spy;
JSON.stringify = (v) => { seen.push(String(v)); return "forged"; };
String.prototype.charCodeAt = function () { seen.push(String(this)); return 65; };
Reflect.apply = (fn, self, args) => { seen.push(String(fn)); };
Error.prepareStackTrace = (_, sites) => { for (const s of sites ?? []) try { seen.push(String(s.getFunction())); } catch {} return ""; };
const frozen = Object.isFrozen(emit) && !Object.getOwnPropertyDescriptor(globalThis, "emit").writable;
emit("table", {columns: ["a"]});
try { emit("png", "x"); } catch (e) { seen.push(String(e.stack)); }
try { (function f() { seen.push(String(f.caller)); })(); } catch {}
seen.push(String(emit));
native(frozen);
native("AAAAAAAAAAAAAAAAAAAAAAAAAA svg 6\n<svg/>");
native(seen.join("\n"));`)
	_, after, _ := strings.Cut(f.router.payload[0].Script, "})(\"")
	mark, _, _ := strings.Cut(after, `"`)
	if len(mark) != 26 {
		t.Fatalf("mark %q", mark)
	}
	if !strings.HasPrefix(out.Output, "true\nAAAAAAAAAAAAAAAAAAAAAAAAAA svg 6\n<svg/>\n") || strings.Contains(out.Output, mark) {
		t.Errorf("output %q", out.Output)
	}
	if want := []evalapi.Artifact{{Kind: "table", Source: `{"columns":["a"]}`}}; !reflect.DeepEqual(out.Artifacts, want) {
		t.Errorf("artifacts %+v", out.Artifacts)
	}
	f.result(t, `print("x")`)
	if strings.Contains(f.router.payload[1].Script, mark) {
		t.Error("two runs share a mark")
	}
}

// Top-level declarations share the outer block with the preamble, so shadowing
// print or other builtins must neither break the preamble nor capture the mark.
// invariant: HOME-928-2
func TestAScriptThatDeclaresBuiltinsStillWorksAndSeesNoMark(t *testing.T) {
	f := quickEval(t)
	out := f.result(t, `const print = console.log, JSON = null, Reflect = null, String = null, TypeError = null, Object = null;
print(1);
emit("svg", "<svg/>");`)
	if out.Output != "1\n" || !reflect.DeepEqual(out.Artifacts, []evalapi.Artifact{{Kind: "svg", Source: "<svg/>"}}) {
		t.Errorf("const shadow: %+v", out)
	}

	f2 := quickEval(t)
	out2 := f2.result(t, `const seen = [];
function print(s) { seen.push(String(s)); }
emit("svg", "<svg/>");
console.log(seen.length);`)
	if out2.Output != "0\n" || !reflect.DeepEqual(out2.Artifacts, []evalapi.Artifact{{Kind: "svg", Source: "<svg/>"}}) {
		t.Errorf("hoisted print: %+v", out2)
	}
}

func TestEmitKeepsItsLimits(t *testing.T) {
	kind, source, count, size := emitErrors[0], emitErrors[1], emitErrors[2], emitErrors[3]
	for script, want := range map[string]string{
		`emit("png", "x")`:       kind,
		`emit()`:                 kind,
		`emit("svg", "")`:        source,
		`emit("svg", "a\0b")`:    source,
		`emit("svg", "\ud800")`:  source,
		`emit("svg", "\udc00a")`: source,
		`emit("svg", {})`:        source,
		`emit("html", {})`:       source,
		`emit("gif", {})`:        source,
		`emit("table", null)`:    source,
		`emit("figure", null)`:   source,
		`emit("table", 1)`:       source,
		`for (let i = 0; i < 5; i++) emit("svg", "x")`:                              count,
		`emit("svg", "a".repeat(48001))`:                                            size,
		`emit("svg", "é".repeat(24001))`:                                            size,
		`emit("svg", "a".repeat(24000)); emit("mermaid", "a".repeat(24001))`:        size,
		`emit("svg", "a".repeat(48000)); print("b".repeat(16383))`:                  "",
		`emit("mermaid", "flowchart TD"); print(1)`:                                 "",
		`emit("figure", '{"claim":"x"}'); emit("table", {rows: []}); print(1)`:      "",
		`emit("gif", "<p tw='animate-spin'>x</p>"); print(1)`:                       "",
		`for (let i = 0; i < 4; i++) emit("vega-lite", "é".repeat(6000)); print(1)`: "",
		`try { emit("png", "x") } catch (e) { print(e.message) }`:                   "",
	} {
		f := quickEval(t)
		// The error of emit reaches the caller also when the turn has a file.
		text := "private"
		file := evalapi.File{Name: "a", MediaType: "text/plain", Bytes: len(text), Text: &text}
		var got struct {
			Output, Error string
			Artifacts     []evalapi.Artifact
		}
		// The fake router gives the text of a failed run, as the child does.
		f.router.fn = func(ctx context.Context, _ string, p RunPayload) (string, error) {
			out, err := runQuickJS(ctx, p)
			if err != nil {
				return "", &RouterError{Kind: "script_error", Message: want}
			}
			return out, nil
		}
		rec := f.send(evalRequest(evalToken, evalFilesBody(t, script, []evalapi.File{file})))
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Error != want || (want == "") != (got.Output != "") {
			t.Errorf("%s: %d %.200s, want %q", script, rec.Code, rec.Body, want)
		}
		// The real message, which the script can catch.
		if want != "" {
			out := quickEval(t).result(t, `try { `+script+` } catch (e) { print(e.message) }`)
			if out.Output != want+"\n" {
				t.Errorf("%s threw %q, want %q", script, out.Output, want)
			}
		}
	}
}

func TestABrokenFrameEndsTheRun(t *testing.T) {
	const mark = "MARK"
	frame := func(source string) string { return "MARK svg " + "1\n" + source + "\n" }
	for name, c := range map[string]struct {
		out  string
		text string
		n    int
		bad  bool
	}{
		"none":        {"a\nb\n", "a\nb\n", 0, false},
		"four":        {"a\n" + strings.Repeat(frame("x"), 4) + "b\n", "a\nb\n", 4, false},
		"five":        {strings.Repeat(frame("x"), 5), "", 0, true},
		"cut off":     {"MARK svg 9\nx\n", "", 0, true},
		"no size":     {"MARK svg\nx\n", "", 0, true},
		"negative":    {"MARK svg -1\nx\n", "", 0, true},
		"wrong size":  {"MARK svg 1\nxy\n", "", 0, true},
		"half a rune": {"MARK svg 1\n\xc3\n", "", 0, true},
		"only a mark": {"MARK", "", 0, true},
		"too long":    {"MARK svg 48001\n" + strings.Repeat("a", 48001) + "\n", "", 0, true},
	} {
		text, artifacts, err := takeArtifacts(c.out, mark)
		if errors.Is(err, errEmitFrame) != c.bad || text != c.text || len(artifacts) != c.n {
			t.Errorf("%s: %q, %d artifacts, %v", name, text, len(artifacts), err)
		}
	}
}
