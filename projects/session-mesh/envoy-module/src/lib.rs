//! `libmesh_envoy.so`: the stream proxy of the session mesh inside Envoy.
//!
//! It has two parts, and a filter needs the bootstrap extension:
//!
//! - The bootstrap extension `mesh_control` owns the control connection. Envoy
//!   tells it to stop before the workers do.
//! - The HTTP filter `mesh_stream_proxy` admits, routes and ends streams.
//!
//! ```text
//! fast_path on:   request -> evaluate -> allow     -> upstream
//!                                     -> deny      -> answer
//!                                     -> fall back -> callout to ext_authz -> grant or answer
//! fast_path off:  request -> Envoy's ext_authz filter -> grant -> upstream
//! ```

use envoy_proxy_dynamic_modules_rust_sdk::abi::*;
use envoy_proxy_dynamic_modules_rust_sdk::*;
use mesh_core::control::{self, Control, Warm};
use mesh_core::fast_path::{
    duplicate_mesh_cookie, evaluate, replaced_request_header, without_mesh_cookies, FastDecision, RequestMeta, Verdict,
    DENY_HEADERS,
};
use mesh_core::grant::{authorize, Challenge, Decision, Forward, Refusal, Request};
use mesh_core::headers::{
    forbidden_set_cookie, grpc_status, identity_headers, private_request_header, valid_name, visible_ascii,
};
use mesh_core::state::{Mesh, Reason, Refused, StreamGuard};
use serde::Deserialize;
use std::cell::{Cell, OnceCell};
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering::SeqCst};
use std::sync::{Arc, LazyLock};

/// The state belongs to the process, not to one listener. Load the module with
/// `do_not_close`: the control threads must keep their code.
static MESH: LazyLock<Mesh> = LazyLock::new(Mesh::default);
static WARM: LazyLock<Warm> = LazyLock::new(Warm::default);
/// The bootstrap extension exists. Envoy creates it before the listeners.
static CONTROLLED: AtomicBool = AtomicBool::new(false);

const GRANT: &str = "x-mesh-envoy-grant";
const ORIGINAL_DST: &str = "x-envoy-original-dst-host";
/// With them, the control plane also names headers that Envoy must remove.
const TO_REMOVE: &str = "x-envoy-auth-headers-to-remove";

/// The headers of a request that the control plane reads, as `allowed_headers`
/// of the `ext_authz` filter. That filter always adds `authorization`.
const AUTHZ_HEADERS: [&str; 10] = [
    "authorization",
    "x-mesh-authorization",
    "x-envoy-external-address",
    "cookie",
    "origin",
    "upgrade",
    "sec-fetch-site",
    "sec-fetch-mode",
    "accept",
    "content-type",
];
/// The headers of a grant that the grant itself does not carry.
const GRANTED_HEADERS: [&str; 3] = ["x-mesh-user", "x-mesh-groups", "traceparent"];
const AUTHZ_PREFIX: &str = "/.mesh/ext_authz";
/// A blocked request waits for a wake in the control plane.
const AUTHZ_TIMEOUT_MS: u64 = 20_000;

type HeadersStatus = envoy_dynamic_module_type_on_http_filter_request_headers_status;
type ResponseStatus = envoy_dynamic_module_type_on_http_filter_response_headers_status;

declare_all_init_functions!(init, http: new_filter_config, bootstrap: new_control_config);

fn init() -> bool {
    true
}

/// An empty configuration is the same as `{}`.
fn parse<'a, T: Deserialize<'a> + Default>(name: &str, config: &'a [u8]) -> Option<T> {
    if config.is_empty() {
        return Some(T::default());
    }
    serde_json::from_slice(config).map_err(|error| envoy_log_error!("{name}: invalid configuration: {error}")).ok()
}

// ---- bootstrap extension ----

#[derive(Default, Deserialize)]
#[serde(deny_unknown_fields)]
struct ControlConfig {
    #[serde(default)]
    control_socket: PathBuf,
    /// The user of the control plane. The default is the user of Envoy.
    control_uid: Option<u32>,
}

fn new_control_config(
    envoy: &mut dyn EnvoyBootstrapExtensionConfig,
    name: &str,
    config: &[u8],
) -> Option<Box<dyn BootstrapExtensionConfig>> {
    if name != "mesh_control" {
        envoy_log_error!("unknown bootstrap extension {name:?}");
        return None;
    }
    let config: ControlConfig = parse(name, config)?;
    if !config.control_socket.is_absolute() {
        envoy_log_error!("mesh_control: control_socket must be an absolute path");
        return None;
    }
    if CONTROLLED.swap(true, SeqCst) {
        envoy_log_error!("mesh_control: configure it once");
        return None;
    }
    // Envoy opens no listener before this. A request without a lease gets a 503,
    // so do not wait for the control plane.
    envoy.signal_init_complete();
    Some(Box::new(config))
}

impl BootstrapExtensionConfig for ControlConfig {
    fn new_bootstrap_extension(&self, _envoy: &mut dyn EnvoyBootstrapExtension) -> Box<dyn BootstrapExtension> {
        let uid = self.control_uid.unwrap_or_else(control::own_uid);
        Box::new(ControlExtension { socket: self.control_socket.clone(), uid, control: None })
    }
}

struct ControlExtension {
    socket: PathBuf,
    uid: u32,
    /// Its drop stops the threads too.
    control: Option<Control>,
}

fn log(warning: bool, message: &str) {
    if warning {
        envoy_log_warn!("mesh_control: {message}");
    } else {
        envoy_log_info!("mesh_control: {message}");
    }
}

impl BootstrapExtension for ControlExtension {
    /// Envoy does not call this in its validation mode.
    fn on_server_initialized(&mut self, _envoy: &mut dyn EnvoyBootstrapExtension) {
        let config = control::Config { socket: self.socket.clone(), uid: self.uid };
        match Control::start(&MESH, &WARM, config, log) {
            Ok(control) => self.control = Some(control),
            // Without a lease, the filter refuses every request.
            Err(error) => envoy_log_error!("mesh_control: no threads: {error}"),
        }
    }

    /// Runs before the workers stop, so no cut can meet a destroyed dispatcher.
    fn on_shutdown(&mut self, _envoy: &mut dyn EnvoyBootstrapExtension, completion: CompletionCallback) {
        self.control = None;
        completion.done();
    }
}

// ---- HTTP filter ----

#[derive(Default, Deserialize)]
#[serde(deny_unknown_fields)]
struct FilterConfig {
    /// The shared upstream router reads the target of a request from this header.
    upstream_target_header: Option<String>,
    /// Decide here, and ask this Envoy cluster only if that is not possible.
    /// Then the filter chain has no `ext_authz` filter.
    #[serde(default)]
    fast_path: bool,
    control_cluster: Option<String>,
}

fn new_filter_config<EC: EnvoyHttpFilterConfig, EHF: EnvoyHttpFilter>(
    _envoy: &mut EC,
    name: &str,
    config: &[u8],
) -> Option<Box<dyn HttpFilterConfig<EHF>>> {
    if name != "mesh_stream_proxy" {
        envoy_log_error!("unknown HTTP filter {name:?}");
        return None;
    }
    let mut config: FilterConfig = parse(name, config)?;
    if let Some(header) = &mut config.upstream_target_header {
        header.make_ascii_lowercase();
        if !valid_name(header) || ["host", GRANT, ORIGINAL_DST].contains(&header.as_str()) {
            envoy_log_error!("mesh_stream_proxy: upstream_target_header {header:?} is not usable");
            return None;
        }
    }
    if config.fast_path && config.control_cluster.as_deref().unwrap_or_default().is_empty() {
        envoy_log_error!("mesh_stream_proxy: fast_path needs control_cluster");
        return None;
    }
    if !CONTROLLED.load(SeqCst) {
        envoy_log_error!("mesh_stream_proxy: it needs the bootstrap extension mesh_control");
        return None;
    }
    Some(Box::new(SharedConfig(Arc::new(config))))
}

struct SharedConfig(Arc<FilterConfig>);

impl<EHF: EnvoyHttpFilter> HttpFilterConfig<EHF> for SharedConfig {
    fn new_http_filter(&self, _envoy: &mut EHF) -> Box<dyn HttpFilter<EHF>> {
        let uncounted = Cell::new(self.0.fast_path);
        Box::new(Filter { config: self.0.clone(), stream: Cell::new(None), csp: OnceCell::new(), callout: Cell::new(None), uncounted })
    }
}

struct Filter {
    config: Arc<FilterConfig>,
    stream: Cell<Option<StreamGuard<'static>>>,
    /// Set for an admitted stream only.
    csp: OnceCell<String>,
    /// The question to the control plane that has no answer yet.
    callout: Cell<Option<u64>>,
    /// The control plane does not see this request, and `stats` does not have it.
    uncounted: Cell<bool>,
}

/// The one value of a header. Two values are as bad as none.
fn only_value<EHF: EnvoyHttpFilter>(envoy: &EHF, name: &str) -> Option<Vec<u8>> {
    match envoy.get_request_header_values(name)[..] {
        [ref value] => Some(value.as_slice().to_vec()),
        _ => None,
    }
}

fn only_text<EHF: EnvoyHttpFilter>(envoy: &EHF, name: &str) -> String {
    // An invalid value becomes text that no grant can name.
    only_value(envoy, name).and_then(|value| String::from_utf8(value).ok()).unwrap_or_default()
}

/// The method, the authority and the target.
fn request_line<EHF: EnvoyHttpFilter>(envoy: &EHF) -> [String; 3] {
    [":method", ":authority", ":path"].map(|name| only_text(envoy, name))
}

fn remove_request_headers<EHF: EnvoyHttpFilter>(envoy: &mut EHF, remove: impl Fn(&[u8]) -> bool) {
    let names = envoy.get_request_headers();
    let names = names.iter().map(|(name, _)| name.as_slice()).filter(|name| remove(name));
    // Envoy accepts only ASCII names, so this loses nothing.
    let names: Vec<String> = names.map(|name| String::from_utf8_lossy(name).into_owned()).collect();
    for name in names {
        envoy.remove_request_header(&name);
    }
}

/// The `Cookie` fields as the client sent them.
fn cookies<EHF: EnvoyHttpFilter>(envoy: &EHF) -> Vec<Vec<u8>> {
    envoy.get_request_header_values("cookie").iter().map(|value| value.as_slice().to_vec()).collect()
}

/// Removes the cookies of the mesh and keeps those of the application.
fn strip_cookies<EHF: EnvoyHttpFilter>(envoy: &mut EHF, cookies: &[Vec<u8>]) {
    if let Some(kept) = without_mesh_cookies(cookies) {
        envoy.remove_request_header("cookie");
        if !kept.is_empty() {
            envoy.set_request_header("cookie", &kept);
        }
    }
}

/// A caller names its own hop-by-hop headers in `Connection`. The next proxy
/// would remove a header of the mesh that it names, such as `x-mesh-user`.
/// Envoy keeps the field only for an upgrade.
fn reset_connection<EHF: EnvoyHttpFilter>(envoy: &mut EHF) {
    if envoy.get_request_header_values("connection").is_empty() {
        return;
    }
    envoy.remove_request_header("connection");
    if !envoy.get_request_header_values("upgrade").is_empty() {
        envoy.set_request_header("connection", b"Upgrade");
    }
}

/// Answers without an upstream.
fn answer<EHF: EnvoyHttpFilter>(envoy: &mut EHF, status: u16, headers: &[(String, String)], body: &str, details: &str) {
    let is_grpc =
        envoy.get_request_header_value("content-type").is_some_and(|v| v.as_slice().starts_with(b"application/grpc"));
    // Envoy sets the framing of its own answer.
    let framing = ["content-length", "transfer-encoding", "connection"];
    let named = headers.iter().find(|(name, _)| name == "grpc-status").map(|(_, value)| value.as_bytes());
    let mut all: Vec<(&str, &[u8])> = headers
        .iter()
        .filter(|(name, _)| !framing.contains(&name.as_str()) && !(is_grpc && name == "grpc-status"))
        .map(|(name, value)| (name.as_str(), value.as_bytes()))
        .collect();
    if is_grpc {
        // A challenge can name its own status, but never a success.
        let known = named.filter(|value| value.iter().any(|b| *b != b'0') && value.iter().all(u8::is_ascii_digit));
        all.push(("grpc-status", known.unwrap_or(grpc_status(status))));
    }
    envoy.send_response(status.into(), &all, Some(body.as_bytes()), Some(details));
}

fn unavailable<EHF: EnvoyHttpFilter>(envoy: &mut EHF, details: &str) {
    answer(envoy, 503, &[], "unavailable", details);
}

/// The way from a warm decision to an open stream.
enum Warmth {
    Open(StreamGuard<'static>, Box<FastDecision>),
    Fallback,
    Answer(u16, &'static str, &'static str),
}

impl Filter {
    /// Redeems a grant, opens its stream and sets the headers of the upstream.
    fn admit<EHF: EnvoyHttpFilter>(&self, envoy: &mut EHF, token: Option<Vec<u8>>) -> Result<Option<Challenge>, Refusal> {
        let [method, authority, target] = request_line(envoy);
        let request = Request { method: &method, authority: &authority, target: &target };
        let want_target = self.config.upstream_target_header.is_some();
        let (ticket, decision) = authorize(&*MESH, token.as_deref(), &request, want_target)?;
        let forward = match decision {
            Decision::Challenge(challenge) => return Ok(Some(challenge)),
            Decision::Forward(forward) => forward,
        };
        let Forward { identity, address, host, target, csp } = *forward;

        let headers = identity_headers(&identity);
        // The stream is in the registry before Envoy can open the upstream.
        let scheduler = envoy.new_scheduler();
        let stream = MESH.open(&ticket, identity, Box::new(move |reason| scheduler.commit(reason as u64)))?;
        self.opened(envoy, stream, csp, headers, address.map(|address| address.to_string()), host, target);
        Ok(None)
    }

    #[allow(clippy::too_many_arguments)]
    fn opened<EHF: EnvoyHttpFilter>(
        &self,
        envoy: &mut EHF,
        stream: StreamGuard<'static>,
        csp: String,
        headers: Vec<(&'static str, String)>,
        address: Option<String>,
        host: Option<String>,
        target: Option<String>,
    ) {
        self.stream.set(Some(stream));
        let _ = self.csp.set(csp);
        reset_connection(envoy);
        for (name, value) in headers {
            envoy.set_request_header(name, value.as_bytes());
        }
        let target = self.config.upstream_target_header.as_deref().zip(target);
        let upstream = address.map(|v| (ORIGINAL_DST, v)).into_iter().chain(host.map(|v| (":authority", v))).chain(target);
        for (name, value) in upstream {
            envoy.set_request_header(name, value.as_bytes());
        }
    }

    /// Only a verified decision may set these.
    fn remove_selectors<EHF: EnvoyHttpFilter>(&self, envoy: &mut EHF) {
        envoy.remove_request_header(ORIGINAL_DST);
        if let Some(header) = &self.config.upstream_target_header {
            envoy.remove_request_header(header);
        }
    }

    /// Answers a request that has a grant, or no grant. True if the request can
    /// go on.
    fn redeem<EHF: EnvoyHttpFilter>(&self, envoy: &mut EHF, token: Option<Vec<u8>>) -> bool {
        match self.admit(envoy, token) {
            Ok(None) => return true,
            Ok(Some(challenge)) => {
                answer(envoy, challenge.status, &challenge.headers, &challenge.body, "mesh_challenge");
            }
            Err(refusal) => answer(envoy, refusal.status(), &[], refusal.body(), refusal.details()),
        }
        false
    }

    // ---- fast path ----

    /// Holds the facts until the stream is open, so no cut can miss it.
    fn decide<EHF: EnvoyHttpFilter>(&self, envoy: &EHF) -> Warmth {
        let [method, authority, target] = request_line(envoy);
        let headers = envoy.get_request_headers();
        let headers: Vec<(&[u8], &[u8])> = headers.iter().map(|(name, value)| (name.as_slice(), value.as_slice())).collect();
        let Some(nonce) = control::random() else { return Warmth::Fallback };
        WARM.facts.read(|facts| {
            let epoch = MESH.epoch();
            let request =
                RequestMeta { epoch, method: &method, authority: &authority, target: &target, headers: &headers, nonce: &nonce };
            let decision = match evaluate(&request, facts, MESH.wall_ms()) {
                Verdict::FastAllow(decision) => decision,
                Verdict::FallbackToBeam => return Warmth::Fallback,
                Verdict::Deny(denial) => return Warmth::Answer(denial.status, denial.body, denial.details),
            };
            let runtime = decision.identity.runtime_ref.as_deref().unwrap_or_default();
            if self.config.upstream_target_header.is_some() && !visible_ascii(runtime) {
                return Warmth::Fallback;
            }
            let scheduler = envoy.new_scheduler();
            let cancel = Box::new(move |reason| scheduler.commit(reason as u64));
            match MESH.open_warm(epoch.unwrap_or_default(), decision.identity.clone(), cancel) {
                Ok(stream) => Warmth::Open(stream, decision),
                Err(Refused::LeaseExpired) => {
                    let refusal = Refusal::State(Refused::LeaseExpired);
                    Warmth::Answer(refusal.status(), refusal.body(), refusal.details())
                }
                // The control plane knows why.
                Err(_) => Warmth::Fallback,
            }
        })
    }

    fn count(&self, status: u16) {
        if self.uncounted.replace(false) {
            MESH.count_request(status);
        }
    }

    fn warm<EHF: EnvoyHttpFilter>(&self, envoy: &mut EHF) -> HeadersStatus {
        match self.decide(envoy) {
            Warmth::Open(stream, decision) => {
                if decision.trigger_swr_refresh {
                    WARM.refresh(&decision.identity.route_id);
                }
                self.remove_selectors(envoy);
                remove_request_headers(envoy, |name| decision.strips(name));
                let headers = decision.headers();
                let decision = *decision;
                let address = decision.address.map(|address| address.to_string());
                let target = decision.identity.runtime_ref.clone();
                self.opened(envoy, stream, decision.csp, headers, address, Some(decision.host), target);
                HeadersStatus::Continue
            }
            Warmth::Answer(status, body, details) => {
                let headers = DENY_HEADERS.map(|(name, value)| (name.to_owned(), value.to_owned()));
                self.count(status);
                answer(envoy, status, &headers, body, details);
                HeadersStatus::StopIteration
            }
            Warmth::Fallback => self.ask(envoy),
        }
    }

    /// Asks the control plane, as the `ext_authz` filter does.
    fn ask<EHF: EnvoyHttpFilter>(&self, envoy: &mut EHF) -> HeadersStatus {
        self.uncounted.set(false);
        let [method, authority, target] = request_line(envoy);
        let path = format!("{AUTHZ_PREFIX}{target}");
        let scheme = only_text(envoy, ":scheme");
        let forwarded: Vec<(&str, Vec<u8>)> = AUTHZ_HEADERS
            .iter()
            .flat_map(|name| envoy.get_request_header_values(name).into_iter().map(|v| (*name, v.as_slice().to_vec())))
            .collect();
        self.remove_selectors(envoy);
        remove_request_headers(envoy, replaced_request_header);
        // The control plane gets each field and refuses a second session.
        let cookies = cookies(envoy);
        strip_cookies(envoy, &cookies);

        let mut headers: Vec<(&str, &[u8])> = vec![
            (":method", method.as_bytes()),
            (":path", path.as_bytes()),
            (":scheme", scheme.as_bytes()),
            ("host", authority.as_bytes()),
            ("content-length", b"0"),
        ];
        headers.extend(forwarded.iter().map(|(name, value)| (*name, value.as_slice())));
        let cluster = self.config.control_cluster.as_deref().unwrap_or_default();
        let (result, id) = envoy.send_http_callout(cluster, &headers, None, AUTHZ_TIMEOUT_MS);
        if result != envoy_dynamic_module_type_http_callout_init_result::Success {
            unavailable(envoy, "mesh_control_unavailable");
            return HeadersStatus::StopIteration;
        }
        self.callout.set(Some(id));
        // A plain stop would start again with the body, before the answer. This
        // one also stops the client from sending more than the buffer limit.
        HeadersStatus::StopAllIterationAndWatermark
    }

    fn answered<EHF: EnvoyHttpFilter>(&self, envoy: &mut EHF, headers: Vec<(String, Vec<u8>)>, body: &[u8]) {
        let value = |name: &str| headers.iter().find(|(n, _)| n == name).map(|(_, value)| value.clone());
        let status = value(":status").and_then(|v| String::from_utf8(v).ok()).and_then(|v| v.parse::<u16>().ok());
        match (status, value(GRANT)) {
            (Some(200), Some(token)) => {
                for name in value(TO_REMOVE).as_deref().unwrap_or_default().split(|b| *b == b',') {
                    envoy.remove_request_header(String::from_utf8_lossy(name).trim());
                }
                for name in GRANTED_HEADERS {
                    if let Some(value) = value(name) {
                        envoy.set_request_header(name, &value);
                    }
                }
                if self.redeem(envoy, Some(token)) {
                    envoy.continue_decoding();
                }
            }
            // Such as the 202 page of a sandbox that wakes. Envoy itself makes a
            // 503 or a 504 if it gets no answer. Only an answer of the control
            // plane has this header.
            (Some(status @ 201..=599), _) if status < 500 || value("cache-control").is_some() => {
                let hop = |name: &str| {
                    name.starts_with(':') || name.starts_with("x-envoy-") || ["date", "server", GRANT].contains(&name)
                };
                let headers: Vec<(String, String)> = headers
                    .into_iter()
                    .filter(|(name, _)| !hop(name))
                    .filter_map(|(name, value)| Some((name, String::from_utf8(value).ok()?)))
                    .collect();
                answer(envoy, status, &headers, &String::from_utf8_lossy(body), "mesh_denied");
            }
            // This includes a 200 without a grant.
            _ => unavailable(envoy, "mesh_control_unavailable"),
        }
    }
}

impl<EHF: EnvoyHttpFilter> HttpFilter<EHF> for Filter {
    fn on_request_headers(&self, envoy: &mut EHF, _end_of_stream: bool) -> HeadersStatus {
        if self.config.fast_path {
            return self.warm(envoy);
        }
        let token = only_value(envoy, GRANT);
        // Do this before anything else can return. The grant is private too.
        self.remove_selectors(envoy);
        remove_request_headers(envoy, private_request_header);
        // The control plane saw the fields as one text. See `duplicate_mesh_cookie`.
        let cookies = cookies(envoy);
        strip_cookies(envoy, &cookies);
        if duplicate_mesh_cookie(&cookies) {
            answer(envoy, 403, &[], "forbidden", "mesh_duplicate_cookie");
            return HeadersStatus::StopIteration;
        }
        if self.redeem(envoy, token) {
            HeadersStatus::Continue
        } else {
            HeadersStatus::StopIteration
        }
    }

    fn on_http_callout_done(
        &self,
        envoy: &mut EHF,
        callout_id: u64,
        result: envoy_dynamic_module_type_http_callout_result,
        response_headers: Option<&[(EnvoyBuffer, EnvoyBuffer)]>,
        response_body: Option<&[EnvoyBuffer]>,
    ) {
        if self.callout.take() != Some(callout_id) {
            return;
        }
        if result != envoy_dynamic_module_type_http_callout_result::Success {
            return unavailable(envoy, "mesh_control_unavailable");
        }
        let text = |b: &EnvoyBuffer| String::from_utf8_lossy(b.as_slice()).into_owned();
        let headers = response_headers.unwrap_or_default().iter().map(|(n, v)| (text(n), v.as_slice().to_vec())).collect();
        let body: Vec<u8> = response_body.unwrap_or_default().iter().flat_map(|part| part.as_slice().to_vec()).collect();
        self.answered(envoy, headers, &body);
    }

    fn on_response_headers(&self, envoy: &mut EHF, _end_of_stream: bool) -> ResponseStatus {
        // The rate limit of Envoy answers before this filter sees the request, and
        // its 429 comes here too.
        if self.uncounted.get() {
            let status = envoy.get_response_header_value(":status");
            let status = status.and_then(|status| std::str::from_utf8(status.as_slice()).ok()?.parse().ok());
            self.count(status.unwrap_or_default());
        }
        let Some(csp) = self.csp.get() else {
            return ResponseStatus::Continue;
        };
        let cookies: Vec<Vec<u8>> =
            envoy.get_response_header_values("set-cookie").iter().map(|v| v.as_slice().to_vec()).collect();
        if cookies.iter().any(|cookie| forbidden_set_cookie(cookie)) {
            envoy.remove_response_header("set-cookie");
            for cookie in cookies.iter().filter(|cookie| !forbidden_set_cookie(cookie)) {
                envoy.add_response_header("set-cookie", cookie);
            }
        }
        envoy.set_response_header("x-robots-tag", b"noindex");
        let switched = envoy.get_response_header_value(":status").is_some_and(|status| status.as_slice() == b"101");
        if !switched {
            envoy.set_response_header("content-security-policy", csp.as_bytes());
        }
        ResponseStatus::Continue
    }

    /// Runs on the worker of this stream, after a cut took it from the registry.
    fn on_scheduled(&self, envoy: &mut EHF, event: u64) {
        let details = match event {
            e if e == Reason::LeaseExpired as u64 => "mesh_lease_expired",
            e if e == Reason::CredentialExpired as u64 => "mesh_credential_expired",
            _ => "mesh_cut",
        };
        envoy.reset_stream(envoy_dynamic_module_type_http_filter_stream_reset_reason::LocalReset, details);
    }

    /// Envoy defers the drop of this filter, so do not wait for it. This also ends
    /// the time of a cut.
    fn on_stream_complete(&self, _envoy: &mut EHF) {
        self.stream.take();
    }
}
