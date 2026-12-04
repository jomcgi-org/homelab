package main

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestSequence(t *testing.T) {
	var calls []string
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"status":{"sync":{"revision":"abc"}}}`))}, nil
	})
	defer func() { client.Transport = nil }()
	path := api + "app"
	a := application{}
	if err := heal(path, "abc", a, 1); err != nil {
		t.Fatal(err)
	}
	a.Operation = new(json.RawMessage)
	if err := heal(path, "abc", a, 2); err != nil {
		t.Fatal(err)
	}
	want := []string{"GET /api/v1/applications/app?refresh=hard", "DELETE /api/v1/applications/app/operation", "GET /api/v1/applications/app", "POST /api/v1/applications/app/sync"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatal(calls)
	}
}

func TestRevisionBudget(t *testing.T) {
	h := history{Budgets: map[string]budget{}}
	now := time.Now()
	for i := 1; i <= 3; i++ {
		b, ok := reserve(h.Budgets["a"], now)
		if !ok || b.Tries != i {
			t.Fatal(b)
		}
		h.Budgets["a"] = b
		if _, ok := reserve(b, now); ok {
			t.Fatal("no backoff")
		}
		now = b.Next
	}
	if _, ok := reserve(h.Budgets["a"], now); ok {
		t.Fatal("fourth attempt")
	}
	if b, ok := reserve(h.Budgets["b"], now); !ok || b.Tries != 1 {
		t.Fatal(b)
	}
}
