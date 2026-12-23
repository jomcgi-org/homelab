package connector

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"sort"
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

// walkCandidate is a walk with its offer on the day. The rank is that of its verdict,
// and a walk whose bus does not leave near the point comes after all others.
type walkCandidate struct {
	offer  offer
	access *WalkAccess
	w      *walks.Walk
	rank   int
	good   int
	dist   float64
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
	var warned bool        // a warning covers unknown
	var started, gone bool // some good hours are over, and some first buses have left
	var warningExclusion string
	screen := firstScreen(screens)
	ask := walkAsk{lim: q.WeatherLimits.walks(), warnings: screen}
	// An Amber or Red warning makes an undecided day a no. The note says both, so it
	// speaks for a walk that the warning covers.
	undecided := func(w *walks.Walk, v verdict.Verdict) {
		if unknown == nil || v == verdict.No && !warned {
			unknown, warned = w, v == verdict.No
		}
	}
	for _, c := range inRange {
		w := c.w
		d := ds.DayWithin(w, day, now, ask.lim)
		started = started || d.Started
		far := false
		// A person at the point goes to a walk near it on foot.
		if q.CarFree && c.dist > nearStopKm {
			ways, left := busWays(access, w, day, now, q.Lat, q.Lon)
			gone = gone || left
			o, way, fits := byBus(ds, w, d, now, ask, ways)
			if !fits {
				// Hours past the forecast may still hold a slot between the buses.
				until := w.Horizon(ds.HourlyUntil)
				if slices.ContainsFunc(ways, func(b busWay) bool { return until.Before(lastGoodEnd(w, day, b.latest)) }) {
					v, _ := screen.walk(day, w, walks.Assessment{Verdict: verdict.Unknown})
					undecided(w, v)
				}
				continue
			}
			c.offer, c.access, far = o, way.access(access), !way.near()
		} else {
			c.offer = ask.open(ds, w, d)
		}
		v, weather := c.offer.Verdict, c.offer.weather
		if warningExclusion == "" && (weather == verdict.Go || weather == verdict.Marginal) && (v == verdict.No || v == verdict.Unknown) {
			warningExclusion = c.offer.Why
		}
		if weather == verdict.Unknown {
			undecided(w, v)
		}
		if v != verdict.Go && v != verdict.Marginal {
			continue
		}
		c.rank, c.good = v.Rank(), c.offer.day.Best.GoodHours
		if far {
			c.rank += 2
		}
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
		why := "No walk fits both the timetable and walking conditions."
		if gone {
			why += " Some first buses have left, and later ones are not in the data."
		}
		return nil, why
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
		out[i], _ = c.offer.option(c.w, false)
		out[i].Access = c.access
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
	if q.HillFilter, err = q.HillFilter.on(wk, s.Hills != nil, has(q.Activities, ActivityWalk)); err != nil {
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
	parts := []string{"plan-v7", meta.DataVersion, meta.AsOf, canonical(q)}
	if wk != nil && s.RoadworksData != nil {
		parts = append(parts, roads.Validator(now))
	}
	return &Envelope{NoStore: q.CarFree || screen != nil || (s.RoadworksData != nil && has(q.Activities, ActivityWalk)), Data: res, Meta: meta, ETag: etag(parts...), Results: results}, nil
}

// WalkAccess is the first bus to a walk and the last one back, without a change.
type WalkAccess struct {
	From        string   `json:"from"`
	FromLat     float64  `json:"from_lat"`
	FromLon     float64  `json:"from_lon"`
	FromPointKm float64  `json:"from_point_km"`
	Leave       string   `json:"leave"`
	Services    []string `json:"services"`
	Stop        string   `json:"stop"`
	Arrive      string   `json:"arrive"`
	DepartStop  string   `json:"depart_stop"`
	Depart      string   `json:"depart"`
	Note        string   `json:"note"`
}

// nearStopKm is how far a person goes on foot to a bus from the point of a plan.
const nearStopKm = 2.0

// A busWay is a way to a walk and back by bus from the point of a plan.
type busWay struct {
	link             *walks.BusLink
	from             walks.Boarding // the nearest to the point of its places
	km               float64        // from the point to that stop
	earliest, latest time.Time      // the first and the last minute at which the walk can start
}

func (b busWay) near() bool { return b.km <= nearStopKm }

// spare is the time that the buses leave, in hours, less the way on foot from the point
// to the first stop and back.
func (b busWay) spare() float64 { return b.latest.Sub(b.earliest).Hours() - b.km/2 }

func (b busWay) access(s *walks.AccessSnapshot) *WalkAccess {
	from := s.Stops[b.from.Stop]
	return &WalkAccess{
		From: from.Name, FromLat: from.Lat, FromLon: from.Lon, FromPointKm: b.km, Leave: b.from.Leave,
		Services: b.link.Services, Stop: s.Stops[b.link.Stop].Name, Arrive: b.link.Arrive, DepartStop: s.Stops[b.link.DepartStop].Name, Depart: b.link.Depart,
		Note: "first bus there and last bus back; timetable, not live",
	}
}

// busWays has the ways to a walk and back on a day. Those from near the point come
// first, with the most spare time before the rest. The others follow by distance. A
// stop whose first bus has left at now does not count, and gone reports one.
func busWays(s *walks.AccessSnapshot, w *walks.Walk, day int32, now time.Time, lat, lon float64) (ways []busWay, gone bool) {
	// A GTFS service day starts twelve hours before noon, which is not
	// midnight on a clock-change day.
	y, m, d := time.Unix(int64(day)*86400, 0).UTC().Date()
	start := time.Date(y, m, d, 12, 0, 0, 0, lightLondon).Add(-12 * time.Hour)
	// A person walks between a stop and the start at 4 km/h.
	transfer := func(stop int) time.Duration {
		return time.Duration(w.DistanceKm(s.Stops[stop].Lat, s.Stops[stop].Lon) / 4 * float64(time.Hour))
	}
	date, links := slices.Index(s.Dates, dayName(day)), s.Walks[w.ID]
	for i := range links {
		l := &links[i]
		arrive, _ := walks.BusClock(l.Arrive)
		depart, _ := walks.BusClock(l.Depart)
		if !slices.Contains(l.Days, date) || !walks.Morning(arrive) || !walks.Evening(depart) {
			continue
		}
		// Round inward to whole minutes so neither bus coincides with the
		// required transfer.
		way := busWay{
			link: l, km: math.Inf(1),
			earliest: start.Add(arrive + transfer(l.Stop)).Truncate(time.Minute).Add(time.Minute),
			latest:   start.Add(depart - transfer(l.DepartStop) - time.Duration(w.DurationH*float64(time.Hour)) - time.Nanosecond).Truncate(time.Minute),
		}
		if way.earliest.After(way.latest) {
			continue
		}
		for _, b := range l.From {
			km := stars.DistanceKm(lat, lon, s.Stops[b.Stop].Lat, s.Stops[b.Stop].Lon)
			if km >= way.km {
				continue
			}
			if leave, _ := walks.BusClock(b.Leave); start.Add(leave).Before(now) {
				gone = true
				continue
			}
			way.from, way.km = b, km
		}
		if math.IsInf(way.km, 1) {
			continue
		}
		way.km = round(way.km, 1)
		ways = append(ways, way)
	}
	slices.SortStableFunc(ways, func(a, b busWay) int {
		if a.near() && b.near() {
			return cmp.Compare(b.spare(), a.spare())
		}
		return cmp.Compare(a.km, b.km)
	})
	return ways, gone
}

// byBus is the walk between the buses of the first way with the best verdict. A walk
// that a person can reach from near the point is not compared with the other ways.
func byBus(ds *walks.Dataset, w *walks.Walk, d walks.Day, now time.Time, ask walkAsk, ways []busWay) (best offer, by busWay, ok bool) {
	for _, way := range ways {
		if ok && (best.Verdict == verdict.Go || best.Verdict == verdict.Marginal && !way.near()) {
			break
		}
		if o, fits := reachableSpell(ds, w, d, now, ask, way.earliest, way.latest); fits && (!ok || o.Verdict.Rank() < best.Verdict.Rank()) {
			best, by, ok = o, way, true
		}
	}
	return best, by, ok
}

// reachableSpell is the walk in the best slot that leaves a start window between
// the buses: a run of the day, or of the hours between the buses.
func reachableSpell(ds *walks.Dataset, w *walks.Walk, d walks.Day, now time.Time, ask walkAsk, earliest, latest time.Time) (offer, bool) {
	starts := func(d walks.Day) (from, by time.Time, ok bool) {
		if from, by = w.Starts(d); from.IsZero() {
			return from, by, false
		}
		if from.Before(earliest) {
			from = earliest
		}
		if by.After(latest) {
			by = latest
		}
		return from, by, !from.After(by)
	}
	return ask.offer(ds, w, d, starts, func() []walks.Day {
		between := ds.DayBetween(w, d.Day, now, ask.lim, earliest, latest.Add(time.Duration(w.DurationH*float64(time.Hour))))
		return slices.AppendSeq(slices.AppendSeq(slices.Collect(w.CalmSpells(between)), w.Spells(d)), w.Spells(between))
	})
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
