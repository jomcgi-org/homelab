use super::*;
use crate::test_util::{identity, mesh_at, TestClock};
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering::SeqCst};
use std::sync::Arc;
use std::thread;

const TTL: Duration = Duration::from_secs(60);
const NOW: u64 = 1_000_000;
const FAR: u64 = u64::MAX;

fn ticket(epoch: u64, jti: &str, exp_ms: u64) -> Ticket {
    Ticket { epoch, jti: jti.into(), exp_ms }
}

fn noop() -> Cancel {
    Box::new(|_| {})
}

fn route(id: &str) -> Cut {
    Cut::Route { tenant_id: None, route_id: id.into() }
}

fn forward(mesh: &Mesh<TestClock>, monotonic: u64, wall: u64) {
    mesh.clock.monotonic.fetch_add(monotonic, SeqCst);
    mesh.clock.wall.fetch_add(wall, SeqCst);
}

#[test]
fn a_lease_never_returns_to_an_old_epoch() {
    let mesh = mesh_at(NOW);
    assert_eq!(mesh.redeem(&ticket(0, "j", NOW + 1)), Err(Refused::LeaseExpired));
    assert_eq!(mesh.lease(0, TTL), Err(LeaseError::StaleEpoch));
    assert_eq!(mesh.lease(5, Duration::from_millis(100)), Ok(0));
    mesh.grant_key("k".into(), [0; 32]);
    let _a = mesh.open(&ticket(5, "j", NOW + 1), identity("t", "r", "a", "h", FAR), noop()).unwrap();

    // A renewal extends the lease and never shortens it.
    assert_eq!(mesh.lease(5, Duration::from_millis(10)), Ok(0));
    forward(mesh, 99, 0);
    assert!(mesh.live());
    assert_eq!(mesh.lease(4, TTL), Err(LeaseError::StaleEpoch));
    assert_eq!(mesh.lease(5, Duration::from_millis(100)), Ok(0));
    forward(mesh, 99, 0);
    assert!(mesh.live() && !mesh.tick().lapsed);

    // A higher epoch ends the streams of the lower one and keeps the keys.
    assert_eq!(mesh.lease(6, Duration::from_millis(100)), Ok(1));
    assert_eq!((mesh.open_streams(), mesh.keys().len()), (0, 1));
    let refused = mesh.open(&ticket(5, "j", NOW + 1), identity("t", "r", "a", "h", FAR), noop()).err();
    assert_eq!(refused, Some(Refused::LeaseExpired));

    // A lapsed lease ends at the tick, or at a renewal that comes too late.
    let _b = mesh.open(&ticket(6, "j", NOW + 1), identity("t", "r", "a", "h", FAR), noop()).unwrap();
    forward(mesh, 100, 0);
    assert!(!mesh.live() && mesh.lookup("h").is_none());
    assert_eq!(mesh.lease(6, TTL), Err(LeaseError::Lapsed));
    assert_eq!((mesh.open_streams(), mesh.keys().len()), (0, 0));
    assert_eq!(mesh.lease(6, TTL), Err(LeaseError::StaleEpoch));
    assert_eq!(mesh.lease(7, Duration::from_millis(1)), Ok(0));
    forward(mesh, 1, 0);
    assert!(mesh.tick().lapsed && !mesh.tick().lapsed);
    assert_eq!(mesh.lease(8, Duration::MAX), Ok(0));
    assert!(mesh.live());
}

#[test]
fn a_replay_fails_even_when_the_clock_goes_back() {
    let mesh = mesh_at(NOW);
    mesh.lease(1, TTL).unwrap();
    let used = ticket(1, "j", NOW + 1000);
    assert_eq!(mesh.redeem(&used), Ok(()));
    assert_eq!(mesh.redeem(&used), Err(Refused::Replayed));
    forward(mesh, 1000, 1000);
    mesh.tick();
    assert!(lock(&mesh.state).redeemed.is_empty());
    assert_eq!(mesh.redeem(&used), Err(Refused::GrantExpired));
    mesh.clock.wall.store(NOW, SeqCst);
    assert_eq!(mesh.redeem(&used), Err(Refused::GrantExpired));
    assert_eq!(mesh.redeem(&ticket(1, "k", NOW + 1001)), Ok(()));
}

#[test]
fn the_replay_cache_is_bounded() {
    let mesh = mesh_at(NOW);
    mesh.lease(1, TTL).unwrap();
    for n in 0..MAX_REDEEMED {
        mesh.redeem(&ticket(1, &n.to_string(), NOW + 1)).unwrap();
    }
    assert_eq!(mesh.redeem(&ticket(1, "more", NOW + 5)), Err(Refused::Overloaded));
    assert_eq!(mesh.redeem(&ticket(1, "0", NOW + 1)), Err(Refused::Replayed));
    forward(mesh, 1, 1);
    mesh.tick();
    assert_eq!(mesh.redeem(&ticket(1, "more", NOW + 5)), Ok(()));
}

#[test]
fn a_cut_refuses_older_grants_only() {
    let who = || identity("t", "r", "a", "h", FAR);
    let some = |t: &str| Some(t.to_owned());
    let principal = |tenant_id, actor: &str| Cut::Principal { tenant_id, actor_uid: actor.into() };
    for (cut, hit) in [
        (Cut::All, true),
        (Cut::Tenant("t".into()), true),
        (Cut::Tenant("r".into()), false),
        (route("r"), true),
        (route("other"), false),
        (Cut::Route { tenant_id: some("t"), route_id: "r".into() }, true),
        (Cut::Route { tenant_id: some("u"), route_id: "r".into() }, false),
        (principal(None, "a"), true),
        (principal(some("t"), "a"), true),
        (principal(some("u"), "a"), false),
        (principal(None, "id-a"), false),
        (Cut::Stream(99), false),
    ] {
        // Before the cut: the stream ends. After it: the grant is dead.
        let mesh = mesh_at(NOW);
        mesh.lease(1, TTL).unwrap();
        let older = ticket(1, "j", NOW + MAX_HANDOFF_MS);
        let open = mesh.open(&older, who(), noop()).unwrap();
        assert_eq!(mesh.cut(cut.clone(), "test"), usize::from(hit), "{cut:?}");
        drop(open);
        assert_eq!(mesh.open(&older, who(), noop()).is_err(), hit, "{cut:?}");
        // The control plane minted this one after the cut.
        let newer = ticket(1, "k", NOW + MAX_HANDOFF_MS + 1);
        assert!(mesh.open(&newer, who(), noop()).is_ok(), "{cut:?}");
        forward(mesh, MAX_HANDOFF_MS, MAX_HANDOFF_MS);
        mesh.tick();
        assert!(lock(&mesh.state).cuts.is_empty());
    }
}

#[test]
fn too_many_cuts_refuse_every_older_grant() {
    let mesh = mesh_at(NOW);
    mesh.lease(1, TTL).unwrap();
    for n in 0..MAX_CUTS {
        mesh.cut(route(&n.to_string()), "test");
    }
    let open = |jti, exp| mesh.open(&ticket(1, jti, exp), identity("t", "r", "a", "h", FAR), noop()).map(|_| ());
    assert_eq!(open("a", NOW + MAX_HANDOFF_MS), Ok(()));
    mesh.cut(route("one more"), "test");
    assert_eq!(open("b", NOW + MAX_HANDOFF_MS), Err(Refused::Revoked));
    assert!(lock(&mesh.state).cuts.len() <= MAX_CUTS + 1);
}

#[test]
fn the_cut_counts_are_bounded_and_can_go_back() {
    let mesh = mesh_at(NOW);
    mesh.lease(1, TTL).unwrap();
    let cut = |reason: &str| {
        let grant = ticket(1, "j", FAR);
        let open = mesh.open(&grant, identity("t", "r", "a", "h", FAR), noop()).unwrap();
        assert_eq!(mesh.cut(Cut::Stream(open.id()), reason), 1);
    };
    cut(&"x".repeat(MAX_REASON_BYTES + 1));
    for n in 1..MAX_REASONS + 2 {
        cut(&n.to_string());
    }
    cut("1");
    let stats = mesh.take_stats();
    assert_eq!((stats.active_streams, stats.cuts.len()), (0, MAX_REASONS));
    assert_eq!((stats.cuts["other"], stats.cuts["1"]), (3, 2));
    assert!(mesh.take_stats().cuts.is_empty());
    cut("1");
    mesh.restore_stats(stats);
    assert_eq!(mesh.take_stats().cuts["1"], 3);
}

#[test]
fn a_cut_time_ends_with_the_stream_in_envoy() {
    let mesh = mesh_at(NOW);
    mesh.lease(1, TTL).unwrap();
    let open = |handle: &str, expires| {
        let grant = ticket(1, handle, FAR);
        mesh.open(&grant, identity("t", "r", "a", handle, expires), noop()).unwrap()
    };
    let (a, b, c, gone) = (open("a", FAR), open("b", FAR), open("c", NOW + 100), open("d", FAR));
    // A client that leaves is no cut.
    drop(gone);
    mesh.cut_since(Cut::Stream(a.id()), "test", Some(NOW - 40));
    mesh.cut(Cut::Stream(b.id()), "test");
    assert!(mesh.take_stats().cut_ms.is_empty());
    forward(mesh, 7, 7);
    drop(a);
    drop(b);
    // The time of an expiry starts at the expiry and not at its tick.
    forward(mesh, 103, 103);
    mesh.tick();
    drop(c);
    let stats = mesh.take_stats();
    assert_eq!(stats.cut_ms, [47, 7, 10]);
    assert!(lock(&mesh.state).cutting.is_empty() && mesh.take_stats().cut_ms.is_empty());

    // The other node of a revocation can have a clock that is ahead.
    let ahead = open("e", FAR);
    mesh.cut_since(Cut::All, "test", Some(FAR));
    drop(ahead);
    mesh.restore_stats(stats);
    assert_eq!(mesh.take_stats().cut_ms, [0, 47, 7, 10]);
    for _ in 0..MAX_CUT_TIMES + 1 {
        let ended = open("f", FAR);
        mesh.cut_since(Cut::Stream(ended.id()), "test", None);
    }
    assert_eq!(mesh.take_stats().cut_ms.len(), MAX_CUT_TIMES);
}

#[test]
fn each_warm_request_counts_once() {
    let mesh = mesh_at(NOW);
    for status in [100, 200, 200, 429, 599, 0, 99, 600, u16::MAX] {
        mesh.count_request(status);
    }
    let stats = mesh.take_stats();
    assert_eq!(stats.warm_requests, [(100, 1), (200, 2), (429, 1), (599, 1)].into());
    assert!(mesh.take_stats().warm_requests.is_empty());
    mesh.count_request(200);
    mesh.restore_stats(stats);
    assert_eq!(mesh.take_stats().warm_requests[&200], 3);
}

#[test]
fn credentials_expire_on_the_tick() {
    let mesh = mesh_at(NOW);
    mesh.lease(1, TTL).unwrap();
    let grant = ticket(1, "j", NOW + 5000);
    assert_eq!(mesh.open(&grant, identity("t", "r", "a", "h", NOW), noop()).err(), Some(Refused::CredentialExpired));
    let reasons = Arc::new(Mutex::new(vec![]));
    let record = |name: &'static str| -> Cancel {
        let reasons = reasons.clone();
        Box::new(move |reason| lock(&reasons).push((name, reason)))
    };
    let _a = mesh.open(&grant, identity("t", "r", "a", "a", NOW + 200), record("a")).unwrap();
    let _b = mesh.open(&grant, identity("t", "r", "a", "b", NOW + 700), record("b")).unwrap();
    assert_eq!(mesh.tick().next, Duration::from_millis(200));
    // The handle dies at the expiry, not at the tick after it.
    forward(mesh, 200, 200);
    assert!(mesh.lookup("a").is_none() && mesh.lookup("b").is_some());
    let tick = mesh.tick();
    assert_eq!((tick.expired_streams, tick.next), (1, Duration::from_millis(500)));
    assert_eq!(mesh.expire(), 1);
    assert_eq!(*lock(&reasons), [("a", Reason::CredentialExpired), ("b", Reason::LeaseExpired)]);
}

#[test]
fn a_closed_mesh_stays_closed() {
    let mesh = mesh_at(NOW);
    mesh.lease(1, TTL).unwrap();
    let grant = ticket(1, "j", NOW + 5000);
    let _a = mesh.open(&grant, identity("t", "r", "a", "h", FAR), noop()).unwrap();
    assert_eq!(mesh.close(), 1);
    assert_eq!(mesh.lease(2, TTL), Err(LeaseError::Closed));
    mesh.grant_key("k".into(), [0; 32]);
    assert!(mesh.keys().is_empty() && !mesh.live());
    assert_eq!(mesh.close(), 0);
}

// ---- comparison with a simple model ----

/// The rules without any index: lists, and a scan for every question.
#[derive(Default)]
struct Model {
    monotonic: u64,
    wall: u64,
    lease: Option<(u64, u64)>,
    top_epoch: u64,
    keys: Vec<String>,
    /// Every grant used in this epoch.
    used: Vec<String>,
    /// Every cut, with the time of it.
    cuts: Vec<(Cut, u64)>,
    open: Vec<(u64, Identity)>,
    ended: Vec<(u64, Reason)>,
    opened: u64,
}

impl Model {
    fn end(&mut self, reason: Reason, hit: impl Fn(&(u64, Identity)) -> bool) -> usize {
        let (hit, keep): (Vec<_>, Vec<_>) = std::mem::take(&mut self.open).into_iter().partition(hit);
        self.open = keep;
        self.ended.extend(hit.iter().map(|(id, _)| (*id, reason)));
        hit.len()
    }

    fn end_lease(&mut self) -> usize {
        self.lease = None;
        self.keys.clear();
        self.end(Reason::LeaseExpired, |_| true)
    }

    fn live(&self) -> Option<u64> {
        self.lease.filter(|(_, deadline)| self.monotonic < *deadline).map(|(epoch, _)| epoch)
    }

    fn lease(&mut self, epoch: u64, ttl: u64) -> Result<usize, LeaseError> {
        let deadline = self.monotonic + ttl;
        match self.lease {
            Some(_) if self.live().is_none() => {
                self.end_lease();
                Err(LeaseError::Lapsed)
            }
            Some((current, old)) if current == epoch => {
                self.lease = Some((epoch, old.max(deadline)));
                Ok(0)
            }
            _ if epoch <= self.top_epoch => Err(LeaseError::StaleEpoch),
            _ => {
                self.used.clear();
                self.top_epoch = epoch;
                self.lease = Some((epoch, deadline));
                Ok(self.end(Reason::LeaseExpired, |_| true))
            }
        }
    }

    fn redeem(&mut self, t: &Ticket) -> Result<(), Refused> {
        match self.live() {
            None => Err(Refused::LeaseExpired),
            Some(epoch) if epoch != t.epoch => Err(Refused::WrongEpoch),
            _ if t.exp_ms <= self.wall => Err(Refused::GrantExpired),
            _ if t.exp_ms > self.wall + MAX_HANDOFF_MS => Err(Refused::GrantTooLong),
            _ if self.used.contains(&t.jti) => Err(Refused::Replayed),
            _ => {
                self.used.push(t.jti.clone());
                Ok(())
            }
        }
    }

    fn open(&mut self, t: &Ticket, who: &Identity) -> Result<u64, Refused> {
        if self.live() != Some(t.epoch) {
            return Err(Refused::LeaseExpired);
        }
        if t.exp_ms <= self.wall {
            return Err(Refused::GrantExpired);
        }
        if who.expires_at_ms <= self.wall {
            return Err(Refused::CredentialExpired);
        }
        // Id 0 is no stream, so a stream cut matches nothing here.
        if self.cuts.iter().any(|(cut, at)| t.exp_ms <= at + MAX_HANDOFF_MS && cut.matches(0, who)) {
            return Err(Refused::Revoked);
        }
        if self.open.iter().any(|(_, other)| other.charge_handle == who.charge_handle) {
            return Err(Refused::HandleInUse);
        }
        self.opened += 1;
        self.open.push((self.opened, who.clone()));
        Ok(self.opened)
    }

    fn lookup(&self, handle: &str) -> Option<(u64, Identity)> {
        self.live()?;
        self.open.iter().find(|(_, who)| who.charge_handle == handle && self.wall < who.expires_at_ms).cloned()
    }
}

/// SplitMix64. The seed of a failure is in its message.
struct Random(u64);

impl Random {
    fn below(&mut self, n: u64) -> u64 {
        self.0 = self.0.wrapping_add(0x9e37_79b9_7f4a_7c15);
        let mut z = self.0;
        z = (z ^ (z >> 30)).wrapping_mul(0xbf58_476d_1ce4_e5b9);
        z = (z ^ (z >> 27)).wrapping_mul(0x94d0_49bb_1331_11eb);
        (z ^ (z >> 31)) % n
    }

    fn name(&mut self, prefix: &str, n: u64) -> String {
        format!("{prefix}{}", self.below(n))
    }
}

#[test]
fn matches_the_model_on_random_histories() {
    let mut outcomes: HashMap<String, usize> = HashMap::new();
    for seed in 0..3000 {
        let mut random = Random(seed);
        let mesh = mesh_at(NOW);
        let mut model = Model { wall: NOW, ..Model::default() };
        let ended = Arc::new(Mutex::new(vec![]));
        let mut guards: Vec<StreamGuard<TestClock>> = vec![];
        let mut granted: Vec<Ticket> = vec![];
        for step in 0..150 {
            let at = format!("seed {seed} step {step}");
            let mut note = |what: String| *outcomes.entry(what).or_default() += 1;
            match random.below(100) {
                0..10 => {
                    let epoch = (model.top_epoch + random.below(3)).saturating_sub(random.below(2));
                    let ttl = [300, 5000, 20_000, 60_000][random.below(4) as usize];
                    let result = mesh.lease(epoch, Duration::from_millis(ttl));
                    assert_eq!(result, model.lease(epoch, ttl), "lease {at}");
                    note(format!("lease {:?}", result.map(|_| ())));
                }
                10..12 => assert_eq!(mesh.expire(), model.end_lease(), "expire {at}"),
                12..15 => {
                    let kid = random.name("k", 4);
                    model.keys.retain(|k| *k != kid);
                    model.keys.push(kid.clone());
                    if model.keys.len() > MAX_KEYS {
                        model.keys.remove(0);
                    }
                    mesh.grant_key(kid, [0; 32]);
                }
                15..19 => {
                    let tenant_id = (random.below(2) == 0).then(|| random.name("t", 2));
                    let cut = match random.below(20) {
                        0 => Cut::All,
                        1 => Cut::Tenant(random.name("t", 2)),
                        2..8 => Cut::Route { tenant_id, route_id: random.name("r", 3) },
                        8..14 => Cut::Principal { tenant_id, actor_uid: random.name("a", 3) },
                        _ => Cut::Stream(model.opened.saturating_sub(random.below(4))),
                    };
                    let count = mesh.cut(cut.clone(), "test");
                    assert_eq!(count, model.end(Reason::Cut, |(id, who)| cut.matches(*id, who)), "cut {cut:?} {at}");
                    if !matches!(cut, Cut::Stream(_)) {
                        model.cuts.push((cut, model.wall));
                    }
                    note(format!("cut {}", count.min(2)));
                }
                19..35 => {
                    let (ms, skew) = (random.below(800), random.below(20));
                    forward(mesh, ms, ms + skew);
                    model.monotonic += ms;
                    model.wall += ms + skew;
                }
                35..45 => {
                    let tick = mesh.tick();
                    let lapsed = model.lease.is_some() && model.live().is_none();
                    if lapsed {
                        model.end_lease();
                    }
                    let wall = model.wall;
                    let expired = model.end(Reason::CredentialExpired, |(_, who)| who.expires_at_ms <= wall);
                    assert_eq!((tick.lapsed, tick.expired_streams), (lapsed, expired), "tick {at}");
                    note(format!("tick {lapsed} {}", expired.min(1)));
                }
                45..85 => {
                    // One in four is a replay of an earlier grant.
                    let grant = if !granted.is_empty() && random.below(4) == 0 {
                        granted[random.below(granted.len() as u64) as usize].clone()
                    } else {
                        let epoch = model.top_epoch.saturating_sub(random.below(8) / 7);
                        ticket(epoch, &format!("{step}"), model.wall + random.below(MAX_HANDOFF_MS + 100))
                    };
                    granted.push(grant.clone());
                    let redeemed = mesh.redeem(&grant);
                    assert_eq!(redeemed, model.redeem(&grant), "redeem {at}");
                    note(format!("redeem {redeemed:?}"));
                    // Something can happen between the two halves.
                    if random.below(20) == 0 {
                        let cut = route(&random.name("r", 3));
                        let count = mesh.cut(cut.clone(), "test");
                        assert_eq!(count, model.end(Reason::Cut, |(id, who)| cut.matches(*id, who)), "{at}");
                        model.cuts.push((cut, model.wall));
                    }
                    if redeemed.is_ok() {
                        let (tenant, route, actor) = (random.name("t", 2), random.name("r", 3), random.name("a", 3));
                        let expires = model.wall + random.below(6000) * random.below(8).min(1);
                        let who = identity(&tenant, &route, &actor, &random.name("h", 12), expires);
                        let expected = model.open(&grant, &who);
                        let (log, id) = (ended.clone(), model.opened);
                        let cancel: Cancel = Box::new(move |reason| lock(&log).push((id, reason)));
                        let result = mesh.open(&grant, who, cancel);
                        assert_eq!(result.as_ref().map(StreamGuard::id).map_err(|e| *e), expected, "open {at}");
                        note(format!("open {:?}", expected.map(|_| ())));
                        guards.extend(result);
                    }
                }
                85..93 if !guards.is_empty() => {
                    let guard = guards.swap_remove(random.below(guards.len() as u64) as usize);
                    model.open.retain(|(id, _)| *id != guard.id());
                }
                _ => {
                    let handle = random.name("h", 12);
                    let found = mesh.lookup(&handle);
                    assert_eq!(found, model.lookup(&handle), "lookup {at}");
                    note(format!("lookup {}", found.is_some()));
                }
            }
            assert_eq!(mesh.open_streams(), model.open.len(), "streams {at}");
            assert_eq!(mesh.live(), model.live().is_some(), "live {at}");
            let keys: Vec<String> = mesh.keys().into_iter().rev().map(|(kid, _)| kid).collect();
            assert_eq!(keys, model.keys, "keys {at}");
            // Each ended stream gets one cancel, and no other stream gets one.
            // The order inside one cut is free.
            let mut seen = lock(&ended).clone();
            seen.sort_by_key(|(id, _)| *id);
            let mut want = model.ended.clone();
            want.sort_by_key(|(id, _)| *id);
            assert_eq!(seen, want, "cancels {at}");
        }
        drop(guards);
        let state = lock(&mesh.state);
        assert!(state.streams.is_empty() && state.by_route.is_empty() && state.by_handle.is_empty() && state.by_expiry.is_empty());
    }
    // The comparison is worth something only if every outcome happened.
    for outcome in [
        "lease Ok(())", "lease Err(Lapsed)", "lease Err(StaleEpoch)", "cut 0", "cut 1", "cut 2", "tick true 0",
        "tick false 1", "redeem Ok(())", "redeem Err(LeaseExpired)", "redeem Err(WrongEpoch)",
        "redeem Err(GrantExpired)", "redeem Err(GrantTooLong)", "redeem Err(Replayed)", "open Ok(())",
        "open Err(Revoked)", "open Err(HandleInUse)", "open Err(CredentialExpired)", "lookup true", "lookup false",
    ] {
        assert!(outcomes.get(outcome).is_some_and(|n| *n >= 100), "{outcome} is rare: {outcomes:?}");
    }
}

// ---- real threads ----

#[test]
fn one_thread_wins_each_grant() {
    let mesh: Mesh = Mesh::default();
    mesh.lease(1, TTL).unwrap();
    let wins = AtomicUsize::new(0);
    for round in 0..500 {
        let grant = ticket(1, &format!("{round}"), mesh.clock.wall_ms() + 4000);
        thread::scope(|scope| {
            for _ in 0..4 {
                scope.spawn(|| wins.fetch_add(usize::from(mesh.redeem(&grant).is_ok()), SeqCst));
            }
        });
    }
    assert_eq!(wins.load(SeqCst), 500);
}

/// When a change returns, each matching stream of an older grant is cut or was
/// refused. Workers race with it, and each checks its own stream. `stamp` gets the
/// epoch and the time of a grant and tells its age. `change` returns the highest
/// stamp that it ended.
fn no_stream_misses(stamp: impl Fn(u64, u64) -> u64 + Sync, change: impl Fn(&Mesh, u64) -> u64) {
    let mesh: Mesh = Mesh::default();
    mesh.lease(1, TTL).unwrap();
    let (epoch, ended, checked) = (AtomicU64::new(1), AtomicU64::new(0), AtomicUsize::new(0));
    let stop = AtomicBool::new(false);
    thread::scope(|scope| {
        for worker in 0..4 {
            let (mesh, epoch, ended, checked, stop, stamp) = (&mesh, &epoch, &ended, &checked, &stop, &stamp);
            scope.spawn(move || {
                for n in 0u64.. {
                    if stop.load(SeqCst) {
                        break;
                    }
                    let cut = Arc::new(AtomicBool::new(false));
                    let flag = cut.clone();
                    let name = format!("{worker}-{n}");
                    let epoch = epoch.load(SeqCst);
                    let minted = mesh.clock.wall_ms();
                    let born = stamp(epoch, minted);
                    let grant = ticket(epoch, &name, minted + MAX_HANDOFF_MS);
                    if mesh.redeem(&grant).is_err() {
                        continue;
                    }
                    let cancel: Cancel = Box::new(move |_| flag.store(true, SeqCst));
                    let Ok(_guard) = mesh.open(&grant, identity("t", "r", "a", &name, FAR), cancel) else {
                        continue;
                    };
                    for _ in 0..5000 {
                        if ended.load(SeqCst) >= born {
                            assert!(cut.load(SeqCst), "a change missed a stream");
                            assert!(mesh.lookup(&name).is_none());
                            checked.fetch_add(1, SeqCst);
                            break;
                        }
                        std::hint::spin_loop();
                    }
                }
            });
        }
        for n in 2..3000 {
            ended.store(change(&mesh, n), SeqCst);
            thread::sleep(Duration::from_micros(50));
            if mesh.lease(n, TTL).is_ok() {
                epoch.store(n, SeqCst);
            }
            thread::sleep(Duration::from_micros(200));
        }
        stop.store(true, SeqCst);
    });
    assert!(checked.load(SeqCst) > 100, "only {} streams met a change", checked.load(SeqCst));
    assert_eq!(mesh.open_streams(), 0);
}

#[test]
fn no_stream_misses_an_expiry() {
    no_stream_misses(
        |epoch, _| epoch,
        |mesh, n| {
            mesh.expire();
            n - 1
        },
    );
}

#[test]
fn no_stream_misses_a_new_epoch() {
    no_stream_misses(
        |epoch, _| epoch,
        |mesh, n| {
            mesh.lease(n, TTL).unwrap();
            n - 1
        },
    );
}

#[test]
fn no_stream_misses_a_cut() {
    let cuts = [route("r"), Cut::Tenant("t".into()), Cut::All, Cut::Principal { tenant_id: None, actor_uid: "a".into() }];
    no_stream_misses(
        |_, minted| minted,
        |mesh, n| {
            let before = mesh.clock.wall_ms();
            mesh.cut(cuts[n as usize % cuts.len()].clone(), "test");
            before
        },
    );
}

// ---- the warm path ----

fn edges(version: u64, zones: &[(&str, u8)]) -> Arc<Policy> {
    let zones = zones.iter().map(|(from, bits)| (from.to_string(), HashMap::from([("oz".to_owned(), *bits)]))).collect();
    Arc::new(Policy { version, edges: HashMap::from([("t".to_owned(), zones)]) })
}

fn zoned(handle: &str, zone: &str) -> Identity {
    Identity { zone: zone.into(), ..identity("t", "r", "a", handle, FAR) }
}

#[test]
fn a_warm_stream_needs_the_lease_of_its_decision() {
    let mesh = mesh_at(NOW);
    let open = |epoch, handle| mesh.open_warm(epoch, identity("t", "r", "a", handle, NOW + 5), noop());
    assert_eq!((mesh.epoch(), open(0, "h").err()), (None, Some(Refused::LeaseExpired)));
    mesh.lease(1, TTL).unwrap();
    assert_eq!(mesh.epoch(), Some(1));
    let first = open(1, "h").unwrap();
    assert_eq!(mesh.lookup("h").unwrap().0, first.id());
    assert_eq!(open(1, "h").err(), Some(Refused::HandleInUse));
    // A cut from before the decision does not refuse it: the facts do.
    assert_eq!(mesh.cut(route("r"), "test"), 1);
    let second = open(1, "i").unwrap();
    drop((first, second));
    assert_eq!(mesh.open_streams(), 0);
    mesh.lease(2, TTL).unwrap();
    assert_eq!(open(1, "h").err(), Some(Refused::LeaseExpired));
    assert!(open(2, "h").is_ok());
    forward(mesh, 0, 5);
    assert_eq!(open(2, "h").err(), Some(Refused::CredentialExpired));
    mesh.expire();
    assert_eq!((mesh.epoch(), open(2, "h").err()), (None, Some(Refused::LeaseExpired)));
}

#[test]
fn a_policy_holds_for_open_streams_and_for_new_ones() {
    let mesh = mesh_at(NOW);
    mesh.lease(1, TTL).unwrap();
    let both = DISCOVER | ROUTE;
    let ended = Arc::new(AtomicUsize::new(0));
    let open = |handle: &str, zone: &str| {
        let ended = ended.clone();
        mesh.open(&ticket(1, handle, NOW + 1), zoned(handle, zone), Box::new(move |_| _ = ended.fetch_add(1, SeqCst)))
    };
    let streams = [open("a", "za").unwrap(), open("b", "zb").unwrap(), open("c", "zb").unwrap(), open("d", "zd").unwrap()];
    assert_eq!(mesh.policy(edges(1, &[("za", both), ("zb", both), ("zd", both)]), "p"), 0);
    // One of the two edges is not enough.
    assert_eq!(mesh.policy(edges(2, &[("za", both), ("zb", ROUTE), ("zd", DISCOVER)]), "p"), 3);
    assert_eq!(ended.load(SeqCst), 3);
    assert!(mesh.lookup("a").is_some() && mesh.lookup("b").is_none());
    // A grant from before it, and a warm request.
    assert_eq!(open("e", "zb").err(), Some(Refused::Revoked));
    assert_eq!(mesh.open_warm(1, zoned("f", "zb"), noop()).err(), Some(Refused::Revoked));
    // Without a zone of the owner, no edge is certain.
    let unknown = Identity { owner_zone: None, ..zoned("g", "za") };
    assert_eq!(mesh.open_warm(1, unknown, noop()).err(), Some(Refused::Revoked));
    assert_eq!(mesh.policy(edges(3, &[]), "p"), 1);
    drop(streams);
    // The policy ends with the lease.
    mesh.expire();
    mesh.lease(2, TTL).unwrap();
    assert!(mesh.open_warm(2, zoned("h", "zb"), noop()).is_ok());
    mesh.close();
    assert_eq!(mesh.policy(edges(4, &[]), "p"), 0);
}

#[test]
fn a_tombstone_keeps_the_later_expiry_and_its_place() {
    let mut stones = Tombstones::default();
    let hit = |stones: &Tombstones, seq, now| stones.hit("t", "r", seq, "a", now);
    assert_eq!(hit(&stones, 0, 0), Some(false));
    let first = stones.next();
    stones.put(route("r"), Some(10));
    let second = stones.next();
    assert_eq!((hit(&stones, first, 9), hit(&stones, second, 9), hit(&stones, first, 10)), (Some(true), Some(false), Some(false)));
    // A second one is newer than the route, and it does not shorten the first.
    stones.put(route("r"), Some(5));
    assert_eq!((hit(&stones, second, 9), hit(&stones, second, 10)), (Some(true), Some(false)));
    stones.put(route("r"), None);
    stones.put(route("r"), Some(5));
    stones.sweep(FAR);
    assert_eq!((stones.len(), hit(&stones, second, FAR)), (1, Some(true)));
}
