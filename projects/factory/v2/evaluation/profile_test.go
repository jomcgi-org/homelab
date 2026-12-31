package evaluation

import (
	"strings"
	"testing"
)

func TestParseProfile(t *testing.T) {
	const function = `{"name":"f","file":"a","est_cycles":120,"ir":10,"l1_misses":1,"ll_misses":1,"pct":100}`
	const line = `{"file":"a","line":5,"fn":"f","est_cycles":120,"pct":100}`
	const valid = `PROFILE_JSON {"schema":"cachegrind_profile_v1","total_est_cycles":120,"total_ir":10,"total_l1_misses":1,"total_ll_misses":1,"functions":[` + function + `],"lines":[` + line + `]}`
	if p, err := ParseProfile([]byte("METRIC speed=1\n")); p != nil || err != nil {
		t.Fatalf("absent: %+v, %v", p, err)
	}
	p, err := ParseProfile([]byte("noise\n" + valid + "\nMETRIC speed=1"))
	if err != nil || p.TotalEstCycles != 120 || p.Functions[0].LLMisses != 1 || p.Lines[0].Line != 5 {
		t.Fatalf("profile: %+v, %v", p, err)
	}
	for _, bad := range []string{
		valid + "\n" + valid, valid + strings.Repeat(" ", 16<<10), valid + " {}", "PROFILE_JSON {",
		strings.Replace(valid, "v1", "v2", 1),
		strings.Replace(valid, `"fn"`, `"bad"`, 1),
		strings.Replace(valid, `"fn"`, `"fn":"a","fn"`, 1),
		strings.Replace(valid, "120", "null", 1),
		strings.Replace(valid, `"ir":10,`, "", 1),
		strings.Replace(valid, `"line":5,`, "", 1),
		strings.Replace(valid, "120", "1e999", 1),
		strings.Replace(valid, "120", "NaN", 1),
		strings.Replace(valid, "120", "-1", 1),
		strings.Replace(valid, `"ir":10`, `"ir":-1`, 1),
		strings.Replace(valid, `"line":5`, `"line":-1`, 1),
		strings.Replace(valid, function, strings.Repeat(function+",", 40)+function, 1),
		strings.Replace(valid, line, strings.Repeat(line+",", 40)+line, 1),
	} {
		if got, err := ParseProfile([]byte(bad)); err == nil || got != nil {
			t.Errorf("accepted %.350q", bad)
		}
	}
}
