use super::*;
use crate::clock::SECOND;
use envoy_types::pb::envoy::service::auth::v3::{
    authorization_client::AuthorizationClient, check_response::HttpResponse, AttributeContext,
};
use std::path::Path;
use tempfile::{tempdir, TempDir};
use tonic::transport::{Channel, ClientTlsConfig, Endpoint};
use tonic_health::pb::{health_client::HealthClient, HealthCheckRequest};

const LIMITS: Limits = Limits {
    seconds: 60,
    per_principal: 16,
    total: 32,
    bytes: 256,
};
const SCHEMA: &str = include_str!("../fixtures/schema.cedarschema");
const POLICY: &str = include_str!("../fixtures/limit.dw");

fn fixture() -> TempDir {
    let dir = tempdir().unwrap();
    for (name, contents) in [
        ("schema.cedarschema", SCHEMA),
        ("limit.dw", POLICY),
        ("events.json", include_str!("../fixtures/events.json")),
    ] {
        fs::write(dir.path().join(name), contents).unwrap();
    }
    dir
}

fn open(dir: &Path, limits: Limits, now: i64) -> Result<Store> {
    Store::open(
        &dir.join("data"),
        Bundle::load(dir, limits.seconds)?,
        limits,
        now,
    )
}

fn attrs(principal: &str, kind: &str) -> Attributes {
    Attributes::from([
        ("principal".into(), principal.into()),
        ("kind".into(), kind.into()),
        ("input.url".into(), "https://example.org/a".into()),
    ])
}

fn result() -> Attributes {
    attrs("one", "SearchResult")
}

fn fetch() -> Attributes {
    attrs("one", "Fetch")
}

#[test]
fn restart_preserves_the_closed_window_and_denials_do_not_count() -> Result<()> {
    let dir = fixture();
    // Keep more than the policy window, so only Dogwood can expire the limit.
    let limits = Limits {
        seconds: 120,
        ..LIMITS
    };
    let mut store = open(dir.path(), limits, 0)?;
    assert!(store.check(result(), SECOND)?.allow);
    assert!(!store.check(attrs("two", "Fetch"), SECOND + 1)?.allow);
    let mut different = fetch();
    different.insert("input.url".into(), "https://example.org/b".into());
    assert!(!store.check(different, SECOND + 2)?.allow);
    let first = store.check(fetch(), 2 * SECOND)?;
    assert!(first.allow);
    assert_eq!(first.policies, ["returned_url_limit"]);
    assert!(store.check(fetch(), 3 * SECOND)?.allow);
    assert!(!store.check(fetch(), 4 * SECOND)?.allow);
    assert!(store.check(result(), 60 * SECOND)?.allow);
    drop(store);

    let mut store = open(dir.path(), limits, 61 * SECOND)?;
    assert!(!store.check(fetch(), 62 * SECOND)?.allow);
    assert!(store.check(fetch(), 62 * SECOND + 1)?.allow);
    assert!(!store.check(fetch(), 62 * SECOND + 2)?.allow);
    assert!(!store.check(fetch(), 120 * SECOND + 1)?.allow);
    Ok(())
}

#[test]
fn count_caps_never_drop_live_events_and_expiry_frees_capacity() -> Result<()> {
    let dir = fixture();
    let limits = Limits {
        per_principal: 2,
        total: 3,
        ..LIMITS
    };
    let mut store = open(dir.path(), limits, 0)?;
    assert!(store.check(result(), 1)?.allow);
    assert!(store.check(fetch(), 2)?.allow);
    assert!(store.check(fetch(), 3).is_err());
    assert!(store.check(attrs("two", "SearchResult"), 4)?.allow);
    assert!(store.check(attrs("three", "SearchResult"), 5).is_err());
    drop(store);
    let mut store = open(dir.path(), limits, 6)?;
    assert!(store.check(result(), 60 * SECOND + 1).is_err());
    assert!(store.check(result(), 60 * SECOND + 2)?.allow);
    store.expire(121 * SECOND)?;
    let data = fs::read_to_string(dir.path().join("data/history.json"))?;
    assert!(!data.contains("example.org"));
    Ok(())
}

#[test]
fn event_size_includes_the_serialized_record_and_survives_restart() -> Result<()> {
    let dir = fixture();
    let bundle = Bundle::load(dir.path(), LIMITS.seconds)?;
    let bytes = serde_json::to_vec(&bundle.record(result(), 1)?)?.len();
    let limits = Limits { bytes, ..LIMITS };
    let mut store = Store::open(&dir.path().join("data"), bundle, limits, 0)?;
    let mut oversized = result();
    oversized.get_mut("input.url").unwrap().push('x');
    assert!(store.check(oversized, 1).is_err());
    assert!(store.check(result(), 2)?.allow);
    drop(store);
    let mut reopened = open(dir.path(), limits, 3)?;
    assert!(reopened.check(fetch(), 4)?.allow);
    Ok(())
}

#[test]
fn invalid_bundle_and_excessive_combined_horizon_stop_startup() -> Result<()> {
    let dir = fixture();
    assert!(open(
        dir.path(),
        Limits {
            seconds: 59,
            ..LIMITS
        },
        0
    )
    .is_err());
    let policy = dir.path().join("limit.dw");
    fs::write(
        &policy,
        POLICY
            .replace(
                "formerly within 1m",
                "formerly within 30s (formerly within 31s",
            )
            .replace("context.input.url }", "context.input.url })"),
    )?;
    Bundle::load(dir.path(), 61)?;
    assert!(Bundle::load(dir.path(), 60).is_err());
    for bad in [
        "",
        "permit(",
        r#"@id("bad") permit(principal, action, resource) when { context.missing };"#,
    ] {
        fs::write(&policy, bad)?;
        assert!(Bundle::load(dir.path(), 60).is_err());
    }
    fs::write(policy, POLICY)?;
    fs::write(dir.path().join("schema.cedarschema"), "not a schema")?;
    assert!(Bundle::load(dir.path(), 60).is_err());
    fs::write(
        dir.path().join("schema.cedarschema"),
        SCHEMA.replace("Principal", "Other"),
    )?;
    assert!(Bundle::load(dir.path(), 60).is_err());
    fs::write(dir.path().join("schema.cedarschema"), SCHEMA)?;
    fs::write(
        dir.path().join("events.json"),
        r#"{"request":["Fetch"],"history":["Fetch"]}"#,
    )?;
    assert!(Bundle::load(dir.path(), 60).is_err());
    Ok(())
}

#[test]
fn bad_history_and_a_second_writer_stop_startup() -> Result<()> {
    let dir = fixture();
    let mut store = open(dir.path(), LIMITS, 0)?;
    assert!(open(dir.path(), LIMITS, 0).is_err());
    assert!(store.check(result(), 10)?.allow);
    assert!(store.check(result(), 10).is_err());
    assert!(store.check(fetch(), 9).is_err());
    assert!(store.check(fetch(), 11)?.allow);
    drop(store);
    assert!(open(dir.path(), LIMITS, 9).is_err());
    assert!(open(
        dir.path(),
        Limits {
            seconds: 61,
            ..LIMITS
        },
        12
    )
    .is_err());
    assert!(open(
        dir.path(),
        Limits {
            per_principal: 1,
            ..LIMITS
        },
        12
    )
    .is_err());
    let file = dir.path().join("data/history.json");
    let mut snapshot: serde_json::Value = serde_json::from_slice(&fs::read(&file)?)?;
    snapshot["events"].as_array_mut().unwrap().reverse();
    fs::write(&file, serde_json::to_vec(&snapshot)?)?;
    assert!(open(dir.path(), LIMITS, 12).is_err());
    fs::write(&file, "truncated")?;
    assert!(open(dir.path(), LIMITS, 12).is_err());
    fs::remove_file(&file)?;
    assert!(open(dir.path(), LIMITS, 12).is_err());
    Ok(())
}

#[test]
fn cedar_evaluation_error_overrides_an_allow() -> Result<()> {
    let dir = fixture();
    fs::write(
        dir.path().join("schema.cedarschema"),
        SCHEMA.replace("url: String", "url: String, cost: Long"),
    )?;
    fs::write(
        dir.path().join("limit.dw"),
        r#"
        @id("allow") permit (principal, action == Policy::Action::"Fetch", resource);
        @id("overflow") forbid (principal, action == Policy::Action::"Fetch", resource)
        when { context.input.cost + 1 < 0 };
    "#,
    )?;
    let mut store = open(dir.path(), LIMITS, 0)?;
    let mut event = fetch();
    event.insert("input.cost".into(), "invalid".into());
    assert!(store.check(event.clone(), 1).is_err());
    event.insert("input.cost".into(), "1".into());
    assert!(store.check(event.clone(), 2)?.allow);
    event.insert("input.cost".into(), i64::MAX.to_string());
    let verdict = store.check(event, 3)?;
    assert!(!verdict.allow);
    assert!(verdict.policies.iter().any(|id| id == "overflow"));
    Ok(())
}

fn request(attrs: Attributes) -> CheckRequest {
    let mut context = AttributeContext::default();
    context.context_extensions = attrs.into_iter().collect();
    let mut request = CheckRequest::default();
    request.attributes = Some(context);
    request
}

async fn check(mut client: AuthorizationClient<Channel>, attrs: Attributes) -> bool {
    let response = client.check(request(attrs)).await.unwrap().into_inner();
    match (response.status.unwrap().code, response.http_response) {
        (0, Some(HttpResponse::OkResponse(_))) => true,
        (7, Some(HttpResponse::DeniedResponse(_))) => false,
        _ => panic!("inconsistent CheckResponse"),
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn grpc_checks_serialize_and_fail_closed() -> Result<()> {
    let dir = fixture();
    let store = open(dir.path(), LIMITS, clock::now()?)?;
    let listener = TcpListener::bind("127.0.0.1:0").await?;
    let addr = listener.local_addr()?;
    let server = tokio::spawn(serve(listener, None, store));
    let channel = Endpoint::from_shared(format!("http://{addr}"))?
        .connect()
        .await?;
    let mut health = HealthClient::new(channel.clone());
    for name in ["", "envoy.service.auth.v3.Authorization"] {
        let status = health
            .check(HealthCheckRequest {
                service: name.into(),
            })
            .await?;
        assert_eq!(status.into_inner().status, 1);
    }
    let mut client = AuthorizationClient::new(channel);
    assert_eq!(
        client
            .check(CheckRequest::default())
            .await?
            .into_inner()
            .status
            .unwrap()
            .code,
        7
    );
    for key in ["principal", "kind", "input.url"] {
        let mut event = result();
        event.remove(key);
        assert!(!check(client.clone(), event).await);
        let mut event = result();
        event.insert(key.into(), " ".into());
        assert!(!check(client.clone(), event).await);
    }
    for (key, value) in [
        ("kind", "Unrecognized"),
        ("input.extra", "x"),
        ("timestamp", "1"),
        ("mode", "history"),
        ("input.url", &"x".repeat(LIMITS.bytes)),
    ] {
        let mut event = result();
        event.insert(key.into(), value.into());
        assert!(!check(client.clone(), event).await);
    }
    assert!(!check(client.clone(), fetch()).await);
    assert!(check(client.clone(), result()).await);
    let mut calls = tokio::task::JoinSet::new();
    for _ in 0..16 {
        calls.spawn(check(client.clone(), fetch()));
    }
    let mut allowed = 0;
    while let Some(response) = calls.join_next().await {
        allowed += usize::from(response?);
    }
    assert_eq!(allowed, 2);
    let tmp = dir.path().join("data/history.tmp");
    fs::create_dir(&tmp)?;
    assert!(!check(client.clone(), result()).await);
    fs::remove_dir(tmp)?;
    assert!(!check(client, result()).await);
    server.abort();
    Ok(())
}

#[tokio::test]
async fn tls_requires_a_client_certificate_and_plaintext_requires_loopback() -> Result<()> {
    let dir = fixture();
    let public = "0.0.0.0:9001".parse()?;
    assert!(tls(public, [None, None, None]).is_err());
    assert!(tls("127.0.0.1:9001".parse()?, [None, None, None])?.is_none());
    assert!(tls(public, [Some("bad".into()), None, None]).is_err());

    let ca_key = rcgen::KeyPair::generate()?;
    let mut params = rcgen::CertificateParams::new(Vec::<String>::new())?;
    params.is_ca = rcgen::IsCa::Ca(rcgen::BasicConstraints::Unconstrained);
    let ca = params.self_signed(&ca_key)?;
    let issue = || -> Result<_> {
        let key = rcgen::KeyPair::generate()?;
        let cert = rcgen::CertificateParams::new(vec!["localhost".into()])?
            .signed_by(&key, &ca, &ca_key)?;
        Ok((cert.pem(), key.serialize_pem()))
    };
    let (cert, key) = issue()?;
    for (name, pem) in [("cert", cert), ("key", key), ("ca", ca.pem())] {
        fs::write(dir.path().join(name), pem)?;
    }
    let config = tls(
        public,
        ["cert", "key", "ca"].map(|p| Some(dir.path().join(p))),
    )?;
    let listener = TcpListener::bind("127.0.0.1:0").await?;
    let addr = listener.local_addr()?;
    let store = open(dir.path(), LIMITS, clock::now()?)?;
    let server = tokio::spawn(serve(listener, config, store));
    let endpoint = Endpoint::from_shared(format!("https://{addr}"))?;
    let verify = ClientTlsConfig::new()
        .domain_name("localhost")
        .ca_certificate(Certificate::from_pem(ca.pem()));
    let untrusted_key = rcgen::KeyPair::generate()?;
    let untrusted =
        rcgen::CertificateParams::new(vec!["localhost".into()])?.self_signed(&untrusted_key)?;
    let wrong_client = Identity::from_pem(untrusted.pem(), untrusted_key.serialize_pem());
    for rejected in [verify.clone(), verify.clone().identity(wrong_client)] {
        // TLS 1.3 can deliver the alert after connect returns a channel.
        if let Ok(channel) = endpoint.clone().tls_config(rejected)?.connect().await {
            assert!(AuthorizationClient::new(channel)
                .check(request(result()))
                .await
                .is_err());
        }
    }
    let (cert, key) = issue()?;
    let channel = endpoint
        .tls_config(verify.identity(Identity::from_pem(cert, key)))?
        .connect()
        .await?;
    assert!(check(AuthorizationClient::new(channel), result()).await);
    server.abort();
    Ok(())
}
