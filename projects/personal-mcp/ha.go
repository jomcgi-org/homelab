package personalmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultStateLimit bounds the number of entities returned by home_state.
	DefaultStateLimit = 50
	// MaxStateLimit is the upper bound for home_state.limit.
	MaxStateLimit = 200
	// DefaultFaultLimit bounds each fault list returned by home_faults.
	DefaultFaultLimit = 100
	// MaxFaultLimit is the upper bound for home_faults.limit.
	MaxFaultLimit = 200
	// DefaultBatteryThreshold is the battery percentage at or below which a sensor is flagged low.
	DefaultBatteryThreshold = 20.0
	// maxHABody bounds one Home Assistant /api/states response body (16 MiB).
	maxHABody = 16 << 20
	// maxAttributesPerEntity bounds how many attributes home_state retains per entity.
	maxAttributesPerEntity = 20
)

// ParamError is a rejected tool argument.
type ParamError struct {
	Param string
	Msg   string
}

func (e *ParamError) Error() string { return e.Param + ": " + e.Msg }

// APIError is a non-200 HTTP response from Home Assistant.
type APIError struct {
	Status int
	Msg    string
}

func (e *APIError) Error() string {
	if e.Msg == "" {
		return fmt.Sprintf("Home Assistant HTTP %d", e.Status)
	}
	return fmt.Sprintf("Home Assistant HTTP %d: %s", e.Status, e.Msg)
}

// HAState is one entry returned by GET /api/states.
type HAState struct {
	EntityID    string         `json:"entity_id"`
	State       string         `json:"state"`
	Attributes  map[string]any `json:"attributes"`
	LastChanged string         `json:"last_changed,omitempty"`
	LastUpdated string         `json:"last_updated,omitempty"`
}

// Reader calls Home Assistant's read-only /api/states endpoint and builds tool answers.
type Reader struct {
	BaseURL string
	Token   string
	Client  *http.Client
	// MaxResponse overrides DefaultMaxResponse when positive.
	MaxResponse int
}

func (r *Reader) maxResponse() int {
	if r != nil && r.MaxResponse > 0 {
		return r.MaxResponse
	}
	return DefaultMaxResponse
}

func (r *Reader) httpClient() *http.Client {
	if r.Client != nil {
		return r.Client
	}
	return &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// FetchStates performs GET $HOME_ASSISTANT_URL/api/states with the configured Bearer token.
func (r *Reader) FetchStates(ctx context.Context) ([]HAState, error) {
	if r == nil || strings.TrimSpace(r.BaseURL) == "" {
		return nil, errors.New("HOME_ASSISTANT_URL is not configured")
	}
	if strings.TrimSpace(r.Token) == "" {
		return nil, errors.New("HOME_ASSISTANT_TOKEN is not configured")
	}
	endpoint := strings.TrimRight(r.BaseURL, "/") + "/api/states"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+r.Token)
	req.Header.Set("Accept", "application/json")

	resp, err := r.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHABody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxHABody {
		return nil, errors.New("Home Assistant response exceeded 16 MiB limit")
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, &APIError{Status: resp.StatusCode, Msg: msg}
	}

	var states []HAState
	if err := json.Unmarshal(body, &states); err != nil {
		return nil, fmt.Errorf("decode Home Assistant states: %w", err)
	}
	sort.Slice(states, func(i, j int) bool {
		return states[i].EntityID < states[j].EntityID
	})
	return states, nil
}

// HomeStateArgs filters entities returned by home_state.
type HomeStateArgs struct {
	Domain   string `json:"domain"`
	EntityID string `json:"entity_id"`
	Prefix   string `json:"prefix"`
	Limit    int    `json:"limit"`
}

// EntitySummary is one sanitized Home Assistant entity returned by home_state.
type EntitySummary struct {
	EntityID    string         `json:"entity_id"`
	State       string         `json:"state"`
	Attributes  map[string]any `json:"attributes,omitempty"`
	LastChanged string         `json:"last_changed,omitempty"`
	LastUpdated string         `json:"last_updated,omitempty"`
}

// HomeStateResult is the response of home_state.
type HomeStateResult struct {
	Entities     []EntitySummary `json:"entities"`
	TotalMatched int             `json:"total_matched"`
	Returned     int             `json:"returned"`
	Truncated    bool            `json:"truncated"`
}

// noisyAttributes are bulky or purely presentational Home Assistant attributes
// omitted from home_state summaries to stay within the response budget.
var noisyAttributes = map[string]bool{
	"attribution":             true,
	"effect_list":             true,
	"entity_picture":          true,
	"icon":                    true,
	"max_color_temp_kelvin":   true,
	"max_mireds":              true,
	"min_color_temp_kelvin":   true,
	"min_mireds":              true,
	"options":                 true,
	"supported_color_modes":   true,
	"supported_features":      true,
	"hs_color":                true,
	"rgb_color":               true,
	"xy_color":                true,
	"friendly_name_formatted": true,
}

// HomeState filters Home Assistant states by optional domain, entity_id, or prefix.
func (r *Reader) HomeState(ctx context.Context, args HomeStateArgs) (HomeStateResult, error) {
	domain := strings.ToLower(strings.TrimSpace(args.Domain))
	entityID := strings.ToLower(strings.TrimSpace(args.EntityID))
	prefix := strings.ToLower(strings.TrimSpace(args.Prefix))
	if domain != "" && strings.Contains(domain, ".") {
		return HomeStateResult{}, &ParamError{"domain", "must not contain a dot"}
	}
	limit := args.Limit
	if limit == 0 {
		limit = DefaultStateLimit
	}
	if limit < 1 || limit > MaxStateLimit {
		return HomeStateResult{}, &ParamError{"limit", fmt.Sprintf("must be between 1 and %d", MaxStateLimit)}
	}

	states, err := r.FetchStates(ctx)
	if err != nil {
		return HomeStateResult{}, err
	}

	out := make([]EntitySummary, 0)
	matched := 0
	for _, st := range states {
		idLower := strings.ToLower(st.EntityID)
		if entityID != "" && idLower != entityID {
			continue
		}
		if domain != "" && !strings.HasPrefix(idLower, domain+".") {
			continue
		}
		if prefix != "" && !strings.HasPrefix(idLower, prefix) {
			continue
		}
		matched++
		if len(out) < limit {
			out = append(out, EntitySummary{
				EntityID:    st.EntityID,
				State:       st.State,
				Attributes:  sanitizeAttributes(st.Attributes),
				LastChanged: st.LastChanged,
				LastUpdated: st.LastUpdated,
			})
		}
	}
	return HomeStateResult{
		Entities:     out,
		TotalMatched: matched,
		Returned:     len(out),
		Truncated:    matched > len(out),
	}, nil
}

func sanitizeAttributes(attrs map[string]any) map[string]any {
	if len(attrs) == 0 {
		return nil
	}
	keys := make([]string, 0, len(attrs))
	for k := range attrs {
		if noisyAttributes[strings.ToLower(k)] {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]any, min(len(keys), maxAttributesPerEntity))
	for _, k := range keys {
		if len(out) >= maxAttributesPerEntity {
			break
		}
		v := attrs[k]
		if v == nil {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// HeatingStatusArgs optionally narrows heating_status to one climate entity.
type HeatingStatusArgs struct {
	EntityID string `json:"entity_id"`
}

// ClimateSummary describes one climate.* entity and its linked radiator valve sensors.
type ClimateSummary struct {
	EntityID           string   `json:"entity_id"`
	FriendlyName       string   `json:"friendly_name,omitempty"`
	CurrentTemperature *float64 `json:"current_temperature,omitempty"`
	Temperature        *float64 `json:"temperature,omitempty"`
	TargetTempLow      *float64 `json:"target_temp_low,omitempty"`
	TargetTempHigh     *float64 `json:"target_temp_high,omitempty"`
	HVACMode           string   `json:"hvac_mode"`
	HVACAction         string   `json:"hvac_action,omitempty"`
	PresetMode         string   `json:"preset_mode,omitempty"`
	Battery            string   `json:"battery,omitempty"`
	FaultStatus        string   `json:"fault_status,omitempty"`
	LastUpdated        string   `json:"last_updated,omitempty"`
}

// HeatingHelper describes a helper or related sensor associated with heating.
type HeatingHelper struct {
	EntityID     string `json:"entity_id"`
	FriendlyName string `json:"friendly_name,omitempty"`
	State        string `json:"state"`
	Unit         string `json:"unit,omitempty"`
	DeviceClass  string `json:"device_class,omitempty"`
	LastUpdated  string `json:"last_updated,omitempty"`
}

// HeatingStatusResult is the response of heating_status.
type HeatingStatusResult struct {
	Climate []ClimateSummary `json:"climate"`
	Helpers []HeatingHelper  `json:"helpers"`
}

// HeatingStatus summarizes climate.* entities and related heating helpers.
func (r *Reader) HeatingStatus(ctx context.Context, args HeatingStatusArgs) (HeatingStatusResult, error) {
	filterID := strings.ToLower(strings.TrimSpace(args.EntityID))
	states, err := r.FetchStates(ctx)
	if err != nil {
		return HeatingStatusResult{}, err
	}

	byID := make(map[string]HAState, len(states))
	for _, st := range states {
		byID[strings.ToLower(st.EntityID)] = st
	}

	climate := make([]ClimateSummary, 0)
	valvePrefixes := make(map[string]bool)
	for _, st := range states {
		idLower := strings.ToLower(st.EntityID)
		if !strings.HasPrefix(idLower, "climate.") {
			continue
		}
		if filterID != "" && idLower != filterID {
			continue
		}
		suffix := strings.TrimPrefix(idLower, "climate.")
		valvePrefixes[suffix] = true

		mode := st.State
		if m := stringAttr(st.Attributes, "hvac_mode"); m != "" {
			mode = m
		}
		summary := ClimateSummary{
			EntityID:           st.EntityID,
			FriendlyName:       stringAttr(st.Attributes, "friendly_name"),
			CurrentTemperature: floatAttr(st.Attributes, "current_temperature"),
			Temperature:        floatAttr(st.Attributes, "temperature"),
			TargetTempLow:      floatAttr(st.Attributes, "target_temp_low"),
			TargetTempHigh:     floatAttr(st.Attributes, "target_temp_high"),
			HVACMode:           mode,
			HVACAction:         stringAttr(st.Attributes, "hvac_action"),
			PresetMode:         stringAttr(st.Attributes, "preset_mode"),
			LastUpdated:        st.LastUpdated,
		}
		if bat, ok := byID["sensor."+suffix+"_battery"]; ok {
			summary.Battery = bat.State
		}
		if flt, ok := byID["sensor."+suffix+"_fault_status"]; ok {
			summary.FaultStatus = flt.State
		}
		climate = append(climate, summary)
	}

	helpers := make([]HeatingHelper, 0)
	for _, st := range states {
		idLower := strings.ToLower(st.EntityID)
		if strings.HasPrefix(idLower, "climate.") {
			continue
		}
		if !isHeatingHelper(st, valvePrefixes, filterID != "") {
			continue
		}
		helpers = append(helpers, HeatingHelper{
			EntityID:     st.EntityID,
			FriendlyName: stringAttr(st.Attributes, "friendly_name"),
			State:        st.State,
			Unit:         stringAttr(st.Attributes, "unit_of_measurement"),
			DeviceClass:  stringAttr(st.Attributes, "device_class"),
			LastUpdated:  st.LastUpdated,
		})
	}

	return HeatingStatusResult{
		Climate: climate,
		Helpers: helpers,
	}, nil
}

func isHeatingHelper(st HAState, valvePrefixes map[string]bool, narrowed bool) bool {
	domain, objectID, ok := strings.Cut(strings.ToLower(st.EntityID), ".")
	if !ok {
		return false
	}
	// Sibling valve sensors (e.g. sensor.0xa4c138..._battery, _fault_status, _valve_position).
	for prefix := range valvePrefixes {
		if strings.HasPrefix(objectID, prefix+"_") {
			return true
		}
	}
	if narrowed {
		return false
	}
	switch domain {
	case "input_boolean", "input_number", "input_select", "input_datetime", "schedule", "switch", "binary_sensor", "sensor":
	default:
		return false
	}
	haystack := objectID + " " + strings.ToLower(stringAttr(st.Attributes, "friendly_name"))
	for _, kw := range []string{"heating", "thermostat", "radiator", "boiler", "trv", "valve"} {
		if strings.Contains(haystack, kw) {
			return true
		}
	}
	return false
}

// HomeFaultsArgs configures home_faults filtering.
type HomeFaultsArgs struct {
	BatteryThreshold float64 `json:"battery_threshold"`
	Domain           string  `json:"domain"`
	Limit            int     `json:"limit"`
}

// FaultEntity is an entity in unavailable or unknown state.
type FaultEntity struct {
	EntityID     string `json:"entity_id"`
	FriendlyName string `json:"friendly_name,omitempty"`
	State        string `json:"state"`
	LastChanged  string `json:"last_changed,omitempty"`
}

// BatteryFault is a sensor reporting a low battery level or low-battery alert.
type BatteryFault struct {
	EntityID     string   `json:"entity_id"`
	FriendlyName string   `json:"friendly_name,omitempty"`
	State        string   `json:"state"`
	Percent      *float64 `json:"percent,omitempty"`
	Source       string   `json:"source"`
	LastUpdated  string   `json:"last_updated,omitempty"`
}

// ValveFault is a radiator valve reporting an active fault state or attribute.
type ValveFault struct {
	EntityID     string `json:"entity_id"`
	FriendlyName string `json:"friendly_name,omitempty"`
	Status       string `json:"status"`
	Source       string `json:"source"`
	LastUpdated  string `json:"last_updated,omitempty"`
}

// HomeFaultSummary holds total counts before truncation.
type HomeFaultSummary struct {
	UnavailableCount int  `json:"unavailable_count"`
	LowBatteryCount  int  `json:"low_battery_count"`
	ValveFaultCount  int  `json:"valve_fault_count"`
	Truncated        bool `json:"truncated"`
}

// HomeFaultsResult is the response of home_faults.
type HomeFaultsResult struct {
	Unavailable      []FaultEntity    `json:"unavailable"`
	LowBattery       []BatteryFault   `json:"low_battery"`
	ValveFaults      []ValveFault     `json:"valve_faults"`
	BatteryThreshold float64          `json:"battery_threshold"`
	Summary          HomeFaultSummary `json:"summary"`
}

// HomeFaults reports unavailable/unknown entities, low-battery sensors, and
// radiator valve faults matching projects/home-assistant/resources/heating-dashboard.yaml.
func (r *Reader) HomeFaults(ctx context.Context, args HomeFaultsArgs) (HomeFaultsResult, error) {
	threshold := args.BatteryThreshold
	if threshold == 0 {
		threshold = DefaultBatteryThreshold
	}
	if threshold < 1 || threshold > 100 {
		return HomeFaultsResult{}, &ParamError{"battery_threshold", "must be between 1 and 100"}
	}
	domain := strings.ToLower(strings.TrimSpace(args.Domain))
	if domain != "" && strings.Contains(domain, ".") {
		return HomeFaultsResult{}, &ParamError{"domain", "must not contain a dot"}
	}
	limit := args.Limit
	if limit == 0 {
		limit = DefaultFaultLimit
	}
	if limit < 1 || limit > MaxFaultLimit {
		return HomeFaultsResult{}, &ParamError{"limit", fmt.Sprintf("must be between 1 and %d", MaxFaultLimit)}
	}

	states, err := r.FetchStates(ctx)
	if err != nil {
		return HomeFaultsResult{}, err
	}

	unavailable := make([]FaultEntity, 0)
	lowBattery := make([]BatteryFault, 0)
	valveFaults := make([]ValveFault, 0)
	var unavailTotal, batTotal, valveTotal int

	for _, st := range states {
		idLower := strings.ToLower(st.EntityID)
		if domain != "" && !strings.HasPrefix(idLower, domain+".") {
			continue
		}
		stateLower := strings.ToLower(strings.TrimSpace(st.State))
		friendly := stringAttr(st.Attributes, "friendly_name")

		if stateLower == "unavailable" || stateLower == "unknown" {
			unavailTotal++
			if len(unavailable) < limit {
				unavailable = append(unavailable, FaultEntity{
					EntityID:     st.EntityID,
					FriendlyName: friendly,
					State:        st.State,
					LastChanged:  st.LastChanged,
				})
			}
			continue
		}

		if bf, ok := checkLowBattery(st, idLower, stateLower, friendly, threshold); ok {
			batTotal++
			if len(lowBattery) < limit {
				lowBattery = append(lowBattery, bf)
			}
		}

		if vf, ok := checkValveFault(st, idLower, stateLower, friendly); ok {
			valveTotal++
			if len(valveFaults) < limit {
				valveFaults = append(valveFaults, vf)
			}
		}
	}

	return HomeFaultsResult{
		Unavailable:      unavailable,
		LowBattery:       lowBattery,
		ValveFaults:      valveFaults,
		BatteryThreshold: threshold,
		Summary: HomeFaultSummary{
			UnavailableCount: unavailTotal,
			LowBatteryCount:  batTotal,
			ValveFaultCount:  valveTotal,
			Truncated:        unavailTotal > len(unavailable) || batTotal > len(lowBattery) || valveTotal > len(valveFaults),
		},
	}, nil
}

func checkLowBattery(st HAState, idLower, stateLower, friendly string, threshold float64) (BatteryFault, bool) {
	dc := strings.ToLower(stringAttr(st.Attributes, "device_class"))
	// Dedicated binary_sensor low-battery alert.
	if strings.HasPrefix(idLower, "binary_sensor.") && dc == "battery" {
		if stateLower == "on" {
			return BatteryFault{
				EntityID:     st.EntityID,
				FriendlyName: friendly,
				State:        st.State,
				Source:       "binary_sensor",
				LastUpdated:  st.LastUpdated,
			}, true
		}
		return BatteryFault{}, false
	}
	// Dedicated battery percentage sensor (matches sensor.*_battery in heating-dashboard.yaml).
	if strings.HasPrefix(idLower, "sensor.") && (dc == "battery" || strings.HasSuffix(idLower, "_battery")) {
		if pct, err := strconv.ParseFloat(strings.TrimSpace(st.State), 64); err == nil && pct <= threshold {
			return BatteryFault{
				EntityID:     st.EntityID,
				FriendlyName: friendly,
				State:        st.State,
				Percent:      &pct,
				Source:       "sensor",
				LastUpdated:  st.LastUpdated,
			}, true
		}
		return BatteryFault{}, false
	}
	// Battery attribute on non-sensor entities (e.g. climate or device entities without a separate sensor).
	for _, key := range []string{"battery", "battery_level"} {
		if pct := floatAttr(st.Attributes, key); pct != nil && *pct <= threshold {
			return BatteryFault{
				EntityID:     st.EntityID,
				FriendlyName: friendly,
				State:        fmt.Sprintf("%g", *pct),
				Percent:      pct,
				Source:       "attribute:" + key,
				LastUpdated:  st.LastUpdated,
			}, true
		}
	}
	return BatteryFault{}, false
}

func isNormalFaultState(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "none", "ok", "normal", "off", "false", "0", "unknown", "unavailable", "no_fault", "clear":
		return true
	}
	return false
}

// checkValveFault matches the radiator valve fault convention in
// projects/home-assistant/resources/heating-dashboard.yaml:
// sensor.<ieee>_fault_status with state not in ["none", "unknown", "unavailable"],
// plus climate/valve fault attributes.
func checkValveFault(st HAState, idLower, stateLower, friendly string) (ValveFault, bool) {
	if strings.HasSuffix(idLower, "_fault_status") || strings.Contains(idLower, "valve_fault") {
		if !isNormalFaultState(stateLower) {
			return ValveFault{
				EntityID:     st.EntityID,
				FriendlyName: friendly,
				Status:       st.State,
				Source:       "state",
				LastUpdated:  st.LastUpdated,
			}, true
		}
		return ValveFault{}, false
	}
	if strings.HasPrefix(idLower, "climate.") || strings.Contains(idLower, "valve") {
		for _, key := range []string{"fault_status", "valve_fault", "fault"} {
			raw, exists := st.Attributes[key]
			if !exists || raw == nil {
				continue
			}
			switch v := raw.(type) {
			case bool:
				if v {
					return ValveFault{
						EntityID:     st.EntityID,
						FriendlyName: friendly,
						Status:       "true",
						Source:       "attribute:" + key,
						LastUpdated:  st.LastUpdated,
					}, true
				}
			case string:
				if !isNormalFaultState(v) {
					return ValveFault{
						EntityID:     st.EntityID,
						FriendlyName: friendly,
						Status:       v,
						Source:       "attribute:" + key,
						LastUpdated:  st.LastUpdated,
					}, true
				}
			}
		}
	}
	return ValveFault{}, false
}

func stringAttr(attrs map[string]any, key string) string {
	if attrs == nil {
		return ""
	}
	if s, ok := attrs[key].(string); ok {
		return s
	}
	return ""
}

func floatAttr(attrs map[string]any, key string) *float64 {
	if attrs == nil {
		return nil
	}
	raw, exists := attrs[key]
	if !exists || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case float64:
		n := v
		return &n
	case int:
		n := float64(v)
		return &n
	case json.Number:
		if f, err := v.Float64(); err == nil {
			return &f
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			return &f
		}
	}
	return nil
}
