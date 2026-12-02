package dispatch

import (
	"strings"
	"testing"
)

func TestPublicDescription(t *testing.T) {
	block := func(s string) string { return descStart + "\n" + s + "\n" + descEnd }
	diagram := "```mermaid\ngraph TD\nA-->B\n```"
	answer := block("old") + "\nprivate context\n" + block(diagram+"<!-- private -->\u200b\u202e") + "\n" + descStart + "\nunfinished"
	if got, ok := publicDescription(answer); !ok || got != diagram {
		t.Fatalf("description = %q", got)
	}
	for _, input := range []string{"private", descStart + "\nprivate"} {
		if got, ok := publicDescription(input); ok || got != "" {
			t.Fatalf("unexpected replacement %q", got)
		}
	}
}

func TestPublicBodyUpdate(t *testing.T) {
	provenance := ownedStart + "\n<!-- factory-connector work-item=1 -->\n" + ownedEnd
	existing := "prefix\n" + descStart + "old" + descEnd + "\nhuman\n" + provenance + "\nsuffix"
	generated := descStart + strings.Repeat("é", 65536) + descEnd + "\n\n" + provenance
	body, err := mergePublicBody(existing, generated, false)
	if err != nil || len(body) > 65536 || !strings.HasPrefix(body, "prefix\n") || !strings.HasSuffix(body, "\nhuman\n"+provenance+"\nsuffix") || !strings.Contains(body, "description clipped.") {
		t.Fatalf("update length %d, error %v", len(body), err)
	}
	if got := openingTitle("feat: publish (HOME-1) (HOME-1)", "HOME-1"); got != "feat: publish (HOME-1)" {
		t.Fatal(got)
	}
}

func TestFinalBodyRequiresTrustedCapState(t *testing.T) {
	const marker = "<!-- factory-connector review-cap -->"
	if _, err := fitPublicBody(marker, "", "", false); err == nil {
		t.Fatal("unexpected cap marker accepted")
	}
	if _, err := fitPublicBody("", "", "", true); err == nil {
		t.Fatal("missing cap marker accepted")
	}
	if _, err := fitPublicBody(marker, "", "", true); err != nil {
		t.Fatal(err)
	}
}
