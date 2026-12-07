package notify

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// The connector resolves every link from a record in the frozen window.
type (
	DeliveryItem struct{ Project, Outcome, Link string }
	Delivery     struct {
		Day              string
		Merges, NeedsJoe int
		JoeLink          string
		Overrides        []string
		Items            []DeliveryItem
	}
)

var (
	plainOutcome = regexp.MustCompile(`^[\pL\pN][\pL\pN ,’'()/+-]*(\.)?$`)
	overrideKey  = regexp.MustCompile(`^HOME-[1-9][0-9]{0,9} (priority|rank) [(](standing|confirmed|reverted)[)]$`)
)

func (d Delivery) Render() (string, error) {
	invalid := errors.New("notify: invalid delivery fields")
	if _, err := time.Parse(time.DateOnly, d.Day); err != nil || d.NeedsJoe < 0 || d.Merges < 0 {
		return "", invalid
	}
	if d.JoeLink != "https://factory-plan.jomcgi.dev/factory/HOME" && !itemLink.MatchString(d.JoeLink) {
		return "", invalid
	}
	for _, key := range d.Overrides {
		if !overrideKey.MatchString(key) {
			return "", invalid
		}
	}
	overrides := strings.Join(d.Overrides, ", ")
	if overrides == "" {
		overrides = "none"
	}
	footer := fmt.Sprintf("Needs Joe: %d <%s>\nTriage overrides: %s", d.NeedsJoe, d.JoeLink, overrides)
	if len(footer) > 560 {
		return "", invalid
	}
	if d.Merges == 0 {
		return "No PRs merged in the last 24 hours. " + strings.ReplaceAll(footer, "\n", " · "), nil
	}
	if len(d.Items) == 0 || len(d.Items) > 10 {
		return "", invalid
	}
	items := append([]DeliveryItem(nil), d.Items...)
	sort.SliceStable(items, func(i, j int) bool { return items[i].Project < items[j].Project })
	text := "Delivery · " + d.Day + " UTC"
	project := ""
	for _, item := range items {
		if len(item.Project) > 48 || len(item.Outcome) > 180 || !plainOutcome.MatchString(item.Project) || !plainOutcome.MatchString(item.Outcome) || !itemLink.MatchString(item.Link) {
			return "", invalid
		}
		line := "\n" + item.Outcome + " <" + item.Link + ">"
		if project != item.Project {
			line = "\n" + item.Project + line
		}
		if len(text)+len(line)+len(footer)+1 > MaxText {
			continue
		}
		text += line
		project = item.Project
	}
	return text + "\n" + footer, nil
}
