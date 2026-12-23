package connector

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/astro"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

// PlanParams are the plan inputs: where, when, what, which walks and the
// weather a walk needs.
type PlanParams struct {
	CarFree    bool     `json:"car_free,omitempty"`
	Lat        *float64 `json:"lat,omitempty"`
	Lon        *float64 `json:"lon,omitempty"`
	RadiusKm   *float64 `json:"radius_km,omitempty"`
	From       *string  `json:"from,omitempty"`
	To         *string  `json:"to,omitempty"`
	Activities []string `json:"activities,omitempty"`
	WalkFilter
	WeatherLimits
	Limit *int `json:"limit,omitempty"`
}

// WalkFilter narrows a plan's walks by their Walkhighlands facts.
type WalkFilter struct {
	HillFilter
	MinDurationH *float64 `json:"min_duration_h,omitempty"`
	MaxDurationH *float64 `json:"max_duration_h,omitempty"`
	MinLengthKm  *float64 `json:"min_length_km,omitempty"`
	MaxLengthKm  *float64 `json:"max_length_km,omitempty"`
	MaxAscentM   *int     `json:"max_ascent_m,omitempty"`
}

// PlanQuery echoes the canonical inputs used.
type PlanQuery struct {
	CarFree    bool     `json:"car_free,omitempty"`
	Lat        float64  `json:"lat"`
	Lon        float64  `json:"lon"`
	RadiusKm   float64  `json:"radius_km"`
	From       string   `json:"from"`
	To         string   `json:"to"`
	Activities []string `json:"activities"`
	WalkFilter
	WeatherLimits
	Limit int `json:"limit"`
}

// PlanDay is one day of a plan: the sun and moon at the point, then the best
// walks and the best night's stargazing, each with a verdict. A list is
// empty when nothing fits; its note says why.
type PlanDay struct {
	Date string `json:"date"`
	SkyOut
	Walks      []WalkOption  `json:"walks,omitempty"`
	WalkNote   string        `json:"walk_note,omitempty"`
	Stargazing []NightOption `json:"stargazing,omitempty"`
	StarNote   string        `json:"stargazing_note,omitempty"`
}

// PlanResult is plan's data.
type PlanResult struct {
	HourlyUntil *string   `json:"hourly_until"`
	Query       PlanQuery `json:"query"`
	Days        []PlanDay `json:"days"`
}

func activities(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return []string{ActivityWalk, ActivityStargaze}, nil
	}
	seen := map[string]bool{}
	for _, a := range raw {
		a = strings.TrimSpace(a)
		if a != ActivityWalk && a != ActivityStargaze {
			return nil, &ParamError{"activities", `each one of "walk" or "stargaze"`}
		}
		seen[a] = true
	}
	var out []string
	for _, a := range []string{ActivityWalk, ActivityStargaze} {
		if seen[a] {
			out = append(out, a)
		}
	}
	return out, nil
}

// walkFilter validates and rounds a filter; a minimum above its maximum is
// the minimum's error.
func walkFilter(f WalkFilter) (WalkFilter, error) {
	var out WalkFilter
	var hillErr error
	if out.HillFilter, hillErr = hillFilter(f.HillFilter); hillErr != nil {
		return out, hillErr
	}
	between := func(v *float64, param string, lo, hi float64) (*float64, error) {
		if v == nil {
			return nil, nil
		}
		if math.IsNaN(*v) || *v < lo || *v > hi {
			return nil, &ParamError{param, fmt.Sprintf("between %g and %g", lo, hi)}
		}
		return rounded(v, 1), nil
	}
	var err error
	if out.MinDurationH, err = between(f.MinDurationH, "min_duration_h", 0.5, MaxDurationH); err != nil {
		return out, err
	}
	if out.MaxDurationH, err = between(f.MaxDurationH, "max_duration_h", 0.5, MaxDurationH); err != nil {
		return out, err
	}
	if out.MinLengthKm, err = between(f.MinLengthKm, "min_length_km", 0.5, MaxLengthKm); err != nil {
		return out, err
	}
	if out.MaxLengthKm, err = between(f.MaxLengthKm, "max_length_km", 0.5, MaxLengthKm); err != nil {
		return out, err
	}
	if out.MinDurationH != nil && out.MaxDurationH != nil && *out.MinDurationH > *out.MaxDurationH {
		return out, &ParamError{"min_duration_h", "at most max_duration_h"}
	}
	if out.MinLengthKm != nil && out.MaxLengthKm != nil && *out.MinLengthKm > *out.MaxLengthKm {
		return out, &ParamError{"min_length_km", "at most max_length_km"}
	}
	if a := f.MaxAscentM; a != nil {
		if *a < 1 || *a > MaxAscentM {
			return out, &ParamError{"max_ascent_m", fmt.Sprintf("between 1 and %d", MaxAscentM)}
		}
		out.MaxAscentM = a
	}
	return out, nil
}

func (f WalkFilter) matches(w *walks.Walk) bool {
	return f.HillFilter.matches(w) && (f.MinDurationH == nil || w.DurationH >= *f.MinDurationH) &&
		(f.MaxDurationH == nil || w.DurationH <= *f.MaxDurationH) &&
		(f.MinLengthKm == nil || w.LengthKm >= *f.MinLengthKm) &&
		(f.MaxLengthKm == nil || w.LengthKm <= *f.MaxLengthKm) &&
		(f.MaxAscentM == nil || w.AscentM <= *f.MaxAscentM)
}

// planQuery validates a plan. Days run from today (UK date) to MaxDaysAhead
// out, except that before 09:00 the night still under way is yesterday's: a
// plan may start on it, and does by default when it covers stargazing.
func planQuery(p PlanParams, today, tonight int32) (q PlanQuery, from, to int32, err error) {
	if q.Lat, q.Lon, err = coordinates(p.Lat, p.Lon); err != nil {
		return
	}
	q.CarFree = p.CarFree
	q.RadiusKm = DefaultRadiusKm
	if p.RadiusKm != nil {
		r := *p.RadiusKm
		if math.IsNaN(r) || r < 1 || r > MaxRadiusKm {
			err = &ParamError{"radius_km", fmt.Sprintf("between 1 and %d", MaxRadiusKm)}
			return
		}
		q.RadiusKm = round(r, 1)
	}
	if q.Activities, err = activities(p.Activities); err != nil {
		return
	}
	// The night under way is a day to plan only for stargazing.
	earliest := today
	if has(q.Activities, ActivityStargaze) {
		earliest = tonight
	}
	from = earliest
	if p.From != nil && strings.TrimSpace(*p.From) != "" {
		if from, err = parseDay("from", *p.From, earliest, today+MaxDaysAhead); err != nil {
			return
		}
	}
	// The default span counts from today, so a plan that starts on last
	// night still covers three days of walks.
	to = min(max(from, today)+DefaultSpanDays-1, today+MaxDaysAhead)
	if p.To != nil && strings.TrimSpace(*p.To) != "" {
		if to, err = parseDay("to", *p.To, from, min(from+MaxSpanDays-1, today+MaxDaysAhead)); err != nil {
			return
		}
	}
	q.From, q.To = dayName(from), dayName(to)
	if q.WalkFilter, err = walkFilter(p.WalkFilter); err != nil {
		return
	}
	if q.WeatherLimits, err = weatherLimits(p.WeatherLimits); err != nil {
		return
	}
	q.Limit = DefaultOptions
	if p.Limit != nil {
		if *p.Limit < 1 || *p.Limit > MaxOptions {
			err = &ParamError{"limit", fmt.Sprintf("between 1 and %d", MaxOptions)}
			return
		}
		q.Limit = *p.Limit
	}
	return
}

func has(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// walkCandidate is a walk ranked by its verdict before its option is built:
// building every option would format a reason for walks that are dropped.
type walkCandidate struct {
	selected           walks.Day
	access             *WalkAccess
	startFrom, startBy time.Time
	w                  *walks.Walk
	rank               int
	good               int
	dist               float64
}

func (a walkCandidate) better(b walkCandidate) bool {
	if a.rank != b.rank {
		return a.rank < b.rank
	}
	if a.good != b.good {
		return a.good > b.good
	}
	if a.dist != b.dist {
		return a.dist < b.dist
	}
	return a.w.ID < b.w.ID
}

// walksInRange is every walk starting within the radius that meets the
// limits, with its distance: the same for every day of a plan.
func walksInRange(ds *walks.Dataset, q PlanQuery) []walkCandidate {
	var out []walkCandidate
	for i := range ds.Walks {
		w := &ds.Walks[i]
		if !q.WalkFilter.matches(w) {
			continue
		}
		if dist := w.DistanceKm(q.Lat, q.Lon); dist <= q.RadiusKm {
			out = append(out, walkCandidate{w: w, dist: dist})
		}
	}
	return out
}

// planWalks is the day's best walks near the point that fit: go first, then
// marginal, longest good slot, then conservative variety among nearby peers.
func planWalks(ds *walks.Dataset, q PlanQuery, inRange []walkCandidate, day int32, now time.Time, access *walks.AccessSnapshot, screens ...*warningScreen) ([]WalkOption, string) {
	if q.CarFree && !access.Covers(dayName(day), now) {
		return nil, "Public transport access unknown. No current timetable for this date."
	}
	var top []walkCandidate // the best q.Limit that fit, best first
	var unknown *walks.Walk
	var warned, started bool // a warning covers unknown; some good hours are over
	var warningExclusion string
	screen := firstScreen(screens)
	ask := walkAsk{lim: q.WeatherLimits.walks(), warnings: screen}
	for _, c := range inRange {
		w := c.w
		d := ds.DayWithin(w, day, now, ask.lim)
		started = started || d.Started
		if q.CarFree {
			if d.Best == nil {
				if _, ok := access.Walks[w.ID]; ok && w.Verdict(d) == verdict.Unknown {
					unknown = w
				}
				continue
			}
			c.access, c.startFrom, c.startBy = accessFor(access, w, d.Best.Start)
			if c.access == nil {
				continue
			}
			earliest, latest := c.startFrom, c.startBy
			from, by, fits := transitStarts(w, d, ds.HourlyUntil, earliest, latest)
			if !fits {
				covered := !w.Horizon(ds.HourlyUntil).Before(lastGoodEnd(w, day, latest))
				d, from, by, fits = reachableSpell(ds, w, day, now, ask.lim, earliest, latest)
				if !fits {
					// Hours past the forecast may still hold a slot between the buses.
					if !covered {
						unknown = w
					}
					continue
				}
			}
			c.startFrom, c.startBy = from, by
		}
		v := w.Verdict(d)
		undecided := v == verdict.Unknown
		if screen != nil {
			weather := w.AssessWithin(d, ds.HourlyUntil, c.startFrom, c.startBy)
			var reason string
			v, reason = screen.walk(day, w, weather)
			if warningExclusion == "" && (weather.Verdict == verdict.Go || weather.Verdict == verdict.Marginal) && (v == verdict.No || v == verdict.Unknown) {
				warningExclusion = reason
			}
		}
		// An Amber or Red warning makes an undecided day a no. The note says
		// both, so it speaks for a walk that the warning covers.
		if undecided && (unknown == nil || v == verdict.No && !warned) {
			unknown, warned = w, v == verdict.No
		}
		if v != verdict.Go && v != verdict.Marginal {
			continue
		}
		c.rank, c.good = v.Rank(), d.Best.GoodHours
		c.selected = d
		top = append(top, c)
	}
	switch {
	case len(inRange) == 0:
		return nil, fmt.Sprintf("No walk starts within %.0f km that matches the filters.", q.RadiusKm)
	case len(top) == 0 && warningExclusion != "":
		return nil, warningExclusion
	case len(top) == 0 && unknown != nil:
		// An unknown day may yet be good, so it outranks "none fits".
		d := ds.DayWithin(unknown, day, now, ask.lim)
		weather := unknown.Assess(d, ds.HourlyUntil)
		if weather.Verdict == verdict.Unknown && !unknown.Horizon(ds.HourlyUntil).IsZero() {
			weather.Why = "Walk weather uncertain. No long enough slot in the available hours."
			if d.Coverage == walks.CoverageNone {
				weather.Why = "Walk weather unknown."
			}
		} else if weather.Verdict != verdict.Unknown {
			// Only a car-free walk gets here: its slot so far misses the buses.
			weather = walks.Assessment{Verdict: verdict.Unknown, Why: "Walk weather uncertain. No slot in the available hours fits the timetable."}
		}
		_, why := screen.walk(day, unknown, weather)
		return nil, why
	case len(top) == 0 && q.CarFree:
		return nil, "No walk fits both the timetable and walking conditions."
	case len(top) == 0:
		why := fmt.Sprintf("None of the %d walks starting within %.0f km", len(inRange), q.RadiusKm)
		if q.WalkFilter != (WalkFilter{}) {
			why += " that match the filters"
		}
		why += " fits the weather"
		if ask.lim.Active() {
			why += " within the limits"
		}
		if started {
			why += " in the daylight left today"
		}
		// The screen adds only a gap in the warning coverage.
		_, why = screen.apply(inRange[0].w.WarningRegion, day, false, verdict.No, why+".")
		return nil, why
	}
	top = diverseWalks(top, q.Limit)
	out := make([]WalkOption, len(top))
	for i, c := range top {
		ask.startFrom, ask.startBy = c.startFrom, c.startBy
		out[i], _ = walkOptionForDay(ds, c.w, c.selected, ask)
		if c.access != nil {
			out[i].Access = c.access
		}
		km := round(c.dist, 1)
		out[i].FromPointKm = &km
	}
	return out, ""
}

// diverseWalks preserves verdict and exact good-hour rank. The nearest leader
// stays first; subsequent choices may travel at most 10 km farther than the
// nearest remaining peer for a different length, ascent or start area. These
// are coarse variety measures, not claims of more precise weather fit.
// For three or more options, reserve the third for a substantial-climb peer
// if none was selected. Only that slot can use the full caller radius rather
// than the 10 km allowance; verdict and exact good-hour rank still take priority.
func diverseWalks(candidates []walkCandidate, limit int) []walkCandidate {
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].better(candidates[j]) })
	var out []walkCandidate
	for len(candidates) > 0 && len(out) < limit {
		leader := candidates[0]
		best, bestNovelty := 0, -1.0
		needClimb := len(out) == 2
		for _, chosen := range out {
			if chosen.w.SubstantialClimb() {
				needClimb = false
			}
		}
		if needClimb {
			for i, c := range candidates {
				if c.rank != leader.rank || c.good != leader.good {
					break
				}
				if c.w.SubstantialClimb() {
					best = i
					break
				}
			}
		}
		for i, c := range candidates {
			if needClimb && candidates[best].w.SubstantialClimb() {
				break
			}
			if c.rank != leader.rank || c.good != leader.good {
				break
			}
			if c.dist > leader.dist+10 {
				continue
			}
			novelty := 0.0
			if len(out) > 0 {
				novelty = math.Inf(1)
				for _, chosen := range out {
					distance := stars.DistanceKm(c.w.Lat, c.w.Lon, chosen.w.Lat, chosen.w.Lon)
					v := math.Min(math.Abs(c.w.LengthKm-chosen.w.LengthKm)/5, 1) + math.Min(math.Abs(float64(c.w.AscentM-chosen.w.AscentM))/300, 1) + math.Min(distance/10, 1)
					novelty = math.Min(novelty, v)
				}
			}
			if novelty > bestNovelty {
				best, bestNovelty = i, novelty
			}
		}
		out = append(out, candidates[best])
		candidates = append(candidates[:best], candidates[best+1:]...)
	}
	return out
}

type rankedNight struct {
	o     NightOption
	score float64
}

// undecidedNote is the note of a night whose best site is unknown. It names that
// site when others are ruled out. It also gives the warnings at the nearest
// site, because the best one can be in another warning region.
func undecidedNote(ds *stars.Dataset, q PlanQuery, night int32, screen *warningScreen, best NightOption, othersRuledOut bool) string {
	note := best.Why
	if othersRuledOut {
		note = fmt.Sprintf("At site %s, %.1f km away: %s", best.SiteID, best.FromPointKm, best.Why)
	}
	near, km := ds.Nearest(q.Lat, q.Lon, q.RadiusKm)
	if _, warning := screen.apply(near.WarningRegion, night, true, verdict.Unknown, ""); !strings.Contains(note, warning) {
		note += fmt.Sprintf(" At site %s, %.1f km away:%s", near.ID, km, warning)
	}
	return note
}

// planNights is the night's best dark-sky sites near the point, kept at least
// siteSpacingKm apart so the options are different places.
func planNights(ds *stars.Dataset, q PlanQuery, night int32, now time.Time, screens ...*warningScreen) ([]NightOption, string) {
	screen := firstScreen(screens)
	windows := ds.Windows(stars.WindowsQuery{Lat: q.Lat, Lon: q.Lon, RadiusKm: q.RadiusKm, Nights: 1, Night: night, Limit: 50, Now: now, Rank: nightRank(ds, night, screen)})
	if len(windows) == 0 {
		return nil, fmt.Sprintf("No dark-sky site within %.0f km.", q.RadiusKm)
	}
	ranked := make([]rankedNight, len(windows))
	for i := range windows {
		o, score := nightOption(ds, &windows[i], night, now, screen, stars.NightAssessmentOptions{OmitHourlyUntil: true})
		ranked[i] = rankedNight{o, score}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if ra, rb := a.o.Verdict.Rank(), b.o.Verdict.Rank(); ra != rb {
			return ra < rb
		}
		if a.score != b.score {
			return a.score > b.score
		}
		return a.o.FromPointKm < b.o.FromPointKm
	})
	var out []NightOption
	for _, r := range ranked {
		if r.o.Verdict != verdict.Go && r.o.Verdict != verdict.Marginal {
			break
		}
		near := false
		for _, o := range out {
			if stars.DistanceKm(o.Lat, o.Lon, r.o.Lat, r.o.Lon) < siteSpacingKm {
				near = true
				break
			}
		}
		if !near {
			out = append(out, r.o)
		}
		if len(out) == q.Limit {
			break
		}
	}
	if len(out) > 0 {
		return out, ""
	}
	best := ranked[0].o
	if best.Verdict == verdict.Unknown {
		return nil, undecidedNote(ds, q, night, screen, best, ranked[len(ranked)-1].o.Verdict == verdict.No)
	}
	if screen != nil || !stars.GetsDark(night, q.Lat, q.Lon) {
		return nil, best.Why
	}
	return nil, fmt.Sprintf("Cloudy at every dark-sky site within %.0f km.", q.RadiusKm) + " At the requested point: " + stars.MoonAdvice(q.Lat, q.Lon, night, now)
}

// Plan answers "where and when should I go": for each day, the sun and moon,
// the walks that fit and the night's best stargazing near a point.
func (s *Service) Plan(p PlanParams) (*Envelope, error) {
	now := s.Now()
	screen := s.warningScreen(now)
	today := walks.LocalDay(now)
	q, from, to, err := planQuery(p, today, stars.FirstNight(now))
	if err != nil {
		return nil, err
	}
	var sky *stars.Dataset
	var wk *walks.Dataset
	sources := []Source{sourceMET}
	walksMissing := false
	if has(q.Activities, ActivityWalk) {
		if wk = s.walks(); wk != nil {
			sources = append(sources, sourceWalkhighlands)
		} else if walksMissing = true; len(q.Activities) == 1 {
			// The walk snapshot is optional; a plan with stargazing still
			// answers without it.
			return nil, fmt.Errorf("%w: walks", ErrUnavailable)
		}
	}
	if has(q.Activities, ActivityStargaze) {
		if sky = s.Data.Current(); sky == nil {
			return nil, ErrUnavailable
		}
		sources = append(sources, sourceCERRA, sourceOSM, sourceNaturalEarth, sourceFalchi)
	}
	if err := q.WeatherLimits.needsComplete(wk); err != nil {
		return nil, err
	}
	var inRange []walkCandidate
	if err := q.HillFilter.available(wk, s.Hills != nil, has(q.Activities, ActivityWalk)); err != nil {
		return nil, err
	}
	if wk != nil {
		inRange = walksInRange(wk, q)
	}
	var access *walks.AccessSnapshot
	if q.CarFree && wk != nil {
		if s.AccessData != nil {
			access = s.AccessData()
		}
		sources = append(sources, Source{Name: "BODS Scotland", License: "OGL", Attribution: "BODS Scotland", URL: "https://data.bus-data.dft.gov.uk/timetable/download/gtfs-file/scotland/", Use: "Scheduled bus access"})
	}
	roads := s.roadworks()
	if s.RoadworksData != nil && wk != nil {
		sources = append(sources, sourceRoadworks)
	}
	var until time.Time
	if sky != nil {
		until = sky.HourlyUntil
	}
	if wk != nil && wk.HourlyUntil.After(until) {
		until = wk.HourlyUntil
	}
	res := PlanResult{HourlyUntil: timep(until), Query: q, Days: []PlanDay{}}
	results := 0
	for day := from; day <= to; day++ {
		pd := PlanDay{Date: dayName(day), SkyOut: skyAt(day, q.Lat, q.Lon)}
		if day < today && (wk != nil || walksMissing) {
			pd.WalkNote = "This day is over; its night is still under way."
		} else if wk != nil {
			pd.Walks, pd.WalkNote = planWalks(wk, q, inRange, day, now, access, screen)
			attachRoadworks(roads, pd.Walks, pd.Date, now)
			results += len(pd.Walks)
		} else if walksMissing {
			pd.WalkNote = noteWalksLoading
		}
		if sky != nil {
			// The validator holds the as-of hour, so a reason must not quote a minute.
			pd.Stargazing, pd.StarNote = planNights(sky, q, day, now.Truncate(time.Hour), screen)
			results += len(pd.Stargazing)
		}
		res.Days = append(res.Days, pd)
	}
	for _, day := range res.Days {
		if hasNearbyPlace(day.Stargazing) {
			sources = append(sources, sourceOpenNames)
			break
		}
	}
	for _, day := range res.Days {
		if hasCamping(day.Walks, day.Stargazing) {
			sources = append(sources, sourceCampingZones, sourceLochLomondPark, sourceCairngormsPark)
			break
		}
	}
	meta := s.meta(sky, wk, now, sources)
	meta.Notes = []string{"Verdicts are go, marginal, no or unknown. Reasons use UK local time. Hourly weather is unknown beyond hourly_until. Individual walks and sites can lose coverage earlier."}
	screen.annotate(&meta)
	if wk != nil {
		if note := roadworksNote(s.RoadworksData != nil, roads, now); note != "" {
			meta.Notes = append(meta.Notes, note)
		}
	}
	if wk != nil {
		meta.Notes = append(meta.Notes, noteWalkStart)
	}
	var options []WalkOption
	for _, day := range res.Days {
		options = append(options, day.Walks...)
	}
	hillMeta(&meta, wk, q.HillFilter, options)
	parts := []string{"plan-v6", meta.DataVersion, meta.AsOf, canonical(q)}
	if wk != nil && s.RoadworksData != nil {
		parts = append(parts, roads.Validator(now))
	}
	return &Envelope{NoStore: q.CarFree || screen != nil || (s.RoadworksData != nil && has(q.Activities, ActivityWalk)), Data: res, Meta: meta, ETag: etag(parts...), Results: results}, nil
}

type WalkAccess struct {
	Stop     string   `json:"stop"`
	Services []string `json:"services"`
	Arrive   string   `json:"arrive"`
	Depart   string   `json:"depart"`
	Note     string   `json:"note"`
}

// nextMorning is 04:00 on the date after the service day. A later departure is
// the next morning's bus, which is no way home for a day walk.
const nextMorning = 28 * time.Hour

// busClock reads a GTFS time as the time since its service day started. The
// hour passes 24 for a bus after midnight: 24:07:00 is 00:07 on the next date.
func busClock(clock string) (time.Duration, bool) {
	hour, rest, _ := strings.Cut(clock, ":")
	h, err := strconv.ParseUint(hour, 10, 8)
	past, err2 := time.Parse("04:05", rest)
	if err != nil || err2 != nil {
		return 0, false
	}
	return time.Duration(h)*time.Hour + time.Duration(past.Minute())*time.Minute + time.Duration(past.Second())*time.Second, true
}

func accessFor(snapshot *walks.AccessSnapshot, w *walks.Walk, serviceDate time.Time) (*WalkAccess, time.Time, time.Time) {
	stop := snapshot.Walks[w.ID]
	local := serviceDate.In(lightLondon)
	day := stop.Days[local.Format(time.DateOnly)]
	if stop.ID == "" || len(day.Routes) == 0 {
		return nil, time.Time{}, time.Time{}
	}
	arrive, ok := busClock(day.Arrival)
	depart, ok2 := busClock(day.Departure)
	// Estimate each stop-to-trailhead transfer at 4 km/h. The bounds refuse a
	// negative distance and one that a duration cannot hold.
	hours := stop.Distance / 4000
	// Morning ends at noon and evening starts at 18:00 UK local time.
	if !ok || !ok2 || arrive >= 12*time.Hour || depart < 18*time.Hour || depart >= nextMorning || !(hours >= 0 && hours < 24) {
		return nil, time.Time{}, time.Time{}
	}
	// A GTFS service day starts twelve hours before noon, which is not
	// midnight on a clock-change day.
	y, m, d := local.Date()
	start := time.Date(y, m, d, 12, 0, 0, 0, lightLondon).Add(-12 * time.Hour)
	arrival, departure := start.Add(arrive), start.Add(depart)
	// Round inward to whole minutes so neither bus coincides with the
	// required transfer.
	transfer := time.Duration(hours * float64(time.Hour))
	earliest := arrival.Add(transfer).Truncate(time.Minute).Add(time.Minute)
	latest := departure.Add(-transfer - time.Duration(w.DurationH*float64(time.Hour)) - time.Nanosecond).Truncate(time.Minute)
	if earliest.After(latest) {
		return nil, time.Time{}, time.Time{}
	}
	return &WalkAccess{Stop: stop.Name, Services: day.Routes, Arrive: day.Arrival, Depart: day.Departure, Note: "timetable, not live"}, earliest, latest
}

// reachableSpell checks each run against the exact bus times.
func reachableSpell(ds *walks.Dataset, w *walks.Walk, day int32, now time.Time, lim walks.Limits, earliest, latest time.Time) (best walks.Day, from, by time.Time, fits bool) {
	finish := latest.Add(time.Duration(w.DurationH * float64(time.Hour)))
	available := ds.DayBetween(w, day, now, lim, earliest, finish)
	for candidate := range w.Spells(available) {
		f, b, ok := transitStarts(w, candidate, ds.HourlyUntil, earliest, latest)
		if ok && (!fits || candidate.Best.GoodHours > best.Best.GoodHours) {
			best, from, by, fits = candidate, f, b, true
		}
	}
	return
}

// lastGoodEnd is the end of the last hour that can count on a day: a walk from
// latestStart overlaps it, and it is a whole hour of daylight.
func lastGoodEnd(w *walks.Walk, day int32, latestStart time.Time) time.Time {
	finish := latestStart.Add(time.Duration(w.DurationH * float64(time.Hour)))
	end := finish.Add(time.Hour - time.Nanosecond).Truncate(time.Hour)
	if _, sunset, ok := astro.SunTimes(time.Unix(int64(day)*86400, 0), w.Lat, w.Lon); ok && sunset.Before(end) {
		end = sunset.Truncate(time.Hour)
	}
	return end
}

func transitStarts(w *walks.Walk, d walks.Day, horizon, earliest, latest time.Time) (time.Time, time.Time, bool) {
	a := w.Assess(d, horizon)
	if a.StartFrom.IsZero() {
		return time.Time{}, time.Time{}, false
	}
	if earliest.Before(a.StartFrom) {
		earliest = a.StartFrom
	}
	if latest.After(a.StartBy) {
		latest = a.StartBy
	}
	return earliest, latest, !earliest.After(latest)
}
