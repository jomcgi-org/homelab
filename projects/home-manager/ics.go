package homemanager

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

var ownerWords = map[string]string{"joe": "Joe", "anna": "Anna", "both": "Joe and Anna", "either": "Joe or Anna"}

// calendarFeed writes the dates of the open tasks as RFC 5545. A task has one
// event for each date it has. The feed leaves out the notes of the task.
func calendarFeed(views []TaskView, publicURL string) []byte {
	var b strings.Builder
	line := func(format string, args ...any) { foldLine(&b, fmt.Sprintf(format, args...)) }
	line("BEGIN:VCALENDAR")
	line("VERSION:2.0")
	line("PRODID:-//jomcgi//Home Manager//EN")
	line("CALSCALE:GREGORIAN")
	line("METHOD:PUBLISH")
	line("X-WR-CALNAME:Home")
	line("REFRESH-INTERVAL;VALUE=DURATION:PT1H")
	line("X-PUBLISHED-TTL:PT1H")
	for _, v := range views {
		if !v.open() {
			continue
		}
		event := func(kind, title string, when func()) {
			line("BEGIN:VEVENT")
			line("UID:%s-%s@home-manager", v.ID, kind)
			line("DTSTAMP:%s", icsTime(v.UpdatedAt))
			line("LAST-MODIFIED:%s", icsTime(v.UpdatedAt))
			line("SUMMARY:%s", escapeText(title))
			line("DESCRIPTION:%s", escapeText(describe(v)))
			line("URL:%s/tasks?task=%s", publicURL, v.ID)
			line("TRANSP:TRANSPARENT")
			when()
			line("END:VEVENT")
		}
		allDay := func(date string) func() {
			return func() {
				line("DTSTART;VALUE=DATE:%s", strings.ReplaceAll(date, "-", ""))
				line("DTEND;VALUE=DATE:%s", strings.ReplaceAll(addDays(date, 1), "-", ""))
				alarm(line, v.Title, "PT9H") // 09:00 on the day
			}
		}
		if v.DueDate != nil {
			event("due", v.Title, allDay(*v.DueDate))
		}
		if v.TargetDate != nil {
			event("target", "Target: "+v.Title, allDay(*v.TargetDate))
		}
		if v.RemindAt != nil {
			event("remind", "Reminder: "+v.Title, func() {
				line("DTSTART:%s", icsTime(*v.RemindAt))
				line("DTEND:%s", icsTime(v.RemindAt.Add(15*time.Minute)))
				alarm(line, v.Title, "PT0M")
			})
		}
	}
	line("END:VCALENDAR")
	return []byte(b.String())
}

func alarm(line func(string, ...any), title, trigger string) {
	line("BEGIN:VALARM")
	line("ACTION:DISPLAY")
	line("DESCRIPTION:%s", escapeText(title))
	line("TRIGGER:%s", trigger)
	line("END:VALARM")
}

func describe(v TaskView) string {
	parts := []string{}
	if v.AreaName != "" {
		parts = append(parts, "Area: "+v.AreaName)
	}
	parts = append(parts, "Owner: "+ownerWords[v.Owner])
	if v.EffortMinutes != nil {
		parts = append(parts, "Effort: "+hours(*v.EffortMinutes))
	}
	if low, high, ok := v.costRange(); ok {
		cost := pounds(int64(low))
		if high != low {
			cost += " to " + pounds(int64(high))
		}
		parts = append(parts, "Cost: "+cost)
	}
	return strings.Join(parts, "\n")
}

func icsTime(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

var textEscaper = strings.NewReplacer(`\`, `\\`, ";", `\;`, ",", `\,`, "\r\n", `\n`, "\n", `\n`, "\r", `\n`)

func escapeText(s string) string { return textEscaper.Replace(s) }

// foldLine ends each line of 75 octets or fewer with CRLF, and never cuts a
// character.
func foldLine(b *strings.Builder, s string) {
	limit := 75
	for len(s) > limit {
		cut := limit
		for !utf8.RuneStart(s[cut]) {
			cut--
		}
		b.WriteString(s[:cut])
		b.WriteString("\r\n ")
		s = s[cut:]
		limit = 74 // the space counts
	}
	b.WriteString(s)
	b.WriteString("\r\n")
}
