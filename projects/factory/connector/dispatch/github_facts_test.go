package dispatch_test

import (
	"testing"
	"time"
)

// A webhook fact about an owned PR's head makes the next tick poll it, well
// before the review poll interval; without wakeups the tick waits for the
// interval (HOME-1096).
func TestGitHubFactWakesTheDeliveryPoll(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on"}[on], func(t *testing.T) {
			v := newDeliveryEnv(t)
			v.cfg.GitHubFacts = on
			v.e.Release()
			v.e = v.engine("connector-b")
			v.delivered()
			v.poll() // the PR's first poll records polled_at
			v.gh.check("sha-1", "semgrep-review", 200, "failure")
			_, err := v.st.DB.Exec(`INSERT INTO github_fact(repository,kind,object_key,source_version,fact,refresh,change_version)
				VALUES (1,'check_run','["sha-1",9]',1,'{"status":"completed","app":200}',false,nextval('github_change'))`)
			if err != nil {
				t.Fatal(err)
			}
			v.clk.Advance(5 * time.Second)
			v.tick(v.e)
			want := map[bool]int{false: 0, true: 1}[on]
			if n := len(v.rounds()); n != want {
				t.Fatalf("rounds = %d 5 s after the fact, want %d", n, want)
			}
		})
	}
}
