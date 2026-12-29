package main

import (
	"context"
	"encoding/json"
	"maps"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

type memoryRecord struct {
	body      []byte
	retain    time.Time
	lease     *time.Time
	delivered bool
}

type debit struct {
	id        string
	actual    int64
	uncertain bool
}

type memoryTx struct {
	records                 map[string]memoryRecord
	available               map[string]int64
	defaultUserDailyBudget  map[string]int64
	actor                   actorjwt.Identity
	provider, model         string
	total                   int64
	reserves, active, limit int
	closed                  []debit
	deny                    bool
	incurred                map[string]bool
	refills                 []time.Time
	refilled                int
	refillErr               error
	reserveErr, settleErr   error
}

type memoryLedger struct {
	mu sync.Mutex
	memoryTx
}

func newMemoryLedger(c chargeClaims) *memoryLedger {
	t := memoryTx{records: make(map[string]memoryRecord), available: make(map[string]int64), incurred: make(map[string]bool)}
	for _, path := range prefixes(&c) {
		t.available[path] = 1000
	}
	return &memoryLedger{memoryTx: t}
}

// Use the same serialization and rollback boundary as the Postgres ledger.
func (s *memoryLedger) update(_ context.Context, fn func(ledgerTx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.memoryTx
	t.records = maps.Clone(t.records)
	t.available = maps.Clone(t.available)
	t.incurred = maps.Clone(t.incurred)
	if err := fn(&t); err != nil {
		return err
	}
	s.memoryTx = t
	return nil
}

func (t *memoryTx) read(kind, id string, dst any) (bool, error) {
	rec, ok := t.records[kind+"/"+id]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(rec.body, dst)
}

func (t *memoryTx) write(kind, id string, value any, retain time.Time, lease *time.Time) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	t.records[kind+"/"+id] = memoryRecord{data, retain, lease, kind != "event"}
	return nil
}

func (t *memoryTx) adjust(path string, delta int64) error {
	if available, ok := t.available[path]; !ok || available < delta {
		return refusedAccount(path)
	}
	t.available[path] -= delta
	return nil
}

func (t *memoryTx) ensureUserAccount(tenant, atespace, user string) (bool, error) {
	parent := "tenant=" + tenant + "/atespace=" + atespace
	budget := t.defaultUserDailyBudget[parent]
	if budget <= 0 {
		return false, nil
	}
	path := parent + "/user=" + user
	if _, ok := t.available[path]; !ok {
		t.available[path] = budget
	}
	return true, nil
}

func (t *memoryTx) reserve(rid string, id actorjwt.Identity, provider, model string, micros int64, incurred bool) (string, error) {
	if t.reserveErr != nil {
		return "", unavailable
	}
	if !incurred && (t.deny || (t.limit > 0 && t.active >= t.limit)) {
		return "", refusal("concurrency_exceeded")
	}
	t.actor, t.provider, t.model = id, provider, model
	t.total += micros
	t.reserves++
	if incurred {
		t.incurred[rid] = true
	} else {
		t.active++
	}
	return "t", nil
}

func (t *memoryTx) settle(id string, micros int64, uncertain bool) error {
	if t.settleErr != nil {
		return unavailable
	}
	t.closed = append(t.closed, debit{id, micros, uncertain})
	if !t.incurred[id] {
		t.active--
	}
	return nil
}

func (t *memoryTx) due(now time.Time) ([]string, error) {
	var ids []string
	for key, r := range t.records {
		if r.lease != nil && !now.Before(*r.lease) {
			ids = append(ids, key[len("reservation/"):])
		}
	}
	return ids, nil
}

func (t *memoryTx) prune(now time.Time) error {
	for key, r := range t.records {
		if r.delivered && r.lease == nil && !now.Before(r.retain) {
			delete(t.records, key)
		}
	}
	return nil
}

func (t *memoryTx) refill(now time.Time) (int, error) {
	if t.refillErr != nil {
		return 0, t.refillErr
	}
	t.refills = append(t.refills, now)
	return t.refilled, nil
}

// The rules of a move live in SQL, so only the PostgreSQL tests cover them.
func (t *memoryTx) move(budgetMove) (budgetReceipt, error) { return budgetReceipt{}, unavailable }

func (t *memoryTx) balance(string) (accountBalance, bool, error) {
	return accountBalance{}, false, unavailable
}

func (s *memoryLedger) snapshot(context.Context) (ledgerSnapshot, error) {
	return ledgerSnapshot{}, unavailable
}

func (s *memoryLedger) deliver(ctx context.Context, id string, sink UsageSink) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, row := range s.records {
		if row.delivered || (id != "" && key != "event/"+id) {
			continue
		}
		var record eventRecord
		if err := json.Unmarshal(row.body, &record); err != nil {
			return false, err
		}
		if err := sink(ctx, record.Event); err != nil {
			return false, err
		}
		row.delivered = true
		s.records[key] = row
		return true, nil
	}
	return false, nil
}
