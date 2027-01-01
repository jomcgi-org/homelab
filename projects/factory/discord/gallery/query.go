package gallery

import (
	"cmp"
	"slices"
	"strings"
	"unicode"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
	"github.com/jomcgi/homelab/projects/factory/discord/hindsightview"
)

// splitQuery splits q at spaces outside double quotes. A word keeps its
// quotes. An unclosed quote extends to the end of q.
func splitQuery(q string) []string {
	quoted := false
	return strings.FieldsFunc(q, func(r rune) bool {
		if r == '"' {
			quoted = !quoted
		}
		return !quoted && unicode.IsSpace(r)
	})
}

// channelToken returns the channel in #name, in:name, in:#name or in:"name".
func channelToken(word string) (string, bool) {
	name, ok := strings.CutPrefix(word, "#")
	if !ok && len(word) > 3 && strings.EqualFold(word[:3], "in:") {
		name, ok = strings.TrimPrefix(word[3:], "#"), true
	}
	name = strings.TrimSpace(strings.TrimPrefix(strings.Trim(name, `"`), "#"))
	return name, ok && name != ""
}

// namedChannel compares a full channel name or the thread part of "parent /
// thread", as GET /places displays it.
func namedChannel(name, want string) bool {
	_, thread, _ := strings.Cut(name, " / ")
	return want != "" && (strings.EqualFold(name, want) || strings.EqualFold(thread, want))
}

// selectChannels returns the channels that an explicit filter selects by ID
// or name. The result is never nil, because nil means every channel to the
// archive.
// invariant: HOME-2855-1
func selectChannels(g hindsightview.GuildNames, channels []string, filter string) []string {
	byID := len(filter) >= 15 && hindsightview.ValidServerID(filter)
	selected := []string{}
	for _, id := range channels {
		if id == filter || !byID && namedChannel(cmp.Or(g.Channels[id], id), filter) {
			selected = append(selected, id)
		}
	}
	return selected
}

// applyQuery moves the channel filters of q into the scope of a. Each filter
// can only narrow it. Other words that name a channel in the scope also match
// the images of that channel.
// invariant: HOME-2855-1
func applyQuery(a *archive.ImageSearchArgs, g hindsightview.GuildNames, q string) {
	var words []string
	for _, word := range splitQuery(q) {
		if name, ok := channelToken(word); ok {
			a.AllowedChannels = selectChannels(g, a.AllowedChannels, name)
		} else {
			words = append(words, word)
		}
	}
	a.Query = strings.Join(words, " ")
	named := func(name string) (ids []string) {
		for _, id := range a.AllowedChannels {
			if namedChannel(g.Channels[id], name) {
				ids = append(ids, id)
			}
		}
		return ids
	}
	a.MatchChannels = named(a.Query)
	if len(words) < 2 {
		return
	}
	for i, word := range words {
		if len(a.ChannelQueries) == archive.MaxChannelQueries {
			return
		}
		if ids := named(word); len(ids) > 0 {
			rest := strings.Join(slices.Delete(slices.Clone(words), i, i+1), " ")
			a.ChannelQueries = append(a.ChannelQueries, archive.ChannelQuery{Channels: ids, Query: rest})
		}
	}
}
