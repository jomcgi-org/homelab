package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type identity struct {
	Node, Boot, Image, CPU, Architecture string
	MTU                                  int
	MemoryKB, CPUs, Peers                int
}
type (
	gauges   struct{ RSSBytes, Processes, Streams, Routes, Pending int64 }
	snapshot struct {
		Second, Live int
		Nodes        []gauges
	}
	change struct {
		Second, Ordinal int
		Boot, Image     string
	}
	soakReport struct {
		Before, After                                            snapshot
		Samples                                                  []snapshot
		Roll                                                     []change
		Delta                                                    []gauges
		Admits, Settles, Overages, MeterErrors, UnavailablePolls int
		Mixed, Complete                                          bool
		BelowPeakSeconds, LongestDipS                            int
	}
)

func info(peer string) (identity, error) {
	var n identity
	b, err := call(peer+":4002", "/identity", "", nil)
	if err != nil {
		return n, err
	}
	if json.Unmarshal(b, &n) != nil || n.Boot == "" || n.Node == "" || n.Image == "" || n.CPU == "" || n.MemoryKB < 1 || n.CPUs < 1 {
		return n, errors.New("invalid node metadata")
	}
	return n, nil
}

func cluster(c config) ([]identity, error) {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		nodes := map[string]bool{}
		var hw []identity
		for _, p := range c.Peers {
			n, err := info(p)
			if err != nil || n.Peers != 2 || nodes[n.Node] || len(hw) > 0 && n.Image != hw[0].Image {
				break
			}
			if _, err = call(p+":4000", "/readyz", "", nil); err != nil {
				break
			}
			nodes[n.Node] = true
			n.Node = fmt.Sprintf("host-%d", len(hw))
			hw = append(hw, n)
		}
		if len(hw) == 3 {
			return hw, nil
		}
		if time.Now().After(deadline) {
			return nil, errors.New("three distinct connected nodes of one version required")
		}
		time.Sleep(time.Second)
	}
}

func metrics(body string) (gauges, error) {
	var g gauges
	keys := map[string]*int64{
		"process_resident_memory_bytes":            &g.RSSBytes,
		"beam_process_count":                       &g.Processes,
		"session_mesh_stream_proxy_active_streams": &g.Streams,
		"session_mesh_routes_live":                 &g.Routes,
		"session_mesh_meter_overage_pending":       &g.Pending,
	}
	for line := range strings.SplitSeq(body, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || keys[f[0]] == nil {
			continue
		}
		value, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil || value < 0 {
			return g, fmt.Errorf("bad gauge %s", f[0])
		}
		*keys[f[0]] = value
		delete(keys, f[0])
	}
	if len(keys) != 0 || g.RSSBytes == 0 || g.Processes == 0 {
		return g, errors.New("missing mesh gauges")
	}
	return g, nil
}

func sample(c config, second int) (snapshot, error) {
	s := snapshot{Second: second}
	for _, p := range c.Peers {
		b, err := call(p+":4002", "/metrics", "", nil)
		if err != nil {
			return s, err
		}
		g, err := metrics(string(b))
		if err != nil {
			return s, err
		}
		s.Nodes = append(s.Nodes, g)
	}
	return s, nil
}

func waitRoutes(c config, routes int) error {
	for range 30 {
		s, err := sample(c, 0)
		if err != nil {
			return err
		}
		if s.Nodes[0].Routes == int64(routes) && s.Nodes[1].Routes == int64(routes) && s.Nodes[2].Routes == int64(routes) {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("expected %d live routes on each replica", routes)
}

func (s *soakReport) compare(c config) error {
	after, err := sample(c, c.DurationS+c.IdleS)
	if err != nil {
		return err
	}
	s.After = after
	if len(s.Before.Nodes) != 3 {
		return errors.New("missing baseline")
	}
	for i, b := range s.Before.Nodes {
		a := after.Nodes[i]
		d := gauges{a.RSSBytes - b.RSSBytes, a.Processes - b.Processes, a.Streams - b.Streams, a.Routes - b.Routes, a.Pending - b.Pending}
		s.Delta = append(s.Delta, d)
		if d.RSSBytes > 0 || d.Processes > 0 || b.Routes != 3000 || d.Routes != 0 || b.Streams+a.Streams+b.Pending+a.Pending != 0 {
			err = errors.New("idle counts did not recover")
		}
	}
	return err
}

// The StatefulSet uses ordered, descending upgrades. Reject extra boots,
// skipped ordinals, rollback and a second unavailable replica.
func (s *soakReport) observe(c config, last []identity, second int) error {
	unavailable := 0
	prior := len(s.Roll)
	connected := true
	versions := map[string]bool{}
	for i, p := range c.Peers {
		n, err := info(p)
		if err != nil {
			unavailable++
			s.UnavailablePolls++
			continue
		}
		connected = connected && n.Peers == 2
		versions[n.Image] = true
		if last[i].Boot == n.Boot {
			continue
		}
		if i != 2-len(s.Roll) || n.Image == last[i].Image || len(s.Roll) > 0 && n.Image != s.Roll[0].Image {
			return errors.New("unexpected restart or version order")
		}
		s.Roll = append(s.Roll, change{second, i, n.Boot, n.Image})
		last[i] = n
	}
	if unavailable+len(s.Roll)-prior > 1 {
		return errors.New("concurrent outages")
	}
	if connected && unavailable == 0 && len(versions) > 1 {
		s.Mixed = true
	}
	s.Complete = connected && unavailable == 0 && len(s.Roll) == 3 && len(versions) == 1 && s.Mixed
	return nil
}

func (s *soakReport) meter(peer string, i int, run int64) error {
	id := fmt.Sprintf("bench-%d-%d", run, i)
	body := object{
		"subjects":  []object{{"kind": "tenant", "id": "bench"}},
		"actor_uid": "fixture", "activation_id": "one", "trace_id": id,
		"session_id": "load", "request_id": id, "estimated_units": 10,
		"unit_kind": "provider_cash_exposure", "cost_basis": object{"model": "mock"},
	}
	b, err := call(peer+":4000", "/.mesh/meter/admit", "", body)
	if err != nil {
		return err
	}
	var a struct {
		Allowed bool
		Handle  string
	}
	if json.Unmarshal(b, &a) != nil || !a.Allowed || a.Handle == "" {
		return errors.New("bad admission")
	}
	s.Admits++
	over := 0
	if i%5 == 0 {
		over = 1
	}
	for range 3 {
		b, err = call(peer+":4000", "/.mesh/meter/settle", "", object{"handle": a.Handle, "actual_units": 10 + over})
		if err == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	var receipt struct {
		Status string
		Over   int `json:"overage_units"`
	}
	if json.Unmarshal(b, &receipt) != nil || receipt.Status != "settled" || receipt.Over != over {
		return errors.New("bad settlement")
	}
	s.Settles++
	s.Overages += over
	return nil
}

func soak(c config, r *result, t *traffic) error {
	s := r.Soak
	last, err := cluster(c)
	if err != nil {
		return err
	}
	start := time.Now()
	end := start.Add(time.Duration(c.DurationS) * time.Second)
	defer func() { r.ElapsedS = time.Since(start).Seconds() }()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	next := 0
	dip, prev := 0, 0
	var failure error
	for i := 0; time.Now().Before(end); i++ {
		sec := int(time.Since(start).Seconds())
		if e := s.observe(c, last, sec); e != nil {
			return e
		}
		if t.live() < c.Streams {
			s.BelowPeakSeconds += sec - prev
			dip += sec - prev
			s.LongestDipS = max(s.LongestDipS, dip)
			if dip > 120 {
				failure = errors.New("stream count did not recover within two minutes")
			}
		} else {
			dip = 0
		}
		prev = sec
		if sec >= next {
			point, e := sample(c, sec)
			if e != nil {
				if sec >= next+60 {
					failure = errors.New("missing minute of metrics")
				}
			} else {
				point.Live = t.live()
				s.Samples = append(s.Samples, point)
				next = (sec/60 + 1) * 60
			}
		}
		if sec == 0 && len(s.Samples) == 1 {
			total := int64(0)
			for _, n := range s.Samples[0].Nodes {
				total += n.Streams
			}
			if total != int64(c.Streams) {
				failure = errors.New("initial stream count disagrees with server metrics")
			}
		}
		if e := s.meter(c.Peers[i%3], i, start.UnixNano()); e != nil {
			s.MeterErrors++
			if s.Admits > s.Settles {
				failure = e
			}
		}
		<-tick.C
	}
	if s.Overages == 0 || s.Admits != s.Settles || len(s.Samples) != (c.DurationS+59)/60 || s.Settles*100 < c.DurationS*95 {
		return errors.New("incomplete meter traffic or samples")
	}
	if c.DurationS >= 86400 && !s.Complete {
		return errors.New("no complete mixed-version upgrade")
	}
	return failure
}
