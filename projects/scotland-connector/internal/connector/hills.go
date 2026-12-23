package connector

import (
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

type HillFilter struct {
	HillClass string `json:"hill_class,omitempty"`
	HillName  string `json:"hill_name,omitempty"`
	hill      string // the walks.HillKey that HillName means
}

// Only the latest version pair is retained. Store snapshots are immutable.
type hillJoinCache struct {
	mu           sync.Mutex
	walksVersion string
	hillVersion  string
	joined       *walks.Dataset
}

func (c *hillJoinCache) join(w *walks.Dataset, h *walks.HillDataset) *walks.Dataset {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.joined == nil || c.walksVersion != w.Version || c.hillVersion != h.Version {
		c.joined = w.WithHills(h)
		c.walksVersion, c.hillVersion = w.Version, h.Version
	}
	return c.joined
}

func hillFilter(f HillFilter) (HillFilter, error) {
	out := HillFilter{}
	if f.HillClass != "" {
		for _, c := range walks.HillClasses {
			if strings.EqualFold(strings.TrimSpace(f.HillClass), c) {
				out.HillClass = c
			}
		}
		if out.HillClass == "" {
			return out, &ParamError{"hill_class", "one of Munro, Munro Top, Corbett, Graham, Donald"}
		}
	}
	if f.HillName != "" {
		out.HillName = walks.Normalize(f.HillName)
		if utf8.RuneCountInString(f.HillName) > MaxNameLength || out.HillName == "" {
			return out, &ParamError{"hill_name", "1 to 100 characters with letters or digits"}
		}
	}
	return out, nil
}

func (f HillFilter) active() bool { return f.HillClass != "" || f.HillName != "" }
func (f HillFilter) matches(w *walks.Walk) bool {
	if !f.active() {
		return true
	}
	for _, h := range w.Hills {
		if f.HillClass != "" && f.HillClass != h.Class {
			continue
		}
		if f.HillName == "" {
			return true
		}
		for _, key := range walks.HillNameKeys(h.Name) {
			if walks.HillKey(key) == f.hill {
				return true
			}
		}
	}
	return false
}

// on finds the asked name among the loaded hills, or says why the filter cannot be
// used.
func (f HillFilter) on(wk *walks.Dataset, enabled, walkRequested bool) (HillFilter, error) {
	if !f.active() {
		return f, nil
	}
	if !enabled {
		return f, ErrHillsDisabled
	}
	if !walkRequested {
		param := "hill_name"
		if f.HillClass != "" {
			param = "hill_class"
		}
		return f, &ParamError{param, "requires a walk activity"}
	}
	if wk == nil {
		return f, fmt.Errorf("%w: walks", ErrUnavailable)
	}
	if wk.HillSource == nil {
		return f, ErrHillsUnavailable
	}
	if f.HillName != "" {
		if f.hill = wk.HillNamed(f.HillName); f.hill == "" {
			return f, &ParamError{"hill_name", "the name of a Munro, Munro Top, Corbett, Graham or Donald, as the Database of British and Irish Hills spells it"}
		}
	}
	return f, nil
}

func (f HillFilter) filter(wk *walks.Dataset) *walks.Dataset {
	if !f.active() || wk == nil {
		return wk
	}
	out := *wk
	out.Walks = nil
	for _, w := range wk.Walks {
		if f.matches(&w) {
			out.Walks = append(out.Walks, w)
		}
	}
	return &out
}

const (
	errHillUnknown    = "No hill that matches the filters is known for this walk."
	noteHillsInferred = "Hill matches inferred from the walk's name, length and ascent where a walk has no summit list. A hill that the name does not hold is missing, so a hill filter can miss a walk. A route can also stop below a hill in its name."
)

// hillMeta credits the hill source for the hills in an answer. A note says when
// the names of the walks gave them, also when a filter then found no walk.
func hillMeta(meta *Meta, wk *walks.Dataset, f HillFilter, options []WalkOption) {
	if wk == nil || wk.HillSource == nil {
		return
	}
	shown, inferred := false, f.active() && wk.HillsInferred
	for _, o := range options {
		shown = shown || len(o.Hills) > 0
		inferred = inferred || o.hillsInferred
	}
	if shown {
		src := wk.HillSource
		meta.Sources = append(meta.Sources, Source{Name: src.Name, Attribution: src.Attribution, License: src.License, URL: src.URL, Use: "Hill classifications and summit matches", Version: src.Version, Modifications: walks.HillModifications})
	}
	if inferred {
		meta.Notes = append(meta.Notes, noteHillsInferred)
	}
}
