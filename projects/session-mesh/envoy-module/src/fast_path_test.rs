use super::*;
use crate::state::MAX_CUTS;
use ed25519_dalek::{Signer, SigningKey};
use serde_json::{json, Value};

const NOW: u64 = 1_800_000_000_000;
const ID: &str = "0123456789abcdef0123456789abcdef";
const HOST: &str = "a-0123456789abcdef0123456789abcdef.mesh.localhost";

/// A small generator, so a failure repeats.
struct Random(u64);

impl Random {
    fn below(&mut self, limit: usize) -> usize {
        self.0 ^= self.0 << 13;
        self.0 ^= self.0 >> 7;
        self.0 ^= self.0 << 17;
        (self.0 >> 16) as usize % limit
    }

    fn text(&mut self, parts: &[&str], most: usize) -> String {
        (0..self.below(most + 1)).map(|_| parts[self.below(parts.len())]).collect()
    }
}

fn config() -> Config {
    Config {
        enabled: true,
        sandbox_domain: "mesh.localhost".into(),
        auth_host: "auth.example.net".into(),
        shard: "a".into(),
        route_id_format: RouteIdFormat::Hex,
        named_routes_enabled: false,
        mesh_issuer: "mesh".into(),
        interstitial_enabled: true,
        caller_cache_ttl_ms: 5_000,
        endpoint_swr_ms: 0,
        pseudonym_key: Hidden(vec![1; 32]),
        caller_cache_key: Hidden(vec![2; 32]),
        local_dev_only: false,
        upstream_mode: UpstreamMode::OriginalDst,
    }
}

fn route() -> Route {
    Route {
        route_id: ID.into(),
        hostname: Some(HOST.into()),
        shard: Some("a".into()),
        tenant_id: "t".into(),
        owner_actor_uid: Some("app".into()),
        owner_zone: Some("oz".into()),
        route_epoch: 1,
        activation_id: Some("first".into()),
        runtime_ref: Some("space/app".into()),
        upstream_addr: Some("127.0.0.1:80".parse().unwrap()),
        parked: false,
        allow_iframe_embed: false,
        interstitial_enabled: false,
        allow_principals: None,
        allow_zones: None,
        allow_groups: None,
        owner_binding: None,
        binding_id: ID.into(),
        csp: "frame-ancestors 'none'".into(),
        endpoint_expires_at_ms: None,
        seq: 0,
    }
}

fn principal() -> Principal {
    Principal {
        tenant_id: "t".into(),
        actor_id: "alice".into(),
        actor_uid: "uid-alice".into(),
        zone: "client".into(),
        groups: vec![],
        expires_at_ms: NOW + 60_000,
    }
}

fn key() -> SigningKey {
    SigningKey::from_bytes(&[7; 32])
}

fn digest(token: &str) -> [u8; 32] {
    hmac(&[2; 32]).chain_update(token).finalize().into_bytes().into()
}

fn facts() -> Snapshot {
    let zones = HashMap::from([("client".to_owned(), HashMap::from([("oz".to_owned(), DISCOVER | ROUTE)]))]);
    let mut facts = Snapshot {
        config: Some(config()),
        jwks: HashMap::from([("k".into(), key().verifying_key())]),
        policy: Some(Arc::new(Policy { version: 1, edges: HashMap::from([("t".into(), zones)]) })),
        ..Default::default()
    };
    facts.put_route(route());
    facts.put_caller(digest("token"), Caller { principal: principal(), until_ms: NOW + 5_000 }, NOW);
    facts
}

fn token(change: impl Fn(&mut Value, &mut Value)) -> String {
    let mut header = json!({"alg": "EdDSA", "kid": "k", "typ": COOKIE_TYPE});
    let mut claims = json!({
        "iss": "mesh", "exp": NOW / 1000 + 60, "route_id": ID, "embed": false,
        "tenant_id": "t", "actor_id": "alice", "zone": "client", "groups": ["readers"],
    });
    change(&mut header, &mut claims);
    let signed = [header, claims].map(|part| URL_SAFE_NO_PAD.encode(part.to_string())).join(".");
    let signature = key().sign(signed.as_bytes()).to_bytes();
    format!("{signed}.{}", URL_SAFE_NO_PAD.encode(signature))
}

fn ask(facts: &Snapshot, method: &str, authority: &str, headers: &[(&str, &str)], now_ms: u64) -> Verdict {
    let headers: Vec<(&[u8], &[u8])> = headers.iter().map(|(n, v)| (n.as_bytes(), v.as_bytes())).collect();
    let request = RequestMeta { epoch: Some(1), method, authority, target: "/", headers: &headers, nonce: &[9; 48] };
    evaluate(&request, facts, now_ms)
}

const BEARER: (&str, &str) = ("x-mesh-authorization", "Bearer token");

fn warm(facts: &Snapshot) -> Verdict {
    ask(facts, "GET", HOST, &[BEARER], NOW)
}

fn allowed(verdict: Verdict) -> bool {
    matches!(verdict, Verdict::FastAllow(_))
}

#[test]
fn an_allow_needs_each_fact() {
    assert!(allowed(warm(&facts())));
    assert_eq!(warm(&Snapshot::default()), Verdict::FallbackToBeam);
    type Change = fn(&mut Snapshot);
    let fallback: [Change; 9] = [
        |f| f.config = None,
        |f| f.config.as_mut().unwrap().enabled = false,
        |f| f.config.as_mut().unwrap().caller_cache_ttl_ms = 0,
        |f| f.config.as_mut().unwrap().caller_cache_key = Hidden(vec![]),
        |f| f.policy = None,
        |f| f.callers.clear(),
        |f| f.routes.clear(),
        |f| f.put_route(Route { upstream_addr: None, ..route() }),
        |f| f.put_route(Route { csp: "a\r\nb".into(), ..route() }),
    ];
    for (n, change) in fallback.iter().enumerate() {
        let mut facts = facts();
        change(&mut facts);
        assert_eq!(warm(&facts), Verdict::FallbackToBeam, "{n}");
    }
    let hidden: [Change; 6] = [
        |f| f.policy = Some(Arc::default()),
        |f| f.put_route(Route { owner_actor_uid: None, ..route() }),
        |f| f.put_route(Route { owner_actor_uid: Some(String::new()), ..route() }),
        |f| f.put_route(Route { hostname: None, ..route() }),
        |f| f.put_route(Route { shard: None, ..route() }),
        |f| f.put_route(Route { owner_zone: None, ..route() }),
    ];
    for (n, change) in hidden.iter().enumerate() {
        let mut facts = facts();
        change(&mut facts);
        assert_eq!(warm(&facts), NOT_FOUND.into(), "{n}");
    }
    // A cluster has its own address.
    let mut facts = facts();
    facts.put_route(Route { upstream_addr: None, ..route() });
    facts.config.as_mut().unwrap().upstream_mode = UpstreamMode::Cluster;
    assert!(matches!(warm(&facts), Verdict::FastAllow(d) if d.address.is_none()));
}

#[test]
fn a_tombstone_outlasts_its_cut_but_not_a_newer_route() {
    let route_cut = |tenant: Option<&str>| Cut::Route { tenant_id: tenant.map(Into::into), route_id: ID.into() };
    let owner = [route_cut(None), route_cut(Some("t")), Cut::Tenant("t".into())];
    for cut in owner {
        let mut facts = facts();
        facts.tombstone(cut.clone(), Some(NOW + 10));
        assert_eq!(warm(&facts), NOT_FOUND.into(), "{cut:?}");
        // Its end brings no old route back.
        assert_eq!(ask(&facts, "GET", HOST, &[BEARER], NOW + 10), Verdict::FallbackToBeam);
        // The control plane sends only a route that it does not deny.
        facts.put_route(route());
        assert!(allowed(warm(&facts)), "{cut:?}");
    }
    for tenant in [None, Some("t".to_owned())] {
        let mut facts = facts();
        facts.tombstone(Cut::Principal { tenant_id: tenant, actor_uid: "uid-alice".into() }, Some(NOW + 10));
        facts.put_route(route());
        assert_eq!(warm(&facts), NOT_FOUND.into());
        assert!(allowed(ask(&facts, "GET", HOST, &[BEARER], NOW + 10)));
        facts.sweep(NOW + 10);
        assert!(facts.tombstones.is_empty());
    }
    let others = [
        route_cut(Some("other")),
        Cut::Tenant("other".into()),
        Cut::Principal { tenant_id: Some("other".into()), actor_uid: "uid-alice".into() },
        Cut::Principal { tenant_id: None, actor_uid: "alice".into() },
    ];
    let mut facts = facts();
    others.into_iter().for_each(|cut| facts.tombstone(cut, None));
    assert!(allowed(warm(&facts)));
    // Without room for each one, nothing is certain.
    for n in 0..MAX_CUTS {
        facts.tombstone(Cut::Tenant(n.to_string()), None);
    }
    assert_eq!(warm(&facts), Verdict::FallbackToBeam);
}

#[test]
fn an_endpoint_is_fresh_then_due_then_stale() {
    let mut facts = facts();
    facts.config.as_mut().unwrap().endpoint_swr_ms = 100;
    let ask = |facts: &Snapshot| match warm(facts) {
        Verdict::FastAllow(decision) => Some(decision.trigger_swr_refresh),
        verdict => {
            assert_eq!(verdict, Verdict::FallbackToBeam);
            None
        }
    };
    let expiries = [(1, Some(false)), (0, Some(true)), (-99, Some(true)), (-100, None), (-(NOW as i64), None)];
    for (left, want) in expiries {
        let expiry = NOW.checked_add_signed(left);
        facts.put_route(Route { endpoint_expires_at_ms: expiry, ..route() });
        assert_eq!(ask(&facts), want, "{left}");
    }
    facts.config.as_mut().unwrap().endpoint_swr_ms = 0;
    facts.put_route(Route { endpoint_expires_at_ms: Some(NOW), ..route() });
    assert_eq!(ask(&facts), None);
}

#[test]
fn a_caller_ends_with_its_entry_and_with_its_credential() {
    let mut facts = facts();
    assert!(allowed(ask(&facts, "GET", HOST, &[BEARER], NOW + 4_999)));
    assert_eq!(ask(&facts, "GET", HOST, &[BEARER], NOW + 5_000), Verdict::FallbackToBeam);
    let short = Principal { expires_at_ms: NOW + 1, ..principal() };
    facts.put_caller(digest("token"), Caller { principal: short, until_ms: NOW + 5_000 }, NOW);
    assert!(allowed(warm(&facts)));
    assert_eq!(ask(&facts, "GET", HOST, &[BEARER], NOW + 1), Verdict::FallbackToBeam);

    // The same key keeps the callers, and a new one has other digests.
    facts.configure(config());
    assert_eq!(facts.callers.len(), 1);
    facts.configure(Config { caller_cache_key: Hidden(vec![3; 32]), ..config() });
    assert!(facts.callers.is_empty());

    let caller = |until_ms| Caller { principal: principal(), until_ms };
    for n in 0..MAX_CALLERS as u64 {
        facts.put_caller(digest(&n.to_string()), caller(NOW + 1 + n % 2), NOW);
    }
    facts.put_caller(digest("no room"), caller(NOW + 9), NOW);
    assert_eq!(facts.callers.len(), MAX_CALLERS);
    facts.put_caller(digest("room"), caller(NOW + 9), NOW + 1);
    assert_eq!(facts.callers.len(), MAX_CALLERS / 2 + 1);
}

#[test]
fn no_changed_cookie_verifies() {
    let good = token(|_, _| {});
    let facts = facts();
    let verify = |token: &str| verify_cookie(token, &facts.jwks, "mesh", NOW).is_some();
    assert!(verify(&good));
    for at in 0..good.len() {
        for with in [b'A', b'B', b'.', b'=', b'_'] {
            let mut bytes = good.clone().into_bytes();
            if bytes[at] != with {
                bytes[at] = with;
                assert!(!verify(std::str::from_utf8(&bytes).unwrap()), "{at}");
            }
        }
        assert!(!verify(&good[..at]) && !verify(&good[at + 1..]), "{at}");
    }
    assert!(!verify(&format!("{good}.")) && !verify(&format!("{good}=")) && !verify(&format!(" {good}")));
    assert!(verify_cookie(&good, &facts.jwks, "other", NOW).is_none());
    assert!(verify_cookie(&good, &Jwks::new(), "mesh", NOW).is_none());
    let expiry = NOW + 60_000;
    assert!(verify_cookie(&good, &facts.jwks, "mesh", expiry - 1).is_some());
    assert!(verify_cookie(&good, &facts.jwks, "mesh", expiry).is_none());

    type Change = fn(&mut Value, &mut Value);
    let refused: [Change; 12] = [
        |h, _| h["alg"] = "none".into(),
        |h, _| h["alg"] = "Ed25519".into(),
        |h, _| h["typ"] = "JWT".into(),
        |h, _| h["crit"] = json!(["b64"]),
        |h, _| drop(h.as_object_mut().unwrap().remove("kid")),
        |_, c| c["exp"] = json!(NOW as f64 / 1000.0 + 60.5),
        |_, c| c["exp"] = json!(u64::MAX),
        |_, c| c["embed"] = "false".into(),
        |_, c| c["tenant_id"] = "".into(),
        |_, c| c["groups"] = json!([""]),
        |_, c| c["runtime_binding"] = json!({"actor_uid": "u"}),
        |_, c| c["new_claim"] = json!(1),
    ];
    for (n, change) in refused.iter().enumerate() {
        assert!(!verify(&token(change)), "{n}");
    }
}

/// `Regex.match?` of the two patterns of `Mesh.Ingress.Hostname`, one character
/// class after the other.
fn reference_host(label: &str, words: bool, named: bool) -> Option<(bool, String)> {
    let lower = |s: &str| s.bytes().all(|b| b.is_ascii_lowercase());
    let shard = |s: &str| !s.is_empty() && s.len() <= 16 && s.bytes().all(|b| b.is_ascii_lowercase() || b.is_ascii_digit());
    let parts: Vec<&str> = label.split('-').collect();
    let hex = |s: &str| s.len() == 32 && s.chars().all(|c| "0123456789abcdef".contains(c));
    if parts.len() == 2 && shard(parts[0]) && hex(parts[1]) {
        return Some((true, parts[1].into()));
    }
    let valid = !label.is_empty() && label.len() <= 63 && !parts[0].is_empty() && !parts.last().unwrap().is_empty();
    if named {
        return valid.then(|| (false, label.into()));
    }
    let word = |s: &&str| (3..=16).contains(&s.len()) && lower(s);
    let is_words = [3, 4].contains(&parts.len()) && shard(parts[0]) && parts[1..].iter().all(word);
    (words && valid && is_words).then(|| (true, label.into()))
}

#[test]
fn a_host_is_read_as_its_patterns_say() {
    let mut random = Random(1);
    let parts = ["a", "-", "-fox", "-bold", "b7", "0", ID, "-", "sixteenletterszz", "x"];
    let mut found = [0; 3];
    for n in 0..60_000 {
        let (words, named) = (n % 3 == 1, n % 3 == 2);
        let label = random.text(&parts, 6);
        let format = if words { RouteIdFormat::Words } else { RouteIdFormat::Hex };
        let config = Config { route_id_format: format, named_routes_enabled: named, ..config() };
        let host = format!("{label}.mesh.localhost");
        let got = parse_host(&host, &config).map(|name| (name.shard.is_some(), name.route_id.to_owned()));
        let want = reference_host(&label, words, named);
        assert_eq!(got, want, "{label} words {words} named {named}");
        found[n % 3] += usize::from(want.is_some());
    }
    assert!(found.iter().all(|n| *n > 20), "{found:?}");

    for authority in ["", ":1", "a:", "a:0", "a:080", "a:65536", "a:+1", "a:1:2", "A", "a_b", "[::1]", "a b", "é"] {
        assert_eq!(split_authority(authority), None, "{authority:?}");
    }
    assert_eq!(split_authority("a.b-c:65535"), Some(("a.b-c", Some(65535))));
    assert_eq!(split_authority("a"), Some(("a", None)));
}

#[test]
fn a_bearer_has_one_scheme_and_one_token() {
    for (value, token) in [("Bearer a", "a"), ("bEARER \t a.b=", "a.b="), ("Bearer\tBearer", "Bearer")] {
        assert_eq!(bearer_token(value), Some(token));
    }
    for value in ["", "Bearer", "Bearer ", "Bearera", " Bearer a", "Bearer a ", "Bearer a b", "Bearer a,b", "Bearer \u{b}a", "Basic a"] {
        assert_eq!(bearer_token(value), None, "{value:?}");
    }
}

#[test]
fn no_mesh_cookie_survives() {
    let mut random = Random(2);
    let parts = ["__Host-mesh-session", "__host-MESH-x", "app", "=", "1", ";", "; ", " ", "\t", "mesh-", ";;"];
    let mut changed = 0;
    for _ in 0..60_000 {
        let values: Vec<String> = (0..random.below(3)).map(|_| random.text(&parts, 8)).collect();
        let values: Vec<&str> = values.iter().map(String::as_str).collect();
        // Every pair of the caller, without those of the mesh and the empty ones.
        let pairs = |text: &str| -> Vec<String> {
            text.split(';').map(|pair| pair.trim().to_owned()).filter(|pair| !pair.is_empty()).collect()
        };
        let mesh = |pair: &String| pair.to_ascii_lowercase().starts_with("__host-mesh-");
        let all = pairs(&values.join(";"));
        let kept: Vec<String> = all.iter().filter(|pair| !mesh(pair)).cloned().collect();
        match strip_mesh_cookies(&values) {
            CookieRewrite::Keep => assert_eq!(all, kept, "{values:?}"),
            CookieRewrite::Remove => assert!(kept.is_empty() && !all.is_empty(), "{values:?}"),
            CookieRewrite::Set(cookies) => {
                assert_eq!(pairs(&cookies), kept, "{values:?}");
                assert!(!kept.is_empty() && !cookies.starts_with(' '));
                changed += 1;
            }
        }
    }
    assert!(changed > 1_000, "{changed}");
}

#[test]
fn cookie_fields_need_no_utf8() {
    let fields = |values: &[&[u8]]| values.iter().map(|value| value.to_vec()).collect::<Vec<_>>();
    let stripped: [(&[&[u8]], Option<&[u8]>); 6] = [
        (&[b"a=\xff", b"b=1"], None),
        (&[b"a=\xff", b"__Host-mesh-session=x", b"b=1;c"], Some(b"a=\xff; b=1;c")),
        (&[b"\xc2\xa0__HOST-mesh-x=\xff; \xff=1"], Some(b"\xff=1")),
        (&[b"__Host-mesh-x", b" ;; "], Some(b"")),
        (&[b"app=1,__Host-mesh-x=1"], None),
        (&[], None),
    ];
    for (values, kept) in stripped {
        assert_eq!(without_mesh_cookies(&fields(values)).as_deref(), kept, "{values:?}");
    }
    let sessions: [(&[&[u8]], bool); 4] = [
        (&[b"__Host-mesh-session=x", b"a=\xff; __HOST-MESH-x"], true),
        (&[b"__Host-mesh-session=x; __Host-mesh-session=x"], true),
        (&[b"__Host-mesh-session=x", b"__Host-mesh-oauth-tx=y", b"\xff"], false),
        (&[], false),
    ];
    for (values, duplicate) in sessions {
        assert_eq!(duplicate_mesh_cookie(&fields(values)), duplicate, "{values:?}");
    }
}

#[test]
fn an_origin_is_exact() {
    let ok = |origin: &[&str], scheme, port| origin_ok("POST", false, origin, scheme, "h", port);
    for (origin, scheme, port, want) in [
        ("https://h", "https", None, true),
        ("https://h", "https", Some(443), true),
        ("https://h:443", "https", None, true),
        ("https://h:8443", "https", Some(8443), true),
        ("https://h", "https", Some(8443), false),
        ("https://h:080", "https", Some(80), false),
        ("https://hh", "https", None, false),
        ("https://h@h", "https", None, false),
        ("https://user@h", "https", None, false),
        ("HTTPS://h", "https", None, false),
        ("https://h ", "https", None, false),
        ("https://h, https://h", "https", None, false),
        ("http://h", "http", None, true),
        ("http://h:80", "http", Some(80), true),
        ("http://h", "http", Some(443), false),
    ] {
        assert_eq!(ok(&[origin], scheme, port), want, "{origin} {scheme} {port:?}");
    }
    assert!(!ok(&[], "https", None) && !ok(&["https://h", "https://h"], "https", None));
    // CONNECT is a WebSocket over HTTP/2.
    assert!(websocket_upgrade("CONNECT", &[]) && !origin_ok("CONNECT", true, &[], "https", "h", None));
    assert!(!websocket_upgrade("POST", &["websocket"]) && websocket_upgrade("GET", &["a", "b , WebSocket"]));
}

/// The format of `Headers.pseudonymous_user/4`, with a value from Erlang's
/// `term_to_binary({<<"r">>, <<"t">>, <<"a">>})`.
#[test]
fn a_pseudonym_covers_the_external_term() {
    let term = [131, 104, 3, 109, 0, 0, 0, 1, b'r', 109, 0, 0, 0, 1, b't', 109, 0, 0, 0, 1, b'a'];
    let mac = URL_SAFE_NO_PAD.encode(hmac(&[1; 32]).chain_update(term).finalize().into_bytes());
    assert_eq!(pseudonymous_user(&[1; 32], "r", "t", "a"), format!("u_{}", &mac[..22]));
    // The sizes keep the three values apart.
    let others = [("rt", "", "a"), ("r", "ta", ""), ("", "rt", "a"), ("r", "a", "t")];
    assert!(others.iter().all(|(b, t, a)| pseudonymous_user(&[1; 32], b, t, a) != pseudonymous_user(&[1; 32], "r", "t", "a")));
}

#[test]
fn a_value_that_is_not_ascii_goes_to_the_control_plane() {
    for name in ["authorization", "x-mesh-authorization", "cookie", "origin", "upgrade", "accept", "content-type"] {
        let headers: Vec<(&[u8], &[u8])> = vec![(b"x-mesh-authorization", b"Bearer token"), (name.as_bytes(), b"a\xff")];
        let request =
            RequestMeta { epoch: Some(1), method: "GET", authority: HOST, target: "/", headers: &headers, nonce: &[0; 48] };
        assert_eq!(evaluate(&request, &facts(), NOW), Verdict::FallbackToBeam, "{name}");
    }
}

/// Random requests: none gets in without a good credential for this host, and no
/// request makes the module panic.
#[test]
fn an_allow_needs_a_good_credential() {
    let good = token(|_, _| {});
    let other = token(|_, c| c["route_id"] = "f".repeat(32).into());
    let session = format!("__Host-mesh-session={good}");
    let foreign = format!("__Host-mesh-session={other}");
    let hosts = [HOST, HOST, HOST, "mesh.localhost", "a-f.mesh.localhost", "x", ""];
    let methods = ["GET", "GET", "POST", "CONNECT", "", "get"];
    let names = ["x-mesh-authorization", "cookie", "origin", "authorization", "upgrade", "accept", "content-type", "x"];
    let origin = format!("https://{HOST}");
    let values = ["Bearer token", "Bearer x", &session, &foreign, "a=1", &origin, "websocket", "text/html", "", ","];
    let facts = facts();
    let mut random = Random(3);
    let (mut opened, mut denied) = (0, 0);
    for _ in 0..20_000 {
        let headers: Vec<(&str, &str)> = (0..random.below(5))
            .map(|_| {
                let name = names[random.below(names.len())];
                // Most values fit their name.
                let fit = match name {
                    "x-mesh-authorization" => random.below(2),
                    "cookie" => 2 + random.below(3),
                    "origin" => 5,
                    _ => random.below(values.len()),
                };
                (name, values[if random.below(8) == 0 { random.below(values.len()) } else { fit }])
            })
            .collect();
        let (method, host) = (methods[random.below(methods.len())], hosts[random.below(hosts.len())]);
        match ask(&facts, method, host, &headers, NOW) {
            Verdict::FastAllow(decision) => {
                let count = |name, value| headers.iter().filter(|h| **h == (name, value)).count();
                let bearers = headers.iter().filter(|(name, _)| *name == "x-mesh-authorization").count();
                let by_bearer = bearers == 1 && count("x-mesh-authorization", "Bearer token") == 1;
                let by_cookie = bearers == 0 && count("cookie", session.as_str()) == 1;
                assert!(host == HOST && (by_bearer || by_cookie), "{method} {headers:?}");
                assert!(by_bearer || method == "GET" || count("origin", origin.as_str()) == 1, "{method} {headers:?}");
                assert!(decision.strips(b"x-mesh-authorization"));
                assert!(!decision.headers().iter().any(|(_, value)| value.contains(good.as_str())));
                opened += 1;
            }
            Verdict::Deny(_) => denied += 1,
            Verdict::FallbackToBeam => {}
        }
    }
    assert!(opened > 500 && denied > 500, "{opened} {denied}");
}
