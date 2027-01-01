package clusterop

import (
	"fmt"
	"strings"
	"testing"
)

func TestAssess(t *testing.T) {
	deploy := Detect([]File{{Path: "a/d.yaml", After: newDeployment}})
	quota := func(before, after Quota) Change {
		c := Change{Triggers: []Trigger{{Kind: TriggerGarageQuota}}, QuotaBefore: map[string]Quota{"cache": before}, QuotaAfter: map[string]Quota{"cache": after}}
		if after.above(before) {
			c.Grows, c.AddsDisk = true, true
		}
		return c
	}
	claim := func(count int, size float64, existing bool) Change {
		return Change{Grows: true, AddsDisk: true, Triggers: []Trigger{{Kind: TriggerStorage}}, Claims: []Claim{{Count: count, Bytes: size, Existing: existing}}}
	}
	disks := func(a, b float64) func(*Headroom) {
		return func(h *Headroom) { h.Nodes[0].Disk, h.Nodes[1].Disk = a, b }
	}
	fullBucket := func(h *Headroom) { h.Buckets[0].Ratio = .9 }
	for _, tc := range []struct {
		name   string
		change Change
		with   func(*Headroom)
		ratio  float64
		reason string // empty: the cluster has room
		first  string // the recommended choice
	}{
		{name: "room", change: deploy, ratio: .5},
		{name: "memory after the merge", change: deploy, ratio: .82, reason: "86% of its memory", first: "`factory/pilot` (Tier 5"},
		{name: "no growth on a full cluster", change: Change{Triggers: deploy.Triggers}, ratio: .99, with: func(h *Headroom) { h.Level = 2 }},
		{name: "pressure", change: deploy, ratio: .5, with: func(h *Headroom) { h.Level = 1 }, reason: "pressure level is 1", first: "`factory/pilot` (Tier 5"},
		{name: "pressure of a bucket", change: deploy, ratio: .5, with: func(h *Headroom) {
			h.Level, h.Sources = 1, []Constraint{{Resource: ResourceBucket, Bucket: "cache"}}
		}, reason: "pressure level is 1", first: "old objects of the Garage bucket `cache`"},
		{name: "a disk at the limit", change: deploy, ratio: .5, with: disks(.8, .5)},
		{name: "a full disk", change: deploy, ratio: .5, with: disks(.81, .5), reason: "disk would be at 81%", first: "logs and caches"},
		{name: "DiskPressure", change: deploy, ratio: .5, with: func(h *Headroom) { h.Nodes[0].DiskPressure = true }, reason: "DiskPressure", first: "logs and caches"},

		// A volume that grows is on a node already. A new one goes to the emptiest.
		{name: "a new volume with room", change: claim(1, 290*gib, false), ratio: .5, with: disks(.79, .5)},
		{name: "a new volume without room", change: claim(1, 310*gib, false), ratio: .5, with: disks(.6, .5), reason: "disk would be at 81%", first: "logs and caches"},
		{name: "two new volumes", change: claim(2, 200*gib, false), ratio: .5, with: disks(.5, .5)},
		{name: "a volume that grows", change: claim(1, 30*gib, true), ratio: .5, with: disks(.78, .1), reason: "disk would be at 81%", first: "logs and caches"},

		// More room for a full bucket is the repair.
		{name: "a higher quota of a full bucket", change: quota(Quota{Bytes: 80 * gib}, Quota{Bytes: 120 * gib}), ratio: .5, with: fullBucket},
		{name: "a higher quota under pressure", change: quota(Quota{Bytes: 80 * gib}, Quota{Bytes: 120 * gib}), ratio: .5, with: func(h *Headroom) { fullBucket(h); h.Level = 1 }},
		{name: "no quota for a full bucket", change: quota(Quota{Bytes: 80 * gib}, Quota{}), ratio: .5, with: fullBucket},
		{name: "a lower quota", change: quota(Quota{Bytes: 80 * gib}, Quota{Bytes: 40 * gib}), ratio: .5, reason: "`cache` at 100%", first: "`cache`"},
		{name: "a lower quota with room", change: quota(Quota{Bytes: 80 * gib}, Quota{Bytes: 60 * gib}), ratio: .5},
		{name: "more for another bucket", change: quota(Quota{Bytes: gib}, Quota{Bytes: 2 * gib}), ratio: .5, with: func(h *Headroom) { h.Buckets[1].Ratio = .9 }, reason: "`logs` is at 90%", first: "`logs`"},

		{name: "no node has the CPU", change: Change{Grows: true, Added: []Pods{{Count: 1, CPU: 13}}}, ratio: .5, reason: "would stay Pending", first: "`factory/pilot` (Tier 5"},
		{name: "each node", change: Change{Grows: true, Added: []Pods{{Count: 1, CPU: 1, Memory: 2 * gib, EveryNode: true}}}, ratio: .84, reason: "86% of its memory", first: "(Tier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := ReadHeadroom(t.Context(), cluster(tc.ratio, 0))
			if tc.with != nil {
				tc.with(&h)
			}
			got := Assess(tc.change, h)
			if got.Tight != (tc.reason != "") || !strings.Contains(strings.Join(got.Reasons, " "), tc.reason) || len(got.Unknown) != 0 {
				t.Errorf("got %+v, want %q", got, tc.reason)
			}
			if got.Tight && (len(got.Options) < 2 || len(got.Options) > 4 || !strings.Contains(got.Options[0], tc.first) || !strings.HasSuffix(got.Options[0], recommended)) {
				t.Errorf("got options %q", got.Options)
			}
		})
	}
}

// An answer with a hole in it never says that there is room.
func TestAssessUnknown(t *testing.T) {
	h := ReadHeadroom(t.Context(), cluster(.5, 0))
	if got := Assess(Change{Grows: true, Unknown: []string{"The number of pods is not known."}}, h); got.Tight || len(got.Unknown) != 1 {
		t.Errorf("got %+v", got)
	}
	h.Missing = []Gap{{EvidenceNodes, "the nodes"}, {EvidenceBuckets, "the buckets"}, {EvidenceChoices, "the workloads"}}
	got := Assess(Change{Grows: true}, h)
	if len(got.Unknown) != 1 || !strings.Contains(got.Unknown[0], "the nodes") || len(got.Notes) != 2 {
		t.Errorf("got %+v", got)
	}
	if got := Assess(Change{}, h); len(got.Unknown) != 0 {
		t.Errorf("without growth: got %+v", got)
	}
}

func TestAssessHidesSecurityWorkloads(t *testing.T) {
	h := ReadHeadroom(t.Context(), cluster(.5, 1))
	h.Workloads = []Workload{{Namespace: "factory-intsec", Name: "scan", Tier: 5, CPU: 1, Memory: gib}, {Namespace: "apps", Name: "web", Tier: 3, CPU: 1, Memory: gib}}
	h.Volumes = []Volume{{Namespace: "factory-intsec", Name: "scans", Bytes: 9 * gib}, {Namespace: "apps", Name: "photos", Bytes: gib}}
	for resource, want := range map[string]string{ResourceMemory: "apps/web", ResourceDisk: "apps/photos"} {
		h.Sources = []Constraint{{Resource: resource}}
		if got := strings.Join(Assess(Change{Grows: true}, h).Options, "\n"); strings.Contains(got, "intsec") || !strings.Contains(got, want) {
			t.Errorf("%s: got %s", resource, got)
		}
	}
}

func TestPlaceBoundsTheReplicas(t *testing.T) {
	after, unplaced := place(ReadHeadroom(t.Context(), cluster(.5, 0)).Nodes, []Pods{{Count: 1 << 40, Memory: 1}})
	if len(after) != 2 || len(unplaced) != 0 {
		t.Errorf("got %v, %v", after, unplaced)
	}
}

func TestTradeOffForMemory(t *testing.T) {
	w := func(name, node string, tier int, cpu, memory float64) Workload {
		return Workload{Namespace: "f", Name: name, Node: node, Tier: tier, CPU: cpu, MemoryRequest: memory / 2, Memory: memory}
	}
	workloads := []Workload{w("a", "n1", 5, 1, 2*gib), w("b", "n1", 5, 1, gib), w("c", "n1", 4, 1, 4*gib), w("d", "n1", 3, 1, 8*gib), w("z", "n2", 5, 9, 90*gib)}
	memory := func(node string, v float64) Constraint {
		return Constraint{Resource: ResourceMemory, Node: node, Memory: v}
	}
	for _, tc := range []struct {
		name       string
		with       []Workload
		c          Constraint
		first, not string
		count      int
	}{
		{"one is enough", workloads, memory("n1", gib), "`f/a` (Tier 5", "f/b", 4},
		{"the lowest tiers first", workloads, memory("n1", 5*gib), "`f/c` (Tier 4", "f/d", 4},
		{"not enough", workloads, memory("n1", 100*gib), "only a part", "f/d", 4},
		{"free requests", workloads, Constraint{Resource: ResourceMemory, Node: "n1", Memory: gib, Requests: true}, "`f/a` (Tier 5", "f/b", 4},
		{"no need is known", workloads, memory("n1", 0), "`f/a` (Tier 5", "f/b", 4},
		{"no single node", workloads, memory("", gib), "`f/z` (Tier 5", "f/a", 4},
		{"CPU", []Workload{w("m", "n1", 5, 0, gib), w("n", "n1", 4, 2, 0)}, Constraint{Resource: ResourceMemory, Node: "n1", CPU: 1}, "`f/n` (Tier 4", "f/m", 3},
		// A workload of another node does not help, and the text says so.
		{"no candidate on the node", workloads, memory("n3", gib), "no workload of Tier 3 to 5 on the full node", "f/", 2},
		{"no candidate", nil, memory("", gib), "no workload of Tier 3 to 5", "f/", 2},
	} {
		got := TradeOff(Candidates{Workloads: tc.with}, []Constraint{tc.c}, "keep")
		if len(got) != tc.count || !strings.Contains(got[0], tc.first) || strings.Contains(got[0], tc.not) || !strings.HasSuffix(got[0], recommended) || got[len(got)-1] != "keep" {
			t.Errorf("%s: got %q", tc.name, got)
		}
		if tc.c.Node == "n1" && strings.Contains(fmt.Sprint(got), "f/z") {
			t.Errorf("%s: names a workload of another node: %q", tc.name, got)
		}
	}
}

// Fewer pods free no disk and no bucket.
func TestTradeOffForStorage(t *testing.T) {
	from := Candidates{
		Workloads: []Workload{{Namespace: "f", Name: "a", Node: "n1", Tier: 5, Memory: gib}},
		Volumes:   []Volume{{"apps", "photos", "n1", 40 * gib}, {"apps", "notes", "n1", gib}, {"apps", "mail", "n2", 90 * gib}},
	}
	for _, tc := range []struct {
		c         Constraint
		want, not string
	}{
		{Constraint{Resource: ResourceDisk, Node: "n1"}, "`apps/photos` (40.0 GiB)", "mail"},
		{Constraint{Resource: ResourceDisk, Node: "n3"}, "no volume claim there", "apps/"},
		{Constraint{Resource: ResourceBucket, Bucket: "cache"}, "lifecycle rule", "apps/"},
	} {
		got := strings.Join(TradeOff(from, []Constraint{tc.c}, "keep"), "\n")
		if !strings.Contains(got, tc.want) || strings.Contains(got, tc.not) || strings.Contains(got, "f/a") || !strings.Contains(got, recommended) {
			t.Errorf("%+v: got %s", tc.c, got)
		}
	}
	// Each full resource has its first choice before any second one.
	got := TradeOff(from, []Constraint{{Resource: ResourceMemory, Node: "n1"}, {Resource: ResourceBucket, Bucket: "cache"}}, "keep")
	if len(got) != 4 || !strings.Contains(got[0], "f/a") || !strings.Contains(got[1], "`cache`") {
		t.Errorf("got %q", got)
	}
}
