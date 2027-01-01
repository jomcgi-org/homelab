package clusterop

import (
	"cmp"
	"fmt"
	"math"
	"slices"
)

// Assessment is the answer to one pull request. Its text has no node name,
// because GitHub shows it to the public.
type Assessment struct {
	// Tight says that the cluster has no room for the growth.
	Tight   bool
	Reasons []string
	// Unknown says what the review does not know: a growth, or the state of the
	// cluster. An answer with an entry here never says that there is room.
	Unknown []string
	// Options are the add or drop choices of a tight cluster.
	Options []string
	// Memory is the highest p95 memory ratio of a node after the merge, and zero
	// without data.
	Memory float64
	Notes  []string
}

// maxPlaced bounds the work for a diff with an absurd number of replicas.
const maxPlaced = 1000

// Assess compares the demand of a pull request with the cluster. A pull request
// that asks for nothing more is never tight, also while the cluster is full.
func Assess(c Change, h Headroom) Assessment {
	var a Assessment
	for _, n := range h.Nodes {
		a.Memory = max(a.Memory, n.memoryRatio())
	}
	garage := slices.Contains(c.Kinds(), TriggerGarageQuota)
	lowered := c.loweredBuckets(h.Buckets)
	needs := []string{}
	if c.Grows {
		needs = append(needs, EvidenceNodes)
		if c.AddsDisk {
			needs = append(needs, EvidenceDisks)
		}
	}
	if garage {
		needs = append(needs, EvidenceBuckets)
	}
	a.Unknown = append(a.Unknown, c.Unknown...)
	for _, gap := range h.Missing {
		if slices.Contains(needs, gap.Kind) {
			a.Unknown = append(a.Unknown, "Prometheus has no data for "+gap.Text+".")
		} else {
			a.Notes = append(a.Notes, "No data for "+gap.Text+".")
		}
	}

	var limits []Constraint
	reason := func(by []Constraint, format string, args ...any) {
		a.Reasons = append(a.Reasons, fmt.Sprintf(format, args...))
		limits = append(limits, by...)
	}
	for _, b := range lowered {
		reason([]Constraint{{Resource: ResourceBucket, Bucket: b.Name}},
			"The new quota would put the Garage bucket `%s` at %s. The limit is %s.", b.Name, percent(b.Ratio), percent(MaxQuotaRatio))
	}
	if c.Grows && !c.onlyRelief(h.Buckets) {
		a.nodes(c, h, reason)
		if c.AddsDisk {
			a.disks(c, h, reason)
		}
		if garage {
			for _, b := range h.Buckets {
				if b.Ratio > MaxQuotaRatio && !c.relieves(b) && !slices.ContainsFunc(lowered, func(l Bucket) bool { return l.Name == b.Name }) {
					reason([]Constraint{{Resource: ResourceBucket, Bucket: b.Name}},
						"The Garage bucket `%s` is at %s of its quota at p95. The limit is %s.", b.Name, percent(b.Ratio), percent(MaxQuotaRatio))
				}
			}
		}
		if h.Level >= 1 {
			by := h.Sources
			if len(by) == 0 {
				by = []Constraint{{Resource: ResourceMemory, Node: h.fullest()}}
			}
			reason(by, "The cluster pressure level is %d, so the cluster already sheds load.", h.Level)
		}
	}
	if a.Tight = len(a.Reasons) > 0; a.Tight {
		keep := "Keep all workloads, and make this pull request smaller"
		if c.Memory > 0 {
			keep += fmt.Sprintf(" than its %s memory and %s CPU", bytesText(c.Memory), coresText(max(c.CPU, 0)))
		}
		a.Options = TradeOff(h.Candidates.public(), limits, keep+".")
	}
	return a
}

type reasonFunc func(by []Constraint, format string, args ...any)

// nodes places the new pods, and gives the nodes that are then too full.
func (a *Assessment) nodes(c Change, h Headroom, reason reasonFunc) {
	after, unplaced := place(h.Nodes, c.Added)
	var full []Constraint
	for _, n := range after {
		a.Memory = max(a.Memory, n.memoryRatio())
		if over := n.P95Memory - MaxMemoryRatio*n.Capacity; over > 0 {
			full = append(full, Constraint{Resource: ResourceMemory, Node: n.Name, Memory: over})
		}
	}
	if len(full) > 0 {
		slices.SortStableFunc(full, func(a, b Constraint) int { return cmp.Compare(b.Memory, a.Memory) })
		reason(full, "A node would use %s of its memory at p95. The limit is %s.", percent(a.Memory), percent(MaxMemoryRatio))
	}
	if len(unplaced) == 0 || len(h.Nodes) == 0 {
		return
	}
	var cpu, memory float64
	for _, p := range unplaced {
		cpu, memory = cpu+p.CPU*float64(p.Count), memory+p.Memory*float64(p.Count)
	}
	reason([]Constraint{shortfall(after, unplaced[0])},
		"No node has free requests for %s memory and %s CPU of the new pods, so they would stay Pending.", bytesText(memory), coresText(cpu))
}

// shortfall is the need of one pod on the node that lacks the least for it.
func shortfall(nodes []Node, p Pods) Constraint {
	best, least := Constraint{Resource: ResourceMemory}, math.Inf(1)
	for _, n := range nodes {
		cpu, memory := max(0, n.RequestedCPU+p.CPU-n.CPU), max(0, n.RequestedMem+p.Memory-n.Memory)
		if n.Cordoned || n.CPU <= 0 || n.Memory <= 0 || cpu == 0 && memory == 0 {
			continue
		}
		if part := cpu/n.CPU + memory/n.Memory; part < least {
			best, least = Constraint{Resource: ResourceMemory, Node: n.Name, CPU: cpu, Memory: memory, Requests: true}, part
		}
	}
	return best
}

// disks puts the new volumes on the disks. A new volume goes to the disk with the
// most room. Nobody knows here which node has a volume that grows, so that growth
// counts on the fullest disk.
func (a *Assessment) disks(c Change, h Headroom, reason reasonFunc) {
	var disks []Node
	for _, n := range h.Nodes {
		if n.DiskPressure {
			reason([]Constraint{{Resource: ResourceDisk, Node: n.Name}}, "A node reports DiskPressure.")
		}
		if n.DiskSize > 0 {
			disks = append(disks, n)
		}
	}
	if len(disks) == 0 {
		return
	}
	byUse := func(a, b Node) int { return cmp.Compare(a.Disk, b.Disk) }
	for _, claim := range c.Claims {
		for range min(claim.Count, maxPlaced) {
			slices.SortStableFunc(disks, byUse)
			to := len(disks) - 1
			if !claim.Existing {
				to = max(0, slices.IndexFunc(disks, func(n Node) bool { return !n.Cordoned && !n.DiskPressure }))
			}
			disks[to].Disk += claim.Bytes / disks[to].DiskSize
		}
	}
	if worst := slices.MaxFunc(disks, byUse); worst.Disk > MaxDiskRatio {
		reason([]Constraint{{Resource: ResourceDisk, Node: worst.Name}},
			"The fullest node disk would be at %s at p95 after the merge. The limit is %s.", percent(worst.Disk), percent(MaxDiskRatio))
	}
}

// fullest is the node with the highest p95 memory ratio.
func (h Headroom) fullest() string {
	name, ratio := "", -1.0
	for _, n := range h.Nodes {
		if n.memoryRatio() > ratio {
			name, ratio = n.Name, n.memoryRatio()
		}
	}
	return name
}

// relieves says if the pull request gives a bucket more room.
func (c Change) relieves(b Bucket) bool {
	return c.QuotaAfter != nil && quotaOf(c.QuotaAfter, b.Name).above(quotaOf(c.QuotaBefore, b.Name))
}

// onlyRelief says that all the growth is more room for buckets, and that one of
// them is over the limit. That is the repair, and not the problem.
func (c Change) onlyRelief(buckets []Bucket) bool {
	return len(c.Added) == 0 && len(c.Claims) == 0 && len(c.Unknown) == 0 && !slices.ContainsFunc(c.Triggers, func(t Trigger) bool { return t.Kind != TriggerGarageQuota }) &&
		slices.ContainsFunc(buckets, func(b Bucket) bool { return b.Ratio > MaxQuotaRatio && c.relieves(b) })
}

// loweredBuckets are the buckets that a lower quota puts over the limit.
func (c Change) loweredBuckets(buckets []Bucket) []Bucket {
	var out []Bucket
	for _, b := range buckets {
		if c.QuotaAfter == nil {
			break
		}
		old, now := quotaOf(c.QuotaBefore, b.Name), quotaOf(c.QuotaAfter, b.Name)
		part := 1.0
		for _, q := range [][2]float64{{old.Bytes, now.Bytes}, {old.Objects, now.Objects}} {
			if q[0] > 0 && q[1] > 0 {
				part = max(part, q[0]/q[1])
			}
		}
		if part > 1 && b.Ratio*part > MaxQuotaRatio {
			out = append(out, Bucket{Name: b.Name, Ratio: b.Ratio * part})
		}
	}
	return out
}

// place puts each new pod on the node with the lowest memory ratio that has free
// requests for it, as the scheduler spreads them. A request stands for the use of
// a pod that does not run yet.
func place(nodes []Node, added []Pods) (after []Node, unplaced []Pods) {
	after = slices.Clone(nodes)
	put := func(n *Node, p Pods) {
		n.RequestedCPU += p.CPU
		n.RequestedMem += p.Memory
		n.P95Memory += p.Memory
	}
	fits := func(n Node, p Pods) bool {
		return !n.Cordoned && n.RequestedCPU+p.CPU <= n.CPU && n.RequestedMem+p.Memory <= n.Memory
	}
	for _, p := range added {
		left := 0
		if p.EveryNode {
			for i := range after {
				if fits(after[i], p) {
					put(&after[i], p)
				} else if !after[i].Cordoned {
					left++
				}
			}
		} else {
			for done := range min(p.Count, maxPlaced) {
				best, ratio := -1, math.Inf(1)
				for i, n := range after {
					if fits(n, p) && n.memoryRatio() < ratio {
						best, ratio = i, n.memoryRatio()
					}
				}
				if best < 0 {
					left = p.Count - done
					break
				}
				put(&after[best], p)
			}
		}
		if left > 0 {
			unplaced = append(unplaced, Pods{Count: left, CPU: p.CPU, Memory: p.Memory})
		}
	}
	return after, unplaced
}

func percent(v float64) string { return fmt.Sprintf("%.0f%%", v*100) }
