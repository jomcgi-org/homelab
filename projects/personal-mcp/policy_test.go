package personalmcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

// valve is the address of a radiator valve that the policy shares. The private
// entities below take it too: heating_status joins the sensors of a valve by
// its address.
const valve = "0xa4c13805e32c55b5"

// bareValve is the address of a valve without a shared sensor.
const bareValve = "0x001788010e4a2b1b"

// privateDomains have no row in the sharing policy. They are the other entity
// platforms of Home Assistant 2026.12, the integrations that write their own
// states, and a platform that does not exist yet.
var privateDomains = strings.Fields(`
	device_tracker geo_location person proximity sun weather zone
	calendar schedule tag timer timer_list todo
	ai_task assist_satellite camera conversation image image_processing media_player stt tts wake_word
	alarm_control_panel cover lock siren valve
	air_quality fan lawn_mower light plant switch vacuum water_heater
	automation button event infrared radio_frequency remote scene script update
	date datetime number select text time
	input_boolean input_button input_datetime input_number input_select input_text
	alert configurator counter group notify persistent_notification
	future_platform
`)

// privateSensorClasses are the device classes of a sensor that no row lists.
var privateSensorClasses = strings.Fields(`
	date enum timestamp uptime
	absolute_humidity apparent_power aqi area atmospheric_pressure blood_glucose_concentration
	carbon_dioxide carbon_monoxide conductivity current data_rate data_size distance duration
	energy_distance energy_storage frequency gas illuminance irradiance moisture monetary
	nitrogen_dioxide nitrogen_monoxide nitrous_oxide ozone ph pm1 pm10 pm25 pm4 power_factor
	precipitation precipitation_intensity pressure radon reactive_energy reactive_power
	signal_strength sound_pressure speed sulphur_dioxide temperature_delta
	volatile_organic_compounds volatile_organic_compounds_parts voltage volume volume_flow_rate
	volume_storage water weight wind_direction wind_speed
`)

// privateBinaryClasses are the device classes of a binary sensor that no row lists.
var privateBinaryClasses = strings.Fields(`
	battery_charging carbon_monoxide cold connectivity door garage_door gas glass_break heat light
	lock moisture motion moving occupancy opening plug power presence problem running safety smoke
	sound tamper update vibration window
`)

func homeAssistantTools(t *testing.T, states []HAState) http.Handler {
	t.Helper()
	ha := mockHomeAssistant(t, "ha-test-token", states)
	return &Handler{
		Reader:   &Reader{BaseURL: ha.URL, Token: "ha-test-token"},
		Verifier: stubVerifier{id: actorjwt.Identity{Subject: "actor/test/s1", Atespace: "test"}},
		Log:      testLogger(),
	}
}

// sameAnswers calls each Home Assistant tool, also with a filter that selects
// the entity id, and expects the same answer from two homes.
func sameAnswers(t *testing.T, id string, one, other http.Handler) {
	t.Helper()
	domain, _, _ := strings.Cut(id, ".")
	for _, call := range []string{
		`"home_state","arguments":{"limit":200}`,
		fmt.Sprintf(`"home_state","arguments":{"domain":%q}`, domain),
		fmt.Sprintf(`"home_state","arguments":{"entity_id":%q}`, id),
		fmt.Sprintf(`"home_state","arguments":{"prefix":%q}`, id),
		`"heating_status"`,
		fmt.Sprintf(`"heating_status","arguments":{"entity_id":%q}`, "climate."+valve),
		fmt.Sprintf(`"heating_status","arguments":{"entity_id":%q}`, id),
		`"home_faults","arguments":{"battery_threshold":100}`,
		fmt.Sprintf(`"home_faults","arguments":{"battery_threshold":100,"domain":%q}`, domain),
	} {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":` + call + `}}`
		got, want := callMCP(t, one, body, nil).Body.String(), callMCP(t, other, body, nil).Body.String()
		if got != want {
			t.Errorf("%s\n got %s\nwant %s", call, got, want)
		}
	}
}

// TestPrivateEntitiesChangeNoAnswer adds each private entity to a home and
// compares every answer with the answer of the same home without it. Equal
// answers prove that no tool returns, counts or joins the entity.
//
// invariant: HOME-2527-1
func TestPrivateEntitiesChangeNoAnswer(t *testing.T) {
	shared := []HAState{
		{EntityID: "climate." + valve, State: "heat", Attributes: map[string]any{"friendly_name": "Office", "current_temperature": 18.4}},
		{EntityID: "sensor." + valve + "_battery", State: "76", Attributes: map[string]any{"device_class": "battery"}},
		{EntityID: "sensor." + valve + "_fault_status", State: "none"},
		{EntityID: "sensor." + valve + "_humidity", State: "unavailable", Attributes: map[string]any{"device_class": "humidity"}},
		{EntityID: "climate." + bareValve, State: "off"},
	}
	without := homeAssistantTools(t, shared)

	type entity struct {
		id, class string
		states    []string
	}
	readings := []string{"on", "home", "3"}
	always := append(readings, "unavailable", "unknown")
	entities := []entity{
		// The devices that a person carries, drives or uses.
		{"sensor.phone_battery_level", "battery", always},
		{"sensor.phone_car_battery", "battery", always},
		{"sensor.watch_battery", "battery", always},
		{"binary_sensor.phone_battery", "battery", always},
		{"sensor.laptop_temperature", "temperature", always},
		{"sensor.television_power", "power", always},
		{"climate.car", "", always},
		// Heating words do not share an entity.
		{"input_boolean.heating_away", "", always},
		{"schedule.heating", "", always},
		{"sensor.heating_next_event", "timestamp", always},
		{"sensor.radiator_fault_status", "", always},
		{"sensor." + valve + "_schedule_monday", "", always},
		{"sensor." + valve + "_occupancy", "", always},
		{"sensor." + valve + "_action", "", always},
		// A battery needs its class. heating_status looks for this ID.
		{"sensor." + bareValve + "_battery", "", always},
		// Part of a Zigbee address is not enough, and neither is a longer one.
		{"sensor.0xphone_battery", "battery", always},
		{"sensor.0xa4c13805e32c55b_battery", "battery", always},
		{"sensor.0xa4c13805e32c55b55_battery", "battery", always},
		{"sensor.0xa4c13805e32c55bz_battery", "battery", always},
		{"sensor.phone_" + valve + "_battery", "battery", always},
		// A shared kind with a secret in its name.
		{"climate." + valve + "_wifi_password", "", always},
		{"sensor." + valve + "_code_battery", "battery", always},
		// The readings of an entity that the policy shares only as a fault.
		{"sensor." + valve + "_energy", "energy", readings},
		{"sensor." + valve + "_humidity_2", "humidity", readings},
		{"sensor." + valve + "_power", "power", readings},
		{"sensor." + valve + "_temperature", "temperature", readings},
		{"humidifier.heating_cupboard", "dehumidifier", readings},
	}
	for _, name := range []string{"_fault_status", "_valve_fault", "_valve_position"} {
		entities = append(entities, entity{"sensor.phone_" + valve + name, "", always}, entity{"sensor." + valve + name + "_2", "", always})
	}
	for _, domain := range privateDomains {
		entities = append(entities, entity{domain + "." + valve + "_fault_status", "battery", always})
	}
	for _, class := range privateSensorClasses {
		entities = append(entities, entity{"sensor." + valve + "_" + class, class, always})
	}
	for _, class := range privateBinaryClasses {
		entities = append(entities, entity{"binary_sensor." + valve + "_" + class, class, always})
	}

	for _, e := range entities {
		t.Run(e.id, func(t *testing.T) {
			home := shared
			for _, state := range e.states {
				home = append(home, HAState{EntityID: e.id, State: state, Attributes: map[string]any{
					// Each filter and join would accept these.
					"friendly_name": "Radiator valve", "device_class": e.class, "unit_of_measurement": "%",
					"battery": 3, "battery_level": 3, "fault": true, "fault_status": "motor_error", "valve_fault": "motor_error",
				}})
			}
			sameAnswers(t, e.id, homeAssistantTools(t, home), without)
		})
	}
}

// TestHeatingSettingsChangeNoAnswer compares two homes that differ only in what
// a person sets on a valve, and when.
//
// invariant: HOME-2527-1
func TestHeatingSettingsChangeNoAnswer(t *testing.T) {
	home := func(target float64, preset, at string) http.Handler {
		return homeAssistantTools(t, []HAState{
			{EntityID: "climate." + valve, State: "heat", LastChanged: at, LastUpdated: at, Attributes: map[string]any{
				"friendly_name": "Office", "current_temperature": 18.4, "hvac_action": "idle",
				"temperature": target, "target_temp_low": target, "target_temp_high": target, "preset_mode": preset,
			}},
			{EntityID: "climate." + bareValve, State: "unavailable", LastChanged: at, LastUpdated: at},
			{EntityID: "sensor." + valve + "_valve_position", State: "0", LastChanged: at, LastUpdated: at},
		})
	}
	sameAnswers(t, "climate."+valve, home(20, "comfort", "2026-12-08T07:00:00Z"), home(15, "away", "2026-12-08T09:00:00Z"))
}

// invariant: HOME-2527-1
func TestSharedEntitiesKeepOnlyListedAttributes(t *testing.T) {
	// One entity of each shared kind, and what may leave the service with it.
	fault := map[string]any{"friendly_name": "Office", "device_class": "temperature"}
	everyAttribute := map[string]any{
		"friendly_name": "Office", "current_temperature": 18.4, "hvac_mode": "heat", "hvac_action": "idle",
		"battery": 82.0, "battery_level": 82.0, "fault": false, "fault_status": "none", "valve_fault": "none",
		"device_class": "sample", "unit_of_measurement": "%",
	}
	if len(sharedAttributes) != len(everyAttribute) {
		t.Errorf("the policy shares %d attributes, and this test knows %d", len(sharedAttributes), len(everyAttribute))
	}
	want := map[string]map[string]any{
		"climate." + valve:                    everyAttribute,
		"sensor." + valve + "_battery":        {"friendly_name": "Office", "device_class": "battery", "unit_of_measurement": "%"},
		"binary_sensor." + valve + "_battery": {"friendly_name": "Office", "device_class": "battery"},
		"sensor." + valve + "_fault_status":   {"friendly_name": "Office"},
		"sensor." + valve + "_valve_fault":    {"friendly_name": "Office"},
		"sensor." + valve + "_valve_position": {"friendly_name": "Office", "unit_of_measurement": "%"},
		"sensor." + valve + "_temperature":    fault,
		"sensor." + bareValve + "_power":      {"device_class": "power"},
		"humidifier.utility_room":             {"friendly_name": "Utility room"},
		"climate." + bareValve:                {},
	}
	private := map[string]any{
		"temperature": 20.0, "target_temp_low": 16.0, "target_temp_high": 21.0, "preset_mode": "away", "last_seen": "sample",
		"latitude": 1.5, "longitude": 2.5, "id": "sample", "user_id": "sample", "access_token": "sample",
		"entity_picture": "/local/sample.png", "current_humidity": 55.0, "window_open": true, "icon": "mdi:radiator",
		"hvac_modes": []any{"off", "heat"}, "note": "sample",
	}
	const changed, updated = "2026-12-08T10:00:00Z", "2026-12-08T10:05:00Z"
	var states []HAState
	for id, shared := range want {
		state := "20"
		if shared["device_class"] == "power" || strings.HasSuffix(id, valve+"_temperature") {
			state = "unavailable"
		}
		if strings.HasPrefix(id, "humidifier.") {
			state = "unknown"
		}
		attributes := make(map[string]any)
		for _, from := range []map[string]any{private, shared} {
			for name, value := range from {
				attributes[name] = value
			}
		}
		states = append(states, HAState{EntityID: id, State: state, Attributes: attributes, LastChanged: changed, LastUpdated: updated})
	}
	// A shared attribute holds one value. A list or a map can hold anything.
	states = append(states, HAState{EntityID: "climate.0x001788010e4a2b1c", State: "heat", Attributes: map[string]any{
		"friendly_name": map[string]any{"latitude": 1.5}, "fault_status": []any{"sample"},
	}})
	want["climate.0x001788010e4a2b1c"] = map[string]any{}
	// A text field in password mode stays private, also where a row matches it.
	states = append(states, HAState{EntityID: "climate.0x001788010e4a2b1d", State: "sample", Attributes: map[string]any{"mode": "password"}})

	rec := callMCP(t, homeAssistantTools(t, states), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"home_state","arguments":{"limit":200}}}`, nil)
	text, isErr := decodeToolCall(t, rec)
	if isErr {
		t.Fatalf("unexpected tool error: %s", text)
	}
	var res HomeStateResult
	if err := json.Unmarshal([]byte(text), &res); err != nil {
		t.Fatal(err)
	}
	if res.TotalMatched != len(want) || res.Returned != len(want) {
		t.Errorf("total_matched = %d, returned = %d, want %d", res.TotalMatched, res.Returned, len(want))
	}
	for _, e := range res.Entities {
		got := e.Attributes
		if got == nil {
			got = map[string]any{}
		}
		if !reflect.DeepEqual(got, want[e.EntityID]) {
			t.Errorf("%s attributes = %v, want %v", e.EntityID, got, want[e.EntityID])
		}
		times := []string{changed, updated}
		if strings.HasPrefix(e.EntityID, "climate.") || strings.HasSuffix(e.EntityID, "_valve_position") {
			times = []string{"", ""}
		}
		if got := []string{e.LastChanged, e.LastUpdated}; !slices.Equal(got, times) {
			t.Errorf("%s times = %q, want %q", e.EntityID, got, times)
		}
	}
}
