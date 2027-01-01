package clusterop

import (
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// amount is a size that a manifest asks for. gap says why it is not known.
type amount struct {
	value float64
	gap   string
	raw   string // the text of each part, so that a change shows
}

// unit is one part of a manifest that asks for capacity: a workload, a claim, or
// a block of a values file.
type unit struct {
	id, label, path string
	workload        bool
	every           bool // a DaemonSet has one pod on each node
	// floor and ceil bound the number of pods. They differ with an autoscaler.
	floor, ceil int
	countGap    string
	targets     []float64 // of the autoscaler; a lower one gives more pods
	// cpu, memory and storage are for one pod.
	cpu, memory, storage amount
	class                string // the storage classes
	// text has the values of each trigger, so that a change shows.
	text map[string]string
}

func (u *unit) note(kind string, parts ...string) {
	if text := strings.Join(parts, "="); text != "" && parts[len(parts)-1] != "" {
		u.text[kind] += text + ";"
	}
}

func (u *unit) pods(n int) { u.floor, u.ceil = n, n }

// scaler is a HorizontalPodAutoscaler or a KEDA ScaledObject.
type scaler struct {
	target         string // the ID of the workload
	id, name, path string
	min, max       int
	gap            string
	targets        []float64
	text           string
}

// side is the files before or after the pull request.
type side struct {
	path    string // the file that it reads now
	units   []*unit
	scalers []scaler
	ids     map[string]int
	// broken has the capacity lines of the documents that do not parse.
	broken map[string][]string
	nodes  int
}

func newSide() *side { return &side{ids: map[string]int{}, broken: map[string][]string{}} }

const (
	gapHelm     = "Helm sets it"
	gapElse     = "another file sets it"
	gapNoMemory = "a container has no memory request"

	maxYAMLNodes = 200_000
	maxDepth     = 100
	rangeKey     = "helmRange"
)

var (
	helmAction  = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	helmComment = regexp.MustCompile(`(?s)\{\{-?\s*/\*.*?\*/\s*-?\}\}`)
	helmOpen    = regexp.MustCompile(`^\{\{-?\s*(if|with|range|define|block)\b`)
	helmControl = regexp.MustCompile(`^\{\{-?\s*((if|else|end|with|range|define|block|break|continue|fail)\b|\$\w*(,\s*\$\w+)?\s*:?=)`)
	helmToken   = regexp.MustCompile(`HELM[0-9a-f]{16}`)
	tokenLine   = regexp.MustCompile(`^(HELM[0-9a-f]{16})+$`)
	bareKey     = regexp.MustCompile(`^(\s*)(- )?[^\s:#]+:\s*$`)
	kindLine    = regexp.MustCompile(`(?m)^kind:.*$`)
	separator   = regexp.MustCompile(`(?m)^---.*$`)
)

// templated says if Helm fills in a value.
func templated(value string) bool {
	return helmToken.MatchString(value) || strings.Contains(value, "{{")
}

// unhelm makes YAML of a Helm template. Each output becomes a token that depends
// only on its text, so a change of it shows. A control line goes away, and both
// branches of a condition stay.
func unhelm(text string) string {
	if !strings.Contains(text, "{{") {
		return text
	}
	text = helmComment.ReplaceAllString(text, "")
	var b strings.Builder
	var open []string
	last := 0
	literal := func(s string) {
		if slices.Contains(open, "range") {
			s = kindLine.ReplaceAllString(s, "$0\n"+rangeKey+": \"true\"")
		}
		b.WriteString(s)
	}
	for _, at := range helmAction.FindAllStringIndex(text, -1) {
		literal(text[last:at[0]])
		action := text[at[0]:at[1]]
		last = at[1]
		switch m := helmOpen.FindStringSubmatch(action); {
		case m != nil:
			open = append(open, m[1])
		case strings.Trim(action, "{}- \t\n") == "end":
			open = open[:max(0, len(open)-1)]
		case !helmControl.MatchString(action):
			h := fnv.New64a()
			h.Write([]byte(strings.Join(strings.Fields(strings.Trim(action, "{}-")), " ")))
			fmt.Fprintf(&b, "HELM%016x", h.Sum64())
		}
	}
	literal(text[last:])

	// An output on its own line is the value of the key above it, or unknown keys.
	lines := strings.Split(b.String(), "\n")
	key := -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "" || trimmed[0] == '#':
		case tokenLine.MatchString(trimmed):
			lines[i] = ""
			if key >= 0 && !hasBlock(lines, key, i+1) {
				lines[key] = strings.TrimRight(lines[key], " \t") + " " + trimmed
			}
			key = -1
		case bareKey.MatchString(line):
			key = i
		default:
			key = -1
		}
	}
	return strings.Join(lines, "\n")
}

// hasBlock says if the lines from next are in the block of the key.
func hasBlock(lines []string, key, next int) bool {
	indent := func(s string) int { return len(s) - len(strings.TrimLeft(s, " ")) }
	for _, line := range lines[next:] {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed[0] == '#' || tokenLine.MatchString(trimmed) {
			continue
		}
		return indent(line) > indent(lines[key]) || indent(line) == indent(lines[key]) && strings.HasPrefix(trimmed, "- ")
	}
	return false
}

// plain turns YAML into maps, lists and strings. A key that is there twice, as in
// both branches of a condition, has a value that is not known.
func (s *side) plain(n *yaml.Node, depth int) (any, error) {
	if s.nodes++; s.nodes > maxYAMLNodes || depth > maxDepth {
		return nil, errors.New("the YAML is too large")
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return s.plain(n.Content[0], depth+1)
	case yaml.AliasNode:
		return s.plain(n.Alias, depth+1)
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := s.plain(c, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		out, merged := map[string]any{}, map[string]any{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			v, err := s.plain(n.Content[i+1], depth+1)
			if err != nil {
				return nil, err
			}
			key := n.Content[i].Value
			if key == "<<" {
				list, ok := v.([]any)
				if !ok {
					list = []any{v}
				}
				for _, m := range list {
					for k, v := range object(m) {
						if _, ok := merged[k]; !ok {
							merged[k] = v
						}
					}
				}
				continue
			}
			if old, ok := out[key]; ok {
				v = either(old, v)
			}
			out[key] = v
		}
		for k, v := range merged {
			if _, ok := out[k]; !ok {
				out[k] = v
			}
		}
		return out, nil
	}
	if n.Tag == "!!null" {
		return nil, nil
	}
	return n.Value, nil
}

func either(a, b any) any {
	x, y := object(a), object(b)
	if x != nil && y != nil {
		out := maps.Clone(x)
		for k, v := range y {
			if old, ok := out[k]; ok {
				v = either(old, v)
			}
			out[k] = v
		}
		return out
	}
	if canonical(a) == canonical(b) {
		return a
	}
	return "{{ " + canonical(a) + " or " + canonical(b) + " }}"
}

func object(v any) map[string]any { m, _ := v.(map[string]any); return m }

func scalar(v any) string { s, _ := v.(string); return strings.TrimSpace(s) }

func canonical(v any) string {
	if v == nil {
		return ""
	}
	raw, _ := json.Marshal(v) // maps, lists and strings always encode
	return string(raw)
}

// at reads a path of maps.
func at(v any, keys ...string) any {
	for _, k := range keys {
		v = object(v)[k]
	}
	return v
}

// read adds the units of a YAML text. partial says that it is a patch, which
// leaves out what it does not change.
func (s *side) read(prefix, text string, partial bool) {
	text = unhelm(text)
	docs := separator.Split(text, -1)
	for i, doc := range docs {
		if strings.TrimSpace(doc) == "" {
			continue
		}
		var n yaml.Node
		err := yaml.Unmarshal([]byte(doc), &n)
		var root any
		if err == nil {
			root, err = s.plain(&n, 0)
		}
		if err != nil {
			s.broken[s.path] = append(s.broken[s.path], capacityLines(doc)...)
			continue
		}
		where := prefix
		if len(docs) > 1 && object(root)["kind"] == nil {
			where += fmt.Sprintf("#%d", i)
		}
		s.document(where, root, partial)
	}
}

func (s *side) unit(id, label string) *unit {
	if s.ids[id]++; s.ids[id] > 1 {
		id = fmt.Sprintf("%s~%d", id, s.ids[id])
	}
	u := &unit{id: id, label: label, path: s.path, floor: 1, ceil: 1, text: map[string]string{}}
	s.units = append(s.units, u)
	return u
}

func objectID(kind string, namespace any, name string) string {
	return strings.Join([]string{"object", kind, scalar(namespace), name}, "|")
}

// quiet are kinds that run nothing, although their text can have capacity keys.
var quiet = []string{"ConfigMap", "Secret", "CustomResourceDefinition", "LimitRange", "ResourceQuota", "VerticalPodAutoscaler", "PrometheusRule"}

func (s *side) document(where string, root any, partial bool) {
	if list, ok := root.([]any); ok {
		s.jsonPatch(where, list)
		return
	}
	doc := object(root)
	kind, name := scalar(doc["kind"]), scalar(at(doc, "metadata", "name"))
	api := scalar(doc["apiVersion"])
	if kind == "" {
		s.walk(where, doc, scope{}, nil)
		return
	}
	id := objectID(kind, at(doc, "metadata", "namespace"), name)
	label := kind
	if name != "" && !templated(name) {
		label += " " + name
	}
	spec := object(doc["spec"])
	workload := func() *unit {
		u := s.unit(id, label)
		u.workload = true
		if doc[rangeKey] != nil {
			u.countGap = gapHelm
		}
		return u
	}
	switch kind {
	case "List":
		items, _ := doc["items"].([]any)
		for _, item := range items {
			s.document(where, item, partial)
		}
	case "Deployment", "ReplicaSet", "ReplicationController", "StatefulSet":
		u := workload()
		u.replicas(spec["replicas"], partial)
		u.podSpec(object(at(spec, "template", "spec")))
		claims, _ := spec["volumeClaimTemplates"].([]any)
		for _, c := range claims {
			u.claim(object(at(c, "spec")))
		}
	case "DaemonSet":
		u := workload()
		u.every = true
		u.podSpec(object(at(spec, "template", "spec")))
	case "Job":
		u := workload()
		u.replicas(spec["parallelism"], false)
		u.podSpec(object(at(spec, "template", "spec")))
	case "CronJob":
		u := workload()
		job := object(at(spec, "jobTemplate", "spec"))
		u.replicas(job["parallelism"], false)
		u.podSpec(object(at(job, "template", "spec")))
		if suspend := scalar(spec["suspend"]); suspend == "true" {
			u.pods(0)
			u.note(TriggerReplicas, "suspend", suspend)
		}
	case "Pod":
		workload().podSpec(spec)
	case "WorkerPool": // each worker of Agent Substrate is a pod
		u := workload()
		u.replicas(spec["replicas"], partial)
		u.podSpec(object(spec["template"]))
	case "PersistentVolumeClaim":
		s.unit(id, label).claim(spec)
	case "PriorityClass":
		u := s.unit(id, label)
		for _, k := range []string{"value", "preemptionPolicy", "globalDefault"} {
			u.note(TriggerPriority, k, scalar(doc[k]))
		}
	case "HorizontalPodAutoscaler", "ScaledObject":
		s.autoscaler(id, label, kind, doc, spec)
	case "Kustomization":
		s.kustomize(where, doc)
	case "Cluster":
		if api == "" || strings.HasPrefix(api, "postgresql.cnpg.io/") {
			u := workload()
			u.replicas(spec["instances"], partial)
			u.resources("postgres", object(spec["resources"]), true)
			for _, k := range []string{"storage", "walStorage"} {
				if v := object(spec[k]); v != nil {
					u.size(k, scalar(v["size"]), scalar(v["storageClass"]))
				}
			}
			u.note(TriggerPriority, "priorityClassName", scalar(spec["priorityClassName"]))
			return
		}
		s.walk(where+"|"+id, spec, scope{}, nil)
	default:
		if !slices.Contains(quiet, kind) {
			s.walk(where+"|"+id, spec, scope{}, nil)
		}
	}
}

func (u *unit) replicas(v any, partial bool) {
	n, err := strconv.Atoi(scalar(v))
	switch {
	case v == nil && partial:
		u.countGap = gapElse
	case v == nil: // Kubernetes starts one
	case err != nil:
		u.countGap = gapHelm
	default:
		u.pods(n)
	}
	u.note(TriggerReplicas, "replicas", canonical(v))
}

// podSpec adds the requests of a pod as the scheduler counts them: all of its
// containers, or its largest init container when that one needs more.
func (u *unit) podSpec(spec map[string]any) {
	u.note(TriggerPriority, "priorityClassName", scalar(spec["priorityClassName"]))
	if own := object(spec["resources"]); own["requests"] != nil || own["limits"] != nil {
		u.resources("pod", own, true)
		return
	}
	containers, _ := spec["containers"].([]any)
	if len(containers) == 0 {
		u.cpu.gap, u.memory.gap = gapElse, gapElse
	}
	for _, c := range containers {
		u.resources(scalar(at(c, "name")), object(at(c, "resources")), true)
		if s := scalar(at(c, "resources")); s != "" {
			u.cpu.gap, u.memory.gap = gapHelm, gapHelm
			u.cpu.raw, u.memory.raw = u.cpu.raw+s, u.memory.raw+s
			u.note(TriggerResources, scalar(at(c, "name")), s)
		}
	}
	inits, _ := spec["initContainers"].([]any)
	var largest unit
	for _, c := range inits {
		name, res := "init "+scalar(at(c, "name")), object(at(c, "resources"))
		if scalar(at(c, "restartPolicy")) == "Always" { // a sidecar
			u.resources(name, res, true)
			continue
		}
		one := unit{text: u.text}
		one.resources(name, res, false)
		for _, d := range []struct{ all, one *amount }{{&largest.cpu, &one.cpu}, {&largest.memory, &one.memory}} {
			d.all.value = max(d.all.value, d.one.value)
			d.all.raw += d.one.raw
			if d.one.gap != "" {
				d.all.gap = d.one.gap
			}
		}
	}
	for _, d := range []struct{ all, init *amount }{{&u.cpu, &largest.cpu}, {&u.memory, &largest.memory}} {
		d.all.value = max(d.all.value, d.init.value)
		d.all.raw += d.init.raw
		if d.all.gap == "" {
			d.all.gap = d.init.gap
		}
	}
}

// resources adds the requests of one container. Kubernetes copies a limit that
// has no request. A container without a memory size can take any amount.
func (u *unit) resources(name string, res map[string]any, needMemory bool) {
	requests, limits := object(res["requests"]), object(res["limits"])
	for _, d := range []struct {
		key string
		sum *amount
	}{{"cpu", &u.cpu}, {"memory", &u.memory}} {
		for _, from := range []struct {
			kind string
			from map[string]any
		}{{"requests", requests}, {"limits", limits}} {
			u.note(TriggerResources, name+" "+from.kind+"."+d.key, scalar(from.from[d.key]))
		}
		v := scalar(requests[d.key])
		if v == "" {
			v = scalar(limits[d.key])
		}
		if v == "" {
			v = scalar(res["requests"]) + scalar(res["limits"]) // Helm output
		}
		d.sum.raw += name + "=" + v + ";"
		n, ok := quantity(v)
		switch {
		case ok:
			d.sum.value += n
		case v != "":
			d.sum.gap = gapHelm
		case d.key == "memory" && needMemory:
			d.sum.gap = gapNoMemory
		}
	}
	for _, k := range []string{"requests", "limits"} {
		u.note(TriggerResources, name+" "+k, scalar(res[k]))
	}
}

func (u *unit) claim(spec map[string]any) {
	u.size("claim", scalar(at(spec, "resources", "requests", "storage")), scalar(spec["storageClassName"]))
}

func (u *unit) size(name, size, class string) {
	if n, ok := quantity(size); ok {
		u.storage.value += n
	} else {
		u.storage.gap = gapHelm
	}
	u.storage.raw += name + "=" + size + ";"
	u.class += name + "=" + class + ";"
	u.note(TriggerStorage, name, size)
	u.note(TriggerStorage, name+" class", class)
}

func (s *side) autoscaler(id, label, kind string, doc, spec map[string]any) {
	ref := object(spec["scaleTargetRef"])
	refKind := scalar(ref["kind"])
	if refKind == "" {
		refKind = "Deployment" // the default of KEDA
	}
	sc := scaler{id: id, name: label, path: s.path, target: objectID(refKind, at(doc, "metadata", "namespace"), scalar(ref["name"]))}
	low, high, metrics, def, top := spec["minReplicas"], spec["maxReplicas"], spec["metrics"], 1, 0
	if kind == "ScaledObject" {
		low, high, metrics, def, top = spec["minReplicaCount"], spec["maxReplicaCount"], spec["triggers"], 0, 100
	}
	bound := func(v any, missing int) int {
		if v == nil {
			return missing
		}
		n, err := strconv.Atoi(scalar(v))
		if err != nil {
			sc.gap = gapHelm
		}
		return n
	}
	sc.min, sc.max = bound(low, def), bound(high, top)
	if high == nil && kind != "ScaledObject" {
		sc.gap = gapElse
	}
	sc.max = max(sc.max, sc.min)
	old := spec["targetCPUUtilizationPercentage"]
	sc.targets = targets(map[string]any{"metrics": metrics, "averageUtilization": old})
	sc.text = strings.Join([]string{"autoscaler", canonical(low), canonical(high), canonical(metrics), canonical(old)}, " ")
	s.scalers = append(s.scalers, sc)
}

var targetKey = regexp.MustCompile(`(?i)^(averageUtilization|averageValue|threshold|target.*(utilization|value).*)$`)

// targets collects the targets of an autoscaler in a stable order.
func targets(v any) (out []float64) {
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			out = append(out, targets(e)...)
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if n, ok := quantity(scalar(v[k])); ok && targetKey.MatchString(k) {
				out = append(out, n)
			} else {
				out = append(out, targets(v[k])...)
			}
		}
	}
	return out
}

// scale gives each autoscaler to its workload. Without the workload in the files
// of the pull request, the size of its pods is not known.
func (s *side) scale() {
	for _, sc := range s.scalers {
		var u *unit
		for _, w := range s.units {
			id, _, _ := strings.Cut(w.id, "~")
			if id == sc.target && (u == nil || w.path == sc.path && u.path != sc.path) {
				u = w
			}
		}
		if u == nil {
			s.path = sc.path
			u = s.unit(sc.id, sc.name)
			u.cpu.gap, u.memory.gap = gapElse, gapElse
		}
		u.floor, u.ceil, u.targets = sc.min, sc.max, sc.targets
		u.countGap = sc.gap
		u.note(TriggerReplicas, sc.text)
	}
}

func (s *side) kustomize(where string, doc map[string]any) {
	list, _ := doc["replicas"].([]any)
	for _, r := range list {
		name := scalar(at(r, "name"))
		u := s.unit(where+"|replicas|"+name, "replicas of "+name)
		u.replicas(at(r, "count"), false)
		u.cpu.gap, u.memory.gap = gapElse, gapElse
	}
	for _, key := range []string{"patches", "patchesStrategicMerge", "patchesJson6902"} {
		patches, _ := doc[key].([]any)
		for i, p := range patches {
			text := scalar(p)
			if m := object(p); m != nil {
				text = scalar(m["patch"])
			}
			if strings.Contains(text, "\n") {
				s.read(fmt.Sprintf("%s|%s|%d", where, key, i), text, true)
			}
		}
	}
}

// jsonPatch reads the operations of a JSON patch. It shows no old value, so its
// demand is never known.
func (s *side) jsonPatch(where string, ops []any) {
	for _, op := range ops {
		p := scalar(at(op, "path"))
		kind := ""
		if p != "" && at(op, "op") != nil {
			kind = capacityKeys[path.Base(p)]
		}
		if kind == "" && strings.Contains(p, "/resources") {
			kind = TriggerResources
		}
		if kind == "" {
			continue
		}
		u, value := s.unit(where+"|"+p, p), canonical(at(op, "value"))
		u.note(kind, value)
		switch kind {
		case TriggerResources:
			u.cpu, u.memory = amount{gap: gapElse, raw: value}, amount{gap: gapElse, raw: value}
		case TriggerReplicas:
			u.countGap = gapElse
		case TriggerStorage:
			u.storage = amount{gap: gapElse, raw: value}
		}
	}
}

// scope is the closest block of a values file that sets a number of pods.
type scope struct {
	floor, ceil int
	found       bool
	gap, text   string
	targets     []float64
	off         string // the block that `enabled: false` turns off
	used        *bool  // a block with requests has this number of pods
}

var (
	countKeys    = []string{"replicas", "replicaCount", "instances", "minReplicas", "maxReplicas"}
	storageKey   = regexp.MustCompile(`(?i)(^storage$|storageSize$|[a-z]Storage$|^(volume|disk|pvc)Size$)`)
	storageBlock = regexp.MustCompile(`(?i)storage|volume|persistence|pvc`)
	byteSize     = regexp.MustCompile(`^["']?[0-9.]+([KMGTPE]i?|k)["']?$`)
)

// counts reads the number of pods that a block sets for itself.
func (sc *scope) counts(m map[string]any) bool {
	own := map[string]string{}
	take := func(m map[string]any) {
		for _, k := range countKeys {
			if s := scalar(m[k]); s != "" {
				own[k] = s
			}
		}
	}
	take(m)
	for _, k := range []string{"autoscaling", "hpa"} {
		if auto := object(m[k]); auto != nil && scalar(auto["enabled"]) != "false" {
			take(auto)
			sc.targets = targets(auto)
		}
	}
	if len(own) == 0 {
		return false
	}
	sc.floor, sc.ceil, sc.found, sc.gap, sc.used = 0, 0, true, "", new(bool)
	sc.text = "replicas " + canonical(anyMap(own)) + fmt.Sprint(sc.targets)
	low := -1
	for k, s := range own {
		n, err := strconv.Atoi(s)
		if err != nil {
			sc.gap = gapHelm
			continue
		}
		sc.ceil = max(sc.ceil, n)
		if k == "minReplicas" || low < 0 && k != "maxReplicas" {
			low = n
		}
	}
	sc.floor = max(low, 0)
	return true
}

func anyMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (sc scope) apply(u *unit) {
	switch {
	case sc.off != "":
		u.pods(0)
		u.note(TriggerReplicas, "off", sc.off)
	case sc.found:
		u.floor, u.ceil, u.countGap, u.targets = sc.floor, sc.ceil, sc.gap, sc.targets
	}
	u.note(TriggerReplicas, sc.text)
}

// walk finds the capacity keys of a values file or of a kind that this package
// does not know. The closest block around a request sets its number of pods.
func (s *side) walk(where string, v any, sc scope, parents []string) {
	label := strings.Join(parents, ".")
	id := func(suffix string) string { return "values|" + where + "|" + label + suffix }
	switch v := v.(type) {
	case []any:
		for i, e := range v {
			name := scalar(object(e)["name"])
			if name == "" {
				name = strconv.Itoa(i)
			}
			s.walk(where, e, sc, append(slices.Clone(parents), name))
		}
	case string:
		if strings.Contains(v, "\n") && len(capacityLines(v)) > 0 {
			s.read(where+"|"+label, v, false)
		}
	case map[string]any:
		own := sc.counts(v)
		if scalar(v["enabled"]) == "false" && sc.off == "" {
			sc.off = label
		}
		res := map[string]any{}
		for _, k := range []string{"requests", "limits"} {
			if m := object(v[k]); m["cpu"] != nil || m["memory"] != nil {
				res[k] = m
			}
			if size := scalar(at(v, k, "storage")); size != "" && k == "requests" {
				u := s.unit(id(".storage"), label)
				sc.apply(u)
				u.size("storage", size, "")
			}
		}
		if len(res) > 0 {
			u := s.unit(id(""), label)
			u.resources("", res, true)
			if !sc.found && sc.off == "" {
				u.countGap = gapElse
			}
			sc.apply(u)
			if sc.used != nil {
				*sc.used = true
			}
		}
		class := scalar(v["storageClassName"])
		if class == "" {
			class = scalar(v["storageClass"])
		}
		sized := false
		for _, k := range slices.Sorted(maps.Keys(v)) {
			value := scalar(v[k])
			inBlock := k == "size" && len(parents) > 0 && storageBlock.MatchString(parents[len(parents)-1])
			if (storageKey.MatchString(k) || inBlock) && (byteSize.MatchString(value) || templated(value)) {
				u := s.unit(id("."+k), strings.TrimPrefix(label+"."+k, "."))
				sc.apply(u)
				u.size(k, value, class)
				sized = true
			}
		}
		if class != "" && !sized {
			u := s.unit(id(".storageClass"), label)
			u.note(TriggerStorage, "class", class)
			u.storage.gap, u.storage.raw = gapElse, class
		}
		for _, k := range []string{"priorityClassName", "priorityClass"} {
			if p := scalar(v[k]); p != "" {
				s.unit(id("."+k), label).note(TriggerPriority, k, p)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(v)) {
			s.walk(where, v[k], sc, append(slices.Clone(parents), k))
		}
		if own && !*sc.used {
			u := s.unit(id(".replicas"), label)
			u.cpu.gap, u.memory.gap = gapElse, gapElse
			sc.apply(u)
		}
	}
}

// capacityKeys are the keys that always ask for capacity, with their trigger.
var capacityKeys = map[string]string{
	"cpu": TriggerResources, "memory": TriggerResources,
	"replicas": TriggerReplicas, "replicaCount": TriggerReplicas, "instances": TriggerReplicas, "parallelism": TriggerReplicas,
	"minReplicas": TriggerReplicas, "maxReplicas": TriggerReplicas, "averageUtilization": TriggerReplicas, "averageValue": TriggerReplicas,
	"targetCPUUtilizationPercentage": TriggerReplicas,
	"storage":                        TriggerStorage, "storageSize": TriggerStorage, "storageClassName": TriggerStorage, "storageClass": TriggerStorage,
	"priorityClassName": TriggerPriority,
}

var (
	capacityLine = regexp.MustCompile(`^\s*(?:-\s+)?["']?([A-Za-z]+)["']?\s*:\s*([^\s\[{&#].*|\{\{.*)$`)
	flowLine     = regexp.MustCompile(`\b(requests|limits)["']?\s*:\s*\{.*\b(cpu|memory|storage)["']?\s*:`)
	outputLine   = regexp.MustCompile(`\{\{[^}]*\b(resources|replicas|storage\w*|priorityClass\w*)\b`)
)

// capacityLines are the lines of a text that ask for capacity. They are the
// second look at a text, for what its structure does not show.
func capacityLines(text string) []string {
	var out []string
	for line := range strings.Lines(text) {
		line, _, _ = strings.Cut(line, " #")
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		if m := capacityLine.FindStringSubmatch(line); m != nil && capacityKeys[m[1]] != "" {
			value := strings.TrimSpace(m[2])
			_, size := quantity(value)
			named := capacityKeys[m[1]] == TriggerPriority || strings.HasPrefix(m[1], "storageClass")
			if size || named || templated(value) {
				out = append(out, line)
				continue
			}
		}
		if flowLine.MatchString(line) || outputLine.MatchString(line) {
			out = append(out, line)
		}
	}
	slices.Sort(out)
	return out
}

// lineKinds are the triggers of the lines that only one side has.
func lineKinds(before, after []string) []string {
	var kinds []string
	count := map[string]int{}
	for _, l := range before {
		count[l]++
	}
	for _, l := range after {
		count[l]--
	}
	for l, n := range count {
		if n == 0 {
			continue
		}
		kind := TriggerResources
		if m := capacityLine.FindStringSubmatch(l); m != nil && capacityKeys[m[1]] != "" {
			kind = capacityKeys[m[1]]
		}
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	return slices.Compact(kinds)
}

var (
	quantityRE = regexp.MustCompile(`^([0-9]+(?:\.[0-9]*)?|\.[0-9]+)([eE][+-]?[0-9]+)?(m|k|[MGTPE]|[KMGTPE]i)?$`)
	unitSizes  = map[string]float64{
		"": 1, "m": 1e-3, "k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15, "E": 1e18,
		"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40, "Pi": 1 << 50, "Ei": 1 << 60,
	}
)

// quantity parses a Kubernetes quantity.
func quantity(s string) (float64, bool) {
	m := quantityRE.FindStringSubmatch(strings.Trim(strings.TrimSpace(s), `"'`))
	if m == nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(m[1]+m[2], 64)
	return v * unitSizes[m[3]], err == nil
}
