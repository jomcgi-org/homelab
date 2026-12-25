package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Printable ASCII from the public-domain X11 misc-fixed 6x13 bitmap font.
//
//go:embed ascii.bin
var glyphs []byte

// A copy of tokens/survey/tokens.flat.json of projects/shared/design-system.
//
//go:embed roles.json
var rolesJSON []byte

const queryStepSeconds = 60

type (
	sample struct{ t, v float64 }
	series struct {
		name   string
		labels map[string]string
		points []sample
	}
	chart struct {
		title, unit   string
		lines         []series
		alert         map[string]string // labels
		start, marker int64
		threshold     float64
	}
)

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func (r *relay) graph(ctx context.Context, a alert, end time.Time) ([]byte, error) {
	start := end.Add(-6 * time.Hour).Unix()
	q := url.Values{"query": {a.Annotations["graph"]}, "start": {strconv.FormatInt(start, 10)}, "end": {strconv.FormatInt(end.Unix(), 10)}, "step": {strconv.Itoa(queryStepSeconds)}}
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(r.prometheus, "/")+"/api/v1/query_range?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Prometheus returned %d", resp.StatusCode)
	}
	var matrix struct {
		Status string
		Data   struct {
			ResultType string
			Result     []struct {
				Metric map[string]string
				Values [][2]json.RawMessage
			}
		}
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&matrix); err != nil {
		return nil, err
	}
	if matrix.Status != "success" || matrix.Data.ResultType != "matrix" || len(matrix.Data.Result) > 256 {
		return nil, errors.New("unusable query result")
	}
	var lines []series
	for _, row := range matrix.Data.Result {
		var names []string
		for k, v := range row.Metric {
			names = append(names, k+"="+v)
		}
		sort.Strings(names)
		s := series{name: strings.Join(names, ", "), labels: row.Metric}
		if s.name == "" {
			s.name = "value"
		}
		for _, pair := range row.Values {
			var t float64
			var raw string
			if json.Unmarshal(pair[0], &t) != nil || json.Unmarshal(pair[1], &raw) != nil {
				continue
			}
			v, err := strconv.ParseFloat(raw, 64)
			if err == nil && finite(v) && t >= float64(start) && t <= float64(end.Unix()) {
				s.points = append(s.points, sample{t, v})
			}
		}
		if len(s.points) > 0 {
			lines = append(lines, s)
		}
	}
	if len(lines) == 0 {
		return nil, errors.New("no graph samples")
	}
	threshold, err := strconv.ParseFloat(a.Annotations["threshold"], 64)
	if err != nil {
		threshold = math.NaN()
	}
	title := a.Annotations["graph_title"]
	if title == "" {
		title = a.Labels["alertname"]
	}
	return render(chart{
		title: title, unit: a.Annotations["graph_unit"], lines: lines, alert: a.Labels,
		start: start, marker: a.StartsAt.Unix(), threshold: threshold,
	})
}

type palette struct{ ink, ink2, hairline, context, focal, comparison, third color.RGBA }

// parseRoles reads the light values, because the ground of the image is white.
func parseRoles(raw []byte) (palette, error) {
	var p palette
	var roles map[string]struct{ Light string }
	if err := json.Unmarshal(raw, &roles); err != nil {
		return p, err
	}
	for name, dst := range map[string]*color.RGBA{
		"ink": &p.ink, "ink2": &p.ink2, "hairline": &p.hairline, "context": &p.context,
		"focal": &p.focal, "comparison": &p.comparison, "third": &p.third,
	} {
		digits, found := strings.CutPrefix(roles[name].Light, "#")
		rgb, err := strconv.ParseUint(digits, 16, 24)
		if !found || len(digits) != 6 || err != nil {
			return p, fmt.Errorf("role %s has no colour: %q", name, roles[name].Light)
		}
		*dst = color.RGBA{R: uint8(rgb >> 16), G: uint8(rgb >> 8), B: uint8(rgb), A: math.MaxUint8}
	}
	return p, nil
}

// The layout is in units. The image has 2 by 2 pixels for each unit, so a phone
// shows one unit as about one CSS pixel.
const (
	width, margin  = 380, 4
	glyphW, glyphH = 6, 13
	// labelMax holds the longest usual number and a unit of five characters.
	labelMax = 16 * glyphW
	// Above the plot are the title, the word "start" and room for the label of
	// a threshold at the highest value.
	titleY, startY = 3, 20
	top, bottom    = startY + 2*glyphH + 1, startY + 2*glyphH + 121
	timeY          = bottom + 8 // below a value label at the lowest value
	keyY, keyRow   = timeY + glyphH + 6, 16
)

var white = color.RGBAModel.Convert(color.White).(color.RGBA)

func textWidth(s string) int { return glyphW * len([]rune(s)) }

// fit cuts text that is wider than room.
func fit(s string, room int) string {
	if textWidth(s) <= room {
		return s
	}
	return string([]rune(s)[:max(0, room/glyphW-3)]) + "..."
}

// number writes at most four significant digits, with a comma for the thousands
// and an exponent only from one million.
func number(v float64) string {
	short := strconv.FormatFloat(v, 'g', 4, 64)
	if rounded, err := strconv.ParseFloat(short, 64); err == nil && math.Abs(rounded) < 1e6 {
		short = strconv.FormatFloat(rounded, 'f', -1, 64)
		// Four significant digits leave no fraction from one thousand.
		if i := len(short) - 3; math.Abs(rounded) >= 1000 {
			short = short[:i] + "," + short[i:]
		}
	}
	return short
}

// label draws text with a white edge of one unit, so a line behind it stays apart.
func label(img *image.RGBA, x, y int, s string, c color.RGBA) {
	each := func(draw func(x, y int)) {
		for i, r := range []rune(s) {
			if r < 32 || r > 126 {
				r = '?'
			}
			for dy, b := range glyphs[(r-32)*glyphH : (r-31)*glyphH] {
				for dx := 0; dx < glyphW; dx++ {
					if b&(128>>dx) != 0 {
						draw(x+i*glyphW+dx, y+dy)
					}
				}
			}
		}
	}
	each(func(x, y int) { fill(img, x-1, y-1, 3, 3, white) })
	each(func(x, y int) { img.SetRGBA(x, y, c) })
}

func fill(img *image.RGBA, x, y, w, h int, c color.RGBA) {
	for yy := y; yy < y+h; yy++ {
		for xx := x; xx < x+w; xx++ {
			img.SetRGBA(xx, yy, c)
		}
	}
}

func line(img *image.RGBA, x, y, xx, yy, weight int, c color.RGBA) {
	dx, dy := xx-x, yy-y
	n := max(1, int(math.Abs(float64(dx))), int(math.Abs(float64(dy))))
	for i := 0; i <= n; i++ {
		fill(img, x+dx*i/n, y+dy*i/n, weight, weight, c)
	}
}

// focalFirst sorts the series by name and puts the one that shares the most
// labels with the alert first.
func focalFirst(lines []series, alert map[string]string) []series {
	shared := func(s series) (n int) {
		for k, v := range s.labels {
			if have, ok := alert[k]; ok && have == v {
				n++
			}
		}
		return n
	}
	sorted := slices.SortedFunc(slices.Values(lines), func(a, b series) int { return strings.Compare(a.name, b.name) })
	focal := 0
	for i, s := range sorted {
		if shared(s) > shared(sorted[focal]) {
			focal = i
		}
	}
	return slices.Concat(sorted[focal:focal+1], sorted[:focal], sorted[focal+1:])
}

func render(g chart) ([]byte, error) {
	p, err := parseRoles(rolesJSON)
	if err != nil {
		return nil, err
	}
	lines := focalFirst(g.lines, g.alert)
	hues := []color.RGBA{p.focal, p.comparison, p.third}
	named := len(lines) // series with a hue and a row in the key
	if named > len(hues) {
		named = 1
	}
	type row struct {
		name string
		hue  color.RGBA
	}
	var key []row
	if len(lines) > 1 || len(lines[0].labels) > 0 {
		for i, s := range lines[:named] {
			key = append(key, row{s.name, hues[i]})
		}
	}
	if named < len(lines) {
		key = append(key, row{fmt.Sprintf("and %d other series", len(lines)-named), p.context})
	}
	weight := func(i int) int {
		if i == 0 {
			return 2
		}
		return 1
	}

	img := image.NewRGBA(image.Rect(0, 0, width, keyY+keyRow*len(key)))
	fill(img, 0, 0, width, img.Bounds().Dy(), white)

	const window = "6 h, UTC"
	label(img, margin, titleY, fit(g.title, width-2*margin-textWidth(window)-2*glyphW), p.ink)
	label(img, width-margin-textWidth(window), titleY, window, p.ink2)

	lo, hi := math.Inf(1), math.Inf(-1)
	for _, s := range lines {
		for _, p := range s.points {
			lo = math.Min(lo, p.v)
			hi = math.Max(hi, p.v)
		}
	}
	limited := finite(g.threshold)
	if limited {
		lo = math.Min(lo, g.threshold)
		hi = math.Max(hi, g.threshold)
	}
	value := func(v float64) string {
		if g.unit == "" {
			return number(v)
		}
		return number(v) + " " + g.unit
	}
	high, low := fit(value(hi), labelMax), fit(value(lo), labelMax)
	last := lines[0].points[len(lines[0].points)-1]
	now := fit(value(last.v), labelMax)

	// The time labels stand on the middle of the first and the last hour line.
	const halfTime, gap = 5*glyphW/2 + margin, 5
	left := max(halfTime, margin+max(textWidth(high), textWidth(low))+gap)
	right := width - max(halfTime, margin+textWidth(now)+gap)
	y := func(v float64) int {
		if lo == hi {
			return (bottom + top) / 2
		}
		return bottom - int((v/2-lo/2)/(hi/2-lo/2)*(bottom-top))
	}
	x := func(t float64) int { return left + int((t-float64(g.start))/21600*float64(right-left)) }

	fill(img, left, y(hi), right-left+1, 1, p.hairline)
	fill(img, left, y(lo), right-left+1, 1, p.hairline)
	label(img, left-gap-textWidth(high), y(hi)-glyphH/2, high, p.ink2)
	label(img, left-gap-textWidth(low), y(lo)-glyphH/2, low, p.ink2)
	for h := int64(0); h <= 6; h += 2 {
		t := g.start + h*3600
		fill(img, x(float64(t)), top, 1, bottom-top+1, p.hairline)
		label(img, x(float64(t))-5*glyphW/2, timeY, time.Unix(t, 0).UTC().Format("15:04"), p.ink2)
	}
	if limited {
		for xx := left; xx < right; xx += 7 {
			fill(img, xx, y(g.threshold), min(4, right-xx), 1, p.ink2)
		}
	}
	if g.marker >= g.start && g.marker <= g.start+21600 {
		xx := x(float64(g.marker))
		fill(img, xx, startY+glyphH, 1, bottom-startY-glyphH+1, p.ink)
		label(img, min(xx, width-margin-textWidth("start")), startY, "start", p.ink)
	}
	for i, s := range slices.Backward(lines) {
		c := p.context
		if i < named {
			c = hues[i]
		}
		for j, p := range s.points {
			prev := p
			if j > 0 && p.t-s.points[j-1].t <= queryStepSeconds {
				prev = s.points[j-1]
			}
			line(img, x(prev.t), y(prev.v), x(p.t), y(p.v), weight(i), c)
		}
	}
	nowX, nowY := x(last.t)+gap, y(last.v)-glyphH/2
	if limited {
		text := fit("threshold "+value(g.threshold), right-left-2*glyphW)
		limitY := y(g.threshold)
		// crossed counts the pixels of a series or of the start line under the
		// label and its white edge.
		crossed := func(textX int) (n int) {
			for yy := limitY - glyphH - 1; yy <= limitY; yy++ {
				for xx := textX - 1; xx <= textX+textWidth(text); xx++ {
					if c := img.RGBAAt(xx, yy); c != white && c != p.hairline && c != p.ink2 {
						n++
					}
				}
			}
			return n
		}
		textX := left + glyphW
		if end := right - glyphW - textWidth(text); crossed(end) < crossed(textX) {
			textX = end
		}
		label(img, textX, limitY-glyphH, text, p.ink2)
		// A focal series that ends early can have its value on this label.
		if nowX < textX+textWidth(text)+glyphW && nowX+textWidth(now)+glyphW > textX && nowY < limitY && nowY > limitY-2*glyphH {
			nowY = limitY + 2
			if limitY > (top+bottom)/2 {
				nowY = limitY - 2*glyphH
			}
		}
	}
	label(img, nowX, nowY, now, p.ink)
	for i, r := range key {
		yy := keyY + keyRow*i
		fill(img, margin, yy+glyphH/2, 18, weight(i), r.hue)
		label(img, margin+24, yy, fit(r.name, width-2*margin-24), p.ink)
	}

	pixels := image.NewRGBA(image.Rect(0, 0, 2*width, 2*img.Bounds().Dy()))
	for y := range pixels.Bounds().Dy() {
		for x := range pixels.Bounds().Dx() {
			pixels.SetRGBA(x, y, img.RGBAAt(x/2, y/2))
		}
	}
	var out bytes.Buffer
	err = png.Encode(&out, pixels)
	return out.Bytes(), err
}
