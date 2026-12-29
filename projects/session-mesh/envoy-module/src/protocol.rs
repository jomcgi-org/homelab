//! Version 1 of the control protocol: one JSON object on each line.

use crate::fast_path::{Caller, Config, Hidden, Jwks, Principal, Route, RouteIdFormat, UpstreamMode};
use crate::state::{Cut, Identity, Key, Policy, Stats, DISCOVER, ROUTE};
use base64::alphabet;
use base64::engine::{DecodePaddingMode, Engine, GeneralPurpose, GeneralPurposeConfig};
use ed25519_dalek::VerifyingKey;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use std::collections::{BTreeMap, HashMap};

pub const VERSION: u64 = 1;
/// A longer line ends the connection. A policy is one line.
pub const MAX_LINE: usize = 8 * 1024 * 1024;

const STANDARD: GeneralPurpose = GeneralPurpose::new(
    &alphabet::STANDARD,
    GeneralPurposeConfig::new().with_decode_padding_mode(DecodePaddingMode::Indifferent),
);

#[derive(Debug, PartialEq, Eq)]
pub enum Command {
    GrantKey { kid: String, key: Secret },
    Lease { epoch: u64, ttl_ms: u64 },
    Expire,
    /// `started_ms` is the wall time of the revocation, for the metrics.
    Cut { cut: Cut, reason: Option<String>, started_ms: Option<u64> },
    LookupHandle { req_id: u64, handle: String },
    Stats,
    FastPathConfig(Box<Config>),
    Jwks(Jwks),
    Policy(Policy),
    /// Replaces every route.
    RouteSnapshot(Vec<Route>),
    RouteUpsert(Box<Route>),
    RouteDelete { route_id: String },
    /// A cut that also refuses each later warm request until its expiry.
    Tombstone { cut: Cut, reason: Option<String>, started_ms: Option<u64>, expires_at_ms: Option<u64> },
    CallerCachePut { digest: Key, caller: Caller },
    /// A later version of the control plane can add a type. Ignore it.
    Unknown(String),
}

/// A key that no log line can show.
#[derive(PartialEq, Eq)]
pub struct Secret(pub Key);

impl std::fmt::Debug for Secret {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Secret")
    }
}

#[derive(Deserialize)]
struct GrantKey {
    kid: String,
    key_b64: String,
}

#[derive(Deserialize)]
struct Lease {
    epoch: u64,
    ttl_ms: u64,
}

#[derive(Deserialize)]
struct CutFields {
    scope: String,
    tenant_id: Option<String>,
    route_id: Option<String>,
    actor_uid: Option<String>,
    stream_id: Option<u64>,
    reason: Option<String>,
    started_ms: Option<u64>,
}

#[derive(Deserialize)]
struct LookupHandle {
    req_id: u64,
    handle: String,
}

#[derive(Deserialize)]
struct ConfigFields {
    enabled: bool,
    sandbox_domain: String,
    auth_host: String,
    shard: String,
    route_id_format: RouteIdFormat,
    named_routes_enabled: bool,
    mesh_issuer: String,
    interstitial_enabled: bool,
    caller_cache_ttl_ms: u64,
    endpoint_swr_ms: u64,
    pseudonym_key_b64: String,
    /// Null without a caller cache.
    caller_cache_key_b64: Option<String>,
    local_dev_only: bool,
    upstream_mode: UpstreamMode,
}

#[derive(Deserialize)]
struct JwksFields {
    keys: Vec<JwkFields>,
}

#[derive(Deserialize)]
struct JwkFields {
    kid: String,
    public_b64: String,
}

#[derive(Deserialize)]
struct PolicyFields {
    version: u64,
    tenants: HashMap<String, TenantFields>,
}

#[derive(Deserialize)]
struct TenantFields {
    edges: Vec<(String, String, Vec<String>)>,
}

#[derive(Deserialize)]
struct RoutesFields {
    routes: Vec<Route>,
}

#[derive(Deserialize)]
struct RouteFields {
    route: Box<Route>,
}

#[derive(Deserialize)]
struct RouteId {
    route_id: String,
}

#[derive(Deserialize)]
struct TombstoneFields {
    kind: String,
    tenant_id: Option<String>,
    route_id: Option<String>,
    actor_uid: Option<String>,
    expires_at_ms: Option<u64>,
    reason: Option<String>,
    started_ms: Option<u64>,
}

#[derive(Deserialize)]
struct CallerFields {
    token_hmac_b64: String,
    principal: Principal,
    cache_expires_at_ms: u64,
}

fn policy(fields: PolicyFields) -> Policy {
    let mut policy = Policy { version: fields.version, edges: HashMap::new() };
    for (tenant, TenantFields { edges }) in fields.tenants {
        let zones = policy.edges.entry(tenant).or_default();
        for (from, to, capabilities) in edges {
            // The other capabilities do not concern a request.
            let bit = |capability: &String| match capability.as_str() {
                "discover" => DISCOVER,
                "route" => ROUTE,
                _ => 0,
            };
            let bits = capabilities.iter().map(bit).fold(0, |a, b| a | b);
            zones.entry(from).or_default().insert(to, bits);
        }
    }
    policy
}

fn subject(kind: &str, tenant_id: Option<String>, route_id: Option<String>, actor_uid: Option<String>) -> Result<Cut, String> {
    match kind {
        "tenant" => Ok(Cut::Tenant(id(tenant_id, "tenant_id")?)),
        "route" => Ok(Cut::Route { tenant_id, route_id: id(route_id, "route_id")? }),
        "principal" => Ok(Cut::Principal { tenant_id, actor_uid: id(actor_uid, "actor_uid")? }),
        kind => Err(format!("cut: scope {kind:?}")),
    }
}

/// An error means that the two sides disagree. The caller must end the
/// connection, which also ends the lease. A cut that this module cannot read
/// must never leave a stream open.
pub fn parse(line: &[u8]) -> Result<Command, String> {
    let value: Value = serde_json::from_slice(line).map_err(|_| "not a JSON object".to_owned())?;
    match value.get("v") {
        None => {}
        Some(v) if v.as_u64() == Some(VERSION) => {}
        Some(v) => return Err(format!("version {v}")),
    }
    let Some(kind) = value.get("type").and_then(Value::as_str).map(str::to_owned) else {
        return Err("no type".into());
    };
    match kind.as_str() {
        "grant_key" => {
            let GrantKey { kid, key_b64 } = fields(value, &kind)?;
            let key = STANDARD.decode(key_b64).ok().and_then(|key| Key::try_from(key).ok());
            let key = key.ok_or("grant_key: want 32 bytes in base64")?;
            Ok(Command::GrantKey { kid: id(Some(kid), "kid")?, key: Secret(key) })
        }
        "lease" => {
            let Lease { epoch, ttl_ms } = fields(value, &kind)?;
            Ok(Command::Lease { epoch, ttl_ms })
        }
        "expire" => Ok(Command::Expire),
        "cut" => {
            let f: CutFields = fields(value, &kind)?;
            let cut = match f.scope.as_str() {
                "all" => Cut::All,
                "stream" => Cut::Stream(f.stream_id.ok_or("cut: no stream_id")?),
                scope => subject(scope, f.tenant_id, f.route_id, f.actor_uid)?,
            };
            Ok(Command::Cut { cut, reason: f.reason, started_ms: f.started_ms })
        }
        "lookup_handle" => {
            let LookupHandle { req_id, handle } = fields(value, &kind)?;
            Ok(Command::LookupHandle { req_id, handle })
        }
        "stats" => Ok(Command::Stats),
        "fast_path_config" => {
            let f: ConfigFields = fields(value, &kind)?;
            let key = |text: &str| STANDARD.decode(text).map(Hidden).map_err(|_| "fast_path_config: a key is not base64");
            Ok(Command::FastPathConfig(Box::new(Config {
                enabled: f.enabled,
                sandbox_domain: f.sandbox_domain.to_ascii_lowercase(),
                auth_host: f.auth_host,
                shard: f.shard,
                route_id_format: f.route_id_format,
                named_routes_enabled: f.named_routes_enabled,
                mesh_issuer: f.mesh_issuer,
                interstitial_enabled: f.interstitial_enabled,
                caller_cache_ttl_ms: f.caller_cache_ttl_ms,
                endpoint_swr_ms: f.endpoint_swr_ms,
                pseudonym_key: key(&f.pseudonym_key_b64)?,
                caller_cache_key: key(&f.caller_cache_key_b64.unwrap_or_default())?,
                local_dev_only: f.local_dev_only,
                upstream_mode: f.upstream_mode,
            })))
        }
        "jwks" => {
            let JwksFields { keys } = fields(value, &kind)?;
            let public = |key: JwkFields| {
                let bytes = STANDARD.decode(key.public_b64).ok().and_then(|key| Key::try_from(key).ok())?;
                Some((key.kid, VerifyingKey::from_bytes(&bytes).ok()?))
            };
            let keys: Option<Jwks> = keys.into_iter().map(public).collect();
            Ok(Command::Jwks(keys.ok_or("jwks: want Ed25519 public keys of 32 bytes in base64")?))
        }
        "policy" => Ok(Command::Policy(policy(fields(value, &kind)?))),
        "route_snapshot" => {
            let RoutesFields { routes } = fields(value, &kind)?;
            Ok(Command::RouteSnapshot(routes))
        }
        "route_upsert" => {
            let RouteFields { route } = fields(value, &kind)?;
            Ok(Command::RouteUpsert(route))
        }
        "route_delete" => {
            let RouteId { route_id } = fields(value, &kind)?;
            Ok(Command::RouteDelete { route_id })
        }
        "tombstone" => {
            let f: TombstoneFields = fields(value, &kind)?;
            let cut = subject(&f.kind, f.tenant_id, f.route_id, f.actor_uid)?;
            Ok(Command::Tombstone { cut, reason: f.reason, started_ms: f.started_ms, expires_at_ms: f.expires_at_ms })
        }
        "caller_cache_put" => {
            let f: CallerFields = fields(value, &kind)?;
            let digest = STANDARD.decode(f.token_hmac_b64).ok().and_then(|digest| Key::try_from(digest).ok());
            Ok(Command::CallerCachePut {
                digest: digest.ok_or("caller_cache_put: want an HMAC of 32 bytes in base64")?,
                caller: Caller { principal: f.principal, until_ms: f.cache_expires_at_ms },
            })
        }
        _ => Ok(Command::Unknown(kind)),
    }
}

// The message of serde can repeat a value, and a value can be a key.
fn fields<T: serde::de::DeserializeOwned>(value: Value, kind: &str) -> Result<T, String> {
    serde_json::from_value(value).map_err(|_| format!("{kind}: a field is missing or has the wrong type"))
}

fn id(value: Option<String>, name: &str) -> Result<String, String> {
    value.filter(|value| !value.is_empty()).ok_or_else(|| format!("no {name}"))
}

#[derive(Serialize)]
#[serde(tag = "type", rename_all = "snake_case")]
enum Reply<'a> {
    Hello {
        v: u64,
    },
    HandleResult {
        req_id: u64,
        open: bool,
        #[serde(flatten)]
        stream: Option<OpenStream<'a>>,
    },
    Stats {
        active_streams: usize,
        cuts: &'a BTreeMap<String, u64>,
        #[serde(skip_serializing_if = "BTreeMap::is_empty")]
        warm_requests: &'a BTreeMap<u16, u64>,
        #[serde(skip_serializing_if = "<[u64]>::is_empty")]
        cut_ms: &'a [u64],
    },
    RefreshEndpoint {
        route_id: &'a str,
    },
}

#[derive(Serialize)]
struct OpenStream<'a> {
    tenant_id: &'a str,
    route_id: &'a str,
    route_epoch: u64,
    owner_actor_uid: &'a str,
    activation_id: Option<&'a str>,
    runtime_ref: Option<&'a str>,
    actor_id: &'a str,
    actor_uid: &'a str,
    zone: &'a str,
    expires_at_ms: u64,
    stream_id: u64,
}

fn line(reply: &Reply) -> Vec<u8> {
    let mut line = serde_json::to_vec(reply).expect("a reply has only strings and numbers");
    line.push(b'\n');
    line
}

pub fn hello() -> Vec<u8> {
    line(&Reply::Hello { v: VERSION })
}

pub fn handle_result(req_id: u64, found: Option<&(u64, Identity)>) -> Vec<u8> {
    let stream = found.map(|(stream_id, who)| OpenStream {
        tenant_id: &who.tenant_id,
        route_id: &who.route_id,
        route_epoch: who.route_epoch,
        owner_actor_uid: &who.owner_actor_uid,
        activation_id: who.activation_id.as_deref(),
        runtime_ref: who.runtime_ref.as_deref(),
        actor_id: &who.actor_id,
        actor_uid: &who.actor_uid,
        zone: &who.zone,
        expires_at_ms: who.expires_at_ms,
        stream_id: *stream_id,
    });
    line(&Reply::HandleResult { req_id, open: stream.is_some(), stream })
}

pub fn stats(stats: &Stats) -> Vec<u8> {
    line(&Reply::Stats {
        active_streams: stats.active_streams,
        cuts: &stats.cuts,
        warm_requests: &stats.warm_requests,
        cut_ms: &stats.cut_ms,
    })
}

pub fn refresh_endpoint(route_id: &str) -> Vec<u8> {
    line(&Reply::RefreshEndpoint { route_id })
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::test_util::identity;

    #[test]
    fn reads_each_command() {
        let key = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";
        for padding in ["", "="] {
            let line = format!(r#"{{"v":1,"type":"grant_key","kid":"k","key_b64":"{key}{padding}"}}"#);
            assert_eq!(parse(line.as_bytes()), Ok(Command::GrantKey { kid: "k".into(), key: Secret([0; 32]) }));
        }
        let ok = |line: &str| parse(line.as_bytes()).unwrap();
        assert_eq!(ok(r#"{"type":"lease","epoch":18446744073709551615,"ttl_ms":5}"#), Command::Lease { epoch: u64::MAX, ttl_ms: 5 });
        assert_eq!(ok(r#"{"type":"expire"}"#), Command::Expire);
        assert_eq!(ok(r#"{"type":"cut","scope":"all","route_id":null}"#), Command::Cut { cut: Cut::All, reason: None, started_ms: None });
        assert_eq!(
            ok(r#"{"type":"cut","scope":"route","tenant_id":"t","route_id":"r","reason":"revoked","started_ms":8}"#),
            Command::Cut { cut: Cut::Route { tenant_id: Some("t".into()), route_id: "r".into() }, reason: Some("revoked".into()), started_ms: Some(8) }
        );
        assert_eq!(
            ok(r#"{"type":"cut","scope":"principal","actor_uid":"a"}"#),
            Command::Cut { cut: Cut::Principal { tenant_id: None, actor_uid: "a".into() }, reason: None, started_ms: None }
        );
        assert_eq!(ok(r#"{"type":"cut","scope":"stream","stream_id":7}"#), Command::Cut { cut: Cut::Stream(7), reason: None, started_ms: None });
        assert_eq!(
            ok(r#"{"type":"lookup_handle","req_id":3,"handle":"h"}"#),
            Command::LookupHandle { req_id: 3, handle: "h".into() }
        );
        assert_eq!(ok(r#"{"type":"stats"}"#), Command::Stats);
        assert_eq!(ok(r#"{"type":"route_delete","route_id":"r"}"#), Command::RouteDelete { route_id: "r".into() });
        assert_eq!(
            ok(r#"{"type":"tombstone","kind":"principal","tenant_id":"t","actor_uid":"a","expires_at_ms":9}"#),
            Command::Tombstone {
                cut: Cut::Principal { tenant_id: Some("t".into()), actor_uid: "a".into() },
                reason: None,
                started_ms: None,
                expires_at_ms: Some(9)
            }
        );
        assert_eq!(
            ok(r#"{"type":"tombstone","kind":"tenant","tenant_id":"t","reason":"tenant","started_ms":7,"expires_at_ms":null}"#),
            Command::Tombstone { cut: Cut::Tenant("t".into()), reason: Some("tenant".into()), started_ms: Some(7), expires_at_ms: None }
        );
        let Command::Policy(policy) =
            ok(r#"{"type":"policy","version":3,"tenants":{"t":{"edges":[["a","b",["discover","route"]],["b","a",["ask","discover"]]]}}}"#)
        else {
            panic!("no policy")
        };
        assert_eq!((policy.version, policy.capabilities("t", "a", "b")), (3, DISCOVER | ROUTE));
        assert_eq!((policy.capabilities("t", "b", "a"), policy.capabilities("t", "a", "a")), (DISCOVER, 0));
        let caller = format!(
            r#"{{"type":"caller_cache_put","token_hmac_b64":"{key}","cache_expires_at_ms":5,"principal":{{"tenant_id":"t",
                "actor_id":"i","actor_uid":"u","zone":"z","groups":["g"],"runtime_binding":null,"expires_at_ms":7}}}}"#
        );
        let Command::CallerCachePut { digest, caller } = ok(&caller.replace('\n', "")) else { panic!("no caller") };
        assert_eq!((digest, caller.until_ms, caller.principal.expires_at_ms), ([0; 32], 5, 7));
        assert_eq!(ok(r#"{"type":"later","x":1}"#), Command::Unknown("later".into()));
    }

    #[test]
    fn refuses_what_it_cannot_apply() {
        for line in [
            "",
            "[]",
            "{",
            r#"{"v":2,"type":"expire"}"#,
            r#"{"v":"1","type":"expire"}"#,
            r#"{"epoch":1}"#,
            r#"{"type":"lease","epoch":-1,"ttl_ms":5}"#,
            r#"{"type":"lease","epoch":1}"#,
            r#"{"type":"cut"}"#,
            r#"{"type":"cut","scope":"galaxy"}"#,
            r#"{"type":"cut","scope":"route"}"#,
            r#"{"type":"cut","scope":"route","route_id":""}"#,
            r#"{"type":"cut","scope":"tenant","route_id":"r"}"#,
            r#"{"type":"cut","scope":"stream","stream_id":"7"}"#,
            r#"{"type":"tombstone","kind":"stream","stream_id":1}"#,
            r#"{"type":"tombstone","kind":"route","tenant_id":"t"}"#,
            r#"{"type":"route_upsert","route":{"route_id":"r"}}"#,
            r#"{"type":"route_snapshot"}"#,
            r#"{"type":"route_delete"}"#,
            r#"{"type":"policy","version":1,"tenants":{"t":{"edges":[["a","b"]]}}}"#,
            r#"{"type":"jwks","keys":[{"kid":"k","public_b64":"AAAA"}]}"#,
            r#"{"type":"caller_cache_put","token_hmac_b64":"AAAA"}"#,
            r#"{"type":"fast_path_config","enabled":true}"#,
            r#"{"type":"grant_key","kid":"","key_b64":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}"#,
        ] {
            assert!(parse(line.as_bytes()).is_err(), "{line}");
        }
        let error = parse(br#"{"type":"grant_key","kid":"k","key_b64":"c2VjcmV0"}"#).unwrap_err();
        assert!(!error.contains("c2VjcmV0"));
    }

    #[test]
    fn writes_the_documented_replies() {
        assert_eq!(hello(), b"{\"type\":\"hello\",\"v\":1}\n");
        assert_eq!(handle_result(4, None), b"{\"type\":\"handle_result\",\"req_id\":4,\"open\":false}\n");
        assert_eq!(refresh_endpoint("r"), b"{\"type\":\"refresh_endpoint\",\"route_id\":\"r\"}\n");
        let cuts = BTreeMap::from([("route".into(), 3)]);
        let mut some = Stats { active_streams: 2, cuts, warm_requests: BTreeMap::new(), cut_ms: vec![] };
        assert_eq!(stats(&some), b"{\"type\":\"stats\",\"active_streams\":2,\"cuts\":{\"route\":3}}\n");
        (some.warm_requests, some.cut_ms) = (BTreeMap::from([(200, 7), (429, 1)]), vec![0, 12]);
        assert_eq!(
            stats(&some),
            b"{\"type\":\"stats\",\"active_streams\":2,\"cuts\":{\"route\":3},\"warm_requests\":{\"200\":7,\"429\":1},\"cut_ms\":[0,12]}\n"
        );
        let who = identity("t", "r", "a", "h", 99);
        let reply: Value = serde_json::from_slice(&handle_result(5, Some(&(8, who)))).unwrap();
        assert_eq!(
            reply,
            serde_json::json!({
                "type": "handle_result", "req_id": 5, "open": true, "tenant_id": "t", "route_id": "r",
                "route_epoch": 1, "owner_actor_uid": "owner", "activation_id": "activation",
                "runtime_ref": null, "actor_id": "id-a", "actor_uid": "a", "zone": "zone",
                "expires_at_ms": 99, "stream_id": 8,
            })
        );
    }
}
