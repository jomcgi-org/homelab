package dispatch

import (
	"strings"
	"testing"
)

func TestPublicDescription(t *testing.T) {
	block := func(s string) string { return descStart + "\n" + s + "\n" + descEnd }
	diagram := "```mermaid\ngraph TD\nA-->B\n```"
	answer := block("old") + "\nprivate context\n" + block(diagram+"<!-- private -->\u200b\u202e") + "\n" + descStart + "\nunfinished"
	if got, ok := publicDescription(answer); !ok || selectedDescription(answer, got) != diagram {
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
	existing := "example `<!-- pr-description -->`\n" + descStart + "\nold\n" + descEnd + "\nhuman\n" + provenance + "\nsuffix"
	generated := descStart + "\n" + strings.Repeat("é", 65536) + "\n" + descEnd + "\n\n" + provenance
	body, err := mergePublicBody(existing, generated, false)
	if err != nil || len(body) > 65536 || !strings.HasPrefix(body, "example `<!-- pr-description -->`\n") || !strings.HasSuffix(body, "\nhuman\n"+provenance+"\nsuffix") || !strings.Contains(body, "description clipped.") {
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

func TestPublicSelectionRequiresContiguousBytes(t *testing.T) {
	for _, public := range []string{"left<!-- omitted -->right", "left\u200bright"} {
		if got := selectedDescription(public, "leftright"); got != "" {
			t.Fatalf("published reconstructed text %q", got)
		}
	}
}

func TestClippedFenceAllowsRevision(t *testing.T) {
	provenance := ownedStart + "\n<!-- factory-connector work-item=1 -->\n" + ownedEnd
	body := descStart + "\n```mermaid\n" + strings.Repeat("a", 65536) + "\n```\n" + descEnd + "\n\n" + provenance
	clipped, err := mergePublicBody("", body, false)
	if err != nil || !strings.Contains(clipped, "description clipped.") {
		t.Fatal(err)
	}
	next := descStart + "\nRevised.\n" + descEnd + "\n\n" + provenance
	if got, err := mergePublicBody(clipped, next, false); err != nil || got != next {
		t.Fatalf("revision = %q, error = %v", got, err)
	}
}
