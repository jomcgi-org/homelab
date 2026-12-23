package personalmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

type stubVerifier struct {
	id  actorjwt.Identity
	err error
}

func (s stubVerifier) Verify(_ context.Context, _ string) (actorjwt.Identity, error) {
	if s.err != nil {
		return actorjwt.Identity{}, s.err
	}
	return s.id, nil
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func mockHomeAssistant(t *testing.T, wantToken string, states []HAState) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected HTTP method %s to Home Assistant", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path != "/api/states" {
			t.Errorf("unexpected path %s to Home Assistant", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+wantToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(states); err != nil {
			t.Errorf("encode mock states: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func callMCP(t *testing.T, h http.Handler, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer valid-actor-jwt")
	for k, v := range headers {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeToolCall(t *testing.T, rec *httptest.ResponseRecorder) (string, bool) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *rpcError `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal response: %v; body = %s", err, rec.Body.String())
	}
	if env.Error != nil {
		t.Fatalf("unexpected JSON-RPC error: %+v", env.Error)
	}
	if len(env.Result.Content) != 1 {
		t.Fatalf("content len = %d, want 1", len(env.Result.Content))
	}
	return env.Result.Content[0].Text, env.Result.IsError
}

func TestAuthAndOriginRejection(t *testing.T) {
	ha := mockHomeAssistant(t, "ha-test-token", nil)
	base := &Handler{
		Reader:   &Reader{BaseURL: ha.URL, Token: "ha-test-token"},
		Verifier: stubVerifier{id: actorjwt.Identity{Subject: "actor/test/s1", Atespace: "test"}},
		Log:      testLogger(),
	}

	t.Run("origin header rejected", func(t *testing.T) {
		rec := callMCP(t, base, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{
			"Origin": "https://evil.example",
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "origin not allowed") {
			t.Errorf("body = %s, want origin not allowed", rec.Body.String())
		}
	})

	t.Run("non-POST rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
		req.Header.Set("Authorization", "Bearer valid-actor-jwt")
		rec := httptest.NewRecorder()
		base.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", rec.Code)
		}
	})

	t.Run("missing bearer header rejected", func(t *testing.T) {
		rec := callMCP(t, base, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{
			"Authorization": "",
		})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
		if rec.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("WWW-Authenticate = %q, want Bearer", rec.Header().Get("WWW-Authenticate"))
		}
	})

	t.Run("invalid actor JWT rejected", func(t *testing.T) {
		rejected := &Handler{
			Reader:   base.Reader,
			Verifier: stubVerifier{err: &actorjwt.Error{Reason: actorjwt.ReasonAudience}},
			Log:      testLogger(),
		}
		rec := callMCP(t, rejected, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("nil verifier fails closed", func(t *testing.T) {
		noVerifier := &Handler{Reader: base.Reader, Log: testLogger()}
		rec := callMCP(t, noVerifier, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})
}

func TestInitializeAndToolsList(t *testing.T) {
	ha := mockHomeAssistant(t, "ha-test-token", nil)
	h := &Handler{
		Reader:   &Reader{BaseURL: ha.URL, Token: "ha-test-token"},
		Verifier: stubVerifier{id: actorjwt.Identity{Subject: "actor/test/s1", Atespace: "test"}},
		Log:      testLogger(),
	}

	initRec := callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, nil)
	if initRec.Code != http.StatusOK {
		t.Fatalf("initialize status = %d", initRec.Code)
	}
	if !strings.Contains(initRec.Body.String(), `"protocolVersion":"2025-06-18"`) {
		t.Errorf("initialize body = %s", initRec.Body.String())
	}

	listRec := callMCP(t, h, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("tools/list status = %d", listRec.Code)
	}
	var out struct {
		Result struct {
			Tools []Tool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	if len(out.Result.Tools) != 3 {
		t.Fatalf("tools count = %d, want 3", len(out.Result.Tools))
	}
	names := []string{out.Result.Tools[0].Name, out.Result.Tools[1].Name, out.Result.Tools[2].Name}
	want := []string{"home_state", "heating_status", "home_faults"}
	for i := range want {
		if names[i] != want[i] {
			t.Errorf("tool[%d] = %q, want %q", i, names[i], want[i])
		}
		if out.Result.Tools[i].Annotations["readOnlyHint"] != true {
			t.Errorf("tool %s readOnlyHint != true", names[i])
		}
		if out.Result.Tools[i].Annotations["destructiveHint"] != false {
			t.Errorf("tool %s destructiveHint != false", names[i])
		}
	}
}

func TestRedactSecretShapes(t *testing.T) {
	secrets := []string{
		"eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJhY3RvciJ9.c2lnbmF0dXJlLXZhbHVl",
		"Authorization: Bearer abcDEF123456789xyz",
		"ghp_" + strings.Repeat("A1b2", 9),
		"sk-ant-api03-" + strings.Repeat("xY9", 10),
		"AKIA" + "IOSFODNN7EXAMPLE",
		"-----BEGIN RSA " + "PRIVATE KEY-----\nMIIEowIBAAKCAQEA\n-----END RSA " + "PRIVATE KEY-----",
		"http://user:" + "hunter2pass@home-assistant:8123/api",
		"password=correct-horse-battery",
		"/api/camera_proxy/camera.hall?token=abcdef0123456789abcdef0123456789",
		"token " + "Zx8Qp2Lm7Rt4Vb9Nc1Kd6Hs3Jf5Gw0Ye",
		"Basic " + "dXNlcjpwYXNz",
		"Basic " + "dXNlcjpwYXNzd29yZA==",
		"basic " + "abcdefg1",
		"basic " + "abcdefg=",
		"psk=" + "sample-words",
		"passcode: " + "sample7x",
		"passphrase=" + "sample-words",
		strings.Repeat("0a1b", 8),
		strings.Repeat("0A1B", 16),
		"id-" + strings.Repeat("0a1b", 8),
	}
	for _, s := range secrets {
		got := Redact("before " + s + " after")
		if !strings.Contains(got, Redacted) || strings.Contains(got, s) {
			t.Errorf("Redact(%q) = %q, want redaction", s, got)
		}
	}
	// After an Authorization key, a token can also look like a word.
	for _, header := range []string{"Basic sampletoken", "basic sample", "Bearer sample"} {
		if got := Redact("Authorization: " + header); strings.Contains(got, "sample") {
			t.Errorf("Redact keeps the token of %q: %q", header, got)
		}
	}

	plain := []string{
		"Living room, behind sofa",
		"climate.0xa4c13805e32c55b5",
		"20.5 °C",
		"battery=85",
		"fault_status=none",
		"Basic thermostat",
		"Basic Thermostat, hall",
		"123e4567-e89b-12d3-a456-426614174000",
	}
	for _, s := range plain {
		if got := Redact(s); got != s {
			t.Errorf("Redact(%q) = %q, want unchanged", s, got)
		}
	}
}

func TestRedactValueReplacesSecretNamedKeys(t *testing.T) {
	for _, key := range []string{"access_token", "code", "door_pin", "guest_passphrase", "passcode", "wifi psk", "webhook_id", "Password"} {
		for _, value := range []any{"correct horse", 1234.0, true, []any{"one", 2.0}, map[string]any{"value": "one"}} {
			got := RedactValue(map[string]any{key: value})
			if !reflect.DeepEqual(got, map[string]any{key: Redacted}) {
				t.Errorf("%s: %v becomes %v, want %s", key, value, got, Redacted)
			}
		}
	}
	for _, plain := range []map[string]any{
		{"shopping": 3.0, "decoder": "on", "barcode": "one", "spinning": true, "zigbee_codec": "one"},
		{"pin": nil, "code": ""},
	} {
		want := maps.Clone(plain)
		if got := RedactValue(plain); !reflect.DeepEqual(got, want) {
			t.Errorf("RedactValue = %v, want %v unchanged", got, want)
		}
	}
}

func TestHomeAssistantErrorBodyIsDropped(t *testing.T) {
	const body = "Backup of the sample house runs until noon."
	ha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, body, http.StatusServiceUnavailable)
	}))
	defer ha.Close()
	var log bytes.Buffer
	h := &Handler{
		Reader:   &Reader{BaseURL: ha.URL, Token: "ha-test-token"},
		Verifier: stubVerifier{},
		Log:      slog.New(slog.NewTextHandler(&log, nil)),
	}
	rec := callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"home_faults"}}`, nil)
	text, isErr := decodeToolCall(t, rec)
	if !isErr || text != "Home Assistant HTTP 503" {
		t.Errorf("isError = %v, text = %q, want the status and nothing else", isErr, text)
	}
	if !strings.Contains(log.String(), "status=503") || strings.Contains(log.String(), "Backup") {
		t.Errorf("log = %q, want the status without the body", log.String())
	}
}

func TestHomeStateToolAndRedaction(t *testing.T) {
	states := []HAState{
		{
			EntityID: "climate.0xa4c13805e32c55b5",
			State:    "heat",
			Attributes: map[string]any{
				"friendly_name":       "Living room sofa, Bearer " + "topSecretBearerValue98765",
				"current_temperature": 19.5,
				"temperature":         20.0,
				"hvac_action":         "heating",
				"access_token":        "super-secret-ha-token-value",
				"entity_picture":      "/api/camera_proxy/x?token=deadbeef",
				"supported_features":  409,
			},
			LastUpdated: "2026-12-08T10:00:00Z",
		},
		{
			EntityID: "sensor.0xa4c13805e32c55b5_battery",
			State:    "82",
			Attributes: map[string]any{
				"friendly_name":       "Living room sofa battery",
				"device_class":        "battery",
				"unit_of_measurement": "%",
			},
		},
	}

	ha := mockHomeAssistant(t, "ha-test-token", states)
	h := &Handler{
		Reader:   &Reader{BaseURL: ha.URL, Token: "ha-test-token"},
		Verifier: stubVerifier{id: actorjwt.Identity{Subject: "actor/test/s1", Atespace: "test"}},
		Log:      testLogger(),
	}

	t.Run("filter by domain and redact secrets", func(t *testing.T) {
		rec := callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"home_state","arguments":{"domain":"climate"}}}`, nil)
		text, isErr := decodeToolCall(t, rec)
		if isErr {
			t.Fatalf("unexpected tool error: %s", text)
		}
		if strings.Contains(text, "super-secret-ha-token-value") || strings.Contains(text, "topSecretBearerValue98765") {
			t.Fatalf("secret leaked in response: %s", text)
		}
		var res HomeStateResult
		if err := json.Unmarshal([]byte(text), &res); err != nil {
			t.Fatalf("unmarshal HomeStateResult: %v", err)
		}
		if res.TotalMatched != 1 || res.Returned != 1 || res.Truncated {
			t.Fatalf("counts = %+v, want 1/1/false", res)
		}
		if got, want := res.Entities[0].Attributes["friendly_name"], "Living room sofa, Bearer "+Redacted; got != want {
			t.Errorf("friendly_name = %v, want %s", got, want)
		}
	})

	t.Run("filter by prefix", func(t *testing.T) {
		rec := callMCP(t, h, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"home_state","arguments":{"prefix":"sensor.0xa4c138"}}}`, nil)
		text, isErr := decodeToolCall(t, rec)
		if isErr {
			t.Fatalf("unexpected tool error: %s", text)
		}
		var res HomeStateResult
		if err := json.Unmarshal([]byte(text), &res); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if res.Returned != 1 || res.Entities[0].EntityID != "sensor.0xa4c13805e32c55b5_battery" {
			t.Errorf("got %+v", res)
		}
	})

	t.Run("filter by exact entity_id", func(t *testing.T) {
		rec := callMCP(t, h, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"home_state","arguments":{"entity_id":"climate.0xa4c13805e32c55b5"}}}`, nil)
		text, isErr := decodeToolCall(t, rec)
		if isErr {
			t.Fatalf("unexpected tool error: %s", text)
		}
		var res HomeStateResult
		if err := json.Unmarshal([]byte(text), &res); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if res.Returned != 1 || res.Entities[0].EntityID != "climate.0xa4c13805e32c55b5" {
			t.Errorf("got %+v", res)
		}
	})

	t.Run("reject unknown argument", func(t *testing.T) {
		rec := callMCP(t, h, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"home_state","arguments":{"bogus":true}}}`, nil)
		text, isErr := decodeToolCall(t, rec)
		if !isErr || !strings.Contains(text, "Invalid") {
			t.Errorf("got isErr=%v text=%q", isErr, text)
		}
	})
}

func TestHeatingStatusTool(t *testing.T) {
	states := []HAState{
		{
			EntityID: "climate.0xa4c13805e32c55b5",
			State:    "heat",
			Attributes: map[string]any{
				"friendly_name":       "Living room behind sofa",
				"current_temperature": 18.4,
				"temperature":         20.0,
				"hvac_action":         "heating",
			},
			LastUpdated: "2026-12-08T10:00:00Z",
		},
		{
			EntityID: "climate.0xa4c138b14d0c16da",
			State:    "off",
			Attributes: map[string]any{
				"friendly_name":       "Kitchen",
				"current_temperature": 19.0,
				"temperature":         17.0,
				"hvac_action":         "off",
			},
		},
		{
			EntityID: "sensor.0xa4c13805e32c55b5_battery",
			State:    "76",
			Attributes: map[string]any{
				"friendly_name":       "Living room, sofa",
				"device_class":        "battery",
				"unit_of_measurement": "%",
			},
		},
		{
			EntityID: "sensor.0xa4c13805e32c55b5_fault_status",
			State:    "none",
			Attributes: map[string]any{
				"friendly_name": "Living room, sofa fault",
			},
		},
		{
			EntityID: "sensor.0x00158d0001a2b3c4_battery",
			State:    "90",
			Attributes: map[string]any{
				"friendly_name": "Boiler cupboard battery",
				"device_class":  "battery",
			},
		},
		{
			EntityID: "light.kitchen_ceiling",
			State:    "on",
			Attributes: map[string]any{
				"friendly_name": "Kitchen ceiling",
			},
		},
	}

	ha := mockHomeAssistant(t, "ha-test-token", states)
	h := &Handler{
		Reader:   &Reader{BaseURL: ha.URL, Token: "ha-test-token"},
		Verifier: stubVerifier{id: actorjwt.Identity{Subject: "actor/test/s1", Atespace: "test"}},
		Log:      testLogger(),
	}

	rec := callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"heating_status","arguments":{}}}`, nil)
	text, isErr := decodeToolCall(t, rec)
	if isErr {
		t.Fatalf("unexpected tool error: %s", text)
	}
	var res HeatingStatusResult
	if err := json.Unmarshal([]byte(text), &res); err != nil {
		t.Fatalf("unmarshal HeatingStatusResult: %v", err)
	}
	if len(res.Climate) != 2 {
		t.Fatalf("climate count = %d, want 2", len(res.Climate))
	}
	sofa := res.Climate[0]
	if sofa.EntityID != "climate.0xa4c13805e32c55b5" || sofa.HVACMode != "heat" || sofa.HVACAction != "heating" {
		t.Errorf("unexpected sofa summary: %+v", sofa)
	}
	if sofa.CurrentTemperature == nil || *sofa.CurrentTemperature != 18.4 {
		t.Errorf("current_temperature = %v, want 18.4", sofa.CurrentTemperature)
	}
	if sofa.Battery != "76" || sofa.FaultStatus != "none" {
		t.Errorf("linked valve sensors = battery:%q fault:%q, want 76/none", sofa.Battery, sofa.FaultStatus)
	}
	// Helpers should include the valve sensors and the boiler cupboard, not light.kitchen_ceiling.
	if len(res.Helpers) != 3 {
		t.Fatalf("helpers = %+v, want 3 entries", res.Helpers)
	}
	for _, helper := range res.Helpers {
		if helper.EntityID == "light.kitchen_ceiling" {
			t.Errorf("unrelated entity %s appeared in heating helpers", helper.EntityID)
		}
	}
}

func TestHomeFaultsTool(t *testing.T) {
	states := []HAState{
		{
			EntityID:   "climate.0xa4c138c9b001bc97",
			State:      "unavailable",
			Attributes: map[string]any{"friendly_name": "Bedroom"},
		},
		{
			EntityID:   "sensor.0x00158d0001a2b3c4_temperature",
			State:      "unknown",
			Attributes: map[string]any{"friendly_name": "Hall temperature", "device_class": "temperature"},
		},
		{
			EntityID: "sensor.0xa4c13805e32c55b5_battery",
			State:    "12",
			Attributes: map[string]any{
				"friendly_name":       "Living room, sofa",
				"device_class":        "battery",
				"unit_of_measurement": "%",
			},
		},
		{
			EntityID: "sensor.0xa4c1385383b4192c_battery",
			State:    "88",
			Attributes: map[string]any{
				"friendly_name": "Living room, TV",
				"device_class":  "battery",
			},
		},
		{
			EntityID: "binary_sensor.0x00158d0002a2b3c4_battery",
			State:    "on",
			Attributes: map[string]any{
				"friendly_name": "Front door low battery",
				"device_class":  "battery",
			},
		},
		{
			EntityID: "sensor.0xa4c138b14d0c16da_fault_status",
			State:    "valve_stuck",
			Attributes: map[string]any{
				"friendly_name": "Kitchen",
			},
		},
		{
			EntityID: "sensor.0xa4c13816a86fa6ae_fault_status",
			State:    "none",
			Attributes: map[string]any{
				"friendly_name": "Office",
			},
		},
		{
			EntityID: "climate.0xa4c13816a86fa6ae",
			State:    "heat",
			Attributes: map[string]any{
				"friendly_name": "Office",
				"fault_status":  "motor_error",
			},
		},
	}

	ha := mockHomeAssistant(t, "ha-test-token", states)
	h := &Handler{
		Reader:   &Reader{BaseURL: ha.URL, Token: "ha-test-token"},
		Verifier: stubVerifier{id: actorjwt.Identity{Subject: "actor/test/s1", Atespace: "test"}},
		Log:      testLogger(),
	}

	rec := callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"home_faults","arguments":{}}}`, nil)
	text, isErr := decodeToolCall(t, rec)
	if isErr {
		t.Fatalf("unexpected tool error: %s", text)
	}
	var res HomeFaultsResult
	if err := json.Unmarshal([]byte(text), &res); err != nil {
		t.Fatalf("unmarshal HomeFaultsResult: %v", err)
	}
	if res.Summary.UnavailableCount != 2 || len(res.Unavailable) != 2 {
		t.Errorf("unavailable = %+v (summary=%d), want 2", res.Unavailable, res.Summary.UnavailableCount)
	}
	if res.Summary.LowBatteryCount != 2 || len(res.LowBattery) != 2 {
		t.Errorf("low_battery = %+v (summary=%d), want 2", res.LowBattery, res.Summary.LowBatteryCount)
	}
	if res.Summary.ValveFaultCount != 2 || len(res.ValveFaults) != 2 {
		t.Errorf("valve_faults = %+v (summary=%d), want 2", res.ValveFaults, res.Summary.ValveFaultCount)
	}
}

func TestOutputCappedAt48KiB(t *testing.T) {
	// Build a Home Assistant state list whose serialized JSON exceeds 48 KiB,
	// including multi-byte UTF-8 characters near the truncation boundary.
	states := make([]HAState, 0, 80)
	padding := strings.Repeat("°C-radiator-telemetry-", 45)
	for i := range 80 {
		states = append(states, HAState{
			EntityID: fmt.Sprintf("sensor.0x%016x_battery", i),
			State:    "82",
			Attributes: map[string]any{
				"friendly_name": padding,
				"device_class":  "battery",
			},
		})
	}

	ha := mockHomeAssistant(t, "ha-test-token", states)
	h := &Handler{
		Reader:   &Reader{BaseURL: ha.URL, Token: "ha-test-token"},
		Verifier: stubVerifier{id: actorjwt.Identity{Subject: "actor/test/s1", Atespace: "test"}},
		Log:      testLogger(),
	}

	rec := callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"home_state","arguments":{"limit":200}}}`, nil)
	text, isErr := decodeToolCall(t, rec)
	if isErr {
		t.Fatalf("unexpected tool error: %s", text)
	}
	const marker = "\n[truncated at 49152 bytes: narrow the filter or limit]"
	if !strings.HasSuffix(text, marker) {
		t.Fatalf("expected 48 KiB truncation marker, got len=%d tail=%q", len(text), text[max(0, len(text)-80):])
	}
	prefix := strings.TrimSuffix(text, marker)
	if len(prefix) > DefaultMaxResponse {
		t.Errorf("truncated prefix len = %d > %d", len(prefix), DefaultMaxResponse)
	}
	if !utf8.ValidString(text) {
		t.Errorf("truncated output is not valid UTF-8")
	}
}

func TestRequestBoundaries(t *testing.T) {
	const ping = `{"jsonrpc":"2.0","method":"ping","id":1}`
	atLimit := ping + strings.Repeat(" ", maxBody-len(ping))
	h := &Handler{Verifier: stubVerifier{}}
	for _, tc := range []struct {
		name, body      string
		status, rpcCode int
	}{
		{"exact body limit", atLimit, http.StatusOK, 0},
		{"one byte over", atLimit + " ", http.StatusRequestEntityTooLarge, -32600},
		{"whitespace before batch", "  []", http.StatusBadRequest, -32600},
		{"truncated JSON", "{", http.StatusBadRequest, -32700},
		{"missing method", `{"jsonrpc":"2.0","id":1}`, http.StatusBadRequest, -32600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := callMCP(t, h, tc.body, nil)
			var resp response
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if tc.rpcCode == 0 {
				if resp.Error != nil || resp.Result == nil || string(resp.ID) != "1" {
					t.Fatalf("unexpected ping response: %s", rec.Body)
				}
			} else if resp.Error == nil || resp.Error.Code != tc.rpcCode {
				t.Fatalf("error = %+v, want code %d", resp.Error, tc.rpcCode)
			}
		})
	}
}

func TestMalformedAuthorization(t *testing.T) {
	h := &Handler{Verifier: stubVerifier{}}
	for _, header := range []string{"Basic sample", "Bearer", "Bearer "} {
		t.Run(header, func(t *testing.T) {
			rec := callMCP(t, h, "{", map[string]string{"Authorization": header})
			if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Fatalf("status %d, challenge %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
			}
		})
	}
}

func TestToolErrorBoundaries(t *testing.T) {
	h := &Handler{Verifier: stubVerifier{}, Reader: &Reader{}, Log: testLogger()}
	for _, tc := range []struct{ name, params, want string }{
		{"malformed params", "[]", "tools/call needs a tool name and arguments"},
		{"unknown tool", `{"name":"missing"}`, "Unknown tool: missing"},
		{"unknown argument", `{"name":"heating_status","arguments":{"extra":true}}`, `Invalid arguments: unknown field "extra"`},
		{"unconfigured backend", `{"name":"home_state"}`, "Backend error; try again."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+tc.params+"}", nil)
			msg, isError := decodeToolCall(t, rec)
			if !isError || msg != tc.want {
				t.Fatalf("isError = %v, text = %q, want tool error %q", isError, msg, tc.want)
			}
		})
	}
}
