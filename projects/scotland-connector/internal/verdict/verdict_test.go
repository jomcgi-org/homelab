package verdict

import "testing"

func TestRankOrder(t *testing.T) {
	for i, v := range All {
		if v.Rank() != i {
			t.Errorf("%s ranks %d, want %d", v, v.Rank(), i)
		}
	}
}

func TestRankFallback(t *testing.T) {
	for _, tt := range []struct {
		name  string
		value Verdict
		want  int
	}{
		{"forecast unavailable", Unknown, 2},
		{"known bad", No, 3},
		{"zero value", "", 3},
		{"unrecognized value", "undecided", 3},
		{"misformatted go", "Go", 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.value.Rank(); got != tt.want {
				t.Errorf("Verdict(%q).Rank() = %d, want %d", tt.value, got, tt.want)
			}
		})
	}
}
