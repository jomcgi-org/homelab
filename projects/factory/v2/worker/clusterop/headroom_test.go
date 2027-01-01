package clusterop

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// fakeQuerier answers each query with its rows. A query without rows is empty.
type fakeQuerier struct {
	rows  map[string][]Sample
	fails map[string]bool
}

func (f *fakeQuerier) Query(_ context.Context, promql string) ([]Sample, error) {
	if f.fails[promql] {
		return nil, errors.New("down")
	}
	return f.rows[promql], nil
}

func sample(v float64, labels ...string) Sample {
	s := Sample{Labels: map[string]string{}, Value: v}
	for i := 0; i < len(labels); i += 2 {
		s.Labels[labels[i]] = labels[i+1]
	}
	return s
}

// cluster is two nodes with 100 GiB of memory and 1000 GiB of disk each. ratio is
// the p95 memory of both. Node a has the elastic workload, and node b the others.
func cluster(ratio, level float64) *fakeQuerier {
	owner := func(v float64, node, namespace, kind, name, class string, more ...string) Sample {
		return sample(v, append([]string{"node", node, "namespace", namespace, "created_by_kind", kind, "created_by_name", name, "priority_class", class}, more...)...)
	}
	rows := map[string][]Sample{
		queryBuckets: {sample(.5, "bucket", "cache"), sample(.3, "bucket", "logs")},
		queryLevel:   {sample(level)},
		queryTierMemory: {
			owner(8*gib, "b", "apps", "StatefulSet", "web", "workload-standard"),
			owner(4*gib, "a", "factory", "ReplicaSet", "pilot-5d9c7b6f4d", "factory-elastic"),
			owner(6*gib, "b", "factory", "Job", "coder-29000000", "factory-delivery"),
		},
		queryTierRequest: {
			owner(2, "a", "factory", "ReplicaSet", "pilot-5d9c7b6f4d", "factory-elastic", "resource", "cpu"),
			owner(3*gib, "a", "factory", "ReplicaSet", "pilot-5d9c7b6f4d", "factory-elastic", "resource", "memory"),
		},
		queryVolumes: {
			sample(40*gib, "node", "a", "namespace", "apps", "persistentvolumeclaim", "photos"),
			sample(90*gib, "node", "b", "namespace", "apps", "persistentvolumeclaim", "mail"),
		},
	}
	for _, n := range []string{"a", "b"} {
		rows[queryNodes] = append(rows[queryNodes], sample(1, "node", n))
		rows[queryAllocatable] = append(rows[queryAllocatable], sample(16, "node", n, "resource", "cpu"), sample(100*gib, "node", n, "resource", "memory"))
		rows[queryRequested] = append(rows[queryRequested], sample(4, "node", n, "resource", "cpu"), sample(40*gib, "node", n, "resource", "memory"))
		rows[queryCapacity] = append(rows[queryCapacity], sample(100*gib, "node", n))
		rows[queryP95Memory] = append(rows[queryP95Memory], sample(ratio*100*gib, "node", n))
		rows[queryDisk] = append(rows[queryDisk], sample(.5, "node", n))
		rows[queryDiskSize] = append(rows[queryDiskSize], sample(1000*gib, "node", n))
		rows[queryDiskPress] = append(rows[queryDiskPress], sample(0, "node", n))
		rows[queryCordoned] = append(rows[queryCordoned], sample(0, "node", n))
	}
	return &fakeQuerier{rows: rows, fails: map[string]bool{}}
}

func TestReadHeadroom(t *testing.T) {
	q := cluster(.5, 1)
	q.rows[queryCordoned][1].Value = 1
	q.rows[queryDiskPress][0].Value = 1
	// A node that is gone keeps some series for a while.
	q.rows[queryP95Memory] = append(q.rows[queryP95Memory], sample(gib, "node", "gone"))
	h := ReadHeadroom(t.Context(), q)
	want := Node{Name: "a", CPU: 16, Memory: 100 * gib, RequestedCPU: 4, RequestedMem: 40 * gib, Capacity: 100 * gib, P95Memory: 50 * gib, Disk: .5, DiskSize: 1000 * gib, DiskPressure: true}
	if len(h.Nodes) != 2 || h.Nodes[0] != want || !h.Nodes[1].Cordoned || h.Level != 1 || len(h.Missing) != 0 || h.Buckets[0] != (Bucket{"cache", .5}) {
		t.Errorf("got %+v", h)
	}
	if want := []Constraint{{Resource: ResourceDisk, Node: "a"}}; !slices.Equal(h.Sources, want) {
		t.Errorf("got the causes %+v", h.Sources)
	}
	// The lowest tier comes first, with the name of the Deployment or CronJob.
	if want := []Workload{
		{Namespace: "factory", Name: "pilot", Node: "a", Tier: 5, CPU: 2, MemoryRequest: 3 * gib, Memory: 4 * gib},
		{Namespace: "factory", Name: "coder", Node: "b", Tier: 4, Memory: 6 * gib},
		{Namespace: "apps", Name: "web", Node: "b", Tier: 3, Memory: 8 * gib},
	}; !reflect.DeepEqual(h.Workloads, want) {
		t.Errorf("got workloads %+v", h.Workloads)
	}
}

// A node without a value is no node with a lot of room.
func TestANodeWithoutDataIsNoRoom(t *testing.T) {
	grow := Change{Grows: true, AddsDisk: true, Added: []Pods{{Count: 1, CPU: 1, Memory: 30 * gib}}}
	for query, kind := range map[string]string{
		queryAllocatable: EvidenceNodes, queryRequested: EvidenceNodes, queryCapacity: EvidenceNodes, queryP95Memory: EvidenceNodes, queryCordoned: EvidenceNodes,
		queryDisk: EvidenceDisks, queryDiskSize: EvidenceDisks, queryDiskPress: EvidenceDisks,
	} {
		q := cluster(.5, 0)
		q.rows[query] = slices.DeleteFunc(q.rows[query], func(s Sample) bool { return s.Labels["node"] == "b" })
		h := ReadHeadroom(t.Context(), q)
		if len(h.Missing) == 0 || h.Missing[0].Kind != kind {
			t.Errorf("%s: got the gaps %+v", query, h.Missing)
		}
		if kind == EvidenceNodes && (len(h.Nodes) != 1 || h.Nodes[0].Name != "a") || kind == EvidenceDisks && h.Nodes[1].DiskSize != 0 {
			t.Errorf("%s: got the nodes %+v", query, h.Nodes)
		}
		if got := Assess(grow, h); len(got.Unknown) == 0 {
			t.Errorf("%s: the answer is complete: %+v", query, got)
		}
	}
}

func TestReadHeadroomWithoutData(t *testing.T) {
	for query, kind := range map[string]string{queryNodes: EvidenceNodes, queryP95Memory: EvidenceNodes, queryDisk: EvidenceDisks, queryBuckets: EvidenceBuckets, queryLevel: EvidenceNodes} {
		for _, fails := range []bool{true, false} {
			q := cluster(.5, 0)
			q.fails[query] = fails
			delete(q.rows, query)
			h := ReadHeadroom(t.Context(), q)
			if !slices.ContainsFunc(h.Missing, func(g Gap) bool { return g.Kind == kind }) {
				t.Errorf("%s: got %+v", query, h.Missing)
			}
		}
	}
	q := cluster(.5, 0)
	q.fails[queryTierMemory] = true
	if h := ReadHeadroom(t.Context(), q); len(h.Missing) != 1 || h.Missing[0].Kind != EvidenceChoices {
		t.Errorf("got %+v", h.Missing)
	}
}

// The limits are about a day, and not about the moment of the review.
func TestHeadroomUsesTheP95(t *testing.T) {
	for _, q := range []string{queryP95Memory, queryDisk, queryBuckets} {
		if !strings.Contains(q, "quantile_over_time(0.95,") || !strings.Contains(q, "["+headroomWindow+"]") {
			t.Error(q)
		}
	}
	if !strings.Contains(queryDisk, "node:root_filesystem_usage:ratio") || !strings.Contains(queryDiskSize, "> 20e9) * 0.95") {
		t.Error("the disk does not follow nodes.yml")
	}
}

func TestPrometheusQuery(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   int
		fails  bool
	}{
		{200, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"node":"a"},"value":[0,"1.5"]},{"metric":{},"value":[0,"NaN"]}]}}`, 1, false},
		{200, `{"status":"success","data":{"resultType":"vector","result":[]}}`, 0, false},
		{200, `{"status":"error"}`, 0, true},
		{200, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[0]}]}}`, 0, true},
		{200, `x`, 0, true},
		{503, ``, 0, true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/query" || r.URL.Query().Get("query") != `up{a="b"}` {
				t.Error(r.Method, r.URL)
			}
			w.WriteHeader(tc.status)
			fmt.Fprint(w, tc.body)
		}))
		got, err := Prometheus{URL: srv.URL}.Query(t.Context(), `up{a="b"}`)
		srv.Close()
		if len(got) != tc.want || (err != nil) != tc.fails || tc.want == 1 && (got[0].Value != 1.5 || got[0].Labels["node"] != "a") {
			t.Errorf("%d %s: got %v, %v", tc.status, tc.body, got, err)
		}
	}
}
