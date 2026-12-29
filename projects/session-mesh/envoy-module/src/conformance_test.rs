//! The requests that `fast_path_conformance_test.exs` gives to
//! `Mesh.Ingress.ExtAuthz`. The facts go through the control protocol.

use super::*;
use crate::protocol::{self, Command};
use base64::engine::general_purpose::STANDARD;
use ed25519_dalek::{Signer, SigningKey};
use serde_json::{json, Map, Value};

const FIXTURE: &str = include_str!("../../control/test/support/fast_path_conformance.json");
const NOW: u64 = 1_800_000_000_000;

fn text(value: &Value) -> &str {
    value.as_str().unwrap_or_else(|| panic!("want a string, got {value}"))
}

fn merged(mut base: Value, change: &Value) -> Value {
    let fields = change.as_object().cloned().unwrap_or_default();
    base.as_object_mut().unwrap().extend(fields);
    base
}

fn apply(snapshot: &mut Snapshot, message: Value) {
    let line = serde_json::to_vec(&message).unwrap();
    match protocol::parse(&line).unwrap_or_else(|error| panic!("{error}: {message}")) {
        Command::FastPathConfig(config) => snapshot.configure(*config),
        Command::Jwks(jwks) => snapshot.jwks = jwks,
        Command::Policy(policy) => snapshot.policy = Some(Arc::new(policy)),
        Command::RouteSnapshot(routes) => snapshot.replace_routes(routes),
        Command::Tombstone { cut, expires_at_ms, .. } => snapshot.tombstone(cut, expires_at_ms),
        Command::CallerCachePut { digest, caller } => snapshot.put_caller(digest, caller, 0),
        other => panic!("{other:?} is no fact"),
    }
}

/// The facts of the fixture in their order, with the settings of one request.
fn snapshot(doc: &Value, change: &Value) -> Snapshot {
    let mut snapshot = Snapshot::default();
    let config = merged(doc["config"].clone(), change);
    apply(&mut snapshot, merged(config, &json!({"type": "fast_path_config"})));

    let seed = STANDARD.decode(text(&doc["session_key"]["seed_b64"])).unwrap();
    let public = SigningKey::from_bytes(&seed.try_into().unwrap()).verifying_key();
    let key = json!({"kid": doc["session_key"]["kid"], "public_b64": STANDARD.encode(public)});
    apply(&mut snapshot, json!({"type": "jwks", "keys": [key]}));
    apply(&mut snapshot, doc["policy"].clone());

    let ttl = doc["endpoint_ttl_ms"].as_u64().unwrap();
    let routes = doc["routes"].as_object().unwrap().values().map(|route| {
        let expiry = route["endpoint_age_ms"].as_u64().map(|age| NOW + ttl - age);
        merged(route.clone(), &json!({"endpoint_expires_at_ms": expiry}))
    });
    apply(&mut snapshot, json!({"type": "route_snapshot", "routes": routes.collect::<Value>()}));
    doc["tombstones"].as_array().unwrap().iter().for_each(|tombstone| apply(&mut snapshot, tombstone.clone()));

    let secret = STANDARD.decode(text(&doc["config"]["caller_cache_key_b64"])).unwrap();
    for (token, caller) in doc["callers"].as_object().unwrap() {
        let Some(left) = caller["cached_for_ms"].as_u64() else { continue };
        let principal = &doc["principals"][text(&caller["principal"])];
        let message = json!({
            "type": "caller_cache_put",
            "token_hmac_b64": STANDARD.encode(hmac(&secret).chain_update(token).finalize().into_bytes()),
            "principal": merged(principal.clone(), &json!({"expires_at_ms": NOW + 600_000})),
            "cache_expires_at_ms": NOW + left,
        });
        apply(&mut snapshot, message);
    }
    snapshot
}

fn cookie(doc: &Value, cookie: &Value) -> String {
    let who = &doc["principals"][text(&cookie["principal"])];
    let header = json!({"alg": "EdDSA", "typ": COOKIE_TYPE, "kid": doc["session_key"]["kid"]});
    let claims = json!({
        "iss": doc["config"]["mesh_issuer"],
        "exp": NOW as i64 / 1000 + cookie["exp_in_s"].as_i64().unwrap_or(600),
        "route_id": doc["routes"][text(&cookie["route"])]["route_id"],
        "embed": false,
        "tenant_id": who["tenant_id"],
        "actor_id": who["actor_id"],
        "zone": who["zone"],
        "groups": who["groups"],
        "runtime_binding": {"actor_uid": who["actor_uid"], "activation_id": "first", "runtime_ref": "local"},
    });
    let part = |value: Value| URL_SAFE_NO_PAD.encode(value.to_string());
    let signed = format!("{}.{}", part(merged(header, &cookie["header"])), part(merged(claims, &cookie["claims"])));
    let mut seed: [u8; 32] = STANDARD.decode(text(&doc["session_key"]["seed_b64"])).unwrap().try_into().unwrap();
    if cookie["seed"] == "other" {
        seed[0] ^= 1;
    }
    let signature = SigningKey::from_bytes(&seed).sign(signed.as_bytes());
    format!("{signed}.{}", URL_SAFE_NO_PAD.encode(signature.to_bytes()))
}

/// The headers of the upstream request, as the filter rewrites them.
fn upstream(headers: &[(String, String)], decision: &FastDecision) -> Vec<(String, String)> {
    let mut all: Vec<(String, String)> =
        headers.iter().filter(|(name, _)| !decision.strips(name.as_bytes())).cloned().collect();
    all.extend(decision.headers().into_iter().map(|(name, value)| (name.to_owned(), value)));
    all.sort();
    all
}

#[test]
fn a_sandbox_sets_the_cookies_that_the_stream_proxy_allows() {
    let doc: Value = serde_json::from_str(FIXTURE).unwrap();
    for pair in doc["set_cookies"].as_array().unwrap() {
        let forbidden = crate::headers::forbidden_set_cookie(text(&pair[0]).as_bytes());
        assert_eq!(!forbidden, pair[1].as_bool().unwrap(), "{pair}");
    }
}

#[test]
fn the_warm_path_answers_as_ext_authz_does() {
    let doc: Value = serde_json::from_str(FIXTURE).unwrap();
    let cookies: Map<String, Value> = doc["cookies"].as_object().unwrap().clone();
    let cookies: Vec<(String, String)> =
        cookies.iter().map(|(name, value)| (format!("{{{name}}}"), cookie(&doc, value))).collect();
    let mut counts = HashMap::new();
    for case in doc["cases"].as_array().unwrap() {
        let name = text(&case["name"]);
        let facts = snapshot(&doc, &case["config"]);
        let mut authority = match case["host"].as_str() {
            Some(host) => host.to_owned(),
            None => text(&doc["routes"][text(&case["route"])]["hostname"]).to_owned(),
        };
        if let Some(port) = case["port"].as_u64() {
            authority = format!("{authority}:{port}");
        }
        let fill = |value: &str| cookies.iter().fold(value.to_owned(), |text, (name, token)| text.replace(name, token));
        let headers: Vec<(String, String)> = case["headers"]
            .as_array()
            .unwrap()
            .iter()
            .map(|pair| (text(&pair[0]).to_owned(), fill(text(&pair[1]))))
            .collect();
        let raw: Vec<(&[u8], &[u8])> = headers.iter().map(|(n, v)| (n.as_bytes(), v.as_bytes())).collect();
        let request = RequestMeta {
            epoch: Some(1),
            method: case["method"].as_str().unwrap_or("GET"),
            authority: &authority,
            target: case["path"].as_str().unwrap_or("/"),
            headers: &raw,
            nonce: &std::array::from_fn(|i| i as u8),
        };
        let warm = match evaluate(&request, &facts, NOW) {
            Verdict::FastAllow(decision) => {
                let route = &doc["routes"].as_object().unwrap().values().find(|r| r["route_id"] == decision.identity.route_id);
                assert_eq!(decision.csp, text(&route.unwrap()["csp"]), "{name}");
                assert_eq!(decision.trigger_swr_refresh, case["refresh"] == true, "{name}");
                assert_eq!(decision.host, authority.split(':').next().unwrap(), "{name}");
                let handle = decision.identity.charge_handle.clone();
                let trace = decision.traceparent.clone();
                assert_eq!((handle.len(), trace.len()), (32, 55), "{name}");
                let mut want: Vec<(String, String)> = serde_json::from_value(case["upstream"].clone()).unwrap();
                want.push(("x-mesh-charge-handle".into(), handle));
                want.push(("traceparent".into(), trace));
                want.sort();
                assert_eq!(upstream(&headers, &decision), want, "{name}");
                assert_eq!(case["status"], 200, "{name}");
                "allow"
            }
            Verdict::Deny(denial) => {
                assert_eq!((json!(denial.status), json!(denial.body)), (case["status"].clone(), case["body"].clone()), "{name}");
                "deny"
            }
            Verdict::FallbackToBeam => "fallback",
        };
        assert_eq!(warm, text(&case["warm"]), "{name}");
        *counts.entry(warm).or_insert(0) += 1;
        // Without a lease, no fact counts.
        let denied = evaluate(&RequestMeta { epoch: None, ..request }, &facts, NOW);
        assert!(matches!(denied, Verdict::Deny(Denial { status: 503, .. })), "{name}");
    }
    eprintln!("conformance: {counts:?}");
    assert!(counts.values().sum::<i32>() > 100 && counts.len() == 3, "{counts:?}");
}
