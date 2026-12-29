use super::*;
use crate::state::{Identity, Reason, Ticket};
use crate::test_util::identity;
use std::os::unix::net::UnixListener;
use std::sync::atomic::{AtomicU64, Ordering::SeqCst};
use std::sync::mpsc;
use std::time::{SystemTime, UNIX_EPOCH};

const KEY: &str = r#"{"type":"grant_key","kid":"k","key_b64":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}"#;

struct Server {
    path: PathBuf,
    listener: UnixListener,
}

struct Client {
    stream: BufReader<UnixStream>,
}

impl Server {
    fn new() -> Server {
        static NEXT: AtomicU64 = AtomicU64::new(0);
        // A socket path has at most 107 bytes, and the test directory can be longer.
        let name = format!("/tmp/mesh-{}-{}.sock", std::process::id(), NEXT.fetch_add(1, SeqCst));
        let path = PathBuf::from(name);
        let _ = std::fs::remove_file(&path);
        Server { listener: UnixListener::bind(&path).unwrap(), path }
    }

    fn start(&self, mesh: &'static Mesh) -> Control {
        self.start_warm(mesh, warm())
    }

    fn start_warm(&self, mesh: &'static Mesh, warm: &'static Warm) -> Control {
        let config = Config { socket: self.path.clone(), uid: own_uid() };
        Control::start(mesh, warm, config, |_, text| eprintln!("{text}")).unwrap()
    }

    /// Waits for a connection and its hello.
    fn accept(&self) -> Client {
        let (stream, _) = self.listener.accept().unwrap();
        stream.set_read_timeout(Some(Duration::from_secs(5))).unwrap();
        let mut client = Client { stream: BufReader::new(stream) };
        assert_eq!(client.read().as_deref(), Some("{\"type\":\"hello\",\"v\":1}\n"));
        client
    }
}

impl Drop for Server {
    fn drop(&mut self) {
        let _ = std::fs::remove_file(&self.path);
    }
}

impl Client {
    fn send(&mut self, line: &str) {
        self.stream.get_mut().write_all(format!("{line}\n").as_bytes()).unwrap();
    }

    /// None at the end of the connection.
    fn read(&mut self) -> Option<String> {
        let mut line = String::new();
        match self.stream.read_line(&mut line) {
            Ok(0) => None,
            Ok(_) => Some(line),
            Err(error) if error.kind() == io::ErrorKind::ConnectionReset => None,
            Err(error) => panic!("{error}"),
        }
    }

    /// Returns after the module applied every line before this one.
    fn is_open(&mut self, handle: &str) -> bool {
        self.send(&format!(r#"{{"type":"lookup_handle","req_id":7,"handle":"{handle}"}}"#));
        let reply = loop {
            let reply = self.read().expect("a reply");
            if !reply.starts_with(r#"{"type":"stats""#) {
                break reply;
            }
        };
        assert!(reply.contains(r#""req_id":7"#));
        reply.contains(r#""open":true"#)
    }

    fn wants_stats(&mut self, active: usize, cuts: &str) {
        let want = format!("{{\"type\":\"stats\",\"active_streams\":{active},\"cuts\":{{{cuts}}}}}\n");
        assert_eq!(self.read(), Some(want));
    }

    fn lease(&mut self, epoch: u64, ttl_ms: u64) {
        self.send(KEY);
        self.send(&format!(r#"{{"v":1,"type":"lease","epoch":{epoch},"ttl_ms":{ttl_ms}}}"#));
        assert!(!self.is_open("none"));
    }
}

fn mesh() -> &'static Mesh {
    Box::leak(Box::default())
}

fn warm() -> &'static Warm {
    Box::leak(Box::default())
}

fn wall() -> u64 {
    SystemTime::now().duration_since(UNIX_EPOCH).unwrap().as_millis() as u64
}

/// Opens a stream and gives the reason of its cut.
fn open(mesh: &'static Mesh, epoch: u64, who: Identity) -> mpsc::Receiver<Reason> {
    let ticket = Ticket { epoch, jti: who.charge_handle.clone(), exp_ms: wall() + 5000 };
    mesh.redeem(&ticket).unwrap();
    let (sender, receiver) = mpsc::channel();
    let guard = mesh.open(&ticket, who, Box::new(move |reason| sender.send(reason).unwrap_or_default())).unwrap();
    std::mem::forget(guard);
    receiver
}

fn far(handle: &str) -> Identity {
    identity("t", "r", "a", handle, u64::MAX)
}

fn reason(cut: &mpsc::Receiver<Reason>) -> Reason {
    cut.recv_timeout(Duration::from_secs(5)).expect("a cut")
}

#[test]
fn commands_reach_the_mesh() {
    let (server, mesh) = (Server::new(), mesh());
    let _control = server.start(mesh);
    let mut client = server.accept();
    client.lease(1, 60_000);
    assert_eq!(mesh.keys().len(), 1);
    let cut = open(mesh, 1, far("a"));
    assert!(client.is_open("a"));
    client.send(r#"{"type":"from_the_future","v":1}"#);
    client.send(r#"{"type":"cut","scope":"route","route_id":"other"}"#);
    assert!(client.is_open("a"));
    client.send(r#"{"type":"cut","scope":"route","tenant_id":"t","route_id":"r","reason":"test"}"#);
    assert!(!client.is_open("a"));
    assert_eq!(reason(&cut), Reason::Cut);
    let last = Ticket { epoch: 1, jti: "z".into(), exp_ms: wall() + 4000 };
    mesh.redeem(&last).unwrap();
    client.send(r#"{"type":"expire"}"#);
    assert!(!client.is_open("a"));
    assert!(!mesh.live() && mesh.keys().is_empty());
    // The connection stays, and only a higher epoch starts again.
    client.lease(2, 60_000);
    assert!(mesh.live());
}

#[test]
fn stats_report_each_cut_once() {
    let (server, mesh) = (Server::new(), mesh());
    let _control = server.start(mesh);
    let mut client = server.accept();
    client.send(KEY);
    client.send(r#"{"type":"lease","epoch":1,"ttl_ms":60000}"#);
    client.wants_stats(0, "");
    let _a = open(mesh, 1, far("a"));
    let _b = open(mesh, 1, identity("t", "other", "a", "b", u64::MAX));
    client.send(r#"{"type":"stats"}"#);
    client.wants_stats(2, "");
    client.send(r#"{"type":"cut","scope":"route","route_id":"r","reason":"route"}"#);
    client.wants_stats(1, r#""route":1"#);
    client.send(r#"{"type":"cut","scope":"all"}"#);
    client.wants_stats(0, r#""revoked":1"#);
    client.send(r#"{"type":"cut","scope":"all"}"#);
    client.wants_stats(0, "");
    // The watchdog cuts this one, and the next report has it. Its grant must be
    // newer than the last cut.
    thread::sleep(Duration::from_millis(2));
    let expired = open(mesh, 1, identity("t", "r", "a", "c", wall() + 50));
    assert_eq!(reason(&expired), Reason::CredentialExpired);
    client.send(r#"{"type":"lease","epoch":1,"ttl_ms":60000}"#);
    client.wants_stats(0, r#""expired":1"#);
    // Nobody hears of a lost connection before the next one.
    let lost = open(mesh, 1, far("d"));
    drop(client);
    assert_eq!(reason(&lost), Reason::LeaseExpired);
    let mut client = server.accept();
    client.send(r#"{"type":"lease","epoch":2,"ttl_ms":60000}"#);
    client.wants_stats(0, r#""lease_expired":1"#);
    let _e = open(mesh, 2, far("e"));
    client.send(r#"{"type":"expire"}"#);
    client.wants_stats(0, r#""lease_expired":1"#);
}

#[test]
fn a_lost_connection_ends_the_lease_and_a_new_one_starts_it() {
    let (server, mesh) = (Server::new(), mesh());
    let _control = server.start(mesh);
    for epoch in 1..4 {
        let mut client = server.accept();
        assert!(!mesh.live());
        client.lease(epoch, 60_000);
        let cut = open(mesh, epoch, far("a"));
        drop(client);
        assert_eq!(reason(&cut), Reason::LeaseExpired);
        assert!(!mesh.live() && mesh.keys().is_empty());
    }
}

#[test]
fn a_bad_line_ends_the_connection() {
    let (server, mesh) = (Server::new(), mesh());
    let _control = server.start(mesh);
    let long = format!(r#"{{"type":"{}"}}"#, "x".repeat(MAX_LINE));
    let lines = ["nonsense", r#"{"type":"cut","scope":"new"}"#, r#"{"v":2,"type":"expire"}"#, r#"{"type":"lease","epoch":1,"ttl_ms":9}"#, &long];
    for (n, line) in lines.iter().enumerate() {
        let epoch = n as u64 + 10;
        let mut client = server.accept();
        client.lease(epoch, 60_000);
        let cut = open(mesh, epoch, far("a"));
        client.send(line);
        assert_eq!(reason(&cut), Reason::LeaseExpired, "line {n}");
        assert_eq!(client.read(), None);
    }
}

#[test]
fn a_lapsed_lease_ends_its_connection() {
    let (server, mesh) = (Server::new(), mesh());
    let _control = server.start(mesh);
    let mut client = server.accept();
    client.lease(1, 200);
    let cut = open(mesh, 1, far("a"));
    let began = Instant::now();
    assert_eq!(reason(&cut), Reason::LeaseExpired);
    assert!(began.elapsed() < Duration::from_millis(500));
    assert_eq!(client.read(), None);
    let mut client = server.accept();
    client.lease(2, 60_000);
    assert!(mesh.live());
}

#[test]
fn a_credential_ends_its_stream_on_time() {
    let (server, mesh) = (Server::new(), mesh());
    let _control = server.start(mesh);
    server.accept().lease(1, 60_000);
    // The client above is gone, so start again with one that stays.
    let mut client = server.accept();
    client.lease(2, 60_000);
    // Let the watchdog park for its longest time.
    thread::sleep(Duration::from_millis(50));
    let expires = wall() + 300;
    let short = open(mesh, 2, identity("t", "r", "a", "short", expires));
    let long = open(mesh, 2, far("long"));
    assert_eq!(reason(&short), Reason::CredentialExpired);
    let late = wall() - expires;
    assert!(late < 200, "{late} ms late");
    assert!(client.is_open("long") && long.try_recv().is_err());
}

#[test]
fn a_foreign_user_gets_no_connection() {
    let (server, mesh) = (Server::new(), mesh());
    let config = Config { socket: server.path.clone(), uid: own_uid() + 1 };
    let _control = Control::start(mesh, warm(), config, |_, _| {}).unwrap();
    let (mut stream, _) = server.listener.accept().unwrap();
    let _ = stream.write_all(format!("{KEY}\n{}\n", r#"{"type":"lease","epoch":1,"ttl_ms":60000}"#).as_bytes());
    let mut hello = String::new();
    // Not even a hello.
    let read = stream.read_to_string(&mut hello);
    assert!(hello.is_empty(), "{read:?} {hello}");
    assert!(!mesh.live());
}

#[test]
fn stop_is_quick_in_every_state() {
    let quick = |mut control: Control, mesh: &Mesh, what: &str| {
        let began = Instant::now();
        let shared = control.shared.clone();
        control.stop();
        assert!(began.elapsed() < Duration::from_millis(500), "{what}: {:?}", began.elapsed());
        drop(control);
        // Each thread gave its handle back.
        assert_eq!(Arc::strong_count(&shared), 1, "{what}");
        assert_eq!(mesh.lease(100, Duration::from_secs(9)), Err(LeaseError::Closed), "{what}");
    };
    let (server, idle) = (Server::new(), mesh());
    let control = server.start(idle);
    let mut client = server.accept();
    client.lease(1, 60_000);
    let cut = open(idle, 1, far("a"));
    quick(control, idle, "connected");
    assert_eq!(cut.try_recv(), Ok(Reason::LeaseExpired));
    assert_eq!(client.read(), None);

    let waiting = mesh();
    let config = Config { socket: "/nonexistent/mesh.sock".into(), uid: own_uid() };
    let control = Control::start(waiting, warm(), config, |_, _| {}).unwrap();
    // Long enough for the longest backoff.
    thread::sleep(Duration::from_millis(1700));
    quick(control, waiting, "in backoff");
    let config = Config { socket: "/nonexistent/mesh.sock".into(), uid: own_uid() };
    quick(Control::start(waiting, warm(), config, |_, _| {}).unwrap(), waiting, "just started");
}

// ---- the warm path ----

const ROUTE: &str = r#"{"route_id":"r","hostname":"h","shard":"a","tenant_id":"t","owner_actor_uid":"owner","owner_zone":"oz","route_epoch":1,"activation_id":null,"runtime_ref":null,"upstream_addr":"127.0.0.1:80","parked":false,"allow_iframe_embed":false,"interstitial_enabled":false,"allow_principals":null,"allow_zones":null,"allow_groups":null,"owner_binding":null,"binding_id":"r","csp":"c","endpoint_expires_at_ms":null}"#;

fn policy(version: u64, zones: &[&str]) -> String {
    let edges: Vec<String> = zones.iter().map(|zone| format!(r#"["{zone}","oz",["discover","route"]]"#)).collect();
    format!(r#"{{"type":"policy","version":{version},"tenants":{{"t":{{"edges":[{}]}}}}}}"#, edges.join(","))
}

impl Client {
    fn facts(&mut self, epoch: u64) {
        self.send(&policy(1, &["zone", "other"]));
        self.send(&format!(r#"{{"type":"route_snapshot","routes":[{ROUTE}]}}"#));
        self.lease(epoch, 60_000);
    }
}

/// Opens a stream of the warm path if the facts have its route.
fn open_warm(mesh: &'static Mesh, warm: &Warm, who: Identity) -> Option<mpsc::Receiver<Reason>> {
    let (sender, receiver) = mpsc::channel();
    let cancel = Box::new(move |reason| sender.send(reason).unwrap_or_default());
    warm.facts.read(|facts| {
        facts.routes.get(&who.route_id)?;
        std::mem::forget(mesh.open_warm(mesh.epoch()?, who, cancel).ok()?);
        Some(receiver)
    })
}

fn zoned(handle: &str, zone: &str) -> Identity {
    Identity { zone: zone.into(), ..far(handle) }
}

#[test]
fn a_policy_cuts_only_the_streams_that_lost_an_edge() {
    let (server, mesh, warm) = (Server::new(), mesh(), warm());
    let _control = server.start_warm(mesh, warm);
    let mut client = server.accept();
    client.facts(1);
    let kept = open_warm(mesh, warm, zoned("kept", "zone")).unwrap();
    let lost = open_warm(mesh, warm, zoned("lost", "other")).unwrap();
    // The policy also holds for a stream with a grant.
    let granted = open(mesh, 1, zoned("granted", "other"));
    // The same edges cut nothing.
    client.send(&policy(2, &["zone", "other"]));
    assert!(client.is_open("kept") && client.is_open("lost") && client.is_open("granted"));
    client.send(&policy(3, &["zone"]));
    client.wants_stats(1, r#""policy_reload":2"#);
    assert!(client.is_open("kept") && !client.is_open("lost") && !client.is_open("granted"));
    assert_eq!((reason(&lost), reason(&granted)), (Reason::Cut, Reason::Cut));
    assert!(kept.try_recv().is_err());
    assert_eq!(warm.facts.read(|facts| facts.policy.as_ref().unwrap().version), 3);
    assert!(open_warm(mesh, warm, zoned("late", "other")).is_none());
}

#[test]
fn a_tombstone_cuts_and_stays() {
    let (server, mesh, warm) = (Server::new(), mesh(), warm());
    let _control = server.start_warm(mesh, warm);
    let mut client = server.accept();
    client.facts(1);
    let cut = open_warm(mesh, warm, far("a")).unwrap();
    client.send(r#"{"type":"tombstone","kind":"principal","tenant_id":"t","actor_uid":"a","expires_at_ms":null,"reason":"principal"}"#);
    assert!(!client.is_open("a"));
    assert_eq!(reason(&cut), Reason::Cut);
    let hit = || warm.facts.read(|facts| facts.tombstones.hit("t", "r", u64::MAX, "a", wall()));
    assert_eq!(hit(), Some(true));
    // A lease that goes on keeps it, and it sweeps only an old one.
    client.send(&format!(r#"{{"type":"tombstone","kind":"tenant","tenant_id":"x","expires_at_ms":{}}}"#, wall() - 1));
    assert!(!client.is_open("a"));
    let stones = || warm.facts.read(|facts| facts.tombstones.len());
    assert_eq!(stones(), 2);
    client.lease(1, 60_000);
    assert_eq!((stones(), hit()), (1, Some(true)));

    let other = open_warm(mesh, warm, identity("t", "r", "b", "b", u64::MAX)).unwrap();
    client.send(r#"{"type":"tombstone","kind":"route","tenant_id":"t","route_id":"r"}"#);
    assert!(!client.is_open("b"));
    assert_eq!(reason(&other), Reason::Cut);
    assert!(open_warm(mesh, warm, far("c")).is_none());
    client.send(&format!(r#"{{"type":"route_upsert","route":{ROUTE}}}"#));
    assert!(!client.is_open("none"));
    assert!(open_warm(mesh, warm, far("d")).is_some());
    client.send(r#"{"type":"route_delete","route_id":"r"}"#);
    assert!(client.is_open("d"));
    assert!(warm.facts.read(|facts| facts.routes.is_empty()));
}

#[test]
fn no_fact_outlives_its_lease() {
    let (server, mesh, warm) = (Server::new(), mesh(), warm());
    let _control = server.start_warm(mesh, warm);
    let facts = |client: &mut Client, epoch| {
        client.send(&format!(
            r#"{{"type":"caller_cache_put","token_hmac_b64":"{}=","principal":{{"tenant_id":"t","actor_id":"a","actor_uid":"a","zone":"zone","groups":[],"runtime_binding":null,"expires_at_ms":{}}},"cache_expires_at_ms":{}}}"#,
            "A".repeat(43),
            u64::MAX,
            u64::MAX
        ));
        client.send(r#"{"type":"tombstone","kind":"tenant","tenant_id":"x"}"#);
        client.facts(epoch);
        assert_eq!(count(warm), (1, 1, 1, true));
    };
    fn count(warm: &Warm) -> (usize, usize, usize, bool) {
        warm.facts.read(|f| (f.routes.len(), f.callers.len(), f.tombstones.len(), f.policy.is_some()))
    }
    let mut client = server.accept();
    facts(&mut client, 1);
    client.send(r#"{"type":"expire"}"#);
    assert!(!client.is_open("none"));
    assert_eq!(count(warm), (0, 0, 0, false));

    facts(&mut client, 2);
    let cut = open_warm(mesh, warm, far("a")).unwrap();
    drop(client);
    assert_eq!(reason(&cut), Reason::LeaseExpired);
    // The next connection comes after the end of this one.
    let mut client = server.accept();
    assert_eq!(count(warm), (0, 0, 0, false));

    // A line that nobody can read ends the lease and the facts too.
    facts(&mut client, 3);
    client.send(r#"{"type":"tombstone","kind":"new"}"#);
    assert_eq!(client.read(), None);
    server.accept();
    assert_eq!(count(warm), (0, 0, 0, false));
}

#[test]
fn a_stale_endpoint_asks_once_at_a_time() {
    let (server, mesh, warm) = (Server::new(), mesh(), warm());
    let _control = server.start_warm(mesh, warm);
    let mut client = server.accept();
    client.lease(1, 60_000);
    (0..100).for_each(|_| warm.refresh("r"));
    assert_eq!(client.read().as_deref(), Some("{\"type\":\"refresh_endpoint\",\"route_id\":\"r\"}\n"));
    let began = Instant::now();
    warm.refresh("s");
    let mut lines = vec![];
    while !lines.iter().any(|line: &String| line.contains("\"s\"")) {
        lines.push(client.read().unwrap());
    }
    // The other thread took "r" before or after the last of the 100 calls.
    assert!(lines.len() <= 2, "{lines:?}");
    assert!(began.elapsed() < Duration::from_secs(2));
}
