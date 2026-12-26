package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// poolRef names the WorkerPool that runs the actors of an atespace.
type poolRef struct {
	Namespace string `json:"namespace"`
	Pool      string `json:"pool"`
}

// parsePoolMap reads a JSON object of atespace to WorkerPool. It refuses an
// unknown field, so a misspelled key stops the bridge.
func parsePoolMap(raw string) (map[string]poolRef, error) {
	dec := json.NewDecoder(bytes.NewBufferString(raw))
	dec.DisallowUnknownFields()
	var pools map[string]poolRef
	if err := dec.Decode(&pools); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("unexpected data after the pool map")
	}
	return pools, nil
}

func validatePoolMap(pools map[string]poolRef, zones map[string]string) error {
	valid := func(id string) bool { return validID(id) && !strings.ContainsAny(id, " \t\r\n") }
	for space, pool := range pools {
		if zones[space] == "" {
			return fmt.Errorf("pool map atespace %q is not in the zone map", space)
		}
		if !valid(pool.Namespace) || !valid(pool.Pool) {
			return fmt.Errorf("pool map atespace %q needs a valid namespace and pool", space)
		}
	}
	return nil
}

var wakeDemandDesc = prometheus.NewDesc(
	"factory_worker_pool_demand",
	"Actors that wait for a worker of the pool, or got one a moment ago.",
	[]string{"pool_namespace", "pool", "source"}, nil,
)

// maxDemandEntries bounds the memory of the demand. It is far above the number
// of workers that a pool can have.
const maxDemandEntries = 10_000

// pruneInterval bounds how often hold scans the whole map.
const pruneInterval = time.Second

type demandKey struct{ space, uid string }

// wakeDemand holds the actors that need a worker, each until its deadline. A
// suspended actor is neither a turn grant nor a live actor, so without this
// series an empty pool never gets a worker for a wake. The labels never name
// an actor.
type wakeDemand struct {
	pools map[string]poolRef
	now   func() time.Time

	mu        sync.Mutex
	deadlines map[demandKey]time.Time
	nextPrune time.Time
}

// hold sets the deadline of an actor. It ignores an atespace without a pool,
// and a new actor while the map is full. The next try of the wake calls it again.
func (d *wakeDemand) hold(a actor, ttl time.Duration) {
	if _, ok := d.pools[a.space]; !ok {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	key := demandKey{a.space, a.uid}
	if _, ok := d.deadlines[key]; !ok {
		pruned := !now.Before(d.nextPrune)
		if pruned {
			d.prune(now)
		}
		if len(d.deadlines) >= maxDemandEntries {
			if pruned {
				log.Printf("wake demand is full with %d actors; new wakes raise no demand", maxDemandEntries)
			}
			return
		}
	}
	d.deadlines[key] = now.Add(ttl)
}

func (d *wakeDemand) clear(a actor) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.deadlines, demandKey{a.space, a.uid})
}

// prune needs mu.
func (d *wakeDemand) prune(now time.Time) {
	d.nextPrune = now.Add(pruneInterval)
	for key, deadline := range d.deadlines {
		if !now.Before(deadline) {
			delete(d.deadlines, key)
		}
	}
}

func (d *wakeDemand) Describe(ch chan<- *prometheus.Desc) { ch <- wakeDemandDesc }

// Collect emits a zero for an idle pool. prometheus-adapter needs this source
// to exist, or the HPA gets no value for the pool.
func (d *wakeDemand) Collect(ch chan<- prometheus.Metric) {
	counts := make(map[poolRef]int, len(d.pools))
	for _, pool := range d.pools {
		counts[pool] = 0
	}
	d.mu.Lock()
	d.prune(d.now())
	for key := range d.deadlines {
		counts[d.pools[key.space]]++
	}
	d.mu.Unlock()
	for pool, n := range counts {
		ch <- prometheus.MustNewConstMetric(wakeDemandDesc, prometheus.GaugeValue, float64(n), pool.Namespace, pool.Pool, "pending")
	}
}

func (d *wakeDemand) handler() http.Handler {
	reg := prometheus.NewRegistry()
	reg.MustRegister(d)
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}
