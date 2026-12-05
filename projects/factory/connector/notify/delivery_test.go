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
