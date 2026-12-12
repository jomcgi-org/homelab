package personalmcp

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
	}
	for _, s := range secrets {
		got := Redact("before " + s + " after")
		if !strings.Contains(got, Redacted) {
			t.Errorf("Redact(%q) = %q, want redaction", s, got)
		}
	}

	plain := []string{
		"Living room, behind sofa",
		"climate.0xa4c13805e32c55b5",
		"20.5 °C",
		"battery=85",
		"fault_status=none",
	}
	for _, s := range plain {
		if got := Redact(s); got != s {
			t.Errorf("Redact(%q) = %q, want unchanged", s, got)
		}
	}
}

func TestHomeStateToolAndRedaction(t *testing.T) {
	states := []HAState{
		{
			EntityID: "climate.0xa4c13805e32c55b5",
			State:    "heat",
			Attributes: map[string]any{
				"friendly_name":       "Living room sofa",
				"current_temperature": 19.5,
				"temperature":         20.0,
				"hvac_action":         "heating",
				"access_token":        "super-secret-ha-token-value",
				"note":                "Bearer " + "topSecretBearerValue98765",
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
		{
			EntityID: "light.bedroom_twilight",
			State:    "off",
			Attributes: map[string]any{
				"friendly_name": "Bedroom Twilight",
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
		if strings.Contains(text, "entity_picture") || strings.Contains(text, "supported_features") {
			t.Errorf("noisy attributes were not stripped: %s", text)
		}
		var res HomeStateResult
		if err := json.Unmarshal([]byte(text), &res); err != nil {
			t.Fatalf("unmarshal HomeStateResult: %v", err)
		}
		if res.TotalMatched != 1 || res.Returned != 1 || res.Truncated {
			t.Fatalf("counts = %+v, want 1/1/false", res)
		}
		if res.Entities[0].Attributes["access_token"] != Redacted {
			t.Errorf("access_token = %v, want %s", res.Entities[0].Attributes["access_token"], Redacted)
		}
		if res.Entities[0].Attributes["note"] != "Bearer "+Redacted {
			t.Errorf("note = %v, want Bearer %s", res.Entities[0].Attributes["note"], Redacted)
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
		rec := callMCP(t, h, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"home_state","arguments":{"entity_id":"light.bedroom_twilight"}}}`, nil)
		text, isErr := decodeToolCall(t, rec)
		if isErr {
			t.Fatalf("unexpected tool error: %s", text)
		}
		var res HomeStateResult
		if err := json.Unmarshal([]byte(text), &res); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if res.Returned != 1 || res.Entities[0].EntityID != "light.bedroom_twilight" {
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
			EntityID: "input_boolean.heating_boost",
			State:    "on",
			Attributes: map[string]any{
				"friendly_name": "Heating boost",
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
	if sofa.Temperature == nil || *sofa.Temperature != 20.0 {
		t.Errorf("temperature = %v, want 20.0", sofa.Temperature)
	}
	if sofa.Battery != "76" || sofa.FaultStatus != "none" {
		t.Errorf("linked valve sensors = battery:%q fault:%q, want 76/none", sofa.Battery, sofa.FaultStatus)
	}
	// Helpers should include the valve sensors and heating_boost, not light.kitchen_ceiling.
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
			EntityID:   "sensor.hall_temperature",
			State:      "unknown",
			Attributes: map[string]any{"friendly_name": "Hall temperature"},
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
			EntityID: "binary_sensor.front_door_battery",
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
			EntityID: "sensor.room_" + strings.Repeat("0", 3-len(string(rune('0'+i%10)))) + string(rune('a'+i/26)) + string(rune('a'+i%26)),
			State:    "ok",
			Attributes: map[string]any{
				"friendly_name": padding,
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

type statesTransport func(*http.Request) (*http.Response, error)

func (f statesTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestHomeStateLimitBoundary(t *testing.T) {
	transport := statesTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.RequestURI() != "/api/states" {
			t.Fatalf("unexpected backend request %s %s", req.Method, req.URL.RequestURI())
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`[{"entity_id":"sensor.b"},{"entity_id":"sensor.a"}]`))}, nil
	})
	reader := &Reader{BaseURL: "http://ha.invalid", Token: "fixture", Client: &http.Client{Transport: transport}}
	for _, limit := range []int{1, 2} {
		got, err := reader.HomeState(context.Background(), HomeStateArgs{Limit: limit})
		if err != nil || got.TotalMatched != 2 || got.Returned != limit || len(got.Entities) != limit || got.Truncated != (limit == 1) || got.Entities[0].EntityID != "sensor.a" {
			t.Fatalf("limit %d: got %+v, err %v", limit, got, err)
		}
	}
}

func TestRenderUnicodeBoundary(t *testing.T) {
	for _, tc := range []struct {
		limit     int
		want      string
		truncated bool
	}{
		{2, `"`, true},
		{3, `"é`, true},
		{4, `"é"`, false},
	} {
		h := Handler{Reader: &Reader{MaxResponse: tc.limit}}
		got, structured := h.render("é")
		prefix, _, truncated := strings.Cut(got, "\n[truncated at ")
		if prefix != tc.want || truncated != tc.truncated || (structured == nil) != tc.truncated {
			t.Errorf("limit %d: text %q, structured %v", tc.limit, got, structured)
		}
	}
}

func TestRejectedToolArguments(t *testing.T) {
	h := &Handler{Reader: &Reader{}, Verifier: stubVerifier{}, Log: testLogger()}
	for _, tc := range []struct{ args, want string }{
		{`{"sql":"SELECT 1"}`, "unknown field"},
		{`{"limit":[]}`, "limit"},
		{`{"password=fixturesecret":1}`, Redacted},
	} {
		rec := callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"home_state","arguments":`+tc.args+`}}`, nil)
		msg, failed := decodeToolCall(t, rec)
		if !failed || !strings.Contains(msg, tc.want) || strings.Contains(msg, "fixturesecret") {
			t.Errorf("unexpected tool response %q, isError %v", msg, failed)
		}
	}
}
