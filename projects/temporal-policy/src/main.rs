mod clock;
mod policy;
mod store;
#[cfg(test)]
mod tests;

use envoy_types::ext_authz::v3::{
    pb::{
        Authorization, AuthorizationServer, CheckRequest, CheckResponse, DeniedHttpResponse,
        OkHttpResponse,
    },
    CheckResponseExt,
};
use policy::{Attributes, Bundle, Verdict};
use std::{env, fs, net::SocketAddr, path::PathBuf, sync::Arc, time::Duration};
use store::{Limits, Store};
use tokio::{net::TcpListener, sync::Mutex, task::spawn_blocking};
use tokio_stream::wrappers::TcpListenerStream;
use tonic::{
    transport::{Certificate, Identity, Server, ServerTlsConfig},
    Request, Response, Status,
};

type Result<T> = std::result::Result<T, Box<dyn std::error::Error + Send + Sync>>;

#[derive(Clone)]
struct Service(Arc<Mutex<Store>>);

impl Service {
    async fn decide(&self, attrs: Attributes) -> Verdict {
        let mut store = self.0.clone().lock_owned().await;
        spawn_blocking(move || {
            let kind = store
                .bundle
                .known_kind(&attrs)
                .unwrap_or("unknown")
                .to_owned();
            let verdict = clock::now()
                .and_then(|now| store.check(attrs, now))
                .unwrap_or_default();
            eprintln!(
                "decision={} kind={kind:?} policy_ids={:?}",
                if verdict.allow { "allow" } else { "deny" },
                verdict.policies
            );
            verdict
        })
        .await
        .unwrap_or_default()
    }
}

#[tonic::async_trait]
impl Authorization for Service {
    async fn check(
        &self,
        request: Request<CheckRequest>,
    ) -> std::result::Result<Response<CheckResponse>, Status> {
        let attrs = request
            .into_inner()
            .attributes
            .unwrap_or_default()
            .context_extensions
            .into_iter()
            .collect();
        let mut response;
        if self.decide(attrs).await.allow {
            response = CheckResponse::with_status(Status::ok(""));
            response.set_http_response(OkHttpResponse::default());
        } else {
            response = CheckResponse::with_status(Status::permission_denied("denied"));
            response.set_http_response(DeniedHttpResponse::default());
        }
        Ok(Response::new(response))
    }
}

fn tls(addr: SocketAddr, paths: [Option<PathBuf>; 3]) -> Result<Option<ServerTlsConfig>> {
    match paths {
        [None, None, None] if addr.ip().is_loopback() => Ok(None),
        [Some(cert), Some(key), Some(ca)] => Ok(Some(
            ServerTlsConfig::new()
                .identity(Identity::from_pem(fs::read(cert)?, fs::read(key)?))
                .client_ca_root(Certificate::from_pem(fs::read(ca)?))
                .client_auth_optional(false),
        )),
        _ => Err("set TLS_CERT, TLS_KEY and CLIENT_CA together or use loopback".into()),
    }
}

async fn serve(listener: TcpListener, tls: Option<ServerTlsConfig>, store: Store) -> Result<()> {
    let service = Service(Arc::new(Mutex::new(store)));
    let mut server = Server::builder();
    if let Some(config) = tls {
        server = server.tls_config(config)?;
    }
    let (reporter, health) = tonic_health::server::health_reporter();
    reporter.set_serving::<AuthorizationServer<Service>>().await;
    let rpc = server
        .add_service(health)
        .add_service(AuthorizationServer::new(service.clone()))
        .serve_with_incoming(TcpListenerStream::new(listener));
    let cleanup = async move {
        loop {
            tokio::time::sleep(Duration::from_secs(30)).await;
            let mut store = service.0.clone().lock_owned().await;
            spawn_blocking(move || store.expire(clock::now()?)).await??;
        }
    };
    tokio::select! {
        result = rpc => Ok(result?),
        result = cleanup => result,
    }
}

fn setting(name: &str, default: &str) -> Result<String> {
    match env::var(name) {
        Ok(s) if !s.is_empty() => Ok(s),
        Err(env::VarError::NotPresent) => Ok(default.to_string()),
        _ => Err(format!("invalid {name}").into()),
    }
}

async fn run() -> Result<()> {
    let addr = setting("LISTEN_ADDR", "127.0.0.1:9001")?.parse()?;
    let config = tls(
        addr,
        ["TLS_CERT", "TLS_KEY", "CLIENT_CA"].map(|k| env::var_os(k).map(PathBuf::from)),
    )?;
    let limits = Limits {
        seconds: setting("RETENTION_SECONDS", "3600")?.parse()?,
        per_principal: setting("MAX_PER_PRINCIPAL", "256")?.parse()?,
        total: setting("MAX_EVENTS", "4096")?.parse()?,
        bytes: setting("MAX_EVENT_BYTES", "8192")?.parse()?,
    };
    let policies = PathBuf::from(setting("POLICY_DIR", "/etc/temporal-policy")?);
    let data = PathBuf::from(setting("DATA_DIR", "/var/lib/temporal-policy")?);
    let bundle = Bundle::load(&policies, limits.seconds).map_err(|_| "invalid policy bundle")?;
    let store = Store::open(&data, bundle, limits, clock::now()?)
        .map_err(|_| "cannot initialize history")?;
    serve(TcpListener::bind(addr).await?, config, store).await
}

#[tokio::main]
async fn main() -> Result<()> {
    // A panic or library diagnostic may include values from a request.
    std::panic::set_hook(Box::new(|_| eprintln!("internal error")));
    run().await
}
