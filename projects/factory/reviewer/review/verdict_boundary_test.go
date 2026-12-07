package review

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/reviewer/config"
)

// gatedSources are the package files REVIEW.md "Joe decides" gates. Only they
// may give a check a passing conclusion (HOME-1769).
var gatedSources = []string{"authorapproved.go", "gate.go", "issues.go", "report.go", "rules.go", "verdict.go"}

// TestOnlyGatedFilesPass keeps the gate's verdict in gated files after the
// rest of engine.go left the human gate. An ungated file may compare a
// conclusion with success, but may set a conclusion only to failure or
// cancelled, may build Outcome and CheckRunWrite values only with keys, and
// may call authorApproved only as begin's whole if condition. A file can
// still compute a conclusion other ways; the review agent reports those
// (REVIEW.md "Joe decides").
func TestOnlyGatedFilesPass(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("list sources: %v", err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		// Check registry access against the configured gate independently of
		// the smaller list of files allowed to publish a passing conclusion.
		if !slices.Contains(config.DefaultHumanGatePaths, "projects/factory/reviewer/review/"+name) {
			ast.Inspect(f, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					switch id.Name {
					case "beforeScope", "afterScope", "evidencePhase", "evidenceCheck", "evidenceContext":
						t.Errorf("%s: verdict hook access requires a default human gate path", fset.Position(id.Pos()))
					}
				}
				return true
			})
		}
		if !slices.Contains(gatedSources, name) {
			checkUngated(t, fset, f)
		}
	}
}

func checkUngated(t *testing.T, fset *token.FileSet, f *ast.File) {
	t.Helper()
	compared := map[ast.Node]bool{}
	allowedCalls := map[ast.Node]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BinaryExpr:
			if n.Op == token.EQL || n.Op == token.NEQ {
				compared[n.X], compared[n.Y] = true, true
			}
		case *ast.CaseClause:
			for _, e := range n.List {
				compared[e] = true
			}
		case *ast.FuncDecl:
			if n.Name.Name == "begin" && n.Body != nil {
				for _, s := range n.Body.List {
					if is, ok := s.(*ast.IfStmt); ok && is.Init == nil {
						if call, ok := is.Cond.(*ast.CallExpr); ok && calls(call, "authorApproved") {
							allowedCalls[call] = true
						}
					}
				}
			}
		case *ast.CompositeLit:
			// An unkeyed Outcome or CheckRunWrite could carry any conclusion.
			if id, ok := n.Type.(*ast.Ident); ok && (id.Name == "Outcome") && len(n.Elts) > 0 {
				if _, keyed := n.Elts[0].(*ast.KeyValueExpr); !keyed {
					t.Errorf("%s: unkeyed %s literal", fset.Position(n.Pos()), id.Name)
				}
			}
			if sel, ok := n.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "CheckRunWrite" && len(n.Elts) > 0 {
				if _, keyed := n.Elts[0].(*ast.KeyValueExpr); !keyed {
					t.Errorf("%s: unkeyed CheckRunWrite literal", fset.Position(n.Pos()))
				}
			}
		case *ast.KeyValueExpr:
			if k, ok := n.Key.(*ast.Ident); ok && k.Name == "Conclusion" && !failing(n.Value) {
				t.Errorf("%s: sets Conclusion to a value that may pass", fset.Position(n.Pos()))
			}
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Conclusion" && (len(n.Rhs) != len(n.Lhs) || !failing(n.Rhs[i])) {
					t.Errorf("%s: assigns Conclusion a value that may pass", fset.Position(n.Pos()))
				}
			}
		}
		return true
	})
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			if n.Name == "ConclusionSuccess" && !compared[n] {
				t.Errorf("%s: ConclusionSuccess outside a comparison", fset.Position(n.Pos()))
			}
		case *ast.BasicLit:
			// GitHub branch protection also passes neutral and skipped.
			if n.Kind == token.STRING && passingWords[strings.ToLower(strings.Trim(n.Value, "\"`"))] && !compared[n] {
				t.Errorf("%s: %s outside a comparison", fset.Position(n.Pos()), n.Value)
			}
		case *ast.CallExpr:
			if calls(n, "authorApproved") && !allowedCalls[n] {
				t.Errorf("%s: authorApproved outside begin's if condition", fset.Position(n.Pos()))
			}
		}
		return true
	})
}

var passingWords = map[string]bool{"success": true, "neutral": true, "skipped": true}

func calls(c *ast.CallExpr, name string) bool {
	switch fn := c.Fun.(type) {
	case *ast.Ident:
		return fn.Name == name
	case *ast.SelectorExpr:
		return fn.Sel.Name == name
	}
	return false
}

func failing(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && (id.Name == "ConclusionFailure" || id.Name == "ConclusionCancelled")
}

func TestEvidenceChecksRunInOrderUntilFailure(t *testing.T) {
	var phase evidencePhase
	var ran []int
	for _, order := range []int{30, 20, 10} {
		phase.register(order, func(context.Context, evidenceContext) string {
			ran = append(ran, order)
			if order == 20 {
				return "missing evidence"
			}
			return ""
		})
	}
	if reason := phase.run(t.Context(), evidenceContext{}); reason != "missing evidence" || !slices.Equal(ran, []int{10, 20}) {
		t.Fatalf("ran %v, returned %q", ran, reason)
	}
}

func TestEvidencePhaseRejectsDuplicateOrder(t *testing.T) {
	var phase evidencePhase
	phase.register(10, func(context.Context, evidenceContext) string { return "original" })
	defer func() {
		if got := recover(); got != "duplicate evidence check order" {
			t.Fatalf("duplicate registration panic = %v", got)
		}
		if len(phase) != 1 || phase.run(t.Context(), evidenceContext{}) != "original" {
			t.Fatal("duplicate registration changed the existing phase")
		}
	}()
	phase.register(10, func(context.Context, evidenceContext) string { return "duplicate" })
}
