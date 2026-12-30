//! The warm path of `mesh_core` in one process, without Envoy and a network.
//!
//! ```text
//! microbench --mode=count   10,240 requests between the client requests that
//!                           switch the counters of Cachegrind on and off
//! microbench --mode=time    the median time of a request, and its allocations
//! ```
//!
//! `gate` builds it against the `mesh_core` of a candidate. Each request makes
//! the calls of `Filter::warm` and `on_response_headers` in `src/lib.rs`, without
//! the calls into Envoy. A change of `src/lib.rs` alone thus changes no number.
//!
//! Two runs on one tree execute the same instructions: the corpus is fixed, and
//! `getrandom` below also gives the hash maps of std the same keys.

use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use ed25519_dalek::{Signer, SigningKey};
use hmac::{Hmac, KeyInit, Mac};
use mesh_core::control::{random, Warm};
use mesh_core::fast_path::{
    evaluate, Caller, Config, Hidden, Principal, RequestMeta, Route, RouteIdFormat, UpstreamMode, Verdict,
};
use mesh_core::headers::forbidden_set_cookie;
use mesh_core::state::{Cut, Mesh, Policy, StreamGuard, DISCOVER, ROUTE};
use sha2::Sha256;
use std::alloc::{GlobalAlloc, Layout, System};
use std::collections::{HashMap, VecDeque};
use std::hint::black_box;
use std::sync::atomic::{AtomicU64, Ordering::Relaxed};
use std::sync::Arc;
use std::time::{Duration, Instant};

const ROUTES: usize = 256;
const TENANTS: usize = 8;
const CALLERS: usize = 512;
const BROWSERS: usize = 32;
/// The requests that the corpus repeats. One of `COOKIE_EVERY` is of a browser.
const CORPUS: usize = 1024;
const COOKIE_EVERY: usize = 16;
/// Each request opens a stream and ends the one that is this many requests old.
const OPEN_STREAMS: usize = 256;

const COUNT_REQUESTS: usize = 10 * CORPUS;
const WARMUP_REQUESTS: usize = 20 * CORPUS;
/// Each batch has the full corpus, so all batches do the same work.
const BATCHES: usize = 201;

const DOMAIN: &str = "apps.example.net";
const ISSUER: &str = "https://mesh.example.net";
const CALLER_KEY: [u8; 32] = [2; 32];
/// 2100-01-01. A signature covers it, so it must not come from the clock.
const EXPIRY_S: u64 = 4_102_444_800;
const CSP: &str = "frame-ancestors 'none'; object-src 'none'; base-uri 'self'";

// ---- allocations ----

struct Counting;

static ALLOCATIONS: AtomicU64 = AtomicU64::new(0);
static ALLOCATED: AtomicU64 = AtomicU64::new(0);

fn allocated(size: usize) {
    ALLOCATIONS.fetch_add(1, Relaxed);
    ALLOCATED.fetch_add(size as u64, Relaxed);
}

// Safety: each call goes to `System` without a change.
unsafe impl GlobalAlloc for Counting {
    unsafe fn alloc(&self, layout: Layout) -> *mut u8 {
        allocated(layout.size());
        System.alloc(layout)
    }

    unsafe fn alloc_zeroed(&self, layout: Layout) -> *mut u8 {
        allocated(layout.size());
        System.alloc_zeroed(layout)
    }

    /// A growth can copy the bytes, so it counts as an allocation.
    unsafe fn realloc(&self, old: *mut u8, layout: Layout, size: usize) -> *mut u8 {
        allocated(size);
        System.realloc(old, layout, size)
    }

    unsafe fn dealloc(&self, old: *mut u8, layout: Layout) {
        System.dealloc(old, layout)
    }
}

#[global_allocator]
static ALLOCATOR: Counting = Counting;

// ---- random bytes ----

static SEED: AtomicU64 = AtomicU64::new(0x9e37_79b9_7f4a_7c15);
static CALLS: AtomicU64 = AtomicU64::new(0);

/// Replaces `getrandom` of libc for `mesh_core` and for std, so its bytes repeat in
/// each run. It counts the calls and makes none: in Systrap one call can take 40%
/// of the time of a request and most of its noise. `gate` gives each call a price.
#[no_mangle]
unsafe extern "C" fn getrandom(bytes: *mut u8, size: usize, _flags: u32) -> isize {
    CALLS.fetch_add(1, Relaxed);
    for at in 0..size {
        let mut seed = SEED.load(Relaxed);
        seed ^= seed << 13;
        seed ^= seed >> 7;
        seed ^= seed << 17;
        SEED.store(seed, Relaxed);
        *bytes.add(at) = (seed >> 32) as u8;
    }
    size as isize
}

// ---- Cachegrind ----

/// `CACHEGRIND_START_INSTRUMENTATION` and `CACHEGRIND_STOP_INSTRUMENTATION` of
/// cachegrind.h. Without Valgrind, these instructions do nothing.
fn cachegrind(on: bool) {
    let request = [0x4347_0000 + u64::from(!on), 0, 0, 0, 0, 0];
    // Safety: the rotations add up to 128 bits, and the exchange has one operand.
    unsafe {
        std::arch::asm!(
            "rol rdi, 3",
            "rol rdi, 13",
            "rol rdi, 61",
            "rol rdi, 51",
            "xchg rbx, rbx",
            in("rax") request.as_ptr(),
            inout("rdx") 0u64 => _,
        );
    }
}

// ---- corpus ----

struct Wire {
    method: &'static str,
    authority: String,
    target: String,
    headers: Vec<(&'static str, String)>,
}

fn hex(number: usize) -> String {
    format!("{:032x}", (number as u128 + 1) * 0x0123_4567_89ab_cdef_0123_4567)
}

fn tenant(route: usize) -> String {
    format!("tenant-{}", route % TENANTS)
}

fn host(route: usize) -> String {
    format!("a-{}.{DOMAIN}", hex(route))
}

fn route(n: usize) -> Route {
    Route {
        route_id: hex(n),
        hostname: Some(host(n)),
        shard: Some("a".into()),
        tenant_id: tenant(n),
        owner_actor_uid: Some(format!("actor-{}", hex(n + ROUTES))),
        owner_zone: Some("sandbox".into()),
        route_epoch: 3,
        activation_id: Some(format!("activation-{}", hex(n + 2 * ROUTES))),
        runtime_ref: Some(format!("factory-r-homelab/actor-{n}")),
        upstream_addr: Some(([10, 42, 7, n as u8], 8080).into()),
        parked: false,
        allow_iframe_embed: false,
        interstitial_enabled: false,
        allow_principals: None,
        allow_zones: None,
        // Half of the routes name their readers.
        allow_groups: (n / TENANTS % 2 == 0).then(|| vec!["operators".into(), "readers".into()]),
        owner_binding: None,
        binding_id: hex(n + 3 * ROUTES),
        csp: CSP.into(),
        endpoint_expires_at_ms: Some(EXPIRY_S * 1000),
        seq: 0,
    }
}

fn principal(caller: usize) -> Principal {
    Principal {
        tenant_id: tenant(caller),
        actor_id: format!("spiffe://mesh.example.net/ns/agents/sa/caller-{caller}"),
        actor_uid: format!("uid-{}", hex(caller)),
        zone: "client".into(),
        groups: vec!["everyone".into(), "readers".into()],
        expires_at_ms: EXPIRY_S * 1000,
    }
}

/// A signed token, as long as those of the control plane.
fn token(key: &SigningKey, typ: &str, claims: &serde_json::Value) -> String {
    let header = serde_json::json!({"alg": "EdDSA", "kid": "mesh-1", "typ": typ});
    let signed = [&header, claims].map(|part| URL_SAFE_NO_PAD.encode(part.to_string())).join(".");
    let signature = key.sign(signed.as_bytes()).to_bytes();
    format!("{signed}.{}", URL_SAFE_NO_PAD.encode(signature))
}

fn bearer(key: &SigningKey, caller: usize) -> String {
    let who = principal(caller);
    let claims = serde_json::json!({
        "iss": ISSUER, "aud": "mesh", "exp": EXPIRY_S, "sub": who.actor_id, "uid": who.actor_uid,
        "tenant_id": who.tenant_id, "zone": who.zone, "groups": who.groups,
    });
    token(key, "JWT", &claims)
}

fn session(key: &SigningKey, browser: usize) -> String {
    let claims = serde_json::json!({
        "iss": ISSUER, "exp": EXPIRY_S, "route_id": hex(browser), "embed": false, "tenant_id": tenant(browser),
        "actor_id": format!("user-{browser}@example.net"), "zone": "client", "groups": ["everyone", "readers"],
    });
    token(key, "mesh-session+jwt", &claims)
}

/// The headers that Envoy adds or passes on for each request.
fn common(n: usize, method: &str, authority: &str, target: &str) -> Vec<(&'static str, String)> {
    [
        (":authority", authority),
        (":method", method),
        (":path", target),
        (":scheme", "https"),
        ("x-forwarded-for", "203.0.113.7"),
        ("x-forwarded-proto", "https"),
        ("x-envoy-external-address", "203.0.113.7"),
        ("x-request-id", &hex(n)),
        ("traceparent", &format!("00-{}-{}-01", hex(n), &hex(n)[16..])),
    ]
    .map(|(name, value)| (name, value.to_owned()))
    .into()
}

fn agent_request(key: &SigningKey, n: usize) -> Wire {
    let caller = n * 7 % CALLERS;
    // A caller reaches the routes of its own tenant.
    let authority = host((caller + n / 3 * TENANTS) % ROUTES);
    let method = ["GET", "POST", "GET", "PUT"][n % 4];
    let target = format!("/v1/sessions/{n}/events?after={}&limit=50", n * 31);
    let mut headers = common(n, method, &authority, &target);
    headers.push(("x-mesh-authorization", format!("Bearer {}", bearer(key, caller))));
    headers.push(("user-agent", "turn-agent/2".into()));
    headers.push(("accept", "application/json".into()));
    headers.push(("content-type", ["application/json", "application/grpc"][n / 5 % 2].into()));
    if n % 4 == 1 {
        // The token of the application itself. The module must read its issuer.
        let claims = serde_json::json!({"iss": "https://app.example.net", "sub": n, "exp": EXPIRY_S});
        headers.push(("authorization", format!("Bearer {}", token(key, "JWT", &claims))));
    }
    Wire { method, authority, target, headers }
}

fn browser_request(key: &SigningKey, n: usize) -> Wire {
    let browser = n / COOKIE_EVERY % BROWSERS;
    let authority = host(browser);
    let kind = n / COOKIE_EVERY % 4;
    let (method, target, accept) = [
        ("GET", "/", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8"),
        ("GET", "/assets/app-5f3a9c.js?v=12", "*/*"),
        ("POST", "/api/messages", "application/json"),
        ("GET", "/socket", "*/*"),
    ][kind];
    let mut headers = common(n, method, &authority, target);
    headers.push(("cookie", format!("theme=dark; __Host-mesh-session={}; app_sid={}", session(key, browser), hex(n))));
    headers.push(("user-agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko)".into()));
    headers.push(("accept", accept.into()));
    headers.push(("accept-encoding", "gzip, deflate, br, zstd".into()));
    headers.push(("accept-language", "en-GB,en;q=0.9".into()));
    headers.push(("sec-fetch-site", "same-origin".into()));
    if kind >= 2 {
        headers.push(("origin", format!("https://{authority}")));
    }
    if kind == 3 {
        headers.push(("upgrade", "websocket".into()));
        headers.push(("connection", "Upgrade".into()));
    }
    Wire { method, authority, target: target.into(), headers }
}

/// The facts and the lease that the control plane sends.
fn connect(mesh: &Mesh, warm: &Warm, key: &SigningKey) {
    let edges = |tenant: usize| {
        let zones = HashMap::from([("sandbox".to_owned(), DISCOVER | ROUTE), ("infra".to_owned(), DISCOVER)]);
        (format!("tenant-{tenant}"), HashMap::from([("client".to_owned(), zones)]))
    };
    let policy = Arc::new(Policy { version: 1, edges: (0..TENANTS).map(edges).collect() });
    warm.facts.change(|facts| {
        facts.configure(Config {
            enabled: true,
            sandbox_domain: DOMAIN.into(),
            auth_host: "auth.example.net".into(),
            shard: "a".into(),
            route_id_format: RouteIdFormat::Hex,
            named_routes_enabled: false,
            mesh_issuer: ISSUER.into(),
            interstitial_enabled: true,
            caller_cache_ttl_ms: 5_000,
            endpoint_swr_ms: 0,
            pseudonym_key: Hidden(vec![1; 32]),
            caller_cache_key: Hidden(CALLER_KEY.into()),
            local_dev_only: false,
            upstream_mode: UpstreamMode::OriginalDst,
        });
        facts.jwks = HashMap::from([("mesh-1".to_owned(), key.verifying_key())]);
        facts.policy = Some(policy.clone());
        // A revocation of the last minutes, which hits none of the requests.
        facts.tombstone(Cut::Principal { tenant_id: None, actor_uid: "uid-revoked".into() }, None);
        facts.replace_routes((0..ROUTES).map(route).collect());
        for n in 0..CALLERS {
            let mac = Hmac::<Sha256>::new_from_slice(&CALLER_KEY).expect("a key of any length");
            let digest = mac.chain_update(bearer(key, n)).finalize().into_bytes().into();
            facts.put_caller(digest, Caller { principal: principal(n), until_ms: EXPIRY_S * 1000 }, 0);
        }
    });
    mesh.lease(1, Duration::from_secs(24 * 3600)).expect("the first lease");
    mesh.policy(policy, "microbench");
}

// ---- requests ----

type Fields<'a> = Vec<(&'a [u8], &'a [u8])>;

/// One request and the headers of its response. The stream stays open.
fn serve(mesh: &'static Mesh, warm: &Warm, wire: &Wire, headers: &Fields) -> StreamGuard<'static> {
    let nonce = random().expect("random bytes");
    let (stream, decision) = warm.facts.read(|facts| {
        let epoch = mesh.epoch();
        let request = RequestMeta {
            epoch,
            method: black_box(wire.method),
            authority: black_box(&wire.authority),
            target: black_box(&wire.target),
            headers: black_box(headers),
            nonce: &nonce,
        };
        let Verdict::FastAllow(decision) = evaluate(&request, facts, mesh.wall_ms()) else {
            panic!("{} {} is not a warm request", wire.method, wire.authority);
        };
        let cancel = Box::new(|reason| {
            black_box(reason);
        });
        let stream = mesh.open_warm(epoch.unwrap_or_default(), decision.identity.clone(), cancel);
        (stream.unwrap_or_else(|refused| panic!("no stream: {refused:?}")), decision)
    });
    for (name, _) in headers {
        black_box(decision.strips(black_box(name)));
    }
    black_box(decision.headers());
    black_box(&decision);

    mesh.count_request(black_box(200));
    black_box(forbidden_set_cookie(black_box(b"app_sid=5f3a9c; Path=/; HttpOnly; Secure; SameSite=Lax")));
    stream
}

struct Bench {
    mesh: &'static Mesh,
    warm: Warm,
    wires: &'static [Wire],
    fields: Vec<Fields<'static>>,
    open: VecDeque<StreamGuard<'static>>,
}

impl Bench {
    fn new() -> Self {
        let key = SigningKey::from_bytes(&[7; 32]);
        let mesh: &'static Mesh = Box::leak(Box::default());
        let warm = Warm::default();
        connect(mesh, &warm, &key);
        let wire = |n| if n % COOKIE_EVERY == 0 { browser_request(&key, n) } else { agent_request(&key, n) };
        let wires: &'static [Wire] = Vec::leak((0..CORPUS).map(wire).collect());
        let bytes = |wire: &'static Wire| wire.headers.iter().map(|(n, v)| (n.as_bytes(), v.as_bytes())).collect();
        let fields = wires.iter().map(bytes).collect();
        let mut bench = Bench { mesh, warm, wires, fields, open: VecDeque::with_capacity(OPEN_STREAMS + 1) };
        // Fills the registry, and finds a request that the module does not allow.
        bench.run(CORPUS);
        assert_eq!(bench.mesh.open_streams(), OPEN_STREAMS);
        bench
    }

    fn run(&mut self, requests: usize) {
        for n in 0..requests {
            let n = n % CORPUS;
            self.open.push_back(serve(self.mesh, &self.warm, &self.wires[n], &self.fields[n]));
            if self.open.len() > OPEN_STREAMS {
                self.open.pop_front();
            }
        }
    }
}

fn count(bench: &mut Bench) {
    let before = CALLS.load(Relaxed);
    cachegrind(true);
    bench.run(COUNT_REQUESTS);
    cachegrind(false);
    println!("count: {COUNT_REQUESTS} requests {} getrandom", CALLS.load(Relaxed) - before);
}

fn time(bench: &mut Bench) {
    bench.run(WARMUP_REQUESTS);
    let mut batches = Vec::with_capacity(BATCHES);
    let before = [&ALLOCATIONS, &ALLOCATED].map(|counter| counter.load(Relaxed));
    for _ in 0..BATCHES {
        let start = Instant::now();
        bench.run(CORPUS);
        batches.push(start.elapsed().as_nanos() as f64 / CORPUS as f64);
    }
    let after = [&ALLOCATIONS, &ALLOCATED].map(|counter| counter.load(Relaxed));
    batches.sort_by(f64::total_cmp);
    let per_request = |n: usize| (after[n] - before[n]) as f64 / (BATCHES * CORPUS) as f64;
    println!("microbench: METRIC fast_path_ns={:.1}", batches[BATCHES / 2]);
    println!("microbench: METRIC fast_path_allocs={:.4}", per_request(0));
    println!("microbench: METRIC fast_path_alloc_bytes={:.2}", per_request(1));
}

fn main() {
    match std::env::args().nth(1).as_deref() {
        Some("--mode=count") => count(&mut Bench::new()),
        Some("--mode=time") => time(&mut Bench::new()),
        _ => {
            eprintln!("usage: microbench --mode=count|--mode=time");
            std::process::exit(64);
        }
    }
}
