package notify

import (
	"strings"
	"testing"
)

func TestDeliveryWindow(t *testing.T) {
	d := Delivery{Day: "2026-12-04", Merges: 2, NeedsJoe: 1, JoeLink: "https://factory-plan.jomcgi.dev/issue/21", Overrides: []string{"HOME-4 rank (standing)"}, Items: []DeliveryItem{
		{"Maps", "Routes show distances.", "https://github.com/jomcgi-org/homelab/pull/2"},
		{"Factory", "Retries recover failed jobs.", "https://factory-plan.jomcgi.dev/issue/3"},
	}}
	got, err := d.Render()
	want := "Delivery · 2026-12-04 UTC\nFactory\nRetries recover failed jobs. <https://factory-plan.jomcgi.dev/issue/3>\nMaps\nRoutes show distances. <https://github.com/jomcgi-org/homelab/pull/2>\nNeeds Joe: 1 <https://factory-plan.jomcgi.dev/issue/21>\nTriage overrides: HOME-4 rank (standing)"
	if err != nil || got != want {
		t.Fatalf("render = %q, %v", got, err)
	}
	d.Merges = 0
	d.Items = nil
	got, err = d.Render()
	if err != nil || strings.Contains(got, "\n") || !strings.HasPrefix(got, "No PRs merged") {
		t.Fatalf("quiet day = %q, %v", got, err)
	}
}

func TestDeliveryTextLimit(t *testing.T) {
	const link = "https://github.com/jomcgi-org/homelab/pull/1"
	const footer = "\nNeeds Joe: 0 <https://factory-plan.jomcgi.dev/factory/HOME>\nTriage overrides: none"
	const header = "Delivery · 2026-12-04 UTC\nFactory"
	long := strings.Repeat("é", 90)
	line := func(outcome string) string { return "\n" + outcome + " <" + link + ">" }
	prefix := header + strings.Repeat(line(long), 3)
	room := MaxText - len(prefix+line("")+footer)
	for _, tc := range []struct {
		name  string
		extra int
	}{
		{"one byte spare", -1},
		{"exact fit", 0},
		{"one byte over", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := strings.Repeat("x", room+tc.extra)
			d := Delivery{Day: "2026-12-04", Merges: 5, JoeLink: "https://factory-plan.jomcgi.dev/factory/HOME"}
			for _, outcome := range []string{long, long, long, last, "Fix"} {
				d.Items = append(d.Items, DeliveryItem{"Factory", outcome, link})
			}
			want := prefix + line(last) + footer
			if tc.extra > 0 {
				want = prefix + line("Fix") + footer
			}
			got, err := d.Render()
			if err != nil || got != want {
				t.Fatalf("Render() = %q, %v; want %q", got, err, want)
			}
		})
	}
}
