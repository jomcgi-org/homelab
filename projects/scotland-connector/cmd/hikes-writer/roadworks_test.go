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
	unsafe := strings.ReplaceAll(string(csv), "Pole Replacement", "https://example.invalid/download?"+"sig="+"test")
	if output, err := replayRoadworks(strings.NewReader(unsafe), modified, collected); err == nil || output != nil || strings.Contains(err.Error(), "sig=") {
		t.Fatal("unsafe source text escaped validation")
	}
}
