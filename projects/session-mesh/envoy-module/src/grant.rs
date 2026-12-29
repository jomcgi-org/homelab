//! Signed single-use grants, the Envoy side of `StreamProxy.take_grant/2`.
//!
//! ```text
//! x-mesh-envoy-grant: P "." base64url(HMAC-SHA256(key, P)),  P = base64url(JSON)
//! ```
//!
//! Both parts have no padding. The MAC covers the text of P, so nothing parses
//! the JSON before the signature is good.

use crate::headers::{normalize_host, request_path, valid_name, valid_value, visible_ascii};
use crate::state::{Clock, Identity, Key, Mesh, Refused, Ticket};
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use hmac::{Hmac, KeyInit, Mac};
use serde::Deserialize;
use sha2::Sha256;
use std::net::SocketAddr;

/// Why the module does not forward a request. Only the access log gets the name.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Refusal {
    NoGrant,
    BadSignature,
    BadGrant,
    WrongRequest,
    /// The grant names no usable upstream.
    BadUpstream,
    State(Refused),
}

impl From<Refused> for Refusal {
    fn from(refused: Refused) -> Self {
        Refusal::State(refused)
    }
}

impl Refusal {
    pub fn status(self) -> u16 {
        match self {
            Refusal::State(Refused::LeaseExpired | Refused::Overloaded) => 503,
            Refusal::BadUpstream => 502,
            _ => 403,
        }
    }

    /// The client learns the class of the refusal and nothing more.
    pub fn body(self) -> &'static str {
        match self {
            Refusal::State(Refused::LeaseExpired) => "lease expired",
            Refusal::State(Refused::Overloaded) => "overloaded",
            Refusal::BadUpstream => "upstream unavailable",
            _ => "forbidden",
        }
    }

    pub fn details(self) -> &'static str {
        match self {
            Refusal::NoGrant => "mesh_no_grant",
            Refusal::BadSignature => "mesh_bad_signature",
            Refusal::BadGrant => "mesh_bad_grant",
            Refusal::WrongRequest => "mesh_wrong_request",
            Refusal::BadUpstream => "mesh_bad_upstream",
            Refusal::State(refused) => match refused {
                Refused::LeaseExpired => "mesh_lease_expired",
                Refused::WrongEpoch => "mesh_wrong_epoch",
                Refused::GrantExpired => "mesh_grant_expired",
                Refused::GrantTooLong => "mesh_grant_too_long",
                Refused::Replayed => "mesh_grant_replayed",
                Refused::Overloaded => "mesh_overloaded",
                Refused::Revoked => "mesh_revoked",
                Refused::CredentialExpired => "mesh_credential_expired",
                Refused::HandleInUse => "mesh_handle_in_use",
            },
        }
    }
}

#[derive(Deserialize)]
struct Payload {
    kid: String,
    jti: String,
    exp_ms: u64,
    epoch: u64,
    method: String,
    host: String,
    path: String,
    challenge: Option<Challenge>,

    // A challenge has none of these.
    route_id: Option<String>,
    route_epoch: Option<u64>,
    tenant_id: Option<String>,
    owner_actor_uid: Option<String>,
    owner_zone: Option<String>,
    activation_id: Option<String>,
    runtime_ref: Option<String>,
    principal: Option<Principal>,
    charge_handle: Option<String>,
    upstream: Option<Upstream>,
    csp: Option<String>,
}

#[derive(Deserialize)]
struct Principal {
    actor_id: String,
    actor_uid: String,
    zone: String,
    expires_at_ms: u64,
}

#[derive(Deserialize)]
struct Upstream {
    mode: Mode,
    addr: Option<String>,
    host: Option<String>,
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Mode {
    OriginalDst,
    Cluster,
}

/// An answer of the control plane that `ext_authz` cannot return, because it
/// takes every 200 as an allow.
#[derive(Debug, PartialEq, Eq, Deserialize)]
pub struct Challenge {
    pub status: u16,
    pub headers: Vec<(String, String)>,
    pub body: String,
}

#[derive(Debug, PartialEq, Eq)]
pub struct Forward {
    pub identity: Identity,
    /// The value of `x-envoy-original-dst-host`. Without one, the Envoy route
    /// selects the upstream.
    pub address: Option<SocketAddr>,
    pub host: Option<String>,
    /// The value of the configured target header.
    pub target: Option<String>,
    pub csp: String,
}

#[derive(Debug, PartialEq, Eq)]
pub enum Decision {
    Challenge(Challenge),
    /// The caller must still `open` the stream with this ticket.
    Forward(Box<Forward>),
}

pub struct Request<'a> {
    pub method: &'a str,
    pub authority: &'a str,
    pub target: &'a str,
}

/// Verifies and uses up a grant. As in `StreamProxy.pop_grant/2`, a grant that
/// is shown with the wrong request is used up too.
pub fn authorize<C: Clock>(
    mesh: &Mesh<C>,
    token: Option<&[u8]>,
    request: &Request,
    want_target: bool,
) -> Result<(Ticket, Decision), Refusal> {
    // A lost control plane also takes the keys. Say so instead of 403.
    if !mesh.live() {
        return Err(Refused::LeaseExpired.into());
    }
    let payload = verify(token.ok_or(Refusal::NoGrant)?, &mesh.keys())?;
    if payload.jti.is_empty() || payload.jti.len() > 128 {
        return Err(Refusal::BadGrant);
    }
    let ticket = Ticket { epoch: payload.epoch, jti: payload.jti.clone(), exp_ms: payload.exp_ms };
    mesh.redeem(&ticket)?;
    if payload.method != request.method
        || normalize_host(&payload.host) != normalize_host(request.authority)
        || payload.path != request_path(request.target)
    {
        return Err(Refusal::WrongRequest);
    }
    Ok((ticket, decide(payload, want_target)?))
}

fn verify(token: &[u8], keys: &[(String, Key)]) -> Result<Payload, Refusal> {
    let dot = token.iter().position(|b| *b == b'.').ok_or(Refusal::BadGrant)?;
    let (signed, mac) = (&token[..dot], &token[dot + 1..]);
    let mac = URL_SAFE_NO_PAD.decode(mac).map_err(|_| Refusal::BadGrant)?;
    let (kid, _) = keys
        .iter()
        .find(|(_, key)| {
            let expected = Hmac::<Sha256>::new_from_slice(key).expect("HMAC takes a key of any length");
            // This compares in constant time.
            expected.chain_update(signed).verify_slice(&mac).is_ok()
        })
        .ok_or(Refusal::BadSignature)?;
    let json = URL_SAFE_NO_PAD.decode(signed).map_err(|_| Refusal::BadGrant)?;
    let payload: Payload = serde_json::from_slice(&json).map_err(|_| Refusal::BadGrant)?;
    if payload.kid == *kid {
        Ok(payload)
    } else {
        Err(Refusal::BadSignature)
    }
}

fn decide(payload: Payload, want_target: bool) -> Result<Decision, Refusal> {
    let bad = Refusal::BadGrant;
    if let Some(challenge) = payload.challenge {
        let headers = challenge.headers.iter().all(|(name, value)| valid_name(name) && valid_value(value));
        if !headers || !(200..600).contains(&challenge.status) {
            return Err(bad);
        }
        return Ok(Decision::Challenge(challenge));
    }
    let principal = payload.principal.ok_or(bad)?;
    let identity = Identity {
        tenant_id: payload.tenant_id.ok_or(bad)?,
        route_id: payload.route_id.ok_or(bad)?,
        route_epoch: payload.route_epoch.ok_or(bad)?,
        owner_actor_uid: payload.owner_actor_uid.ok_or(bad)?,
        owner_zone: payload.owner_zone,
        activation_id: payload.activation_id,
        runtime_ref: payload.runtime_ref,
        actor_id: principal.actor_id,
        actor_uid: principal.actor_uid,
        zone: principal.zone,
        expires_at_ms: principal.expires_at_ms,
        charge_handle: payload.charge_handle.ok_or(bad)?,
    };
    // These become request headers.
    let named = [&identity.route_id, &identity.owner_actor_uid, &identity.charge_handle];
    let activation = identity.activation_id.as_deref().unwrap_or_default();
    if !named.iter().all(|value| visible_ascii(value)) || !valid_value(activation) || identity.charge_handle.len() > 128 {
        return Err(bad);
    }
    let csp = payload.csp.filter(|csp| !csp.is_empty() && valid_value(csp)).ok_or(bad)?;

    let upstream = payload.upstream.ok_or(bad)?;
    let address = match (upstream.mode, upstream.addr) {
        (Mode::Cluster, _) => None,
        (Mode::OriginalDst, addr) => {
            Some(addr.and_then(|addr| addr.parse::<SocketAddr>().ok()).ok_or(Refusal::BadUpstream)?)
        }
    };
    let host = upstream.host.filter(|host| !host.is_empty());
    if host.as_deref().is_some_and(|host| !visible_ascii(host)) {
        return Err(Refusal::BadUpstream);
    }
    // Only the binding of the runtime may name the target, so no value means no
    // request.
    let target = match (want_target, &identity.runtime_ref) {
        (false, _) => None,
        (true, Some(target)) if visible_ascii(target) => Some(target.clone()),
        (true, _) => return Err(Refusal::BadUpstream),
    };
    Ok(Decision::Forward(Box::new(Forward { identity, address, host, target, csp })))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::state::{Cut, Reason, MAX_HANDOFF_MS};
    use crate::test_util::{mesh_at, TestClock};
    use serde_json::{json, Value};
    use std::time::Duration;

    const KEY: Key = [7; 32];
    const NOW: u64 = 1_000_000;
    const GET: Request = Request { method: "GET", authority: "App.Example:443", target: "/a?q=1" };

    fn sign(key: &Key, payload: &Value) -> String {
        let signed = URL_SAFE_NO_PAD.encode(payload.to_string());
        let mac = Hmac::<Sha256>::new_from_slice(key).unwrap().chain_update(&signed).finalize().into_bytes();
        format!("{signed}.{}", URL_SAFE_NO_PAD.encode(mac))
    }

    fn payload(jti: &str) -> Value {
        json!({
            "kid": "k1", "jti": jti, "exp_ms": NOW + 5000, "epoch": 1,
            "method": "GET", "host": "app.example", "path": "/a",
            "route_id": "r", "route_epoch": 3, "tenant_id": "t", "owner_actor_uid": "o", "owner_zone": "oz",
            "activation_id": "act", "runtime_ref": "space/actor",
            "principal": {"actor_id": "i", "actor_uid": "u", "zone": "z", "expires_at_ms": NOW + 60_000},
            "charge_handle": "h",
            "upstream": {"mode": "original_dst", "addr": "192.0.2.1:80", "host": "app.example"},
            "csp": "frame-ancestors 'none'", "challenge": null, "later": true,
        })
    }

    fn mesh() -> &'static Mesh<TestClock> {
        let mesh = mesh_at(NOW);
        mesh.grant_key("k1".into(), KEY);
        mesh.lease(1, Duration::from_secs(20)).unwrap();
        mesh
    }

    fn run(mesh: &Mesh<TestClock>, token: &str) -> Result<(Ticket, Decision), Refusal> {
        authorize(mesh, Some(token.as_bytes()), &GET, true)
    }

    // The answer to one change of a good grant.
    fn changed(change: impl FnOnce(&mut Value)) -> Result<Decision, Refusal> {
        let mut payload = payload("j");
        change(&mut payload);
        run(mesh(), &sign(&KEY, &payload)).map(|(_, decision)| decision)
    }

    /// The vector that a second implementation of the format can use.
    #[test]
    fn signature_vector() {
        let signed = URL_SAFE_NO_PAD.encode(r#"{"kid":"k1"}"#);
        assert_eq!(signed, "eyJraWQiOiJrMSJ9");
        let mac = Hmac::<Sha256>::new_from_slice(&[0x0b; 20]).unwrap().chain_update(b"Hi There").finalize().into_bytes();
        // RFC 4231, test case 1.
        assert_eq!(mac[..4], [0xb0, 0x34, 0x4c, 0x61]);
    }

    #[test]
    fn a_good_grant_works_once() {
        let mesh = mesh();
        let token = sign(&KEY, &payload("j"));
        let (ticket, decision) = run(mesh, &token).unwrap();
        let Decision::Forward(forward) = decision else { panic!("no route") };
        assert_eq!((ticket.epoch, forward.address), (1, Some("192.0.2.1:80".parse().unwrap())));
        assert_eq!((forward.host.as_deref(), forward.target.as_deref()), (Some("app.example"), Some("space/actor")));
        assert_eq!((forward.identity.route_epoch, forward.csp.as_str()), (3, "frame-ancestors 'none'"));
        assert_eq!(forward.identity.owner_zone.as_deref(), Some("oz"));
        assert_eq!(run(mesh, &token).unwrap_err(), Refused::Replayed.into());
        // A second token with the same jti is the same grant.
        let mut other = payload("j");
        other["path"] = json!("/b");
        assert_eq!(run(mesh, &sign(&KEY, &other)).unwrap_err(), Refused::Replayed.into());
    }

    #[test]
    fn the_wrong_request_uses_the_grant_up() {
        for (method, authority, target) in [
            ("POST", "app.example", "/a"),
            ("get", "app.example", "/a"),
            ("GET", "app.example.evil", "/a"),
            ("GET", "", "/a"),
            ("GET", "app.example", "/a/"),
            ("GET", "app.example", "/A"),
            ("GET", "app.example", "/%61"),
            ("GET", "app.example", "/?/a"),
        ] {
            let mesh = mesh();
            let token = sign(&KEY, &payload("j"));
            let request = Request { method, authority, target };
            let refused = authorize(mesh, Some(token.as_bytes()), &request, true).unwrap_err();
            assert_eq!(refused, Refusal::WrongRequest, "{method} {authority} {target}");
            assert_eq!(run(mesh, &token).unwrap_err(), Refused::Replayed.into());
        }
    }

    #[test]
    fn only_an_active_key_signs() {
        let mesh = mesh();
        let good = sign(&KEY, &payload("j"));
        let (signed, mac) = good.split_once('.').unwrap();
        for token in [
            sign(&[8; 32], &payload("j")),
            format!("{}.{mac}", URL_SAFE_NO_PAD.encode(payload("k").to_string())),
            format!("{signed}."),
            format!("{signed}.{}", &mac[..42]),
        ] {
            let refused = run(mesh, &token).unwrap_err();
            assert!(matches!(refused, Refusal::BadSignature | Refusal::BadGrant), "{refused:?}");
        }
        for token in ["", ".", "a", "a.b.c", signed] {
            assert!(matches!(run(mesh, token).unwrap_err(), Refusal::BadSignature | Refusal::BadGrant), "{token}");
        }
        assert_eq!(authorize(mesh, None, &GET, true).unwrap_err(), Refusal::NoGrant);
        let mut wrong_kid = payload("j");
        wrong_kid["kid"] = json!("k2");
        assert_eq!(run(mesh, &sign(&KEY, &wrong_kid)).unwrap_err(), Refusal::BadSignature);

        // Both keys work during a rotation, and the third ends the first.
        let signed_by = |kid: &str, key: &Key, jti: &str| {
            let mut payload = payload(jti);
            payload["kid"] = json!(kid);
            run(mesh, &sign(key, &payload)).map(|_| ())
        };
        mesh.grant_key("k2".into(), [2; 32]);
        assert_eq!(signed_by("k1", &KEY, "a"), Ok(()));
        assert_eq!(signed_by("k2", &[2; 32], "b"), Ok(()));
        mesh.grant_key("k3".into(), [3; 32]);
        assert_eq!(signed_by("k1", &KEY, "c"), Err(Refusal::BadSignature));
        assert_eq!(signed_by("k2", &[2; 32], "d"), Ok(()));
        assert_eq!(signed_by("k3", &[3; 32], "e"), Ok(()));
        // The good grant from the start is still unused.
        mesh.grant_key("k1".into(), KEY);
        assert!(run(mesh, &good).is_ok());
    }

    #[test]
    fn time_and_epoch() {
        for (exp_ms, refused) in [
            (NOW - 1, Refused::GrantExpired),
            (NOW, Refused::GrantExpired),
            (NOW + MAX_HANDOFF_MS + 1, Refused::GrantTooLong),
            (u64::MAX, Refused::GrantTooLong),
        ] {
            assert_eq!(changed(|p| p["exp_ms"] = json!(exp_ms)).unwrap_err(), refused.into(), "{exp_ms}");
        }
        assert!(changed(|p| p["exp_ms"] = json!(NOW + 1)).is_ok());
        for epoch in [0, 2] {
            assert_eq!(changed(|p| p["epoch"] = json!(epoch)).unwrap_err(), Refused::WrongEpoch.into());
        }
        let mesh = mesh();
        mesh.expire();
        assert_eq!(run(mesh, "x").unwrap_err().status(), 503);
        assert_eq!(authorize(mesh, None, &GET, true).unwrap_err().status(), 503);
    }

    #[test]
    fn a_grant_from_before_a_cut_is_dead() {
        let mesh = mesh();
        let (ticket, decision) = run(mesh, &sign(&KEY, &payload("j"))).unwrap();
        mesh.cut(Cut::Route { tenant_id: Some("t".into()), route_id: "r".into() }, "test");
        let Decision::Forward(forward) = decision else { panic!("no route") };
        let cancel = Box::new(|_: Reason| panic!("never opened"));
        assert_eq!(mesh.open(&ticket, forward.identity, cancel).err(), Some(Refused::Revoked));
    }

    #[test]
    fn upstream_rules() {
        let route = |change: fn(&mut Value)| match changed(change) {
            Ok(Decision::Forward(forward)) => Ok(forward),
            Ok(_) => panic!("a challenge"),
            Err(refusal) => Err(refusal),
        };
        let cluster = route(|p| p["upstream"] = json!({"mode": "cluster", "addr": null, "host": null})).unwrap();
        assert_eq!((cluster.address, cluster.host), (None, None));
        assert!(route(|p| p["upstream"]["addr"] = json!("[2001:db8::1]:80")).is_ok());
        for bad in [json!(null), json!("sandbox:80"), json!("192.0.2.1"), json!("192.0.2.1:80\r\nx: y"), json!("")] {
            let refusal = changed(|p| p["upstream"]["addr"] = bad.clone()).unwrap_err();
            assert_eq!((refusal, refusal.status()), (Refusal::BadUpstream, 502), "{bad}");
        }
        for bad in [json!(null), json!(""), json!("a b"), json!("a\n"), json!("é")] {
            assert_eq!(changed(|p| p["runtime_ref"] = bad.clone()).unwrap_err(), Refusal::BadUpstream, "{bad}");
        }
        assert_eq!(changed(|p| p["upstream"]["host"] = json!("a\r\nb")).unwrap_err(), Refusal::BadUpstream);
        // Without the setting, no route needs a runtime reference.
        let mut plain = payload("j");
        plain["runtime_ref"] = json!(null);
        assert!(authorize(mesh(), Some(sign(&KEY, &plain).as_bytes()), &GET, false).is_ok());
    }

    #[test]
    fn a_grant_must_be_complete() {
        for field in ["jti", "exp_ms", "epoch", "method", "host", "path", "route_id", "route_epoch", "tenant_id", "owner_actor_uid", "principal", "charge_handle", "upstream", "csp", "kid"] {
            assert_eq!(changed(|p| drop(p.as_object_mut().unwrap().remove(field))).unwrap_err(), Refusal::BadGrant, "{field}");
        }
        for (field, value) in [
            ("jti", json!("")),
            ("jti", json!("j".repeat(129))),
            ("charge_handle", json!("h".repeat(129))),
            ("charge_handle", json!("a\r\nb: c")),
            ("route_id", json!("")),
            ("activation_id", json!("a\nb")),
            ("csp", json!("a\r\nset-cookie: b")),
            ("csp", json!("")),
            ("upstream", json!({"mode": "other"})),
        ] {
            assert_eq!(changed(|p| p[field] = value.clone()).unwrap_err(), Refusal::BadGrant, "{field} {value}");
        }
    }

    #[test]
    fn challenges() {
        let minimal = |challenge: Value| {
            changed(|p| {
                *p = json!({"kid": "k1", "jti": "j", "exp_ms": NOW + 5000, "epoch": 1, "method": "GET",
                            "host": "app.example", "path": "/a", "challenge": challenge})
            })
        };
        let good = json!({"status": 200, "headers": [["content-type", "text/html"]], "body": "<p>"});
        assert_eq!(
            minimal(good).unwrap(),
            Decision::Challenge(Challenge {
                status: 200,
                headers: vec![("content-type".into(), "text/html".into())],
                body: "<p>".into()
            })
        );
        for bad in [
            json!({"status": 101, "headers": [], "body": ""}),
            json!({"status": 600, "headers": [], "body": ""}),
            json!({"status": 200, "headers": [[":status", "500"]], "body": ""}),
            json!({"status": 200, "headers": [["a", "b\r\nc: d"]], "body": ""}),
            json!({"status": 200, "headers": [["a"]], "body": ""}),
            json!({"status": 200, "headers": []}),
        ] {
            assert_eq!(minimal(bad.clone()).unwrap_err(), Refusal::BadGrant, "{bad}");
        }
        // A route in the same grant does not open an upstream.
        let both = changed(|p| p["challenge"] = json!({"status": 200, "headers": [], "body": ""})).unwrap();
        assert!(matches!(both, Decision::Challenge(_)));
    }
}
