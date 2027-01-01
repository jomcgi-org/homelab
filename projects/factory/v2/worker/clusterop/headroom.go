package clusterop

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
)

// Limits of a review. They are the thresholds of the cluster pressure rules,
// plus one for the disks: near 80% the kubelet stops taking pods on a node. Each
// comparison is strict.
const (
	MaxMemoryRatio = 0.85
	MaxDiskRatio   = 0.80
	MaxQuotaRatio  = 0.80

	// headroomWindow covers a working day of the cluster with its nightly Jobs.
	headroomWindow = "24h"
)

// tiers are the PriorityClasses that give way, by their tier. The cluster sheds
// the highest number first (projects/home-cluster/platform/priority).
var tiers = map[string]int{"workload-standard": 3, "factory-delivery": 4, "factory-elastic": 5}

// Node is the headroom of one node. Memory and disk are in bytes and CPU in cores.
type Node struct {
	Name                       string
	CPU, Memory                float64 // allocatable
	RequestedCPU, RequestedMem float64
	Capacity, P95Memory        float64
	Disk                       float64 // the p95 of the used part of the root disk
	DiskSize                   float64 // without the blocks that only root can use; zero without complete data
	DiskPressure               bool
	Cordoned                   bool
}

func (n Node) memoryRatio() float64 {
	if n.Capacity <= 0 {
		return 0
	}
	return n.P95Memory / n.Capacity
}

// Bucket is a Garage bucket with a quota. Ratio is its p95.
type Bucket struct {
	Name  string
	Ratio float64
}

// The kinds of evidence. Each growth needs the nodes. Storage also needs the
// disks, and a Garage quota the buckets.
const (
	EvidenceNodes   = "nodes"
	EvidenceDisks   = "disks"
	EvidenceBuckets = "buckets"
	EvidenceChoices = "choices" // only the text of the choices needs it
)

// Gap is evidence that Prometheus did not give. Its text names no node.
type Gap struct{ Kind, Text string }

// Pressure is the level of the cluster, and what causes it now.
type Pressure struct {
	Level   int // cluster_pressure_level
	Sources []Constraint
	Candidates
}

// Headroom is the capacity of the cluster. Nodes has only the nodes with
// complete data, so a missing value never counts as free room.
type Headroom struct {
	Pressure
	Nodes   []Node
	Buckets []Bucket
	Missing []Gap
}

const (
	lowTiers    = `priority_class=~"workload-standard|factory-delivery|factory-elastic"`
	podsByOwner = `max by (namespace, pod, node, created_by_kind, created_by_name, priority_class) (kube_pod_info{` + lowTiers + `})`
	byOwner     = `sum by (namespace, node, created_by_kind, created_by_name, priority_class`
)

// The queries of a review. Prometheus does not scrape node_exporter, so the disk
// of a node is the recording rule of NodeDiskFilling (nodes.yml).
const (
	queryNodes       = `max by (node) (kube_node_info)`
	queryAllocatable = `max by (node, resource) (kube_node_status_allocatable{resource=~"cpu|memory"})`
	queryRequested   = `sum by (node, resource) (kube_pod_container_resource_requests{resource=~"cpu|memory"} and on (namespace, pod) (kube_pod_status_phase{phase=~"Pending|Running"} == 1))`
	queryCapacity    = `max by (node) (machine_memory_bytes{job="kubelet-cadvisor"})`
	queryP95Memory   = `max by (node) (quantile_over_time(0.95, node_memory_working_set_bytes{job="kubelet-resource"}[` + headroomWindow + `]))`
	queryDisk        = `max by (node) (quantile_over_time(0.95, node:root_filesystem_usage:ratio[` + headroomWindow + `]))`
	queryDiskSize    = `max by (node) (container_fs_limit_bytes{job="kubelet-cadvisor",id="/",device=~"/dev/(mapper/|nvme|sd).+"} > 20e9) * 0.95`
	queryCordoned    = `max by (node) (kube_node_spec_unschedulable)`
	queryDiskPress   = `max by (node) (kube_node_status_condition{condition="DiskPressure",status="true"})`
	queryBuckets     = `max by (bucket) (quantile_over_time(0.95, cluster_pressure_bucket_quota_ratio[` + headroomWindow + `])) and on (bucket) cluster_pressure_bucket_quota_ratio`
	queryLevel       = `cluster_pressure_level`
	queryRAMNow      = `cluster_pressure_node_ram_ratio > 0.85`
	queryBucketsNow  = `cluster_pressure_bucket_quota_ratio > 0.80`
	queryTierMemory  = byOwner + `) (` + podsByOwner + ` * on (namespace, pod) group_left () max by (namespace, pod) (pod_memory_working_set_bytes))`
	queryTierRequest = byOwner + `, resource) (` + podsByOwner + ` * on (namespace, pod) group_right (node, created_by_kind, created_by_name, priority_class) sum by (namespace, pod, resource) (kube_pod_container_resource_requests{resource=~"cpu|memory"} and on (namespace, pod) (kube_pod_status_phase{phase="Running"} == 1)))`
	queryVolumes     = `max by (namespace, persistentvolumeclaim, node) (max by (namespace, persistentvolumeclaim) (kube_persistentvolumeclaim_resource_requests_storage_bytes) * on (namespace, persistentvolumeclaim) group_right () max by (namespace, persistentvolumeclaim, pod) (kube_pod_spec_volumes_persistentvolumeclaims_info) * on (namespace, pod) group_left (node) max by (namespace, pod, node) (kube_pod_info{node!=""}))`
)

// ReadHeadroom reads the capacity of the cluster. Missing has the evidence that
// did not come, for one node or for all of them.
func ReadHeadroom(ctx context.Context, q Querier) Headroom {
	r := &reader{q: q}
	var h Headroom
	gap := func(kind, format string, args ...any) {
		h.Missing = append(h.Missing, Gap{kind, fmt.Sprintf(format, args...)})
	}
	nodes := map[string]*Node{}
	for _, s := range r.must(ctx, "nodes", queryNodes) {
		if name := s.Labels["node"]; name != "" {
			nodes[name] = &Node{Name: name}
		}
	}
	if len(nodes) == 0 {
		gap(EvidenceNodes, "the nodes")
	}
	incomplete := map[string]map[string]bool{EvidenceNodes: {}, EvidenceDisks: {}}
	// each reads one value of each node. A series of a node that is gone stays for
	// a while, and nobody needs it.
	each := func(kind, name, query, resource string, set func(*Node, float64)) {
		have := map[string]bool{}
		for _, s := range r.read(ctx, name, query) {
			if n := nodes[s.Labels["node"]]; n != nil && (resource == "" || s.Labels["resource"] == resource) {
				set(n, s.Value)
				have[n.Name] = true
			}
		}
		if missing := len(nodes) - len(have); missing > 0 {
			gap(kind, "%s of %d of %d nodes", name, missing, len(nodes))
			for n := range nodes {
				if !have[n] {
					incomplete[kind][n] = true
				}
			}
		}
	}
	each(EvidenceNodes, "the allocatable CPU", queryAllocatable, "cpu", func(n *Node, v float64) { n.CPU = v })
	each(EvidenceNodes, "the allocatable memory", queryAllocatable, "memory", func(n *Node, v float64) { n.Memory = v })
	each(EvidenceNodes, "the CPU requests", queryRequested, "cpu", func(n *Node, v float64) { n.RequestedCPU = v })
	each(EvidenceNodes, "the memory requests", queryRequested, "memory", func(n *Node, v float64) { n.RequestedMem = v })
	each(EvidenceNodes, "the memory size", queryCapacity, "", func(n *Node, v float64) { n.Capacity = v })
	each(EvidenceNodes, "the p95 memory", queryP95Memory, "", func(n *Node, v float64) { n.P95Memory = v })
	each(EvidenceNodes, "the schedulable state", queryCordoned, "", func(n *Node, v float64) { n.Cordoned = v > 0 })
	each(EvidenceDisks, "the DiskPressure state", queryDiskPress, "", func(n *Node, v float64) { n.DiskPressure = v > 0 })
	each(EvidenceDisks, "the p95 disk use", queryDisk, "", func(n *Node, v float64) { n.Disk = v })
	each(EvidenceDisks, "the disk size", queryDiskSize, "", func(n *Node, v float64) { n.DiskSize = v })
	for _, n := range nodes {
		if incomplete[EvidenceDisks][n.Name] {
			n.DiskSize = 0
		}
		if !incomplete[EvidenceNodes][n.Name] && n.Capacity > 0 {
			h.Nodes = append(h.Nodes, *n)
		}
	}
	slices.SortFunc(h.Nodes, func(a, b Node) int { return cmp.Compare(a.Name, b.Name) })

	for _, s := range r.must(ctx, "buckets", queryBuckets) {
		h.Buckets = append(h.Buckets, Bucket{Name: s.Labels["bucket"], Ratio: s.Value})
	}
	if len(h.Buckets) == 0 {
		gap(EvidenceBuckets, "the quotas of the Garage buckets")
	}
	slices.SortFunc(h.Buckets, func(a, b Bucket) int {
		return cmp.Or(cmp.Compare(b.Ratio, a.Ratio), cmp.Compare(a.Name, b.Name))
	})
	before := len(r.missing)
	h.Pressure = readPressure(ctx, r)
	for _, name := range r.missing[before:] {
		kind := EvidenceChoices
		if name == levelName {
			kind = EvidenceNodes
		}
		gap(kind, "%s", name)
	}
	return h
}

const levelName = "the cluster pressure level"

// readPressure reads the level of cluster pressure, its causes, and what can
// give way.
func readPressure(ctx context.Context, r *reader) Pressure {
	var p Pressure
	for _, s := range r.must(ctx, levelName, queryLevel) {
		p.Level = max(p.Level, int(s.Value))
	}
	if p.Level > 0 {
		for _, s := range r.read(ctx, "the nodes with DiskPressure", queryDiskPress) {
			if s.Value > 0 {
				p.Sources = append(p.Sources, Constraint{Resource: ResourceDisk, Node: s.Labels["node"]})
			}
		}
		for _, s := range r.read(ctx, "the nodes without free memory", queryRAMNow) {
			p.Sources = append(p.Sources, Constraint{Resource: ResourceMemory, Node: s.Labels["node"]})
		}
		for _, s := range r.read(ctx, "the full buckets", queryBucketsNow) {
			p.Sources = append(p.Sources, Constraint{Resource: ResourceBucket, Bucket: s.Labels["bucket"]})
		}
	}

	found := map[string]*Workload{}
	workload := func(s Sample) *Workload {
		w := Workload{
			Namespace: s.Labels["namespace"],
			Name:      ownerName(s.Labels["created_by_kind"], s.Labels["created_by_name"]),
			Node:      s.Labels["node"],
			Tier:      tiers[s.Labels["priority_class"]],
		}
		key := fmt.Sprintf("%s/%s/%d", w.Node, w.Ref(), w.Tier)
		if found[key] == nil {
			found[key] = &w
		}
		return found[key]
	}
	for _, s := range r.read(ctx, "the memory of the workloads", queryTierMemory) {
		workload(s).Memory += s.Value
	}
	for _, s := range r.read(ctx, "the requests of the workloads", queryTierRequest) {
		if s.Labels["resource"] == "cpu" {
			workload(s).CPU += s.Value
		} else {
			workload(s).MemoryRequest += s.Value
		}
	}
	for _, w := range found {
		if w.Tier > 0 && w.Name != "" {
			p.Workloads = append(p.Workloads, *w)
		}
	}
	slices.SortFunc(p.Workloads, byShedOrder)
	for _, s := range r.read(ctx, "the volume claims", queryVolumes) {
		p.Volumes = append(p.Volumes, Volume{
			Namespace: s.Labels["namespace"], Name: s.Labels["persistentvolumeclaim"], Node: s.Labels["node"], Bytes: s.Value,
		})
	}
	return p
}

var (
	replicaSetHash = regexp.MustCompile(`-[a-z0-9]{6,10}$`)
	cronJobTime    = regexp.MustCompile(`-[0-9]{8,10}$`)
)

// ownerName is the Deployment of a ReplicaSet and the CronJob of a Job.
func ownerName(kind, name string) string {
	switch kind {
	case "ReplicaSet":
		return replicaSetHash.ReplaceAllString(name, "")
	case "Job":
		return cronJobTime.ReplaceAllString(name, "")
	case "", "<none>", "Node":
		return ""
	}
	return name
}
