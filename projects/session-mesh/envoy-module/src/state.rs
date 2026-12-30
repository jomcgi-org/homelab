//! The lease, the grant keys and the registry of open streams.
//!
//! One mutex orders every change, so an admission and a cut never interleave:
//!
//! ```text
//! request:  redeem the grant (lease, epoch, replay)  -> open (lease, epoch, cuts, insert)
//! control:  end the lease, or record a cut           -> take the matching streams
//! ```
//!
//! A request reads the lease twice (MESH-8). If the change comes first, `open`
//! refuses. If `open` comes first, the change finds the stream and cuts it.
//!
//! A grant can be on its way to Envoy when a cut arrives. The cut therefore also
//! refuses each matching grant that existed at that time.
//!
//! The warm path has no grant. It decides from `Facts`, and it holds them until
//! its stream is in the registry:
//!
//! ```text
//! request:  [ read the facts -> decide -> open_warm ]
//! control:  [ change the facts ]  -> cut, or policy
//! ```
//!
//! So a stream of the old facts is in the registry before the cut looks for it.

#[cfg(loom)]
use loom::sync::{Mutex, MutexGuard, RwLock};
use std::collections::hash_map::Entry;
use std::collections::{BTreeMap, BTreeSet, HashMap};
#[cfg(not(loom))]
use std::sync::{Mutex, MutexGuard, RwLock};
use std::sync::atomic::{AtomicU64, Ordering::Relaxed};
use std::sync::{Arc, OnceLock, PoisonError};
use std::thread::Thread;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

/// The longest life of a grant, as `@handoff_ms` in `Mesh.StreamProxy`. A cut
/// uses it to know which grants are older than the cut.
pub const MAX_HANDOFF_MS: u64 = 5_000;
/// Two keys, so a new one can replace the old one without a refused request.
pub const MAX_KEYS: usize = 2;
/// Each bound is far above 5 seconds of traffic. Above it the module refuses.
pub const MAX_REDEEMED: usize = 1 << 17;
pub const MAX_CUTS: usize = 1 << 16;
/// Above it, a new reason counts as `other`.
pub const MAX_REASONS: usize = 32;
const MAX_REASON_BYTES: usize = 64;
/// The cut times of one `Stats`. The control plane reads lines of 64 KiB.
pub const MAX_CUT_TIMES: usize = 1_000;
/// The wall clock can move, so look at the credentials at least this often.
const MAX_TICK: Duration = Duration::from_secs(1);

pub type Key = [u8; 32];

/// Why a stream ends. The value goes through Envoy as an event id.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
#[repr(u64)]
pub enum Reason {
    LeaseExpired = 0,
    Cut = 1,
    CredentialExpired = 2,
}

impl Reason {
    /// The metric label of an end that no command asked for.
    fn label(self) -> &'static str {
        match self {
            Reason::LeaseExpired => "lease_expired",
            Reason::Cut => "revoked",
            Reason::CredentialExpired => "expired",
        }
    }
}

/// Asks the worker that owns a stream to end it.
pub type Cancel = Box<dyn Fn(Reason) + Send + Sync>;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Refused {
    LeaseExpired,
    WrongEpoch,
    GrantExpired,
    GrantTooLong,
    Replayed,
    Overloaded,
    Revoked,
    CredentialExpired,
    HandleInUse,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum LeaseError {
    /// The lease lapsed before this renewal arrived.
    Lapsed,
    /// The epoch is older than the current one, or its lease already ended.
    StaleEpoch,
    /// Envoy is about to exit.
    Closed,
}

/// The part of a grant that makes it valid once.
#[derive(Clone, Debug)]
pub struct Ticket {
    pub epoch: u64,
    pub jti: String,
    pub exp_ms: u64,
}

/// Who a stream belongs to. The meter reads this through its charge handle.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Identity {
    pub tenant_id: String,
    pub route_id: String,
    pub route_epoch: u64,
    pub owner_actor_uid: String,
    /// Only a policy reads it. The control plane sends one with the warm path.
    pub owner_zone: Option<String>,
    pub activation_id: Option<String>,
    pub runtime_ref: Option<String>,
    pub actor_id: String,
    pub actor_uid: String,
    pub zone: String,
    pub expires_at_ms: u64,
    pub charge_handle: String,
}

/// A cut without a tenant matches every tenant.
#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub enum Cut {
    All,
    Tenant(String),
    Route { tenant_id: Option<String>, route_id: String },
    Principal { tenant_id: Option<String>, actor_uid: String },
    Stream(u64),
}

impl Cut {
    fn matches(&self, id: u64, who: &Identity) -> bool {
        let tenant = |t: &Option<String>| t.as_ref().is_none_or(|t| *t == who.tenant_id);
        match self {
            Cut::All => true,
            Cut::Tenant(t) => *t == who.tenant_id,
            Cut::Route { tenant_id, route_id } => *route_id == who.route_id && tenant(tenant_id),
            Cut::Principal { tenant_id, actor_uid } => *actor_uid == who.actor_uid && tenant(tenant_id),
            Cut::Stream(stream) => *stream == id,
        }
    }
}

/// A `:discover` edge and a `:route` edge of the policy.
pub const DISCOVER: u8 = 1;
pub const ROUTE: u8 = 2;

/// The directed edges of one policy version, as in `Mesh.Policy`: tenant, from
/// zone, to zone, capabilities.
#[derive(Debug, Default, PartialEq, Eq)]
pub struct Policy {
    pub version: u64,
    pub edges: HashMap<String, HashMap<String, HashMap<String, u8>>>,
}

impl Policy {
    pub fn capabilities(&self, tenant: &str, from: &str, to: &str) -> u8 {
        self.edges.get(tenant).and_then(|t| t.get(from)).and_then(|f| f.get(to)).copied().unwrap_or(0)
    }

    fn permits(&self, who: &Identity) -> bool {
        let allowed = |zone: &String| self.capabilities(&who.tenant_id, &who.zone, zone) == DISCOVER | ROUTE;
        who.owner_zone.as_ref().is_some_and(allowed)
    }
}

#[derive(Debug)]
struct Tombstone {
    seq: u64,
    /// Without an expiry, it lasts until the lease ends.
    until_ms: Option<u64>,
}

impl Tombstone {
    fn live(&self, now_ms: u64) -> bool {
        self.until_ms.is_none_or(|until| now_ms < until)
    }
}

/// The tombstones of each name. One with a tenant hits only that tenant.
type Named = HashMap<String, Vec<(Option<String>, Tombstone)>>;

/// The revocations that outlast their cut. The control plane sends no route that
/// it denies. So a route that comes after the tombstone of its ID or its tenant
/// is a new grant, and the tombstone does not hit it.
///
/// Each request looks here, so a lookup borrows its names and makes no `Cut`.
#[derive(Debug, Default)]
pub struct Tombstones {
    seq: u64,
    tenants: Named,
    routes: Named,
    principals: Named,
    /// The tombstones of the three maps.
    len: usize,
    /// One did not fit, so no answer is certain.
    overflow: bool,
}

impl Tombstones {
    /// The next place in the order of routes and tombstones.
    pub fn next(&mut self) -> u64 {
        self.seq += 1;
        self.seq
    }

    pub fn put(&mut self, cut: Cut, until_ms: Option<u64>) {
        let seq = self.next();
        let (named, name, tenant) = match cut {
            Cut::Tenant(tenant) => (&mut self.tenants, tenant, None),
            Cut::Route { tenant_id, route_id } => (&mut self.routes, route_id, tenant_id),
            Cut::Principal { tenant_id, actor_uid } => (&mut self.principals, actor_uid, tenant_id),
            // `protocol.rs` refuses a tombstone of these, and no request has one.
            Cut::All | Cut::Stream(_) => return,
        };
        let old = named.get_mut(&name).and_then(|stones| stones.iter_mut().find(|(scope, _)| *scope == tenant));
        if let Some((_, stone)) = old {
            stone.seq = seq;
            // The later expiry wins, and none is the latest.
            stone.until_ms = stone.until_ms.zip(until_ms).map(|(a, b)| a.max(b));
        } else if self.len >= MAX_CUTS {
            self.overflow = true;
        } else {
            named.entry(name).or_default().push((tenant, Tombstone { seq, until_ms }));
            self.len += 1;
        }
    }

    /// Whether a tombstone hits this request. None if that is not certain.
    pub fn hit(&self, tenant: &str, route: &str, route_seq: u64, actor_uid: &str, now_ms: u64) -> Option<bool> {
        if self.overflow {
            return None;
        }
        // `after` is the place of the route. A principal has none.
        let hits = |named: &Named, name: &str, after: Option<u64>| {
            named.get(name).is_some_and(|stones| {
                stones.iter().any(|(scope, stone)| {
                    scope.as_deref().is_none_or(|scope| scope == tenant)
                        && stone.live(now_ms)
                        && after.is_none_or(|seq| stone.seq > seq)
                })
            })
        };
        Some(
            hits(&self.principals, actor_uid, None)
                || hits(&self.tenants, tenant, Some(route_seq))
                || hits(&self.routes, route, Some(route_seq)),
        )
    }

    pub fn sweep(&mut self, now_ms: u64) {
        let mut len = 0;
        for named in [&mut self.tenants, &mut self.routes, &mut self.principals] {
            named.retain(|_, stones| {
                stones.retain(|(_, stone)| stone.live(now_ms));
                len += stones.len();
                !stones.is_empty()
            });
        }
        self.len = len;
    }

    pub fn len(&self) -> usize {
        self.len
    }

    pub fn is_empty(&self) -> bool {
        self.len == 0
    }
}

/// What the warm path decides from. See the top of this file for the order.
pub struct Facts<S>(RwLock<S>);

impl<S: Default> Default for Facts<S> {
    fn default() -> Self {
        Facts::new(S::default())
    }
}

impl<S> Facts<S> {
    pub fn new(facts: S) -> Self {
        Facts(RwLock::new(facts))
    }

    /// `decide` must open the stream before it returns.
    pub fn read<R>(&self, decide: impl FnOnce(&S) -> R) -> R {
        decide(&self.0.read().unwrap_or_else(PoisonError::into_inner))
    }

    /// The caller must cut the streams of the old facts after this.
    pub fn change<R>(&self, change: impl FnOnce(&mut S) -> R) -> R {
        change(&mut self.0.write().unwrap_or_else(PoisonError::into_inner))
    }
}

pub trait Clock: Send + Sync {
    /// Milliseconds that never go back. For the lease.
    fn monotonic_ms(&self) -> u64;
    /// Unix time in milliseconds. For grants and credentials.
    fn wall_ms(&self) -> u64;
}

pub struct SystemClock(Instant);

impl Default for SystemClock {
    fn default() -> Self {
        SystemClock(Instant::now())
    }
}

impl Clock for SystemClock {
    fn monotonic_ms(&self) -> u64 {
        self.0.elapsed().as_millis() as u64
    }

    fn wall_ms(&self) -> u64 {
        SystemTime::now().duration_since(UNIX_EPOCH).unwrap_or_default().as_millis() as u64
    }
}

struct Stream {
    /// The warm path shares it with its decision.
    identity: Arc<Identity>,
    cancel: Cancel,
}

#[derive(Default)]
struct State {
    closed: bool,
    /// The deadline of a live lease, on the monotonic clock.
    deadline: Option<u64>,
    /// The epoch of the live lease, or of the last one. It never goes back.
    epoch: u64,
    keys: Vec<(String, Key)>,

    /// The id and the expiry of each used grant of this epoch.
    redeemed: HashMap<String, u64>,
    /// The latest expiry that a sweep removed from `redeemed`. No grant up to it
    /// is valid again, even after the wall clock goes back.
    swept_exp_ms: u64,
    /// The policy of the control plane. Without one, it cuts the streams itself.
    policy: Option<Arc<Policy>>,
    /// Each recent cut, with the latest expiry of a grant that is older than it.
    cuts: HashMap<Cut, u64>,

    last_id: u64,
    streams: HashMap<u64, Stream>,
    /// The start of each cut that Envoy did not complete yet, on the wall clock.
    /// No id is here and in `streams`.
    cutting: HashMap<u64, u64>,
    by_route: HashMap<String, BTreeSet<u64>>,
    by_handle: HashMap<String, u64>,
    by_expiry: BTreeSet<(u64, u64)>,
}

impl State {
    fn live(&self, now: u64) -> bool {
        self.deadline.is_some_and(|deadline| now < deadline)
    }

    fn take(&mut self, id: u64) -> Option<Stream> {
        let stream = self.streams.remove(&id)?;
        let who = &stream.identity;
        self.by_handle.remove(&who.charge_handle);
        self.by_expiry.remove(&(who.expires_at_ms, id));
        if let Some(ids) = self.by_route.get_mut(&who.route_id) {
            ids.remove(&id);
            if ids.is_empty() {
                self.by_route.remove(&who.route_id);
            }
        }
        Some(stream)
    }

    /// Takes a stream that its guard still holds. The guard ends the cut.
    fn cut(&mut self, id: u64, since: u64) -> Option<Stream> {
        let stream = self.take(id)?;
        self.cutting.insert(id, since);
        Some(stream)
    }

    fn cut_all(&mut self, since: u64) -> Vec<Stream> {
        self.by_route.clear();
        self.by_handle.clear();
        self.by_expiry.clear();
        self.cutting.extend(self.streams.keys().map(|id| (*id, since)));
        self.streams.drain().map(|(_, stream)| stream).collect()
    }

    fn end_lease(&mut self, since: u64) -> Vec<Stream> {
        self.deadline = None;
        self.keys.clear();
        self.policy = None;
        self.cut_all(since)
    }

    fn sweep(&mut self, wall: u64) {
        let mut swept = self.swept_exp_ms;
        self.redeemed.retain(|_, exp| {
            let keep = *exp > wall;
            if !keep {
                swept = swept.max(*exp);
            }
            keep
        });
        self.swept_exp_ms = swept;
        self.cuts.retain(|_, until| *until > wall);
    }

    /// Puts a stream into the registry. `soon` is true if the watchdog must wake.
    fn insert(&mut self, identity: Arc<Identity>, cancel: Cancel, wall: u64) -> Result<(u64, bool), Refused> {
        if identity.expires_at_ms <= wall {
            return Err(Refused::CredentialExpired);
        }
        if self.policy.as_ref().is_some_and(|policy| !policy.permits(&identity)) {
            return Err(Refused::Revoked);
        }
        let Entry::Vacant(handle) = self.by_handle.entry(identity.charge_handle.clone()) else {
            return Err(Refused::HandleInUse);
        };
        self.last_id += 1;
        let id = self.last_id;
        handle.insert(id);
        let expires = identity.expires_at_ms;
        self.by_route.entry(identity.route_id.clone()).or_default().insert(id);
        self.by_expiry.insert((expires, id));
        self.streams.insert(id, Stream { identity, cancel });
        let soon = expires - wall < MAX_TICK.as_millis() as u64 && self.by_expiry.first() == Some(&(expires, id));
        Ok((id, soon))
    }

    /// Whether a cut came after the grant with this expiry.
    fn revoked(&self, who: &Identity, exp_ms: u64) -> bool {
        // Almost every request finds no cut here.
        !self.cuts.is_empty() && {
            let (tenant, route, actor) = (&who.tenant_id, &who.route_id, &who.actor_uid);
            let some = Some(tenant.clone());
            [
                Cut::All,
                Cut::Tenant(tenant.clone()),
                Cut::Route { tenant_id: None, route_id: route.clone() },
                Cut::Route { tenant_id: some.clone(), route_id: route.clone() },
                Cut::Principal { tenant_id: None, actor_uid: actor.clone() },
                Cut::Principal { tenant_id: some, actor_uid: actor.clone() },
            ]
            .iter()
            .any(|cut| self.cuts.get(cut).is_some_and(|until| exp_ms <= *until))
        }
    }
}

/// For the metrics of the control plane.
#[derive(Debug, PartialEq, Eq)]
pub struct Stats {
    pub active_streams: usize,
    /// The streams that a cut ended since the last `take_stats`, by reason. A
    /// stream that its client or its upstream ended does not count.
    pub cuts: BTreeMap<String, u64>,
    /// The requests that the control plane did not see, by HTTP status.
    pub warm_requests: BTreeMap<u16, u64>,
    /// The time of each cut in milliseconds, from its cause to the end of the
    /// stream in Envoy. At most `MAX_CUT_TIMES`.
    pub cut_ms: Vec<u64>,
}

#[derive(Default)]
struct Counts {
    cuts: BTreeMap<String, u64>,
    cut_ms: Vec<u64>,
}

impl Counts {
    fn add_times(&mut self, times: &[u64]) {
        let room = MAX_CUT_TIMES.saturating_sub(self.cut_ms.len());
        self.cut_ms.extend(times.iter().take(room));
    }
}

const FIRST_STATUS: u16 = 100;
const STATUSES: usize = 500;

pub struct Tick {
    /// This tick ended a lease that nobody renewed.
    pub lapsed: bool,
    pub expired_streams: usize,
    /// The next tick is due after this time.
    pub next: Duration,
}

pub struct Mesh<C: Clock = SystemClock> {
    clock: C,
    state: Mutex<State>,
    /// False after `close`. A cut holds it while it calls into Envoy.
    may_cancel: Mutex<bool>,
    /// The cuts of the next `Stats`. No request uses it, only the end of a cut.
    counts: std::sync::Mutex<Counts>,
    /// The `warm_requests` of the next `Stats`, without a lock.
    requests: [AtomicU64; STATUSES],
    watchdog: OnceLock<Thread>,
}

impl Default for Mesh {
    fn default() -> Self {
        Self::with_clock(SystemClock::default())
    }
}

fn count(counts: &mut BTreeMap<String, u64>, reason: &str, streams: u64) {
    if let Some(total) = counts.get_mut(reason) {
        *total += streams;
    } else {
        let known = counts.len() < MAX_REASONS && reason.len() <= MAX_REASON_BYTES;
        *counts.entry(if known { reason } else { "other" }.into()).or_default() += streams;
    }
}

fn lock<T>(mutex: &Mutex<T>) -> MutexGuard<'_, T> {
    mutex.lock().unwrap_or_else(PoisonError::into_inner)
}

impl<C: Clock> Mesh<C> {
    /// Starts with no lease, so every request fails until the first one.
    pub fn with_clock(clock: C) -> Self {
        Mesh {
            clock,
            state: Mutex::new(State::default()),
            may_cancel: Mutex::new(true),
            counts: Default::default(),
            requests: std::array::from_fn(|_| AtomicU64::new(0)),
            watchdog: OnceLock::new(),
        }
    }

    /// Runs after the change is complete: a handle is dead before its worker acts.
    fn cancel(&self, taken: Vec<Stream>, reason: Reason, label: &str) -> usize {
        if !taken.is_empty() {
            count(&mut self.counts().cuts, label, taken.len() as u64);
            let may_cancel = lock(&self.may_cancel);
            if *may_cancel {
                taken.iter().for_each(|stream| (stream.cancel)(reason));
            }
        }
        taken.len()
    }

    /// An end that no command asked for.
    fn end(&self, taken: Vec<Stream>, reason: Reason) -> usize {
        self.cancel(taken, reason, reason.label())
    }

    fn counts(&self) -> std::sync::MutexGuard<'_, Counts> {
        self.counts.lock().unwrap_or_else(PoisonError::into_inner)
    }

    // ---- control ----

    /// The third key replaces the oldest one. The same id replaces its own key.
    pub fn grant_key(&self, kid: String, key: Key) {
        let mut state = lock(&self.state);
        if state.closed {
            return;
        }
        state.keys.retain(|(id, _)| *id != kid);
        if state.keys.len() == MAX_KEYS {
            state.keys.remove(0);
        }
        state.keys.push((kid, key));
    }

    /// Starts or renews a lease. After a lease ended, only a higher epoch starts
    /// one, so no older grant is valid again. A higher epoch also ends a live
    /// lease. It keeps the keys, because a grant names its epoch.
    pub fn lease(&self, epoch: u64, ttl: Duration) -> Result<usize, LeaseError> {
        let (result, taken) = {
            let mut state = lock(&self.state);
            let (now, wall) = (self.clock.monotonic_ms(), self.clock.wall_ms());
            let deadline = now.saturating_add(ttl.as_millis().try_into().unwrap_or(u64::MAX));
            if state.closed {
                (Err(LeaseError::Closed), vec![])
            } else if state.deadline.is_some() && !state.live(now) {
                (Err(LeaseError::Lapsed), state.end_lease(wall))
            } else if state.deadline.is_some() && epoch == state.epoch {
                state.deadline = state.deadline.max(Some(deadline));
                (Ok(()), vec![])
            } else if epoch <= state.epoch {
                (Err(LeaseError::StaleEpoch), vec![])
            } else {
                let taken = state.cut_all(wall);
                state.epoch = epoch;
                state.deadline = Some(deadline);
                // These belong to grants of the old epoch.
                state.redeemed.clear();
                state.swept_exp_ms = 0;
                (Ok(()), taken)
            }
        };
        let count = self.end(taken, Reason::LeaseExpired);
        if result.is_ok() {
            self.wake();
        }
        result.map(|()| count)
    }

    /// Ends the lease, forgets the keys and cuts every stream.
    pub fn expire(&self) -> usize {
        let taken = lock(&self.state).end_lease(self.clock.wall_ms());
        self.end(taken, Reason::LeaseExpired)
    }

    /// The control plane gives the reason, and it only counts.
    pub fn cut(&self, cut: Cut, reason: &str) -> usize {
        self.cut_since(cut, reason, None)
    }

    /// `since` is the time of the revocation, or none for now. It only counts.
    pub fn cut_since(&self, cut: Cut, reason: &str, since: Option<u64>) -> usize {
        let taken: Vec<Stream> = {
            let mut state = lock(&self.state);
            let wall = self.clock.wall_ms();
            let ids: Vec<u64> = match &cut {
                Cut::Stream(id) => vec![*id],
                Cut::Route { route_id, .. } => state
                    .by_route
                    .get(route_id)
                    .into_iter()
                    .flatten()
                    .copied()
                    .filter(|id| cut.matches(*id, &state.streams[id].identity))
                    .collect(),
                _ => state.streams.iter().filter(|(id, s)| cut.matches(**id, &s.identity)).map(|(id, _)| *id).collect(),
            };
            // A stream id exists only after the grant, so it needs no record.
            if !matches!(cut, Cut::Stream(_)) {
                let until = wall.saturating_add(MAX_HANDOFF_MS);
                // Without room for the record, refuse every grant of now.
                let full = state.cuts.len() >= MAX_CUTS && !state.cuts.contains_key(&cut);
                let last = state.cuts.entry(if full { Cut::All } else { cut }).or_default();
                *last = until.max(*last);
            }
            ids.into_iter().filter_map(|id| state.cut(id, since.unwrap_or(wall))).collect()
        };
        self.cancel(taken, Reason::Cut, reason)
    }

    /// Replaces the policy and cuts only the streams that lost an edge. A grant
    /// from before it must pass the new policy too.
    pub fn policy(&self, policy: Arc<Policy>, reason: &str) -> usize {
        let taken: Vec<Stream> = {
            let mut state = lock(&self.state);
            if state.closed {
                return 0;
            }
            let ids: Vec<u64> =
                state.streams.iter().filter(|(_, s)| !policy.permits(&s.identity)).map(|(id, _)| *id).collect();
            state.policy = Some(policy);
            let wall = self.clock.wall_ms();
            ids.into_iter().filter_map(|id| state.cut(id, wall)).collect()
        };
        self.cancel(taken, Reason::Cut, reason)
    }

    /// Counts a request that the control plane does not see.
    pub fn count_request(&self, status: u16) {
        if let Some(requests) = self.requests.get(usize::from(status.wrapping_sub(FIRST_STATUS))) {
            requests.fetch_add(1, Relaxed);
        }
    }

    /// Hands out each count once. If the caller cannot deliver them, it gives
    /// them back with `restore_stats`.
    pub fn take_stats(&self) -> Stats {
        let active_streams = self.open_streams();
        let counts = std::mem::take(&mut *self.counts());
        let requests = (FIRST_STATUS..).zip(self.requests.iter().map(|requests| requests.swap(0, Relaxed)));
        let warm_requests = requests.filter(|(_, count)| *count > 0).collect();
        Stats { active_streams, cuts: counts.cuts, warm_requests, cut_ms: counts.cut_ms }
    }

    pub fn restore_stats(&self, stats: Stats) {
        let mut counts = self.counts();
        stats.cuts.iter().for_each(|(reason, streams)| count(&mut counts.cuts, reason, *streams));
        counts.add_times(&stats.cut_ms);
        for (status, count) in stats.warm_requests {
            self.requests[usize::from(status - FIRST_STATUS)].fetch_add(count, Relaxed);
        }
    }

    /// The stream of a charge handle, until that stream ends.
    pub fn lookup(&self, handle: &str) -> Option<(u64, Identity)> {
        let state = lock(&self.state);
        let id = *state.by_handle.get(handle)?;
        let who = &state.streams[&id].identity;
        let live = state.live(self.clock.monotonic_ms()) && self.clock.wall_ms() < who.expires_at_ms;
        live.then(|| (id, Identity::clone(who)))
    }

    /// Ends a lapsed lease and the streams of expired credentials.
    pub fn tick(&self) -> Tick {
        let (lapsed, dead, expired, next) = {
            let mut state = lock(&self.state);
            let (now, wall) = (self.clock.monotonic_ms(), self.clock.wall_ms());
            let lapsed = state.deadline.is_some() && !state.live(now);
            let dead = if lapsed { state.end_lease(wall) } else { vec![] };
            let mut expired = vec![];
            while let Some((at, id)) = state.by_expiry.first().copied().filter(|(at, _)| *at <= wall) {
                expired.extend(state.cut(id, at));
            }
            state.sweep(wall);
            let lease = state.deadline.map(|deadline| deadline - now);
            let credential = state.by_expiry.first().map(|(at, _)| at - wall);
            let next = lease.into_iter().chain(credential).map(Duration::from_millis).fold(MAX_TICK, Duration::min);
            (lapsed, dead, expired, next)
        };
        self.end(dead, Reason::LeaseExpired);
        let expired_streams = self.end(expired, Reason::CredentialExpired);
        Tick { lapsed, expired_streams, next }
    }

    /// Cuts every stream and admits nothing again. When this returns, no cut
    /// runs and none starts, so Envoy can destroy its worker dispatchers.
    pub fn close(&self) -> usize {
        let taken = {
            let mut state = lock(&self.state);
            state.closed = true;
            state.end_lease(self.clock.wall_ms())
        };
        let count = self.end(taken, Reason::LeaseExpired);
        *lock(&self.may_cancel) = false;
        count
    }

    /// The thread that calls `tick`. An earlier deadline wakes it.
    pub fn set_watchdog(&self, thread: Thread) {
        let _ = self.watchdog.set(thread);
    }

    fn wake(&self) {
        if let Some(thread) = self.watchdog.get() {
            thread.unpark();
        }
    }

    // ---- requests ----

    pub fn live(&self) -> bool {
        self.epoch().is_some()
    }

    /// The epoch of the live lease.
    pub fn epoch(&self) -> Option<u64> {
        let state = lock(&self.state);
        state.live(self.clock.monotonic_ms()).then_some(state.epoch)
    }

    pub fn wall_ms(&self) -> u64 {
        self.clock.wall_ms()
    }

    /// The newest key first.
    pub fn keys(&self) -> Vec<(String, Key)> {
        lock(&self.state).keys.iter().rev().cloned().collect()
    }

    /// Uses up a grant. The caller must verify its signature first.
    pub fn redeem(&self, ticket: &Ticket) -> Result<(), Refused> {
        let mut state = lock(&self.state);
        let wall = self.clock.wall_ms();
        if !state.live(self.clock.monotonic_ms()) {
            return Err(Refused::LeaseExpired);
        }
        if ticket.epoch != state.epoch {
            return Err(Refused::WrongEpoch);
        }
        if ticket.exp_ms <= wall || ticket.exp_ms <= state.swept_exp_ms {
            // A replay after the sweep comes here.
            return Err(Refused::GrantExpired);
        }
        if ticket.exp_ms - wall > MAX_HANDOFF_MS {
            return Err(Refused::GrantTooLong);
        }
        if state.redeemed.contains_key(&ticket.jti) {
            return Err(Refused::Replayed);
        }
        if state.redeemed.len() >= MAX_REDEEMED {
            return Err(Refused::Overloaded);
        }
        state.redeemed.insert(ticket.jti.clone(), ticket.exp_ms);
        Ok(())
    }

    /// Registers the stream of a redeemed grant. The guard removes it, on every
    /// path, exactly once.
    pub fn open(
        &self,
        ticket: &Ticket,
        identity: impl Into<Arc<Identity>>,
        cancel: Cancel,
    ) -> Result<StreamGuard<'_, C>, Refused> {
        let identity = identity.into();
        let (id, soon) = {
            let mut state = lock(&self.state);
            let wall = self.clock.wall_ms();
            if !state.live(self.clock.monotonic_ms()) || ticket.epoch != state.epoch {
                return Err(Refused::LeaseExpired);
            }
            // A sweep forgets a cut only after every grant that is older than it.
            if ticket.exp_ms <= wall {
                return Err(Refused::GrantExpired);
            }
            if identity.expires_at_ms <= wall {
                return Err(Refused::CredentialExpired);
            }
            if state.revoked(&identity, ticket.exp_ms) {
                return Err(Refused::Revoked);
            }
            state.insert(identity, cancel, wall)?
        };
        Ok(self.guard(id, soon))
    }

    /// Registers a stream of the warm path. The caller must still hold the facts
    /// of its decision, and `epoch` is the lease from before the decision.
    pub fn open_warm(
        &self,
        epoch: u64,
        identity: impl Into<Arc<Identity>>,
        cancel: Cancel,
    ) -> Result<StreamGuard<'_, C>, Refused> {
        let identity = identity.into();
        let (id, soon) = {
            let mut state = lock(&self.state);
            if !state.live(self.clock.monotonic_ms()) || epoch != state.epoch {
                return Err(Refused::LeaseExpired);
            }
            let wall = self.clock.wall_ms();
            state.insert(identity, cancel, wall)?
        };
        Ok(self.guard(id, soon))
    }

    fn guard(&self, id: u64, soon: bool) -> StreamGuard<'_, C> {
        if soon {
            self.wake();
        }
        StreamGuard { mesh: self, id }
    }

    pub fn open_streams(&self) -> usize {
        lock(&self.state).streams.len()
    }
}

pub struct StreamGuard<'a, C: Clock = SystemClock> {
    mesh: &'a Mesh<C>,
    id: u64,
}

impl<C: Clock> StreamGuard<'_, C> {
    pub fn id(&self) -> u64 {
        self.id
    }
}

impl<C: Clock> Drop for StreamGuard<'_, C> {
    fn drop(&mut self) {
        let (stream, cut) = {
            let mut state = lock(&self.mesh.state);
            // A cut can have taken the stream already. Ids are never used again.
            let stream = state.take(self.id);
            let cut = if stream.is_none() { state.cutting.remove(&self.id) } else { None };
            (stream, cut)
        };
        drop(stream);
        if let Some(since) = cut {
            let time = self.mesh.clock.wall_ms().saturating_sub(since);
            self.mesh.counts().add_times(&[time]);
        }
    }
}

#[cfg(all(test, not(loom)))]
#[path = "state_test.rs"]
mod tests;

#[cfg(all(test, loom))]
#[path = "state_loom_test.rs"]
mod loom_tests;
