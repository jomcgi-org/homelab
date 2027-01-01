// Package pressure classifies cluster capacity for admission of new work.
// The Prometheus rules in rules/home-cluster/cluster-pressure.yml use the same
// defaults. Only activities read providers. Workflows use recorded snapshots.
package pressure

import "context"

type Level string

const (
	LevelNormal       Level = "normal"
	LevelShedElastic  Level = "shed_elastic"
	LevelShedDelivery Level = "shed_delivery"
)

func (l Level) Valid() bool {
	return l == LevelNormal || l == LevelShedElastic || l == LevelShedDelivery
}

func (l Level) Severity() int {
	switch l {
	case LevelShedDelivery:
		return 2
	case LevelShedElastic:
		return 1
	default:
		return 0
	}
}

func (l Level) ShedsElastic() bool  { return l.Severity() >= 1 }
func (l Level) ShedsDelivery() bool { return l == LevelShedDelivery }

// Thresholds are fractions. A nil Input.Thresholds selects the cluster defaults.
type Thresholds struct {
	RAM, SevereRAM     float64
	Quota, SevereQuota float64
}

func defaultThresholds() Thresholds {
	return Thresholds{RAM: .85, SevereRAM: .92, Quota: .80, SevereQuota: .90}
}

type NodeSample struct {
	Node         string
	RAMRatio     float64 // Five-minute average working set divided by capacity.
	DiskPressure bool
}

type BucketSample struct {
	Bucket     string
	QuotaRatio float64 // Max of bytes and objects over their positive quotas.
}

type Input struct {
	Nodes      []NodeSample
	Buckets    []BucketSample
	Thresholds *Thresholds
}

// Snapshot stays small enough for Temporal history regardless of cluster size.
// Degraded means at least one source was unavailable. Known pressure still applies.
type Snapshot struct {
	Level    Level `json:"level"`
	Degraded bool  `json:"degraded,omitempty"`
}

type Provider interface {
	Read(context.Context) (Snapshot, error)
}

// Evaluate counts distinct nodes above the RAM threshold. All comparisons are
// strict. Recovery uses the same thresholds and needs no previous snapshot.
func Evaluate(in Input) Snapshot {
	t := defaultThresholds()
	if in.Thresholds != nil {
		t = *in.Thresholds
	}
	level := LevelNormal
	hot := make(map[string]bool)
	for _, n := range in.Nodes {
		if n.RAMRatio > t.RAM {
			hot[n.Node] = true
			level = LevelShedElastic
		}
		if n.DiskPressure || n.RAMRatio > t.SevereRAM || len(hot) >= 2 {
			return Snapshot{Level: LevelShedDelivery}
		}
	}
	for _, b := range in.Buckets {
		if b.QuotaRatio > t.SevereQuota {
			return Snapshot{Level: LevelShedDelivery}
		}
		if b.QuotaRatio > t.Quota {
			level = LevelShedElastic
		}
	}
	return Snapshot{Level: level}
}
