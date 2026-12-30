//! The warm path: the decision of `Mesh.Ingress.ExtAuthz` for a request that
//! needs no lookup, no wake and no page.
//!
//! ```text
//! evaluate(request, snapshot, now) -> FastAllow       open the stream, forward
//!                                  -> Deny            answer now
//!                                  -> FallbackToBeam  ask the control plane
//! ```
//!
//! Each thread caches the claims of verified cookies, the digests of bearer tokens
//! that had a caller, and short pseudonym inputs with their results. Each bearer
//! request still looks for its caller in the snapshot, and each cookie still needs
//! its key there, the issuer and time that is left. The module may only allow
//! or deny when `ExtAuthz` gives the same answer for the same facts. In each other
//! case it falls back, also for a request that it cannot read.
//! `conformance_test.rs` and `fast_path_conformance_test.exs` run the same vectors
//! on both sides.

use crate::control::random;
use crate::headers::{identity_headers, private_request_header, request_path, valid_value, visible_ascii};
use crate::state::{Cut, Identity, Policy, Tombstones, DISCOVER, ROUTE};
use base64::alphabet;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::engine::{DecodePaddingMode, Engine, GeneralPurpose, GeneralPurposeConfig};
use ed25519_dalek::{Signature, VerifyingKey};
use hmac::{Hmac, KeyInit, Mac};
use serde::de::{DeserializeSeed, MapAccess, SeqAccess, Visitor};
use serde::{Deserialize, Deserializer};
use sha2::Sha256;
use std::cell::RefCell;
use std::collections::HashMap;
use std::net::SocketAddr;
use std::ops::Deref;
use std::rc::Rc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;

/// Above it, the module does not keep a caller, and the control plane decides.
pub const MAX_CALLERS: usize = 10_000;
/// Above it, a thread forgets its good cookies and checks each one again.
const MAX_VERIFIED: usize = 4_096;
/// Above it, a thread forgets its digests of tokens and computes each one again.
const MAX_DIGESTS: usize = 4_096;
/// Above it, a thread forgets its pseudonyms and computes each one again.
const MAX_PSEUDONYMS: usize = 4_096;
/// Longer encoded terms get a pseudonym without a cache entry.
const MAX_PSEUDONYM_TERM_BYTES: usize = 512;

const SESSION: &str = "__Host-mesh-session";
const EMBED_SESSION: &str = "__Host-mesh-embed-session";
const OAUTH_TX: &str = "__Host-mesh-oauth-tx";
const COOKIE_TYPE: &str = "mesh-session+jwt";

/// `Base.url_decode64(_, padding: false)` takes padding and loose last bits.
const LENIENT: GeneralPurpose = GeneralPurpose::new(
    &alphabet::URL_SAFE,
    GeneralPurposeConfig::new()
        .with_decode_padding_mode(DecodePaddingMode::Indifferent)
        .with_decode_allow_trailing_bits(true),
);

/// Key bytes that no log line can show.
#[derive(Clone, Default, PartialEq, Eq)]
pub struct Hidden(pub Vec<u8>);

impl std::fmt::Debug for Hidden {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Hidden")
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum UpstreamMode {
    Cluster,
    OriginalDst,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum RouteIdFormat {
    Hex,
    Words,
}

/// The part of the ingress configuration that a decision reads.
#[derive(Debug, PartialEq, Eq)]
pub struct Config {
    pub enabled: bool,
    pub sandbox_domain: String,
    pub auth_host: String,
    pub shard: String,
    pub route_id_format: RouteIdFormat,
    pub named_routes_enabled: bool,
    pub mesh_issuer: String,
    pub interstitial_enabled: bool,
    pub caller_cache_ttl_ms: u64,
    pub endpoint_swr_ms: u64,
    pub pseudonym_key: Hidden,
    pub caller_cache_key: Hidden,
    pub local_dev_only: bool,
    pub upstream_mode: UpstreamMode,
}

/// A live route that the control plane may serve. It never sends a route that
/// Envoy cannot serve, such as one with a path in its upstream URL.
#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
pub struct Route {
    pub route_id: String,
    pub hostname: Option<String>,
    pub shard: Option<String>,
    pub tenant_id: String,
    pub owner_actor_uid: Option<String>,
    pub owner_zone: Option<String>,
    pub route_epoch: u64,
    pub activation_id: Option<String>,
    pub runtime_ref: Option<String>,
    pub upstream_addr: Option<SocketAddr>,
    pub parked: bool,
    pub allow_iframe_embed: bool,
    pub interstitial_enabled: bool,
    pub allow_principals: Option<Vec<String>>,
    pub allow_zones: Option<Vec<String>>,
    pub allow_groups: Option<Vec<String>>,
    /// Tenant, owner and generation of an alias.
    pub owner_binding: Option<(String, String, u64)>,
    pub binding_id: String,
    pub csp: String,
    /// A static route has no expiry.
    pub endpoint_expires_at_ms: Option<u64>,
    /// The place of this route in the order of routes and tombstones.
    #[serde(skip)]
    pub seq: u64,
}

#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
pub struct Principal {
    pub tenant_id: String,
    pub actor_id: String,
    pub actor_uid: String,
    pub zone: String,
    pub groups: Vec<String>,
    pub expires_at_ms: u64,
}

#[derive(Debug, PartialEq, Eq)]
pub struct Caller {
    pub principal: Principal,
    pub until_ms: u64,
}

/// A MAC that already has the blocks of its key. A request copies it, so it does
/// not hash the key again.
#[derive(Default)]
struct Keyed(Option<(Hidden, Hmac<Sha256>, u64)>);

impl Keyed {
    fn new(key: &Hidden) -> Self {
        static NEXT: AtomicU64 = AtomicU64::new(0);
        Keyed(Some((key.clone(), hmac(&key.0), NEXT.fetch_add(1, Ordering::Relaxed))))
    }

    /// The number of this MAC, which no other one gets. None if it has another
    /// key than `key`.
    fn id(&self, key: &Hidden) -> Option<u64> {
        self.0.as_ref().filter(|(own, ..)| own == key).map(|(.., id)| *id)
    }

    /// A MAC with `key`, also if this one has another key.
    fn start(&self, key: &Hidden) -> Hmac<Sha256> {
        match &self.0 {
            Some((own, mac, _)) if own == key => mac.clone(),
            _ => hmac(&key.0),
        }
    }
}

pub type Jwks = HashMap<String, VerifyingKey>;

/// Everything that the control plane told this module. It is empty without a
/// lease.
#[derive(Default)]
pub struct Snapshot {
    pub config: Option<Config>,
    pub jwks: Jwks,
    pub policy: Option<Arc<Policy>>,
    pub routes: HashMap<String, Route>,
    pub tombstones: Tombstones,
    pub callers: Callers,
    /// For the two keys of `config`. They end with the lease, as the keys do.
    caller_mac: Keyed,
    pseudonym_mac: Keyed,
}

impl Snapshot {
    pub fn put_route(&mut self, mut route: Route) {
        route.seq = self.tombstones.next();
        self.routes.insert(route.route_id.clone(), route);
    }

    pub fn replace_routes(&mut self, routes: Vec<Route>) {
        self.routes.clear();
        routes.into_iter().for_each(|route| self.put_route(route));
    }

    /// Also drops the routes that it hits, so none of them comes back when the
    /// tombstone expires.
    pub fn tombstone(&mut self, cut: Cut, until_ms: Option<u64>) {
        match &cut {
            Cut::Tenant(tenant) => self.routes.retain(|_, route| route.tenant_id != *tenant),
            Cut::Route { tenant_id, route_id } => {
                let same = |route: &Route| tenant_id.as_ref().is_none_or(|tenant| *tenant == route.tenant_id);
                if self.routes.get(route_id).is_some_and(same) {
                    self.routes.remove(route_id);
                }
            }
            _ => {}
        }
        self.tombstones.put(cut, until_ms);
    }

    /// The digest of a caller is a MAC with the key of its configuration.
    pub fn configure(&mut self, config: Config) {
        if self.config.as_ref().is_some_and(|old| old.caller_cache_key != config.caller_cache_key) {
            self.callers.clear();
        }
        self.caller_mac = Keyed::new(&config.caller_cache_key);
        self.pseudonym_mac = Keyed::new(&config.pseudonym_key);
        self.config = Some(config);
    }

    pub fn put_caller(&mut self, digest: [u8; 32], caller: Caller, now_ms: u64) {
        if self.callers.len() >= MAX_CALLERS {
            self.callers.retain(|_, caller| caller.until_ms > now_ms);
        }
        if self.callers.len() < MAX_CALLERS {
            self.callers.insert(digest, caller);
        }
    }

    /// Forgets what no request can use any more.
    pub fn sweep(&mut self, now_ms: u64) {
        self.callers.retain(|_, caller| caller.until_ms > now_ms);
        self.tombstones.sweep(now_ms);
    }
}

pub struct RequestMeta<'a> {
    /// The epoch of the live lease.
    pub epoch: Option<u64>,
    pub method: &'a str,
    pub authority: &'a str,
    /// The path with its query.
    pub target: &'a str,
    pub headers: &'a [(&'a [u8], &'a [u8])],
    /// Fresh random bytes for the charge handle and the trace.
    pub nonce: &'a [u8; 48],
}

#[derive(Debug, PartialEq, Eq)]
pub enum CookieRewrite {
    Keep,
    Remove,
    Set(String),
}

#[derive(Debug, PartialEq, Eq)]
pub struct FastDecision {
    /// The registry of streams keeps it too, so a warm request makes its texts once.
    pub identity: Arc<Identity>,
    pub user: String,
    pub groups: String,
    pub traceparent: String,
    pub cookie: CookieRewrite,
    pub host: String,
    pub address: Option<SocketAddr>,
    pub csp: String,
    pub trigger_swr_refresh: bool,
}

/// The names that `strip?` of `Headers.sanitize_request/4` has. A decision
/// gives each of them a new value, or none.
pub fn replaced_request_header(name: &[u8]) -> bool {
    private_request_header(name) || matches!(name, b"x-mesh-user" | b"x-mesh-groups" | b"traceparent")
}

impl FastDecision {
    /// Whether the request loses this header. This and `headers` are the rewrite
    /// of `Headers.sanitize_request/4`. The caller also removes and sets the
    /// headers that select an upstream.
    pub fn strips(&self, name: &[u8]) -> bool {
        replaced_request_header(name) || (self.cookie != CookieRewrite::Keep && name == b"cookie")
    }

    /// The headers that the request gets.
    pub fn headers(&self) -> Vec<(&'static str, String)> {
        let mut headers = identity_headers(&self.identity);
        headers.push(("x-mesh-user", self.user.clone()));
        headers.push(("x-mesh-groups", self.groups.clone()));
        headers.push(("traceparent", self.traceparent.clone()));
        if let CookieRewrite::Set(cookie) = &self.cookie {
            headers.push(("cookie", cookie.clone()));
        }
        headers
    }
}

#[derive(Debug, PartialEq, Eq)]
pub struct Denial {
    pub status: u16,
    pub body: &'static str,
    /// For the access log.
    pub details: &'static str,
}

/// The headers of each denial of `ExtAuthz` that the warm path can give.
pub const DENY_HEADERS: [(&str, &str); 1] = [("x-robots-tag", "noindex")];

#[derive(Debug, PartialEq, Eq)]
pub enum Verdict {
    FastAllow(Box<FastDecision>),
    FallbackToBeam,
    Deny(Denial),
}

impl From<Denial> for Verdict {
    fn from(denial: Denial) -> Self {
        Verdict::Deny(denial)
    }
}

const UNAVAILABLE: Denial = Denial { status: 503, body: "lease expired", details: "mesh_lease_expired" };
const UNAUTHORIZED: Denial = Denial { status: 401, body: "unauthorized", details: "mesh_unauthorized" };
const BAD_ORIGIN: Denial = Denial { status: 403, body: "forbidden", details: "mesh_bad_origin" };
const FORBIDDEN: Denial = Denial { status: 403, body: "forbidden", details: "mesh_forbidden" };
const NOT_FOUND: Denial = Denial { status: 404, body: "not found", details: "mesh_not_found" };

/// The way out of `decide` before an allow.
struct Stop(Verdict);

impl From<Denial> for Stop {
    fn from(denial: Denial) -> Self {
        Stop(denial.into())
    }
}

const FALLBACK: Stop = Stop(Verdict::FallbackToBeam);

pub fn evaluate(request: &RequestMeta, snapshot: &Snapshot, now_ms: u64) -> Verdict {
    match decide(request, snapshot, now_ms) {
        Ok(decision) => Verdict::FastAllow(Box::new(decision)),
        Err(Stop(verdict)) => verdict,
    }
}

fn decide(request: &RequestMeta, snapshot: &Snapshot, now_ms: u64) -> Result<FastDecision, Stop> {
    if request.epoch.is_none() {
        return Err(UNAVAILABLE.into());
    }
    let config = snapshot.config.as_ref().filter(|config| config.enabled).ok_or(FALLBACK)?;
    let policy = snapshot.policy.as_deref().ok_or(FALLBACK)?;
    let (host, port) = split_authority(request.authority).ok_or(FALLBACK)?;
    if host == config.sandbox_domain || request_path(request.target).starts_with("/.mesh/") {
        return Err(FALLBACK);
    }
    let seen = Seen::read(request.headers).ok_or(FALLBACK)?;

    match mesh_issuer_auth(&seen.authorization, &config.mesh_issuer) {
        Some(false) => {}
        Some(true) => return Err(UNAUTHORIZED.into()),
        None => return Err(FALLBACK),
    }
    let cookie = mesh_cookie(&seen.cookie).map_err(|DuplicateCookie| UNAUTHORIZED)?;
    let login;
    let (principal, session): (&Principal, Option<&Session>) = match seen.bearer[..] {
        [] => {
            let (name, token) = cookie.ok_or(FALLBACK)?;
            login = verify_cookie(token, &snapshot.jwks, &config.mesh_issuer, now_ms).ok_or(FALLBACK)?;
            if login.session.embed != (name == EMBED_SESSION) {
                return Err(FALLBACK);
            }
            (&login.principal, Some(&login.session))
        }
        [bearer] => {
            let token = bearer_token(bearer).ok_or(UNAUTHORIZED)?;
            (cached_caller(token, config, snapshot, now_ms).ok_or(FALLBACK)?, None)
        }
        _ => return Err(UNAUTHORIZED.into()),
    };

    let websocket = websocket_upgrade(request.method, &seen.upgrade);
    if session.is_some() {
        let scheme = if config.local_dev_only { "http" } else { "https" };
        if !origin_ok(request.method, websocket, &seen.origin, scheme, host, port) {
            return Err(BAD_ORIGIN.into());
        }
    }
    let name = parse_host(host, config).ok_or(NOT_FOUND)?;
    if session.is_some_and(|session| session.route_id != name.route_id) {
        return Err(UNAUTHORIZED.into());
    }

    let hit = |tenant: &str, seq| snapshot.tombstones.hit(tenant, name.route_id, seq, &principal.actor_uid, now_ms);
    let Some(route) = snapshot.routes.get(name.route_id) else {
        // The control plane can know a route that this module does not.
        return Err(if hit(&principal.tenant_id, 0) == Some(true) { NOT_FOUND.into() } else { FALLBACK });
    };
    // Only the control plane can wake a sandbox.
    if route.parked {
        return Err(FALLBACK);
    }
    let owner = route.owner_actor_uid.as_deref().filter(|uid| !uid.is_empty()).ok_or(NOT_FOUND)?;
    if route.hostname.as_deref() != Some(host)
        || name.shard.is_some_and(|shard| route.shard.as_deref() != Some(shard))
        || principal.tenant_id != route.tenant_id
    {
        return Err(NOT_FOUND.into());
    }
    match hit(&route.tenant_id, route.seq) {
        Some(false) => {}
        Some(true) => return Err(NOT_FOUND.into()),
        None => return Err(FALLBACK),
    }
    let zone = route.owner_zone.as_deref().unwrap_or_default();
    let capabilities = policy.capabilities(&route.tenant_id, &principal.zone, zone);
    if capabilities & DISCOVER == 0 {
        return Err(NOT_FOUND.into());
    }
    if let Some(session) = session {
        // The control plane sends a browser to sign in again.
        if session.owner_binding != route.owner_binding {
            return Err(FALLBACK);
        }
        if session.embed && !route.allow_iframe_embed {
            return Err(UNAUTHORIZED.into());
        }
    }
    let groups = shared_groups(route, principal);
    if capabilities & ROUTE == 0 || !audience(route, principal, groups.is_some()) {
        return Err(FORBIDDEN.into());
    }

    let trigger_swr_refresh = match route.endpoint_expires_at_ms {
        Some(expiry) if now_ms >= expiry.saturating_add(config.endpoint_swr_ms) => return Err(FALLBACK),
        Some(expiry) => now_ms >= expiry,
        None => false,
    };
    if route.interstitial_enabled && config.interstitial_enabled && browser_navigation(request.method, websocket, &seen) {
        return Err(FALLBACK);
    }
    let address = match config.upstream_mode {
        UpstreamMode::Cluster => None,
        UpstreamMode::OriginalDst => Some(route.upstream_addr.ok_or(FALLBACK)?),
    };

    let groups = groups.unwrap_or_default();
    let activation = route.activation_id.as_deref().unwrap_or_default();
    let usable = visible_ascii(&route.route_id)
        && visible_ascii(owner)
        && valid_value(activation)
        && valid_value(&groups)
        && !route.csp.is_empty()
        && valid_value(&route.csp);
    if !usable {
        return Err(FALLBACK);
    }
    let caller = [&route.binding_id, &principal.tenant_id, &principal.actor_id].map(String::as_str);
    Ok(FastDecision {
        user: known_pseudonym(&snapshot.pseudonym_mac, &config.pseudonym_key, caller),
        groups,
        traceparent: traceparent(&request.nonce[24..40], &request.nonce[40..]),
        cookie: strip_mesh_cookies(&seen.cookie),
        host: host.to_owned(),
        address,
        csp: route.csp.clone(),
        trigger_swr_refresh,
        identity: Arc::new(Identity {
            tenant_id: route.tenant_id.clone(),
            route_id: route.route_id.clone(),
            route_epoch: route.route_epoch,
            owner_actor_uid: owner.to_owned(),
            owner_zone: route.owner_zone.clone(),
            activation_id: route.activation_id.clone(),
            runtime_ref: route.runtime_ref.clone(),
            actor_id: principal.actor_id.clone(),
            actor_uid: principal.actor_uid.clone(),
            zone: principal.zone.clone(),
            expires_at_ms: principal.expires_at_ms,
            charge_handle: URL_SAFE_NO_PAD.encode(&request.nonce[..24]),
        }),
    })
}

// ---- headers ----

use crate::headers::any_byte;

/// The values of one header. Almost every header has one, which needs no heap.
#[derive(Default)]
enum Values<'a> {
    #[default]
    Empty,
    One([&'a str; 1]),
    Many(Vec<&'a str>),
}

impl<'a> Values<'a> {
    fn push(&mut self, value: &'a str) {
        match self {
            Values::Empty => *self = Values::One([value]),
            Values::One([first]) => *self = Values::Many(vec![*first, value]),
            Values::Many(values) => values.push(value),
        }
    }
}

impl<'a> Deref for Values<'a> {
    type Target = [&'a str];

    fn deref(&self) -> &Self::Target {
        match self {
            Values::Empty => &[],
            Values::One(value) => value,
            Values::Many(values) => values,
        }
    }
}

/// The headers that a decision reads, in their order.
#[derive(Default)]
struct Seen<'a> {
    authorization: Values<'a>,
    bearer: Values<'a>,
    cookie: Values<'a>,
    origin: Values<'a>,
    upgrade: Values<'a>,
    accept: Values<'a>,
    content_type: Values<'a>,
}

impl<'a> Seen<'a> {
    /// None if one of them is not ASCII. The two sides could trim it differently.
    fn read(headers: &[(&'a [u8], &'a [u8])]) -> Option<Self> {
        let mut seen = Seen::default();
        for (name, value) in headers {
            let values = match *name {
                b"authorization" => &mut seen.authorization,
                b"x-mesh-authorization" => &mut seen.bearer,
                b"cookie" => &mut seen.cookie,
                b"origin" => &mut seen.origin,
                b"upgrade" => &mut seen.upgrade,
                b"accept" => &mut seen.accept,
                b"content-type" => &mut seen.content_type,
                _ => continue,
            };
            values.push(std::str::from_utf8(value).ok().filter(|value| value.is_ascii())?);
        }
        Some(seen)
    }
}

// `\s` of PCRE.
fn space(c: char) -> bool {
    matches!(c, ' ' | '\t'..='\r')
}

/// `space` of a byte. No byte of a longer character is one.
fn space_byte(b: u8) -> bool {
    (b == b' ') | (b'\t'..=b'\r').contains(&b)
}

/// `Headers.reject_mesh_issuer_auth?/2`. None if the token has a JSON that only
/// the control plane can judge.
fn mesh_issuer_auth(values: &[&str], issuer: &str) -> Option<bool> {
    for part in values.iter().flat_map(|value| value.split(',')) {
        let part = part.trim_matches(space);
        let Some((scheme, token)) = part.split_once(space) else { continue };
        let token = token.trim_start_matches(space);
        if !scheme.eq_ignore_ascii_case("bearer") || any_byte(token, space_byte) {
            continue;
        }
        let mut parts = token.split('.');
        let (Some(header), Some(payload), Some(_), None) = (parts.next(), parts.next(), parts.next(), parts.next()) else {
            continue;
        };
        if header.is_empty() || payload.is_empty() {
            continue;
        }
        let Ok(json) = LENIENT.decode(payload) else { continue };
        match names_issuer(&json, issuer) {
            Ok(true) => return Some(true),
            Ok(false) => {}
            // Text that is no JSON at all is an opaque token. The readers differ
            // only on odd JSON, such as a very deep one.
            Err(_) if json.first().is_some_and(|b| b" \t\r\n{".contains(b)) => return None,
            Err(_) => {}
        }
    }
    Some(false)
}

/// Whether the JSON is an object with this issuer in `iss`.
fn names_issuer(json: &[u8], issuer: &str) -> serde_json::Result<bool> {
    let mut json = serde_json::Deserializer::from_slice(json);
    let named = Look::Claims(issuer).deserialize(&mut json)?;
    json.end()?;
    Ok(named)
}

/// Looks for one text in a JSON. It takes the same steps as the reader of a
/// `serde_json::Value`, so it refuses the same texts, but it keeps no value.
#[derive(Clone, Copy)]
enum Look<'a> {
    /// An object with this text in its last `iss`.
    Claims(&'a str),
    /// This text.
    Text(&'a str),
    /// Any value. It is never a hit.
    Any,
}

impl<'de> DeserializeSeed<'de> for Look<'_> {
    type Value = bool;

    fn deserialize<D: Deserializer<'de>>(self, value: D) -> Result<bool, D::Error> {
        value.deserialize_any(self)
    }
}

impl<'de> Visitor<'de> for Look<'_> {
    type Value = bool;

    fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("any JSON value")
    }

    fn visit_unit<E>(self) -> Result<bool, E> {
        Ok(false)
    }

    fn visit_bool<E>(self, _: bool) -> Result<bool, E> {
        Ok(false)
    }

    fn visit_u64<E>(self, _: u64) -> Result<bool, E> {
        Ok(false)
    }

    fn visit_i64<E>(self, _: i64) -> Result<bool, E> {
        Ok(false)
    }

    fn visit_f64<E>(self, _: f64) -> Result<bool, E> {
        Ok(false)
    }

    fn visit_str<E>(self, text: &str) -> Result<bool, E> {
        Ok(matches!(self, Look::Text(wanted) if wanted == text))
    }

    fn visit_seq<A: SeqAccess<'de>>(self, mut items: A) -> Result<bool, A::Error> {
        while items.next_element_seed(Look::Any)?.is_some() {}
        Ok(false)
    }

    fn visit_map<A: MapAccess<'de>>(self, mut fields: A) -> Result<bool, A::Error> {
        let mut named = false;
        while let Some(is_issuer) = fields.next_key_seed(Look::Text("iss"))? {
            match self {
                Look::Claims(issuer) if is_issuer => named = fields.next_value_seed(Look::Text(issuer))?,
                _ => {
                    fields.next_value_seed(Look::Any)?;
                }
            }
        }
        Ok(named)
    }
}

/// `~r/\ABearer[ \t]+([^\s,]+)\z/i`
fn bearer_token(value: &str) -> Option<&str> {
    let (scheme, rest) = value.split_at_checked(6)?;
    let token = rest.trim_start_matches([' ', '\t']);
    let ok = scheme.eq_ignore_ascii_case("bearer")
        && token.len() < rest.len()
        && !token.is_empty()
        && !any_byte(token, |b| space_byte(b) | (b == b','));
    ok.then_some(token)
}

#[derive(Debug, PartialEq, Eq)]
struct DuplicateCookie;

fn is_mesh_cookie(name: &str) -> bool {
    const PREFIX: &str = "__host-mesh-";
    name.trim().get(..PREFIX.len()).is_some_and(|start| start.eq_ignore_ascii_case(PREFIX))
}

/// `Browser.extract_mesh_cookie/2`
fn mesh_cookie<'a>(values: &[&'a str]) -> Result<Option<(&'a str, &'a str)>, DuplicateCookie> {
    let mut found = None;
    for pair in values.iter().flat_map(|value| value.split(';')) {
        let (name, value) = pair.trim().split_once('=').unwrap_or((pair.trim(), ""));
        let name = name.trim();
        if !is_mesh_cookie(name) || name == OAUTH_TX {
            continue;
        }
        if found.replace((name, value)).is_some() {
            return Err(DuplicateCookie);
        }
    }
    Ok(found.filter(|(name, _)| [SESSION, EMBED_SESSION].contains(name)))
}

/// True if the `Cookie` fields have two sessions, or cookies that look like one.
/// `ext_authz` cannot see this, because Envoy joins the fields with a comma there.
pub fn duplicate_mesh_cookie(values: &[Vec<u8>]) -> bool {
    let values: Vec<_> = values.iter().map(|value| String::from_utf8_lossy(value)).collect();
    mesh_cookie(&values.iter().map(|value| value.as_ref()).collect::<Vec<&str>>()).is_err()
}

/// `Headers.strip_mesh_cookies/1`, on the joined header. None if it has no mesh
/// cookie, and empty if it has nothing else.
pub fn without_mesh_cookies(values: &[impl AsRef<[u8]>]) -> Option<Vec<u8>> {
    let parts = || values.iter().flat_map(|value| value.as_ref().split(|b| *b == b';').enumerate());
    let is_mesh = |part: &[u8]| {
        let name = part.split(|b| *b == b'=').next().unwrap_or_default();
        is_mesh_cookie(&String::from_utf8_lossy(name))
    };
    if !parts().any(|(_, part)| is_mesh(part)) {
        return None;
    }
    let mut kept: Vec<u8> = Vec::new();
    for (place, part) in parts() {
        if is_mesh(part) || String::from_utf8_lossy(part).trim().is_empty() {
            continue;
        }
        if kept.is_empty() {
            kept.extend(std::str::from_utf8(part).map_or(part.trim_ascii_start(), |part| part.trim_start().as_bytes()));
        } else {
            // The first part of a field has no space of its own.
            kept.extend(if place == 0 { &b"; "[..] } else { b";" });
            kept.extend(part);
        }
    }
    Some(kept)
}

fn strip_mesh_cookies(values: &[&str]) -> CookieRewrite {
    match without_mesh_cookies(values).map(String::from_utf8) {
        None => CookieRewrite::Keep,
        Some(Ok(cookies)) if !cookies.is_empty() => CookieRewrite::Set(cookies),
        // The parts of a text are text, so this is always the empty one.
        Some(_) => CookieRewrite::Remove,
    }
}

/// `Browser.websocket_upgrade?/2`
fn websocket_upgrade(method: &str, upgrade: &[&str]) -> bool {
    let named = || upgrade.iter().flat_map(|v| v.split(',')).any(|v| v.trim().eq_ignore_ascii_case("websocket"));
    method == "CONNECT" || (method == "GET" && named())
}

/// `Browser.check_origin/5`
fn origin_ok(method: &str, websocket: bool, origin: &[&str], scheme: &str, host: &str, port: Option<u16>) -> bool {
    if ["GET", "HEAD", "OPTIONS", "CONNECT"].contains(&method) && !websocket {
        return true;
    }
    let default = if scheme == "http" { 80 } else { 443 };
    let port = port.unwrap_or(default);
    let [value] = origin[..] else { return false };
    let Some(rest) = value.strip_prefix(scheme).and_then(|v| v.strip_prefix("://")).and_then(|v| v.strip_prefix(host))
    else {
        return false;
    };
    rest == format!(":{port}") || (port == default && rest.is_empty())
}

/// `WakeGate.classify/2` gives `:browser_nav`.
fn browser_navigation(method: &str, websocket: bool, seen: &Seen) -> bool {
    let media = |values: &[&str], is: fn(&str) -> bool| {
        values.iter().flat_map(|v| v.split(',')).any(|v| is(v.split(';').next().unwrap_or_default().trim()))
    };
    !websocket
        && method == "GET"
        && !media(&seen.content_type, is_grpc)
        && seen.upgrade.is_empty()
        && media(&seen.accept, |v| v.eq_ignore_ascii_case("text/html"))
}

/// `~r/\Aapplication\/grpc(?:\+[\w.-]+)?\z/i`
fn is_grpc(media: &str) -> bool {
    const GRPC: &str = "application/grpc";
    let Some((start, rest)) = media.split_at_checked(GRPC.len()) else { return false };
    let suffix = |s: &str| !s.is_empty() && s.bytes().all(|b| b.is_ascii_alphanumeric() || b"_.-".contains(&b));
    start.eq_ignore_ascii_case(GRPC) && (rest.is_empty() || rest.strip_prefix('+').is_some_and(suffix))
}

// ---- hosts ----

/// The host and the port of an authority. None for a form that the control
/// plane must judge, such as upper case or a port that is out of range.
fn split_authority(authority: &str) -> Option<(&str, Option<u16>)> {
    let (host, port) = match authority.split_once(':') {
        None => (authority, None),
        Some((host, digits)) => {
            let plain = digits.len() <= 5 && digits.bytes().all(|b| b.is_ascii_digit()) && !digits.starts_with('0');
            (host, Some(digits.parse().ok().filter(|_| plain)?))
        }
    };
    let bad = |b: u8| !(b.is_ascii_digit() | b.is_ascii_lowercase() | (b == b'-') | (b == b'.'));
    (!host.is_empty() && !any_byte(host, bad)).then_some((host, port))
}

#[derive(Debug, PartialEq, Eq)]
struct Name<'a> {
    /// An alias names no shard.
    shard: Option<&'a str>,
    route_id: &'a str,
}

/// `Hostname.parse_host/3` of a host without a port.
fn parse_host<'a>(host: &'a str, config: &Config) -> Option<Name<'a>> {
    let (label, domain) = host.split_once('.')?;
    if domain != config.sandbox_domain || host.len() > 253 {
        return None;
    }
    let is_shard = |s: &str| (1..=16).contains(&s.len()) && s.bytes().all(|b| b.is_ascii_digit() || b.is_ascii_lowercase());
    if let Some((shard, id)) = label.split_once('-') {
        let hex = id.len() == 32 && !any_byte(id, |b| !(b.is_ascii_digit() | (b'a'..=b'f').contains(&b)));
        if hex && is_shard(shard) {
            return Some(Name { shard: Some(shard), route_id: id });
        }
    }
    // `split_authority` leaves only the characters of a label.
    if !(1..=63).contains(&label.len()) || label.starts_with('-') || label.ends_with('-') {
        return None;
    }
    if config.named_routes_enabled {
        return Some(Name { shard: None, route_id: label });
    }
    let (shard, words) = label.split_once('-').filter(|_| config.route_id_format == RouteIdFormat::Words)?;
    let words: Vec<&str> = words.split('-').collect();
    let word = |w: &&str| (3..=16).contains(&w.len()) && w.bytes().all(|b| b.is_ascii_lowercase());
    ((2..=3).contains(&words.len()) && words.iter().all(word) && is_shard(shard))
        .then_some(Name { shard: Some(shard), route_id: label })
}

// ---- credentials ----

struct Session {
    route_id: String,
    embed: bool,
    owner_binding: Option<(String, String, u64)>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Protected {
    alg: String,
    kid: String,
    typ: String,
}

/// Only the claims that `Login.exchange_handoff_code/3` writes. A token with
/// another claim goes to the control plane.
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Claims {
    iss: String,
    exp: u64,
    route_id: String,
    embed: bool,
    tenant_id: String,
    actor_id: String,
    zone: String,
    groups: Vec<String>,
    runtime_binding: Option<RuntimeBinding>,
    owner_actor_uid: Option<String>,
    rebind_generation: Option<u64>,
}

#[derive(Deserialize)]
struct RuntimeBinding {
    actor_uid: String,
    activation_id: String,
    runtime_ref: String,
}

/// A polynomial hash with a secret random key of this thread, modulo the prime
/// 2^127 - 1:
///
/// ```text
/// tag = word_1 * key^(n+1) + ... + word_n * key^2 + length * key
/// ```
///
/// Each word has 15 bytes, and zeros fill the last one. The length makes the words
/// of two tokens different, so the difference of two tags is a polynomial that is
/// not zero. It has at most n+1 roots. The key is one of 2^124 numbers, so another
/// token gets the tag of a known one with a chance of at most (n+1) / 2^124. That
/// is below 2^-118 for a token of 600 bytes.
///
/// This holds only while a sender learns nothing about the key. No key and no tag
/// leaves the thread, and the maps hash a tag again with keys of their own.
struct Tags {
    low: u64,
    /// Below 2^60, so no sum in `step` is too large.
    high: u64,
}

const PRIME: u128 = (1 << 127) - 1;
/// The bytes of a word. Each word is below 2^120.
const WORD: usize = 15;

impl Tags {
    /// None without random bytes.
    fn new() -> Option<Self> {
        Some(Self::with_key(u128::from_le_bytes(random()?)))
    }

    fn with_key(key: u128) -> Self {
        Tags { low: key as u64, high: (key >> 64) as u64 & ((1 << 60) - 1) }
    }

    /// `(sum + word) * key`, not fully reduced. The result is below
    /// 2^127 + 2^125, and so must `sum` be.
    #[inline(always)]
    fn step(&self, sum: u128, word: u128) -> u128 {
        let wide = |a: u64, b: u64| u128::from(a) * u128::from(b);
        let sum = sum + word;
        let (low, high) = (sum as u64, (sum >> 64) as u64);
        // The product is over * 2^128 + rest, and `over` is below 2^124.
        let middle = wide(high, self.low) + wide(low, self.high);
        let (rest, carry) = wide(low, self.low).overflowing_add(middle << 64);
        let over = wide(high, self.high) + (middle >> 64) + u128::from(carry);
        // 2^127 is 1 here, so the bits from there on count again from 0.
        (rest & PRIME) + ((over << 1) | (rest >> 127))
    }

    fn tag(&self, token: &str) -> [u64; 2] {
        let mut words = token.as_bytes().chunks_exact(WORD);
        let mut sum = 0;
        for word in &mut words {
            // Two reads of 8 bytes. Both have the byte at 7.
            let part = |at: usize| u64::from_le_bytes(word[at..at + 8].try_into().expect("8 bytes"));
            sum = self.step(sum, (u128::from(part(7) >> 8) << 64) | u128::from(part(0)));
        }
        // It can be empty. The length also gives the number of the words.
        let rest = words.remainder();
        let mut last = [0; 16];
        last[..rest.len()].copy_from_slice(rest);
        sum = self.step(sum, u128::from_le_bytes(last));
        sum = self.step(sum, token.len() as u128);
        // Equal sums must give equal tags, so reduce fully.
        sum = (sum & PRIME) + (sum >> 127);
        if sum >= PRIME {
            sum -= PRIME;
        }
        [sum as u64, (sum >> 64) as u64]
    }
}

/// What a good cookie says. It counts only for its issuer and until its expiry.
struct Login {
    issuer: String,
    principal: Principal,
    session: Session,
}

/// A cookie with a good signature.
struct Verified {
    kid: String,
    /// The key that made the signature. `kid` can name another one later.
    key: [u8; 32],
    /// None if only the control plane can read the claims.
    login: Option<Rc<Login>>,
}

impl Verified {
    /// None without a good signature of a key of `jwks`.
    fn new(token: &str, jwks: &Jwks) -> Option<Self> {
        let (signed, signature) = token.rsplit_once('.')?;
        let (header, payload) = signed.split_once('.')?;
        let header: Protected = serde_json::from_slice(&URL_SAFE_NO_PAD.decode(header).ok()?).ok()?;
        if header.alg != "EdDSA" || header.typ != COOKIE_TYPE {
            return None;
        }
        let key = jwks.get(&header.kid)?;
        let signature = Signature::from_slice(&URL_SAFE_NO_PAD.decode(signature).ok()?).ok()?;
        key.verify_strict(signed.as_bytes(), &signature).ok()?;
        Some(Verified { kid: header.kid, key: *key.as_bytes(), login: read_claims(payload).map(Rc::new) })
    }
}

/// The good cookies that a thread saw. A browser sends the same one with each
/// request, and its signature, base64 and JSON are most of the cost of one.
///
/// ```text
/// token -> tag -> kid, key and claims -> key in the JWKS, issuer, expiry
///          \_______ here _______/        \____ each request ____/
/// ```
///
/// A token names its key and its claims, so a change of one of them has another
/// tag. A removed key, a new key with the same id and an expired token fail as
/// before. Only a good signature takes a place, and the memory has no token.
#[derive(Default)]
struct Cookies {
    /// None before the first cookie, and without random bytes.
    tags: Option<Tags>,
    /// By the tag of the token.
    known: HashMap<[u64; 2], Verified>,
}

thread_local! {
    static COOKIES: RefCell<Cookies> = RefCell::default();
}

impl Cookies {
    /// The claims of a token that a key of `jwks` signed.
    fn login(&mut self, token: &str, jwks: &Jwks) -> Option<Rc<Login>> {
        if self.tags.is_none() {
            self.tags = Tags::new();
        }
        let Some(tags) = &self.tags else { return Verified::new(token, jwks)?.login };
        let tag = tags.tag(token);
        if let Some(known) = self.known.get(&tag) {
            if jwks.get(&known.kid).is_some_and(|key| *key.as_bytes() == known.key) {
                return known.login.clone();
            }
        }
        let verified = Verified::new(token, jwks)?;
        let login = verified.login.clone();
        if self.known.len() >= MAX_VERIFIED {
            self.known.clear();
        }
        self.known.insert(tag, verified);
        login
    }
}

/// `Login.authenticate_cookie/2`. None for each token that is not good. The
/// control plane then answers with a redirect or a 401.
fn verify_cookie(token: &str, jwks: &Jwks, issuer: &str, now_ms: u64) -> Option<Rc<Login>> {
    let login = COOKIES.with_borrow_mut(|cookies| cookies.login(token, jwks))?;
    (login.issuer == issuer && now_ms < login.principal.expires_at_ms).then_some(login)
}

/// The claims of a payload with a good signature. None if one is missing, empty
/// or unknown.
fn read_claims(payload: &str) -> Option<Login> {
    let claims: Claims = serde_json::from_slice(&URL_SAFE_NO_PAD.decode(payload).ok()?).ok()?;
    let expires_at_ms = claims.exp.checked_mul(1000)?;
    let named = |value: &String| !value.trim().is_empty();
    let binding = claims.runtime_binding;
    let whole = [&claims.tenant_id, &claims.actor_id, &claims.zone].into_iter().all(named)
        && claims.groups.iter().all(named)
        && binding.iter().all(|b| [&b.actor_uid, &b.activation_id, &b.runtime_ref].into_iter().all(named));
    if !whole {
        return None;
    }
    let owner = claims.owner_actor_uid.zip(claims.rebind_generation);
    let session = Session {
        route_id: claims.route_id,
        embed: claims.embed,
        owner_binding: owner.map(|(uid, generation)| (claims.tenant_id.clone(), uid, generation)),
    };
    let principal = Principal {
        actor_uid: binding.map_or_else(|| claims.actor_id.clone(), |b| b.actor_uid),
        tenant_id: claims.tenant_id,
        actor_id: claims.actor_id,
        zone: claims.zone,
        groups: claims.groups,
        expires_at_ms,
    };
    Some(Login { issuer: claims.iss, principal, session })
}

fn hmac(key: &[u8]) -> Hmac<Sha256> {
    Hmac::<Sha256>::new_from_slice(key).expect("HMAC takes a key of any length")
}

fn cached_caller<'a>(token: &str, config: &Config, snapshot: &'a Snapshot, now_ms: u64) -> Option<&'a Principal> {
    if config.caller_cache_ttl_ms == 0 || config.caller_cache_key.0.is_empty() {
        return None;
    }
    let (mac, key) = (&snapshot.caller_mac, &config.caller_cache_key);
    let caller = DIGESTS.with_borrow_mut(|digests| {
        if digests.is_none() {
            *digests = Digests::new();
        }
        match (mac.id(key), digests) {
            (Some(id), Some(digests)) => digests.caller(id, mac, key, token, &snapshot.callers, now_ms),
            _ => live_caller(&snapshot.callers, &caller_digest(mac, key, token), now_ms),
        }
    });
    caller.map(|caller| &caller.principal)
}

fn caller_digest(mac: &Keyed, key: &Hidden, token: &str) -> [u8; 32] {
    mac.start(key).chain_update(token).finalize().into_bytes().into()
}

/// The digests that a thread computed with one MAC of a snapshot. An agent sends
/// the same token with each request, and SHA-256 is much of the cost of one.
///
/// ```text
/// token -> tag -> digest -> caller in the snapshot
///          \_ here _/
/// ```
///
/// A digest gives no access: each request looks for its caller in the snapshot,
/// so a caller that the snapshot lost or that expired fails as before. Only a
/// token with a live caller takes a place, and the memory has no token.
struct Digests {
    /// The number of the MAC. The key itself ends with the lease.
    mac: Option<u64>,
    tags: Tags,
    /// By the tag of the token.
    known: HashMap<[u64; 2], [u8; 32]>,
}

thread_local! {
    static DIGESTS: RefCell<Option<Digests>> = const { RefCell::new(None) };
}

impl Digests {
    /// None without random bytes.
    fn new() -> Option<Self> {
        Some(Digests { mac: None, tags: Tags::new()?, known: HashMap::new() })
    }

    /// `id` is the number of `mac`, which has `key`.
    fn caller<'a>(
        &mut self,
        id: u64,
        mac: &Keyed,
        key: &Hidden,
        token: &str,
        callers: &'a Callers,
        now_ms: u64,
    ) -> Option<&'a Caller> {
        if self.mac != Some(id) {
            self.known.clear();
            self.mac = Some(id);
        }
        let tag = self.tags.tag(token);
        if let Some(digest) = self.known.get(&tag) {
            return live_caller(callers, digest, now_ms);
        }
        let digest = caller_digest(mac, key, token);
        let caller = live_caller(callers, &digest, now_ms)?;
        if self.known.len() >= MAX_DIGESTS {
            self.known.clear();
        }
        self.known.insert(tag, digest);
        Some(caller)
    }
}

type Callers = HashMap<[u8; 32], Caller>;

/// The caller of a digest, until its time in the cache or its credential ends.
fn live_caller<'a>(callers: &'a Callers, digest: &[u8; 32], now_ms: u64) -> Option<&'a Caller> {
    callers.get(digest).filter(|caller| now_ms < caller.until_ms && now_ms < caller.principal.expires_at_ms)
}

/// The groups of the route that the caller has, with commas. None without one.
fn shared_groups(route: &Route, principal: &Principal) -> Option<String> {
    let mut shared: Option<String> = None;
    for group in route.allow_groups.iter().flatten().filter(|group| principal.groups.contains(group)) {
        match &mut shared {
            None => shared = Some(group.clone()),
            Some(shared) => {
                shared.push(',');
                shared.push_str(group);
            }
        }
    }
    shared
}

/// `ExtAuthz.audience?/2`. `shared` is true if the caller has a group of the route.
fn audience(route: &Route, principal: &Principal, shared: bool) -> bool {
    let has = |list: &Option<Vec<String>>, value: &String| list.as_ref().is_some_and(|list| list.contains(value));
    (route.allow_principals.is_none() && route.allow_groups.is_none() && route.allow_zones.is_none())
        || has(&route.allow_principals, &principal.actor_id)
        || has(&route.allow_zones, &principal.zone)
        || shared
}

/// The external term format of `{binding_id, tenant_id, actor_id}`.
fn write_term(term: &mut Vec<u8>, values: [&str; 3]) {
    term.clear();
    // Version 131, a tuple of 3, and then each binary with its size.
    term.extend_from_slice(&[131, 104, 3]);
    for value in values {
        term.push(109);
        term.extend_from_slice(&(value.len() as u32).to_be_bytes());
        term.extend_from_slice(value.as_bytes());
    }
}

/// `Headers.pseudonymous_user/4`. The MAC covers the term of `write_term`.
fn pseudonym(mac: Hmac<Sha256>, term: &[u8]) -> String {
    let user = URL_SAFE_NO_PAD.encode(mac.chain_update(term).finalize().into_bytes());
    format!("u_{}", &user[..22])
}

/// The pseudonyms that a thread computed with one MAC of a snapshot.
#[derive(Default)]
struct Pseudonyms {
    /// The number of the MAC. The key itself ends with the lease.
    mac: Option<u64>,
    /// By the full input of the MAC, so only an equal input is a hit.
    users: HashMap<Vec<u8>, String>,
    /// The input for the current request. It keeps its space for the next one.
    term: Vec<u8>,
}

thread_local! {
    static PSEUDONYMS: RefCell<Pseudonyms> = RefCell::default();
}

impl Pseudonyms {
    /// `id` is the number of `mac`, which has `key`.
    fn user(&mut self, id: u64, mac: &Keyed, key: &Hidden, values: [&str; 3]) -> String {
        if self.mac != Some(id) {
            self.users.clear();
            self.mac = Some(id);
        }
        write_term(&mut self.term, values);
        if self.term.len() > MAX_PSEUDONYM_TERM_BYTES {
            let user = pseudonym(mac.start(key), &self.term);
            if self.term.capacity() > 4_096 {
                self.term = Vec::new();
            }
            return user;
        }
        if let Some(user) = self.users.get(self.term.as_slice()) {
            return user.clone();
        }
        let user = pseudonym(mac.start(key), &self.term);
        if self.users.len() >= MAX_PSEUDONYMS {
            self.users.clear();
        }
        self.users.insert(self.term.clone(), user.clone());
        user
    }
}

/// Reuse a pseudonym only for the same MAC and the same encoded term.
fn known_pseudonym(mac: &Keyed, key: &Hidden, values: [&str; 3]) -> String {
    match mac.id(key) {
        Some(id) => PSEUDONYMS.with_borrow_mut(|known| known.user(id, mac, key, values)),
        None => {
            let mut term = Vec::new();
            write_term(&mut term, values);
            pseudonym(mac.start(key), &term)
        }
    }
}

/// The W3C header of a sampled trace, from 16 random bytes and 8 for the span.
fn traceparent(trace: &[u8], span: &[u8]) -> String {
    const DIGITS: &[u8; 16] = b"0123456789abcdef";
    let mut text = *b"00-00000000000000000000000000000000-0000000000000000-01";
    let mut write = |start: usize, bytes: &[u8]| {
        for (digits, byte) in text[start..].chunks_exact_mut(2).zip(bytes) {
            digits[0] = DIGITS[usize::from(byte >> 4)];
            digits[1] = DIGITS[usize::from(byte & 15)];
        }
    };
    write(3, trace);
    write(36, span);
    std::str::from_utf8(&text).expect("each byte is ASCII").to_owned()
}

#[cfg(test)]
fn pseudonymous_user(key: &[u8], binding_id: &str, tenant_id: &str, actor_id: &str) -> String {
    known_pseudonym(&Keyed::default(), &Hidden(key.to_vec()), [binding_id, tenant_id, actor_id])
}

#[cfg(test)]
mod keyed_tests {
    use super::*;

    #[test]
    fn a_kept_mac_is_the_mac_of_the_asked_key() {
        // Empty, short, one block, and longer than a block.
        let keys = [0, 1, 32, 64, 65, 200].map(|size| Hidden(vec![size as u8; size]));
        let tag = |mac: Hmac<Sha256>, text: &str| mac.chain_update(text).finalize().into_bytes();
        for key in &keys {
            let kept = Keyed::new(key);
            for asked in &keys {
                // A request does not change the MAC that the next one copies.
                for text in ["", "token", &"x".repeat(500)] {
                    assert_eq!(tag(kept.start(asked), text), tag(hmac(&asked.0), text));
                    assert_eq!(tag(Keyed::default().start(asked), text), tag(hmac(&asked.0), text));
                }
            }
        }
    }
}

#[cfg(test)]
mod decision_text_tests {
    use super::*;

    #[test]
    fn a_traceparent_has_each_digit_in_its_place() {
        let nonce: [u8; 24] = std::array::from_fn(|n| (n * 11) as u8);
        let hex = |bytes: &[u8]| bytes.iter().map(|byte| format!("{byte:02x}")).collect::<String>();
        let want = format!("00-{}-{}-01", hex(&nonce[..16]), hex(&nonce[16..]));
        assert_eq!(traceparent(&nonce[..16], &nonce[16..]), want);
        assert_eq!(traceparent(&[0xff; 16], &[0xff; 8]), format!("00-{}-{}-01", "f".repeat(32), "f".repeat(16)));
    }

    #[test]
    fn values_keep_each_field_in_its_order() {
        let mut values = Values::default();
        assert!(values.is_empty());
        for size in 1..5 {
            values.push(["a", "b", "c", "d"][size - 1]);
            assert_eq!(values[..], ["a", "b", "c", "d"][..size]);
        }
    }

    #[test]
    fn shared_groups_have_the_order_of_the_route() {
        let shared = |allowed: Option<&[&str]>, own: &[&str]| {
            let texts = |list: &[&str]| list.iter().map(|text| text.to_string()).collect::<Vec<String>>();
            let route = Route {
                route_id: "r".into(),
                hostname: None,
                shard: None,
                tenant_id: "t".into(),
                owner_actor_uid: None,
                owner_zone: None,
                route_epoch: 1,
                activation_id: None,
                runtime_ref: None,
                upstream_addr: None,
                parked: false,
                allow_iframe_embed: false,
                interstitial_enabled: false,
                allow_principals: None,
                allow_zones: None,
                allow_groups: allowed.map(texts),
                owner_binding: None,
                binding_id: "b".into(),
                csp: "c".into(),
                endpoint_expires_at_ms: None,
                seq: 0,
            };
            let principal = Principal {
                tenant_id: "t".into(),
                actor_id: "a".into(),
                actor_uid: "a".into(),
                zone: "z".into(),
                groups: texts(own),
                expires_at_ms: 1,
            };
            shared_groups(&route, &principal)
        };
        assert_eq!(shared(None, &["a"]), None);
        assert_eq!(shared(Some(&[]), &["a"]), None);
        assert_eq!(shared(Some(&["b"]), &["a"]), None);
        assert_eq!(shared(Some(&["c", "b", "a"]), &["a", "x", "c"]).as_deref(), Some("c,a"));
        // An empty name is a group too.
        assert_eq!(shared(Some(&["", "a"]), &["a", ""]).as_deref(), Some(",a"));
    }
}

#[cfg(test)]
mod scan_tests {
    use super::*;

    // Each character of one and two bytes, at each place of a short and a long text.
    #[test]
    fn byte_scans_match_a_plain_reference() {
        let token_ok = |token: &str| !token.contains(|c| space(c) || c == ',');
        let host_ok = |host: &str| host.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'z' | b'-' | b'.'));
        for size in [0, 1, 15, 16, 17, 40] {
            for place in 0..=size {
                for c in '\0'..='\u{7ff}' {
                    let text = format!("{}{c}{}", "a".repeat(place), "a".repeat(size - place));
                    assert_eq!(any_byte(&text, space_byte), text.contains(space), "{text:?}");
                    // A space at the start is a part of the separator.
                    if place > 0 {
                        let token = token_ok(&text).then_some(&text[..]);
                        assert_eq!(bearer_token(&format!("Bearer {text}")), token, "{text:?}");
                    }
                    if c != ':' {
                        assert_eq!(split_authority(&text), host_ok(&text).then_some((&text[..], None)), "{text:?}");
                    }
                }
            }
        }
    }
}

#[cfg(test)]
mod repeated_cookie_tests {
    use super::*;
    use ed25519_dalek::{Signer, SigningKey};

    #[test]
    fn a_full_cache_restarts_with_the_next_verified_cookie() {
        let verified = || Verified { kid: "k".into(), key: [0; 32], login: None };
        COOKIES.with_borrow_mut(|cookies| {
            cookies.known = (0..MAX_VERIFIED as u64).map(|n| ([n, 0], verified())).collect();
        });
        let key = SigningKey::from_bytes(&[7; 32]);
        let header = format!(r#"{{"alg":"EdDSA","kid":"k","typ":"{COOKIE_TYPE}"}}"#);
        let signed = format!("{}.{}", URL_SAFE_NO_PAD.encode(header), URL_SAFE_NO_PAD.encode("no claims"));
        let signature = URL_SAFE_NO_PAD.encode(key.sign(signed.as_bytes()).to_bytes());
        let jwks = Jwks::from([("k".to_owned(), key.verifying_key())]);
        // The signature is good, so the cookie takes a place without a login.
        for _ in 0..2 {
            assert!(verify_cookie(&format!("{signed}.{signature}"), &jwks, "mesh", 0).is_none());
            COOKIES.with_borrow(|cookies| assert_eq!(cookies.known.len(), 1));
        }
    }

    #[test]
    fn a_known_signature_vouches_for_nothing_else() {
        let key = SigningKey::from_bytes(&[7; 32]);
        let signed = |tenant: &str| {
            let header = format!(r#"{{"alg":"EdDSA","kid":"k","typ":"{COOKIE_TYPE}"}}"#);
            let claims = format!(
                r#"{{"iss":"mesh","exp":100,"route_id":"r","embed":false,"tenant_id":"{tenant}","actor_id":"a","zone":"z","groups":[]}}"#
            );
            format!("{}.{}", URL_SAFE_NO_PAD.encode(header), URL_SAFE_NO_PAD.encode(claims))
        };
        let signature = URL_SAFE_NO_PAD.encode(key.sign(signed("t").as_bytes()).to_bytes());
        let good = format!("{}.{signature}", signed("t"));
        let verify = |token: &str, key: &SigningKey, now_ms: u64| {
            let jwks = Jwks::from([("k".to_owned(), key.verifying_key())]);
            verify_cookie(token, &jwks, "mesh", now_ms).is_some()
        };
        for _ in 0..3 {
            assert!(verify(&good, &key, 99_999));
            assert!(!verify(&good, &key, 100_000), "expired");
            let jwks = Jwks::from([("k".to_owned(), key.verifying_key())]);
            assert!(verify_cookie(&good, &jwks, "other", 99_999).is_none(), "another issuer");
            assert!(!verify(&good, &SigningKey::from_bytes(&[8; 32]), 99_999), "another key with the same id");
            assert!(!verify(&format!("{}.{signature}", signed("other")), &key, 99_999), "other claims");
            assert!(!verify(&format!("{good}A"), &key, 99_999), "another signature");
            assert!(verify_cookie(&good, &Jwks::new(), "mesh", 99_999).is_none(), "a removed key");
            COOKIES.with_borrow(|cookies| assert_eq!(cookies.known.len(), 1, "only the good cookie"));
        }
    }
}

#[cfg(test)]
mod tag_tests {
    use super::*;
    use std::collections::HashSet;

    const KEYS: [u128; 6] = [0, 1, 2, u64::MAX as u128, (1 << 124) - 1, 0x0fed_cba9_8765_4321_0123_4567_89ab_cdef];

    /// `a * b` modulo the prime, one bit at a time.
    fn product(a: u128, mut b: u128) -> u128 {
        let (mut a, mut sum) = (a % PRIME, 0u128);
        while b > 0 {
            if b & 1 == 1 {
                sum = (sum + a) % PRIME;
            }
            a = (a * 2) % PRIME;
            b >>= 1;
        }
        sum
    }

    fn reference(key: u128, token: &str) -> [u64; 2] {
        let mut words: Vec<u128> = (0..=token.len() / WORD)
            .map(|n| token.bytes().skip(n * WORD).take(WORD).enumerate().map(|(place, b)| u128::from(b) << (8 * place)).sum())
            .collect();
        words.push(token.len() as u128);
        let sum = words.into_iter().fold(0u128, |sum, word| product((sum + word) % PRIME, key));
        [sum as u64, (sum >> 64) as u64]
    }

    #[test]
    fn a_step_is_a_product_modulo_the_prime() {
        let limit = (1u128 << 127) + (1u128 << 125) - 1;
        let sums = [0, 1, u64::MAX as u128, 1 << 64, PRIME - 1, PRIME, PRIME + 1, limit];
        let words = [0, 1, u64::MAX as u128, (1 << 120) - 1];
        for key in KEYS {
            let tags = Tags::with_key(key);
            for sum in sums {
                for word in words {
                    let next = tags.step(sum, word);
                    assert!(next <= limit, "{key:x} {sum:x} {word:x}");
                    assert_eq!(next % PRIME, product((sum + word) % PRIME, key), "{key:x} {sum:x} {word:x}");
                }
            }
        }
    }

    #[test]
    fn a_tag_matches_a_plain_reference() {
        for key in KEYS {
            let tags = Tags::with_key(key);
            for size in (0..=62).chain([599, 600, 601]) {
                let mixed: String = (0..size).map(|n| char::from((n * 37 % 128) as u8)).collect();
                for token in [mixed, "\0".repeat(size), "\x7f".repeat(size)] {
                    assert_eq!(tags.tag(&token), reference(key, &token), "{key:x} {token:?}");
                }
            }
        }
    }

    #[test]
    fn each_change_of_a_token_changes_its_tag() {
        let tags = Tags::new().expect("random bytes");
        let mut tokens = HashSet::new();
        for size in 0..=4 * WORD + 1 {
            let plain = "a".repeat(size);
            for place in 0..size {
                for other in ["b", "\0", "\x7f"] {
                    tokens.insert(format!("{}{other}{}", &plain[..place], &plain[place + 1..]));
                }
            }
            // Zeros at the end look like the filled bytes of the last word.
            for zeros in 0..=2 * WORD + 1 {
                tokens.insert(format!("{plain}{}", "\0".repeat(zeros)));
                tokens.insert(format!("{}{plain}", "\0".repeat(zeros)));
            }
        }
        let found: HashSet<[u64; 2]> = tokens.iter().map(|token| tags.tag(token)).collect();
        assert!(tokens.len() > 5_000, "{}", tokens.len());
        assert_eq!(found.len(), tokens.len());
        let other = Tags::new().expect("random bytes");
        assert_ne!(tags.tag("token"), other.tag("token"), "each hash has its own key");
    }
}

#[cfg(test)]
mod issuer_tests {
    use super::*;

    #[test]
    fn the_issuer_is_the_one_that_a_json_value_has() {
        let deep = |depth: usize| format!(r#"{{"iss":"mesh","a":{}{}}}"#, "[".repeat(depth), "]".repeat(depth));
        let mut texts: Vec<Vec<u8>> = [
            r#"{"iss":"mesh"}"#,
            r#" { "a" : [1, {"iss":"x"}], "iss" : "mesh" } "#,
            r#"{"\u0069ss":"m\u0065sh"}"#,
            r#"{"iss":"mesh","iss":"other"}"#,
            r#"{"iss":"other","iss":"mesh"}"#,
            r#"{"iss":"mesh","iss":1}"#,
            r#"{"iss":["mesh"]}"#,
            r#"{"iss":{"iss":"mesh"}}"#,
            r#"{"a":{"iss":"mesh"}}"#,
            r#"[{"iss":"mesh"}]"#,
            r#"["iss","mesh"]"#,
            r#""mesh""#,
            r#"{"ISS":"mesh"}"#,
            r#"{"iss":"mesh "}"#,
            r#"{"iss":""}"#,
            r#"{"iss":null,"a":true,"b":false,"c":-1,"d":1.5,"e":18446744073709551616,"f":-0}"#,
            r#"{"iss":"mesh","a":1e308}"#,
            r#"{"iss":"mesh","a":1e999}"#,
            r#"{"iss":"mesh","a":01}"#,
            r#"{"iss":"mesh","a":"\ud800"}"#,
            r#"{"iss":"mesh","a":"\ud83d\ude00"}"#,
            r#"{"iss":"mesh","a":"\x"}"#,
            "{\"iss\":\"mesh\",\"a\":\"\n\"}",
            r#"{"iss":"mesh"} x"#,
            r#"{"iss":"mesh"}{}"#,
            r#"{"iss":"mesh",}"#,
            r#"{"iss":"mesh""#,
            r#"{"iss"}"#,
            r#"{1:"mesh"}"#,
            r#"{"iss":"mesh","a":[1,]}"#,
            "{}",
            "[]",
            "null",
            "1",
            "",
            " ",
            "mesh",
        ]
        .into_iter()
        .map(|text| text.as_bytes().to_vec())
        .collect();
        texts.push(b"{\"iss\":\"mesh\",\"a\":\"\xff\"}".to_vec());
        texts.push(b"{\"iss\":\"mesh\",\"\xff\":1}".to_vec());
        texts.extend([1, 120, 125, 126, 127, 128, 129, 200].map(|depth| deep(depth).into_bytes()));
        let mut counts = [0; 3];
        for text in &texts {
            let value = serde_json::from_slice::<serde_json::Value>(text).ok();
            let want = value.map(|value| value.get("iss").and_then(|iss| iss.as_str()) == Some("mesh"));
            assert_eq!(names_issuer(text, "mesh").ok(), want, "{}", String::from_utf8_lossy(text));
            counts[want.map_or(2, usize::from)] += 1;
        }
        assert!(counts.iter().all(|count| *count > 5), "{counts:?}");
    }
}

#[cfg(test)]
mod known_digest_tests {
    use super::*;

    const NOW: u64 = 1_000;

    fn caller(actor: &str) -> Caller {
        let principal = Principal {
            tenant_id: "t".into(),
            actor_id: actor.into(),
            actor_uid: actor.into(),
            zone: "z".into(),
            groups: vec![],
            expires_at_ms: NOW + 20,
        };
        Caller { principal, until_ms: NOW + 10 }
    }

    fn known() -> usize {
        DIGESTS.with_borrow(|digests| digests.as_ref().map_or(0, |digests| digests.known.len()))
    }

    #[test]
    fn a_known_digest_is_the_one_of_its_key_and_token() {
        let keys = [&b"one"[..], b"two"].map(|key| Hidden(key.to_vec()));
        let macs = keys.each_ref().map(Keyed::new);
        // Neighbours of one, two and many words of the hash.
        let tokens: Vec<String> = [1, 7, 8, 9, 16, 500]
            .into_iter()
            .flat_map(|size| ["a", "b"].map(|end| format!("{}{end}", "x".repeat(size))))
            .collect();
        for _ in 0..2 {
            for (key, mac) in keys.iter().zip(&macs) {
                // A default MAC has no key, so these digests come from `key` alone.
                let digest = |token: &str| caller_digest(&Keyed::default(), key, token);
                let callers: Callers = tokens.iter().map(|token| (digest(token), caller(token))).collect();
                DIGESTS.with_borrow_mut(|digests| {
                    let digests = digests.get_or_insert_with(|| Digests::new().expect("random bytes"));
                    let id = mac.id(key).expect("the key of this MAC");
                    for token in tokens.iter().chain(&tokens) {
                        let found = digests.caller(id, mac, key, token, &callers, NOW).expect("a live caller");
                        assert_eq!(found.principal.actor_id, *token);
                        let other = format!("{token}x");
                        assert!(digests.caller(id, mac, key, &other, &callers, NOW).is_none(), "{other}");
                    }
                });
                assert_eq!(known(), tokens.len(), "only the tokens with a caller");
            }
        }
    }

    #[test]
    fn a_known_digest_gives_no_access() {
        let key = Hidden(b"key".to_vec());
        let mac = Keyed::new(&key);
        let id = mac.id(&key).expect("the key of this MAC");
        let mut digests = Digests::new().expect("random bytes");
        let mut callers = Callers::from([(caller_digest(&mac, &key, "token"), caller("a"))]);
        let mut live = |callers: &Callers, now_ms| digests.caller(id, &mac, &key, "token", callers, now_ms).is_some();
        assert!(live(&callers, NOW) && live(&callers, NOW + 9));
        assert!(!live(&callers, NOW + 10), "expired");
        callers.clear();
        assert!(!live(&callers, NOW), "removed");
    }

    #[test]
    fn the_memory_of_digests_has_a_limit() {
        let key = Hidden(b"key".to_vec());
        let mac = Keyed::new(&key);
        let id = mac.id(&key).expect("the key of this MAC");
        let mut digests = Digests::new().expect("random bytes");
        for n in 0..=MAX_DIGESTS {
            let token = n.to_string();
            let callers = Callers::from([(caller_digest(&mac, &key, &token), caller("a"))]);
            assert!(digests.caller(id, &mac, &key, &token, &callers, NOW).is_some());
            assert!(digests.known.len() <= MAX_DIGESTS);
        }
        assert_eq!(digests.known.len(), 1);
    }
}

#[cfg(test)]
mod known_pseudonym_tests {
    use super::*;

    #[test]
    fn a_known_pseudonym_is_the_one_of_its_key_and_values() {
        let inputs = [["r", "t", "a"], ["rt", "", "a"], ["r", "ta", ""], ["", "rt", "a"], ["r", "a", "t"], ["", "", ""]];
        let keys = [&b""[..], b"one", b"two"].map(|key| Hidden(key.to_vec()));
        let macs: Vec<Keyed> = keys.iter().map(Keyed::new).collect();
        for _ in 0..2 {
            for mac in &macs {
                // A MAC of another key must not give its pseudonyms for this one.
                for key in &keys {
                    for values in [inputs, inputs].concat() {
                        let [binding, tenant, actor] = values;
                        let want = pseudonymous_user(&key.0, binding, tenant, actor);
                        assert_eq!(known_pseudonym(mac, key, values), want, "{values:?}");
                    }
                }
                PSEUDONYMS.with_borrow(|known| assert_eq!(known.users.len(), inputs.len()));
            }
        }
    }

    #[test]
    fn oversized_terms_get_the_same_pseudonym_without_a_cache_entry() {
        let key = Hidden(b"key".to_vec());
        let mac = Keyed::new(&key);
        for size in [MAX_PSEUDONYM_TERM_BYTES, 8_192] {
            let actor = "a".repeat(size);
            let want = pseudonymous_user(&key.0, "r", "t", &actor);
            assert_eq!(known_pseudonym(&mac, &key, ["r", "t", &actor]), want);
            PSEUDONYMS.with_borrow(|known| {
                assert!(known.users.is_empty());
                assert!(known.term.capacity() <= 4_096);
            });
        }
    }

    #[test]
    fn the_memory_of_pseudonyms_has_a_limit() {
        let key = Hidden(b"key".to_vec());
        let mac = Keyed::new(&key);
        let first = known_pseudonym(&mac, &key, ["r", "t", "0"]);
        for n in 1..=MAX_PSEUDONYMS {
            known_pseudonym(&mac, &key, ["r", "t", &n.to_string()]);
            PSEUDONYMS.with_borrow(|known| assert!(known.users.len() <= MAX_PSEUDONYMS));
        }
        PSEUDONYMS.with_borrow(|known| assert_eq!(known.users.len(), 1));
        assert_eq!(known_pseudonym(&mac, &key, ["r", "t", "0"]), first);
    }
}

#[cfg(test)]
#[path = "fast_path_test.rs"]
mod tests;

#[cfg(test)]
#[path = "conformance_test.rs"]
mod conformance;
