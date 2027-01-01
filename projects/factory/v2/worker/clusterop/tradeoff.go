package clusterop

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

const (
	recommended = " (Recommended)"
	// maxChoiceWorkloads is the number of workloads that one choice names.
	maxChoiceWorkloads = 3
	maxChoices         = 4
)

// The resources that can bind.
const (
	ResourceMemory = "memory" // memory and CPU of a node
	ResourceDisk   = "disk"
	ResourceBucket = "bucket"
)

// Constraint is a resource that is full, and the node or the bucket that has it.
type Constraint struct {
	Resource string
	Node     string // empty: no single node
	Bucket   string
	// CPU and Memory are the need on the node. Zero is a need that is not known.
	CPU, Memory float64
	// Requests says that the need is free requests, and not memory in use.
	Requests bool
}

// Workload is the part of a workload of Tier 3, 4 or 5 on one node.
type Workload struct {
	Namespace, Name, Node string
	Tier                  int
	CPU, MemoryRequest    float64 // requested
	Memory                float64 // the working set now
}

// Ref names a workload for a person.
func (w Workload) Ref() string { return w.Namespace + "/" + w.Name }

// Volume is a volume claim that a pod uses.
type Volume struct {
	Namespace, Name, Node string
	Bytes                 float64
}

// Ref names a claim for a person.
func (v Volume) Ref() string { return v.Namespace + "/" + v.Name }

// publicNamespace says if a public page may name what runs there. The names of
// the security namespaces stay in the tracker.
func publicNamespace(namespace string) bool { return !strings.Contains(namespace, "intsec") }

// size is the footprint of a workload for a person.
func (w Workload) size() string {
	return fmt.Sprintf("`%s` (Tier %d, %s memory, %s CPU)", w.Ref(), w.Tier, bytesText(w.Memory), coresText(w.CPU))
}

// on gives the workloads of one node, the lowest tier first. Without a node, it
// adds up the parts of each workload.
func on(workloads []Workload, node string) []Workload {
	var out []Workload
	for _, w := range workloads {
		if node != "" && w.Node != node {
			continue
		}
		i := slices.IndexFunc(out, func(o Workload) bool { return o.Ref() == w.Ref() && o.Tier == w.Tier })
		if i < 0 {
			out = append(out, w)
			continue
		}
		out[i].CPU += w.CPU
		out[i].Memory += w.Memory
		out[i].MemoryRequest += w.MemoryRequest
	}
	slices.SortFunc(out, byShedOrder)
	return out
}

// byShedOrder puts the lowest tier first, and then the largest workload.
func byShedOrder(a, b Workload) int {
	return cmp.Or(cmp.Compare(b.Tier, a.Tier), cmp.Compare(b.Memory, a.Memory), cmp.Compare(b.CPU, a.CPU), cmp.Compare(a.Ref(), b.Ref()), cmp.Compare(a.Node, b.Node))
}

// yield picks the workloads that free the need of a constraint, the lowest tier
// first. It stops at the first ones that are enough.
func yield(workloads []Workload, c Constraint) (picked []Workload, enough bool) {
	memory, cpu := c.Memory, c.CPU
	for _, w := range workloads {
		if len(picked) > 0 && memory <= 0 && cpu <= 0 || len(picked) == maxChoiceWorkloads {
			break
		}
		frees := w.Memory
		if c.Requests {
			frees = w.MemoryRequest
		}
		if frees <= 0 && w.CPU <= 0 || memory > 0 && cpu <= 0 && frees <= 0 || cpu > 0 && memory <= 0 && w.CPU <= 0 {
			continue
		}
		picked = append(picked, w)
		memory -= frees
		cpu -= w.CPU
	}
	return picked, len(picked) > 0 && memory <= 0 && cpu <= 0
}

func list(workloads []Workload) string {
	names := make([]string, len(workloads))
	for i, w := range workloads {
		names[i] = w.size()
	}
	return strings.Join(names, ", ")
}

// Candidates are what can give way.
type Candidates struct {
	Workloads []Workload
	Volumes   []Volume
}

// public leaves out what a public page may not name.
func (c Candidates) public() Candidates {
	return Candidates{
		Workloads: slices.DeleteFunc(slices.Clone(c.Workloads), func(w Workload) bool { return !publicNamespace(w.Namespace) }),
		Volumes:   slices.DeleteFunc(slices.Clone(c.Volumes), func(v Volume) bool { return !publicNamespace(v.Namespace) }),
	}
}

// TradeOff gives two to four choices, the recommended one first. Each choice
// frees the resource that binds: a workload of the same node for its memory and
// CPU, a volume or old data of the node for its disk, and old objects for a
// bucket. Its text names no node. keep is the choice that drops nothing.
func TradeOff(from Candidates, constraints []Constraint, keep string) []string {
	var first, more []string
	for _, c := range constraints {
		var choices []string
		switch c.Resource {
		case ResourceDisk:
			choices = diskChoices(from.Volumes, c)
		case ResourceBucket:
			choices = []string{
				fmt.Sprintf("Delete old objects of the Garage bucket `%s` with a lifecycle rule or a shorter retention period.", c.Bucket),
				fmt.Sprintf("Raise the quota of the Garage bucket `%s`. Its storage node must have the free disk.", c.Bucket),
			}
		default:
			choices = nodeChoices(from.Workloads, c)
		}
		first = append(first, choices[0])
		more = append(more, choices[1:]...)
	}
	var out []string
	for _, choice := range append(first, more...) {
		if len(out) < maxChoices-1 && !slices.Contains(out, choice) {
			out = append(out, choice)
		}
	}
	if len(out) == 0 {
		out = nodeChoices(from.Workloads, Constraint{})
	}
	out = append(out[:min(len(out), maxChoices-1)], keep)
	out[0] += recommended
	return out
}

func nodeChoices(workloads []Workload, c Constraint) []string {
	here, place := on(workloads, c.Node), ""
	if c.Node != "" {
		place = " on the full node"
	}
	picked, enough := yield(here, c)
	if len(picked) == 0 {
		return []string{fmt.Sprintf("Add node capacity first. The metrics show no workload of Tier 3 to 5%s that could give way.", place)}
	}
	drop := fmt.Sprintf("Scale to zero %s%s.", list(picked), place)
	if c.Node != "" {
		drop = fmt.Sprintf("Scale to zero %s. The sizes are its part%s.", list(picked), place)
	}
	if !enough {
		drop += " This frees only a part of the need, so the last choice also applies."
	}
	choices := []string{drop}
	if w := picked[0]; w.Memory > 0 {
		choices = append(choices, fmt.Sprintf("Shrink `%s` (Tier %d) to half. This frees about %s memory and %s CPU%s.",
			w.Ref(), w.Tier, bytesText(w.Memory/2), coresText(w.CPU/2), place))
	}
	for _, w := range here {
		if w.Memory > 0 && !slices.Contains(picked, w) {
			choices = append(choices, "Keep the workloads above and scale to zero "+w.size()+".")
			break
		}
	}
	return choices
}

func diskChoices(volumes []Volume, c Constraint) []string {
	clean := "Bound the images, logs and caches on the full node with a shorter retention period."
	var largest Volume
	for _, v := range volumes {
		if (c.Node == "" || v.Node == c.Node) && (v.Bytes > largest.Bytes || v.Bytes == largest.Bytes && v.Ref() < largest.Ref()) {
			largest = v
		}
	}
	if largest.Bytes == 0 {
		return []string{clean + " The metrics show no volume claim there that could give way."}
	}
	return []string{clean, fmt.Sprintf("Shrink the volume `%s` (%s), the largest claim on that node, or move it to another node.", largest.Ref(), bytesText(largest.Bytes))}
}

func bytesText(v float64) string {
	sign := ""
	if v < 0 {
		sign, v = "-", -v
	}
	if v >= 1<<30 {
		return fmt.Sprintf("%s%.1f GiB", sign, v/(1<<30))
	}
	return fmt.Sprintf("%s%.0f MiB", sign, v/(1<<20))
}

func coresText(v float64) string { return fmt.Sprintf("%.2f", v) }
