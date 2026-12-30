package wake

import "testing"

func woken(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestHubWakesTheWaitersOfATopic(t *testing.T) {
	var h Hub
	h.Publish("nobody waits")
	a, stopA := h.Subscribe("a")
	a2, stopA2 := h.Subscribe("a")
	b, stopB := h.Subscribe("b")

	h.Publish("a")
	h.Publish("a") // the first wake is still there, so this one adds nothing
	if !woken(a) || !woken(a2) || woken(b) || woken(a) {
		t.Fatal("a wake of topic a must reach each waiter of a once, and no other")
	}
	h.PublishAll()
	if !woken(a) || !woken(b) {
		t.Fatal("PublishAll must reach each topic")
	}
	stopA()
	h.Publish("a")
	if woken(a) || !woken(a2) {
		t.Fatal("only the waiter that stays gets a wake")
	}
	stopA2()
	stopB()
	if len(h.topics) != 0 {
		t.Fatalf("%d topics stay after their last waiter", len(h.topics))
	}
}

func TestAnswer(t *testing.T) {
	marked := []Blob{
		{"wakes/0001/request-0001", "m1"},
		{"wakes/0001/manifest.json", "w1"},
		{"wakes/0002/manifest.json", "w2"},
		{"wakes/0003/request-0002", "m2"},
	}
	plain := []Blob{{"wakes/9999/manifest.json", "w9999"}, {"wakes/10000/manifest.json", "w10000"}, {"x/wakes/0004/manifest.json", "x"}}
	for name, tc := range map[string]struct {
		blobs    []Blob
		resident bool
		request  int
		want     string
		stays    bool
	}{
		"the wake of the first request":              {marked, true, 1, "w1", true},
		"a request whose wake has no manifest yet":   {marked, true, 2, "", false},
		"no request takes the last wake":             {marked, true, 0, "w2", false},
		"a turn-agent without markers":               {plain, true, 1, "w10000", false},
		"a later request needs its marker":           {plain, true, 2, "", false},
		"a turn that is not resident has no answer":  {plain, false, 0, "", false},
		"a resident turn before its first wake ends": {marked[:1], true, 1, "", false},
	} {
		got, stays, ok := Answer(tc.blobs, tc.resident, tc.request)
		if got.SHA256 != tc.want || stays != tc.stays || ok != (tc.want != "") {
			t.Errorf("%s: Answer = %+v, %t, %t", name, got, stays, ok)
		}
	}
}

func TestNewestRequest(t *testing.T) {
	for want, inputs := range map[int][]string{
		1:     {"prompt.md", "base.bundle", "requests/0002/base.bundle", "requests/02/prompt.md", "x/requests/0003/prompt.md", "requests/0004/prompt.md.bak"},
		3:     {"requests/0003/prompt.md", "requests/0002/prompt.md", "requests/0004/base.bundle"},
		10000: {"requests/9999/prompt.md", "requests/10000/prompt.md"},
	} {
		if got := NewestRequest(inputs); got != want {
			t.Errorf("NewestRequest(%v) = %d, want %d", inputs, got, want)
		}
	}
	if n, ok := Request("requests/0002/prompt.md"); !ok || n != 2 {
		t.Errorf("Request = %d, %t", n, ok)
	}
	if _, ok := Request("requests/0002/base.bundle"); ok {
		t.Error("a bundle is no complete request")
	}
}
