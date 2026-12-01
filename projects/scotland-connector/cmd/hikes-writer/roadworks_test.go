package main

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRoadworksReplay(t *testing.T) {
	csv, err := os.ReadFile("testdata/CurrentActivities.csv")
	if err != nil {
		t.Fatal(err)
	}
	expected, err := os.ReadFile("testdata/roadworks.json")
	if err != nil {
		t.Fatal(err)
	}
	modified := time.Date(2026, 11, 13, 1, 8, 5, 0, time.UTC)
	collected := time.Date(2026, 11, 13, 3, 0, 0, 0, time.UTC)
	actual, err := replayRoadworks(bytes.NewReader(csv), modified, collected)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if json.Unmarshal(actual, &got) != nil || json.Unmarshal(expected, &want) != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot differs from consumer fixture: %s", actual)
	}
	if bytes.Contains(actual, []byte("PK001-S24936")) {
		t.Fatal("inverted interval included in snapshot")
	}
	future := strings.Replace(string(csv), "2026-10-07T15:19:40.668Z", "2026-11-13T03:00:01Z", 1)
	if output, err := replayRoadworks(strings.NewReader(future), modified, collected); err == nil || output != nil {
		t.Fatal("accepted activity updated after collection")
	}
	unsafe := strings.ReplaceAll(string(csv), "Pole Replacement", "https://example.invalid/download?"+"sig="+"test")
	if output, err := replayRoadworks(strings.NewReader(unsafe), modified, collected); err == nil || output != nil || strings.Contains(err.Error(), "sig=") {
		t.Fatal("unsafe source text escaped validation")
	}
}
