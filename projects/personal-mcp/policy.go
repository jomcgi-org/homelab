package personalmcp

import (
	"regexp"
	"slices"
	"strings"
)

// sharedEntity is one row of the sharing policy: a kind of Home Assistant
// entity that the tools may return, count and join.
type sharedEntity struct {
	domain string
	// id matches the entity ID after its domain. Nil matches every ID.
	id *regexp.Regexp
	// classes lists the permitted device classes. Nil needs no class.
	classes []string
	// noTimes keeps back last_changed and last_updated. Both change when a
	// person sets the heating.
	noTimes bool
	// faultsOnly shares an entity only while it is unavailable or unknown.
	// Its normal state can show that someone is at home, as the power of a
	// television does.
	faultsOnly bool
}

// zigbee matches an entity of a device that Zigbee2MQTT paired: the ID starts
// with the address of the device. Phones, watches, cars and computers have
// battery, temperature and climate entities too, and those show what a person
// does. Their IDs have no such address.
var zigbee = regexp.MustCompile(`^0x[0-9a-f]{16}(_|$)`)

// sharedEntities is the sharing policy. An entity that matches no row does not
// leave FetchStates. Locations, presence, people, calendars, cameras, media,
// lights, switches and the helpers that a person sets have no row.
// policy_test.go lists what stays private, so a wider policy changes both.
//
// invariant: HOME-2527-1
var sharedEntities = []sharedEntity{
	// Heating status.
	{domain: "climate", id: zigbee, noTimes: true},
	{domain: "sensor", id: regexp.MustCompile(`^0x[0-9a-f]{16}_valve_position$`), noTimes: true},

	// Battery levels.
	{domain: "sensor", id: zigbee, classes: []string{"battery"}},
	{domain: "binary_sensor", id: zigbee, classes: []string{"battery"}},

	// Device faults. While Zigbee2MQTT checks availability, a sensor becomes
	// unavailable with its device, so it also reports a plug whose switch is
	// private.
	{domain: "sensor", id: regexp.MustCompile(`^0x[0-9a-f]{16}_(fault_status|valve_fault)$`)},
	{domain: "sensor", id: zigbee, classes: []string{"energy", "humidity", "power", "temperature"}, faultsOnly: true},
	{domain: "humidifier", faultsOnly: true},
}

// sharedAttributes are the only attributes that leave FetchStates. The target
// temperatures and preset_mode stay out: a home has one value for the day, one
// for the night and one for nobody at home.
var sharedAttributes = []string{
	"battery",
	"battery_level",
	"current_temperature",
	"device_class",
	"fault",
	"fault_status",
	"friendly_name",
	"hvac_action",
	"hvac_mode",
	"unit_of_measurement",
	"valve_fault",
}

// shareStates applies the policy. Each tool filters, counts and joins its
// result, so a private entity changes no answer.
func shareStates(states []HAState) []HAState {
	shared := make([]HAState, 0)
	for _, st := range states {
		i := policyRow(st)
		if i < 0 {
			continue
		}
		if sharedEntities[i].noTimes {
			st.LastChanged, st.LastUpdated = "", ""
		}
		attributes := make(map[string]any)
		for _, name := range sharedAttributes {
			// Each shared attribute is a scalar. A list or a map holds something else.
			switch v := st.Attributes[name].(type) {
			case string, float64, bool:
				attributes[name] = v
			}
		}
		st.Attributes = attributes
		shared = append(shared, st)
	}
	return shared
}

// policyRow returns the index of the first row that shares st, or -1.
func policyRow(st HAState) int {
	domain, id, _ := strings.Cut(strings.ToLower(st.EntityID), ".")
	// No row can share a secret: a text field in password mode, or an entity
	// whose ID names one.
	if secretKey(id) || stringAttr(st.Attributes, "mode") == "password" {
		return -1
	}
	state := strings.ToLower(strings.TrimSpace(st.State))
	fault := state == "unavailable" || state == "unknown"
	class := strings.ToLower(stringAttr(st.Attributes, "device_class"))
	return slices.IndexFunc(sharedEntities, func(row sharedEntity) bool {
		return row.domain == domain &&
			(row.id == nil || row.id.MatchString(id)) &&
			(row.classes == nil || slices.Contains(row.classes, class)) &&
			(fault || !row.faultsOnly)
	})
}
