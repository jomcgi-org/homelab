package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestParseClaims(t *testing.T) {
	body := `{"status":"success","data":{"result":[
		{"metric":{"session":"","executor":""},"value":[1,"0"]},
		{"metric":{"session":"s1","executor":"e1"},"value":[1,"1"]},
		{"metric":{"session":"s2","executor":"e2"},"value":[1,"0"]}]}}`
	claims, err := parseClaims(http.StatusOK, strings.NewReader(body))
	if err != nil || !claims["s1"] || claims["s2"] || len(claims) != 1 {
		t.Fatalf("claims = %v, %v", claims, err)
	}
	// No fresh sample is not proof that no claim holds.
	for _, c := range []struct {
		status int
		body   string
	}{
		{http.StatusOK, `{"status":"success","data":{"result":[]}}`},
		{http.StatusOK, `{"status":"error"}`},
		{http.StatusServiceUnavailable, `{}`},
		{http.StatusOK, `{"status":"success","data":{"result":[{"metric":{"session":"s1"},"value":[1,1]}]}}`},
	} {
		if _, err := parseClaims(c.status, strings.NewReader(c.body)); err == nil {
			t.Fatalf("accepted %d %s", c.status, c.body)
		}
	}
	if q := claimQuery(); !strings.Contains(q, "timestamp(") || !strings.Contains(q, "< 35") {
		t.Fatalf("query has no freshness bound: %s", q)
	}
}
