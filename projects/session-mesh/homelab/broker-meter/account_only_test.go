// invariant: FACT-12
package main

import (
	"context"
	"crypto/ed25519"
	"slices"
	"strings"
	"testing"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
)

const appScope = "tenant=t1/atespace=apps"

// appCall is one call of the actor "worker" in the atespace. An empty user
// leaves out the user subject.
type appCall struct {
	id, atespace, user string
	units              uint64
	subjects           []chargeSubject // replaces the subjects when set
}

func (a appCall) claims() chargeClaims {
	c := testClaims()
	c.JTI, c.Limits = "jti-"+a.id, []chargeLimit{{cash, 1000}}
	c.Subjects = []chargeSubject{{"tenant", "t1"}, {"atespace", a.atespace}}
	if a.user != "" {
		c.Subjects = append(c.Subjects, chargeSubject{"user", a.user})
	}
	c.Subjects = append(c.Subjects, chargeSubject{"actor", "worker"}, chargeSubject{"actor_uid", "uid1"})
	if a.subjects != nil {
		c.Subjects = a.subjects
	}
	return c
}

func (a appCall) request(t *testing.T, key ed25519.PrivateKey) (context.Context, *meshv1.ReserveRequest) {
	t.Helper()
	c := a.claims()
	q := request()
	q.RequestId, q.Jti, q.JtiCap, q.MinUnits, q.RequestedUnits, q.Subjects = "r-"+a.id, nil, nil, a.units, a.units, nil
	for _, s := range c.Subjects {
		q.Subjects = append(q.Subjects, &meshv1.Subject{Kind: s.Kind, Id: s.ID})
	}
	raw := signed(t, key, "k", "mesh-charge+jwt", "EdDSA", c)
	return metadata.NewIncomingContext(t.Context(), metadata.Pairs("x-mesh-charge-token", raw)), q
}

// settlement registers the call and then ends it with its cost.
func settlement(g *meshv1.ReserveResponse, subjects []*meshv1.Subject, id string, spent uint64) (register, final *meshv1.SettleRequest) {
	register = &meshv1.SettleRequest{
		ReservationId: g.ReservationId, FencingEpoch: g.FencingEpoch, SettleSeq: 1,
		AuthorizedThroughUnits: g.GrantedUnits, UnresolvedAttemptIds: []string{"attempt-" + id},
	}
	event := tokens("usage-" + id)
	event.AttemptId, event.Subjects = "attempt-"+id, subjects
	return register, &meshv1.SettleRequest{
		ReservationId: g.ReservationId, FencingEpoch: g.FencingEpoch, SettleSeq: 2, Final: true,
		SpentUnits: spent, AuthorizedThroughUnits: g.GrantedUnits, UsageEvents: []*meshv1.UsageEvent{event},
	}
}

func setupApps(t *testing.T) (*fixture, func(appCall) (*meshv1.ReserveResponse, context.Context, *meshv1.ReserveRequest, error)) {
	t.Helper()
	f := setup(t)
	key, set := keyPair(t, "k")
	verifier, err := newChargeVerifier(set, "")
	if err != nil {
		t.Fatal(err)
	}
	f.verifier, f.accountOnly = verifier, []string{"apps"}
	f.store.available = map[string]int64{"tenant=t1": 1000, appScope: 250, "tenant=t1/atespace=other": 1000}
	f.store.defaultUserDailyBudget = map[string]int64{appScope: 100}
	return f, func(a appCall) (*meshv1.ReserveResponse, context.Context, *meshv1.ReserveRequest, error) {
		ctx, q := a.request(t, key)
		g, err := f.Reserve(ctx, q)
		return g, ctx, q, err
	}
}

func TestAccountOnlyCallDebitsTheUser(t *testing.T) {
	f, reserve := setupApps(t)
	want := func(tenant, scope, user int64) {
		t.Helper()
		got := []int64{f.store.available["tenant=t1"], f.store.available[appScope], f.store.available[appScope+"/user=ada"]}
		if !slices.Equal(got, []int64{tenant, scope, user}) {
			t.Fatalf("available = %v, want %v", got, []int64{tenant, scope, user})
		}
	}
	g, ctx, q, err := reserve(appCall{id: "1", atespace: "apps", user: "ada", units: 60})
	code(t, err, codes.OK)
	want(940, 190, 40)
	if again, err := f.Reserve(ctx, q); err != nil || again.ReservationId != g.ReservationId {
		t.Fatalf("replay = %v, %v", again, err)
	}
	want(940, 190, 40)

	register, final := settlement(g, q.Subjects, "1", 25)
	for _, step := range []*meshv1.SettleRequest{register, final, final} {
		_, err = f.Settle(ctx, step)
		code(t, err, codes.OK)
	}
	want(975, 225, 75)
	if f.store.reserves != 0 || len(f.store.closed) != 0 {
		t.Fatalf("an account-only call reached FACT-12: %d reserves, closed %v", f.store.reserves, f.store.closed)
	}
	if len(f.out) != 1 || f.out[0].Tokens.GetOutputTokens() != 12 ||
		!slices.ContainsFunc(f.out[0].Subjects, func(s *meshv1.Subject) bool { return s.Kind == "user" && s.Id == "ada" }) {
		t.Fatalf("usage = %+v", f.out)
	}

	// The user account is empty before the atespace account, and the reverse for
	// a third user. A refusal debits nothing.
	_, _, _, err = reserve(appCall{id: "2", atespace: "apps", user: "ada", units: 76})
	wantRefusal(t, err, refusedUserAccount)
	want(975, 225, 75)
	for _, user := range []string{"bob", "cyd"} {
		_, _, _, err = reserve(appCall{id: user, atespace: "apps", user: user, units: 100})
		code(t, err, codes.OK)
	}
	_, _, _, err = reserve(appCall{id: "3", atespace: "apps", user: "dee", units: 26})
	wantRefusal(t, err, refusedBudget)
	want(775, 25, 75)
	if _, ok := f.store.available[appScope+"/user=dee"]; ok {
		t.Fatal("a refused call opened an account")
	}
}

func TestAccountOnlyLeaseExpiry(t *testing.T) {
	for _, dispatched := range []bool{false, true} {
		f, reserve := setupApps(t)
		g, ctx, q, err := reserve(appCall{id: "1", atespace: "apps", user: "ada", units: 60})
		code(t, err, codes.OK)
		left := int64(100)
		if dispatched {
			register, _ := settlement(g, q.Subjects, "1", 0)
			_, err = f.Settle(ctx, register)
			code(t, err, codes.OK)
			left = 40 // an unknown outcome keeps its estimate
		}
		f.now = func() time.Time { return time.Now().Add(time.Minute) }
		// Nothing in FACT-12 can close this call.
		f.store.settleErr = unavailable
		code(t, f.sweep(t.Context()), codes.OK)
		if got := f.store.available[appScope+"/user=ada"]; got != left {
			t.Fatalf("dispatched=%t: user has %d, want %d", dispatched, got, left)
		}
	}
}

// Without the user, or in another atespace, FACT-12 still decides.
func TestOtherCallsStillNeedAGrant(t *testing.T) {
	for name, call := range map[string]appCall{
		"no user":          {id: "1", atespace: "apps", units: 10},
		"another atespace": {id: "1", atespace: "other", user: "ada", units: 10},
	} {
		t.Run(name, func(t *testing.T) {
			f, reserve := setupApps(t)
			// This account exists, so that only the grant can refuse the call.
			f.store.available["tenant=t1/atespace=other/user=ada"] = 1000
			f.store.deny = true
			_, _, _, err := reserve(call)
			code(t, err, codes.ResourceExhausted)
			f.store.deny = false
			_, _, _, err = reserve(call)
			code(t, err, codes.OK)
			if f.store.reserves != 1 {
				t.Fatalf("FACT-12 calls = %d", f.store.reserves)
			}
		})
	}
}

func TestAccountOnlyNeedsOneUserBelowTheAtespace(t *testing.T) {
	tenant, scope, user, actor := chargeSubject{"tenant", "t1"}, chargeSubject{"atespace", "apps"}, chargeSubject{"user", "ada"}, chargeSubject{"actor", "worker"}
	for name, subjects := range map[string][]chargeSubject{
		"two users":             {tenant, scope, user, {"user", "bob"}, actor},
		"the same user twice":   {tenant, scope, user, user, actor},
		"the user comes first":  {tenant, user, scope, actor},
		"an extra kind":         {tenant, scope, {"team", "x"}, user, actor},
		"a zone names the apps": {tenant, {"zone", "apps"}, user, actor},
	} {
		t.Run(name, func(t *testing.T) {
			f, reserve := setupApps(t)
			_, _, _, err := reserve(appCall{id: "1", units: 10, subjects: subjects})
			code(t, err, codes.InvalidArgument)
			if len(f.store.records) != 0 || f.store.available["tenant=t1"] != 1000 {
				t.Fatal("a refused call changed the ledger")
			}
		})
	}
	// A default of zero closes the atespace for each user.
	f, reserve := setupApps(t)
	f.store.available[appScope+"/user=ada"] = 1000
	f.store.defaultUserDailyBudget = nil
	_, _, _, err := reserve(appCall{id: "1", atespace: "apps", user: "ada", units: 10})
	wantRefusal(t, err, refusedBudget)
}

func TestOpaqueList(t *testing.T) {
	if got, err := opaqueList("f", ""); err != nil || got != nil {
		t.Fatalf("empty list = %v, %v", got, err)
	}
	if got, err := opaqueList("f", "one,two"); err != nil || !slices.Equal(got, []string{"one", "two"}) {
		t.Fatalf("list = %v, %v", got, err)
	}
	for _, bad := range []string{",", "one,", "one, two", "*", "a/b", "192.0.2.1", `a"b`} {
		if got, err := opaqueList("f", bad); err == nil || !strings.Contains(err.Error(), "--f ") {
			t.Errorf("%q = %v, %v", bad, got, err)
		}
	}
}
