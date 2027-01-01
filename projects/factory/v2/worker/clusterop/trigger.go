package clusterop

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// The reasons that a pull request gets a capacity review.
const (
	TriggerResources   = "resources"
	TriggerReplicas    = "replicas"
	TriggerPriority    = "priority"
	TriggerStorage     = "storage"
	TriggerGarageQuota = "garage_quota"
	TriggerNewWorkload = "new_workload"
	TriggerUnread      = "unread_file"
)

// File is one changed file with its whole text on both sides. A side without a
// file is empty.
type File struct {
	Path          string
	Before, After string
	// Unread says why a side has no text. The demand of the file is not known.
	Unread string
}

// Trigger says which file asks for a review, and why.
type Trigger struct {
	Kind string
	Path string
}

// Pods is a number of equal pods that a pull request adds. An existing pod that
// grows counts with its growth only.
type Pods struct {
	Count  int
	CPU    float64 // cores
	Memory float64 // bytes
	// EveryNode is a DaemonSet: each node gets one.
	EveryNode bool
}

// Claim is a number of equal volumes that a pull request adds.
type Claim struct {
	Count int
	Bytes float64
	// Existing is the growth of a volume that is on a node already.
	Existing bool
}

// Quota is the limit of a Garage bucket. A zero field is no limit.
type Quota struct{ Bytes, Objects float64 }

// Change is the demand of a pull request.
type Change struct {
	Triggers []Trigger
	Added    []Pods
	Claims   []Claim
	// CPU, Memory and Storage are the net change of the requests that are known.
	CPU, Memory, Storage float64
	// Grows says that the pull request asks for more of something.
	Grows bool
	// Unknown says which growth the files do not show. Its text is public.
	Unknown []string
	// AddsDisk says that new data or images go to a node.
	AddsDisk bool
	// QuotaBefore and QuotaAfter are the limits of the Garage buckets by name.
	// They are nil when the pull request changes none.
	QuotaBefore, QuotaAfter map[string]Quota
}

// Triggered says if the pull request needs a capacity review.
func (c Change) Triggered() bool { return len(c.Triggers) > 0 }

// Kinds are the kinds of the triggers, without repeats.
func (c Change) Kinds() []string {
	var out []string
	for _, t := range c.Triggers {
		if !slices.Contains(out, t.Kind) {
			out = append(out, t.Kind)
		}
	}
	slices.Sort(out)
	return out
}

func (c *Change) trigger(kind, file string) {
	if t := (Trigger{Kind: kind, Path: file}); !slices.Contains(c.Triggers, t) {
		c.Triggers = append(c.Triggers, t)
	}
}

func (c *Change) unknown(format string, args ...any) {
	c.Grows = true
	if text := fmt.Sprintf(format, args...); !slices.Contains(c.Unknown, text) {
		c.Unknown = append(c.Unknown, text)
	}
}

const (
	garageInitFile   = "garage_init.py"
	bucketOwnersFile = "bucket-owners.json"
	defaultQuota     = "DEFAULT_LIMIT"
)

var (
	manifestExt = regexp.MustCompile(`\.(ya?ml|tpl)$`)
	// notManifests have no workload that the cluster runs.
	notManifests = regexp.MustCompile(`(^|/)(testdata|tests?|rules|docs|\.github)/|[._-]tests?\.ya?ml$|(^|/)crds?[./]`)
	patchPath    = regexp.MustCompile(`(?i)(^|[/._-])patch`)

	// hint is a word of a changed line that can change the demand.
	hint = regexp.MustCompile(`(?i)cpu|memory|storage|replica|instances|parallelism|requests|limits|resources|priorityclass|preemption|globaldefault|volumeclaim|containers|averageutil|averagevalue|utilization|threshold|` +
		`\b(value|kind|size|target|metrics|triggers|enabled|suspend|restartPolicy|autoscaling|hpa|spec|template)\b|\{\{-?\s*(if|else|end|range|with|include|template|define|toYaml)|<<|---|[&*][A-Za-z]`)
)

func isGarage(file string) bool {
	base := path.Base(file)
	return base == garageInitFile || base == bucketOwnersFile
}

// Candidate says if a file can ask for capacity.
func Candidate(file string) bool {
	return isGarage(file) || manifestExt.MatchString(file) && !notManifests.MatchString(file)
}

// Quiet says if the diff proves that a changed file asks for nothing else. It
// needs the whole diff: GitHub leaves out the one of a large file.
func Quiet(f review.PullRequestFile) bool {
	if f.Status != "modified" && f.Status != "renamed" && f.Status != "changed" {
		return false
	}
	if f.PreviousPath != "" && Candidate(f.PreviousPath) != Candidate(f.Path) {
		return false
	}
	if f.Patch == "" {
		return f.Status == "renamed" && f.Additions+f.Deletions == 0
	}
	if isGarage(f.Path) {
		return false
	}
	added, deleted := 0, 0
	for line := range strings.Lines(f.Patch) {
		switch line[0] {
		case '+':
			added++
		case '-':
			deleted++
		default:
			continue
		}
		if hint.MatchString(line[1:]) {
			return false
		}
	}
	return added == f.Additions && deleted == f.Deletions
}

// Detect compares the two sides of the changed files. It calls nothing, so a
// pull request without a trigger costs no query.
func Detect(files []File) Change {
	var c Change
	before, after := newSide(), newSide()
	var manifests []File
	for _, f := range files {
		switch {
		case !Candidate(f.Path):
		case f.Unread != "":
			c.trigger(TriggerUnread, f.Path)
			c.unknown("The review could not read %s: %s.", codeSpan(f.Path), f.Unread)
		case path.Base(f.Path) == garageInitFile:
			c.garage(f)
		case path.Base(f.Path) == bucketOwnersFile:
			c.bucketOwners(f)
		default:
			manifests = append(manifests, f)
			partial := patchPath.MatchString(f.Path)
			before.path, after.path = f.Path, f.Path
			before.read(f.Path, f.Before, partial)
			after.read(f.Path, f.After, partial)
		}
	}
	before.scale()
	after.scale()
	old := map[string]*unit{}
	for _, u := range before.units {
		old[u.id] = u
	}
	for _, u := range after.units {
		was, had := old[u.id]
		delete(old, u.id)
		if !had {
			was = &unit{id: u.id, text: map[string]string{}}
		}
		c.compare(was, u, !had)
	}
	for _, id := range slices.Sorted(maps.Keys(old)) {
		gone := old[id]
		c.compare(gone, &unit{id: id, label: gone.label, path: gone.path, every: gone.every, text: map[string]string{}}, false)
	}
	for _, f := range unmoved(manifests) {
		c.secondLook(f, before.broken[f.Path], after.broken[f.Path])
	}
	return c
}

// unmoved leaves out each pair of a deleted and a new file with the same text.
// GitHub does not show every move as a rename.
func unmoved(files []File) []File {
	out := slices.Clone(files)
	for _, f := range files {
		if f.Before != "" || f.After == "" {
			continue
		}
		if i := slices.IndexFunc(out, func(g File) bool { return g.After == "" && g.Before == f.After }); i >= 0 {
			out = slices.Delete(out, i, i+1)
			out = slices.DeleteFunc(out, func(g File) bool { return g == f })
		}
	}
	return out
}

// secondLook finds a changed capacity line that the structure of the file does
// not explain: in YAML that does not parse, or under a key that the review does
// not know. Its effect is not known.
func (c *Change) secondLook(f File, brokenBefore, brokenAfter []string) {
	kinds := lineKinds(brokenBefore, brokenAfter)
	if !slices.ContainsFunc(c.Triggers, func(t Trigger) bool { return t.Path == f.Path }) {
		kinds = append(kinds, lineKinds(capacityLines(f.Before), capacityLines(f.After))...)
	}
	for _, kind := range kinds {
		c.trigger(kind, f.Path)
		c.unknown("The review cannot size the change of the %s in %s.", strings.ReplaceAll(kind, "_", " "), codeSpan(f.Path))
	}
}

// compare adds the difference of one unit. An old size that is not known counts
// as zero, so the growth is never too low.
func (c *Change) compare(a, b *unit, isNew bool) {
	changed := func(kind string) bool { return a.text[kind] != b.text[kind] }
	for _, kind := range []string{TriggerResources, TriggerReplicas, TriggerPriority, TriggerStorage} {
		if changed(kind) {
			c.trigger(kind, b.path)
		}
	}
	if b.workload && isNew || a.ceil == 0 && b.ceil > 0 && a.text[TriggerReplicas] != "" {
		c.trigger(TriggerNewWorkload, b.path)
		c.Grows, c.AddsDisk = true, true
	}
	// The pods that the change adds: more at the top, more at the bottom, or more
	// for the same load.
	more := max(b.ceil-a.ceil, b.floor-a.floor, 0)
	if !isNew && lower(a.targets, b.targets) {
		more = max(more, b.ceil-b.floor)
	}
	stay, pods := min(a.ceil, b.ceil), b.ceil
	if more > 0 {
		pods = stay + more
	}
	c.CPU += b.cpu.value*float64(pods) - a.cpu.value*float64(a.ceil)
	c.Memory += b.memory.value*float64(pods) - a.memory.value*float64(a.ceil)
	c.Storage += b.storage.value*float64(pods) - a.storage.value*float64(a.ceil)
	if b.ceil == 0 && b.countGap == "" {
		return
	}

	where := codeSpan(b.path)
	if b.label != "" {
		where = codeSpan(b.label) + " in " + where
	}
	// grown is the growth of a pod that stays. Kubernetes reads no size from a
	// container without one, so only more of these pods are a growth.
	grown := func(what string, a, b amount) float64 {
		differs := a.raw != b.raw && !(a.gap == gapNoMemory && b.gap == gapNoMemory)
		if b.gap != "" && (differs || more > 0) {
			c.unknown("The %s of %s is not known: %s.", what, where, b.gap)
		}
		if a.raw == b.raw {
			return 0
		}
		return max(b.value-a.value, 0)
	}
	cpu, memory := grown("CPU", a.cpu, b.cpu), grown("memory", a.memory, b.memory)
	if b.countGap != "" && (changed(TriggerReplicas) || isNew || cpu > 0 || memory > 0) {
		c.unknown("The number of pods of %s is not known: %s.", where, b.countGap)
	}
	add := func(n int, cpu, memory float64) {
		if n > 0 && (cpu > 0 || memory > 0) {
			c.Grows = true
			c.Added = append(c.Added, Pods{Count: n, CPU: cpu, Memory: memory, EveryNode: b.every})
		}
	}
	add(stay, cpu, memory)
	add(more, b.cpu.value, b.memory.value)

	storage := grown("storage", a.storage, b.storage)
	claim := func(n int, size float64, existing bool) {
		if n > 0 && size > 0 {
			c.Grows, c.AddsDisk = true, true
			c.Claims = append(c.Claims, Claim{Count: n, Bytes: size, Existing: existing})
		}
	}
	if a.class != b.class {
		claim(stay, b.storage.value, false) // another class makes a new volume
	} else {
		claim(stay, storage, true)
	}
	claim(more, b.storage.value, false)
}

// lower says if an autoscaler wants more pods for the same load.
func lower(a, b []float64) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	if len(a) != len(b) {
		return true
	}
	for i := range a {
		if b[i] < a[i] {
			return true
		}
	}
	return false
}

var (
	// limitRE is one entry of LIMITS or DEFAULT_LIMIT in garage_init.py.
	limitRE    = regexp.MustCompile(`^\s*(?:"([a-z0-9.-]+)":|(DEFAULT_LIMIT)\s*=)\s*(?:(None)|\(\s*(None|[0-9_]+)\s*(?:\*\s*2\s*\*\*\s*([0-9]+))?\s*,\s*(None|[0-9_]+)\s*\))\s*,?\s*(?:#.*)?$`)
	limitBlock = regexp.MustCompile(`(?ms)^LIMITS\b[^\n]*\{\s*$(.*?)^\}`)
	limitFirst = regexp.MustCompile(`(?m)^DEFAULT_LIMIT\s*=.*$`)
)

// quotas reads the limits of garage_init.py. other has the entries that it
// cannot read.
func quotas(text string) (out map[string]Quota, other []string) {
	out = map[string]Quota{}
	lines := limitFirst.FindAllString(text, -1)
	if m := limitBlock.FindStringSubmatch(text); m != nil {
		lines = append(lines, strings.Split(m[1], "\n")...)
	}
	for _, line := range lines {
		if trimmed := strings.TrimSpace(line); trimmed == "" || trimmed[0] == '#' {
			continue
		}
		m := limitRE.FindStringSubmatch(line)
		if m == nil {
			other = append(other, strings.TrimSpace(line))
			continue
		}
		size := limitNumber(m[4])
		if exp, err := strconv.Atoi(m[5]); err == nil && exp < 63 {
			size *= float64(uint64(1) << exp)
		}
		out[m[1]+m[2]] = Quota{size, limitNumber(m[6])}
	}
	return out, other
}

func limitNumber(s string) float64 {
	v, _ := strconv.ParseFloat(strings.ReplaceAll(s, "_", ""), 64)
	return v
}

func quotaOf(quotas map[string]Quota, bucket string) Quota {
	if q, ok := quotas[bucket]; ok {
		return q
	}
	return quotas[defaultQuota]
}

// above says if a limit gives more room than another one.
func (q Quota) above(old Quota) bool {
	more := func(now, was float64) bool { return was > 0 && (now == 0 || now > was) }
	return more(q.Bytes, old.Bytes) || more(q.Objects, old.Objects)
}

func (c *Change) garage(f File) {
	before, otherBefore := quotas(f.Before)
	after, otherAfter := quotas(f.After)
	if slices.Equal(otherBefore, otherAfter) && maps.Equal(before, after) {
		return
	}
	c.trigger(TriggerGarageQuota, f.Path)
	c.QuotaBefore, c.QuotaAfter = before, after
	if !slices.Equal(otherBefore, otherAfter) || f.After != "" && len(after) == 0 {
		c.unknown("The review cannot read a bucket limit in %s.", codeSpan(f.Path))
	}
	for bucket := range after {
		if after[bucket].above(quotaOf(before, bucket)) {
			c.Grows, c.AddsDisk = true, true
		}
	}
	for bucket := range before {
		if quotaOf(after, bucket).above(before[bucket]) {
			c.Grows, c.AddsDisk = true, true
		}
	}
}

func (c *Change) bucketOwners(f File) {
	if f.Before == f.After {
		return
	}
	c.trigger(TriggerGarageQuota, f.Path)
	buckets := func(text string) (map[string]any, bool) {
		out := map[string]any{}
		return out, text == "" || json.Unmarshal([]byte(text), &out) == nil
	}
	before, _ := buckets(f.Before)
	after, ok := buckets(f.After)
	if !ok {
		c.unknown("The review cannot read the buckets in %s.", codeSpan(f.Path))
	}
	for bucket := range after {
		if _, had := before[bucket]; !had {
			c.Grows, c.AddsDisk = true, true
		}
	}
}
