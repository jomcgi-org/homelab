//! The connection to the control plane.
//!
//! ```text
//! mesh-control:   connect -> hello -> apply commands until EOF or an error -> expire -> back off
//! mesh-watchdog:  tick -> end a lapsed lease, cut expired credentials -> park until the next one
//! mesh-refresh:   wait for a stale endpoint -> ask for its refresh -> pause
//! ```
//!
//! One connection carries one lease. The lease ends with the connection, and a
//! lease that lapsed ends its connection. So the control plane starts again
//! after each `hello`, with its keys, its facts and a higher epoch.

use crate::fast_path::Snapshot;
use crate::protocol::{self, Command, Secret, MAX_LINE};
use crate::state::{Cut, Facts, LeaseError, Mesh};
use std::cell::RefCell;
use std::collections::HashSet;
use std::io::{self, BufRead, BufReader, Read, Write};
use std::net::Shutdown;
use std::os::fd::AsRawFd;
use std::os::unix::net::UnixStream;
use std::panic::{catch_unwind, AssertUnwindSafe};
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Condvar, Mutex, MutexGuard, Once, PoisonError};
use std::thread::{self, JoinHandle};
use std::time::{Duration, Instant};

const MIN_BACKOFF: Duration = Duration::from_millis(50);
const MAX_BACKOFF: Duration = Duration::from_secs(1);
/// A control plane that does not read must not block the commands after it.
const WRITE_TIMEOUT: Duration = Duration::from_secs(1);
const JOIN_TIMEOUT: Duration = Duration::from_secs(1);
/// Each route asks for a refresh at most once in this time.
const REFRESH_PAUSE: Duration = Duration::from_millis(100);

pub struct Config {
    pub socket: PathBuf,
    /// The only user that may own the other end of the socket.
    pub uid: u32,
}

/// Takes a warning (`true`) or a normal event (`false`).
pub type Log = fn(bool, &str);

/// What the warm path needs besides the registry.
#[derive(Default)]
pub struct Warm {
    pub facts: Facts<Snapshot>,
    stale: Mutex<Stale>,
    wake: Condvar,
}

#[derive(Default)]
struct Stale {
    stopped: bool,
    routes: HashSet<String>,
}

impl Warm {
    fn stale(&self) -> MutexGuard<'_, Stale> {
        self.stale.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Asks the control plane to verify the endpoint of a route again. It never
    /// waits for the socket.
    pub fn refresh(&self, route_id: &str) {
        let mut stale = self.stale();
        if !stale.routes.contains(route_id) {
            stale.routes.insert(route_id.to_owned());
            self.wake.notify_one();
        }
    }

    /// Without a lease, no fact is true.
    fn forget(&self) {
        let old = self.facts.change(std::mem::take);
        drop(old);
        self.stale().routes.clear();
    }
}

#[derive(Default)]
struct Link {
    stopped: bool,
    /// The hello is on its way, so another line can follow.
    greeted: bool,
    stream: Option<UnixStream>,
}

struct Shared {
    mesh: &'static Mesh,
    warm: &'static Warm,
    config: Config,
    log: Log,
    link: Mutex<Link>,
    stop: Condvar,
    /// Two threads write. This keeps their lines whole.
    writer: Mutex<()>,
}

pub struct Control {
    shared: Arc<Shared>,
    threads: Vec<JoinHandle<()>>,
}

impl Control {
    pub fn start(mesh: &'static Mesh, warm: &'static Warm, config: Config, log: Log) -> io::Result<Control> {
        let (link, stop, writer) = Default::default();
        let shared = Arc::new(Shared { mesh, warm, config, log, link, stop, writer });
        let mut control = Control { shared: shared.clone(), threads: vec![] };
        // An error drops `control`, which stops the threads before it.
        let (watchdog, refresher) = (shared.clone(), shared.clone());
        control.threads.push(thread::Builder::new().name("mesh-watchdog".into()).spawn(move || watchdog.watch())?);
        control.threads.push(thread::Builder::new().name("mesh-refresh".into()).spawn(move || refresher.refresh())?);
        control.threads.push(thread::Builder::new().name("mesh-control".into()).spawn(move || shared.run())?);
        Ok(control)
    }

    /// Cuts every stream and stops the threads. No cut reaches Envoy after this
    /// returns, not even from a thread that is still busy.
    pub fn stop(&mut self) {
        self.shared.mesh.close();
        {
            let mut link = self.shared.link();
            link.stopped = true;
            if let Some(stream) = &link.stream {
                let _ = stream.shutdown(Shutdown::Both);
            }
            self.shared.stop.notify_all();
        }
        self.shared.warm.stale().stopped = true;
        self.shared.warm.wake.notify_all();
        let deadline = Instant::now() + JOIN_TIMEOUT;
        for thread in self.threads.drain(..) {
            thread.thread().unpark();
            while !thread.is_finished() && Instant::now() < deadline {
                thread::sleep(Duration::from_millis(1));
            }
            // Only connect() can take longer. Do not hold the exit of Envoy for it.
            if thread.is_finished() {
                let _ = thread.join();
            }
        }
    }
}

impl Drop for Control {
    fn drop(&mut self) {
        self.stop();
    }
}

/// Ends the lease on every way out of a connection, a panic included.
struct EndLease<'a>(&'a Shared);

impl Drop for EndLease<'_> {
    fn drop(&mut self) {
        let cut = self.0.mesh.expire();
        self.0.warm.forget();
        let mut link = self.0.link();
        (link.stream, link.greeted) = (None, false);
        drop(link);
        self.0.log(true, &format!("control connection lost, {cut} streams cut"));
    }
}

impl Shared {
    fn link(&self) -> MutexGuard<'_, Link> {
        self.link.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Silent after the stop, because Envoy then destroys its logger.
    fn log(&self, warning: bool, message: &str) {
        if !self.link().stopped {
            (self.log)(warning, message);
        }
    }

    fn watch(&self) {
        self.mesh.set_watchdog(thread::current());
        while !self.link().stopped {
            let next = match catch_unwind(AssertUnwindSafe(|| self.mesh.tick())) {
                Ok(tick) => {
                    if tick.lapsed {
                        self.log(true, "the lease lapsed, every stream is cut");
                        if let Some(stream) = &self.link().stream {
                            let _ = stream.shutdown(Shutdown::Both);
                        }
                    }
                    if tick.expired_streams > 0 {
                        self.log(false, &format!("{} streams cut at the expiry of their credential", tick.expired_streams));
                    }
                    tick.next
                }
                Err(_) => MIN_BACKOFF,
            };
            // Round up: a deadline in whole milliseconds must have passed.
            thread::park_timeout(next + Duration::from_micros(500));
        }
    }

    fn refresh(&self) {
        loop {
            let routes = {
                let idle = |stale: &mut Stale| !stale.stopped && stale.routes.is_empty();
                let stale = self.warm.wake.wait_while(self.warm.stale(), idle);
                let mut stale = stale.unwrap_or_else(PoisonError::into_inner);
                if stale.stopped {
                    return;
                }
                std::mem::take(&mut stale.routes)
            };
            let stream = {
                let link = self.link();
                link.stream.as_ref().filter(|_| link.greeted).and_then(|stream| stream.try_clone().ok())
            };
            // Without a connection, the next one brings new endpoints.
            if let Some(mut stream) = stream {
                let lines: Vec<u8> = routes.iter().flat_map(|id| protocol::refresh_endpoint(id)).collect();
                if self.write(&mut stream, &lines).is_err() {
                    let _ = stream.shutdown(Shutdown::Both);
                }
            }
            thread::sleep(REFRESH_PAUSE);
        }
    }

    fn write(&self, stream: &mut UnixStream, lines: &[u8]) -> io::Result<()> {
        let _whole = self.writer.lock().unwrap_or_else(PoisonError::into_inner);
        stream.write_all(lines)
    }

    fn run(&self) {
        let mut backoff = MIN_BACKOFF;
        let mut last_error = String::new();
        loop {
            let mut leased = false;
            let result = catch_unwind(AssertUnwindSafe(|| self.connection(&mut leased)));
            let error = match result {
                Ok(Ok(())) => "closed by the control plane".into(),
                Ok(Err(error)) => error.to_string(),
                Err(_) => "panic".into(),
            };
            if leased {
                backoff = MIN_BACKOFF;
                last_error.clear();
            }
            // A control plane that is down gives one line, not one for each try.
            if error != last_error {
                self.log(true, &format!("control socket {}: {error}", self.config.socket.display()));
                last_error = error;
            }
            let link = self.link();
            let (link, _) = self
                .stop
                .wait_timeout_while(link, backoff, |link| !link.stopped)
                .unwrap_or_else(PoisonError::into_inner);
            if link.stopped {
                return;
            }
            drop(link);
            backoff = (backoff * 2).min(MAX_BACKOFF);
        }
    }

    fn connection(&self, leased: &mut bool) -> io::Result<()> {
        let mut stream = UnixStream::connect(&self.config.socket)?;
        let uid = peer_uid(&stream)?;
        if uid != self.config.uid {
            return Err(io::Error::other(format!("the peer runs as user {uid}, want {}", self.config.uid)));
        }
        stream.set_write_timeout(Some(WRITE_TIMEOUT))?;
        {
            let mut link = self.link();
            if link.stopped {
                return Ok(());
            }
            link.stream = Some(stream.try_clone()?);
        }
        let _end = EndLease(self);
        self.log(false, "control connection open");
        self.write(&mut stream, &protocol::hello())?;
        self.link().greeted = true;

        let mut reader = BufReader::new(stream.try_clone()?);
        let mut line = Vec::new();
        loop {
            line.clear();
            reader.by_ref().take(MAX_LINE as u64 + 1).read_until(b'\n', &mut line)?;
            match line.pop() {
                None => return Ok(()),
                Some(b'\n') => {}
                Some(_) if line.len() >= MAX_LINE => return Err(io::Error::other("a line is too long")),
                Some(_) => return Err(io::ErrorKind::UnexpectedEof.into()),
            }
            let command = protocol::parse(&line).map_err(io::Error::other)?;
            self.apply(command, &mut stream, leased)?;
        }
    }

    fn apply(&self, command: Command, stream: &mut UnixStream, leased: &mut bool) -> io::Result<()> {
        match command {
            Command::GrantKey { kid, key: Secret(key) } => self.mesh.grant_key(kid, key),
            Command::Lease { epoch, ttl_ms } => match self.mesh.lease(epoch, Duration::from_millis(ttl_ms)) {
                Ok(cut) => {
                    *leased = true;
                    let now = self.mesh.wall_ms();
                    self.warm.facts.change(|facts| facts.sweep(now));
                    if cut > 0 {
                        self.log(true, &format!("epoch {epoch} replaced a live lease, {cut} streams cut"));
                    }
                    self.report(stream)?;
                }
                Err(LeaseError::Closed) => {}
                Err(LeaseError::Lapsed) => return Err(io::Error::other("the lease lapsed before its renewal")),
                Err(LeaseError::StaleEpoch) => {
                    return Err(io::Error::other("the epoch of the lease is not higher than the last one"))
                }
            },
            Command::Expire => {
                let cut = self.mesh.expire();
                self.warm.forget();
                self.log(true, &format!("the control plane ended the lease, {cut} streams cut"));
                self.report(stream)?;
            }
            Command::Cut { cut, reason, started_ms } => {
                self.cut(cut, reason, started_ms);
                self.report(stream)?;
            }
            // Each change of the facts comes before its cut.
            Command::Tombstone { cut, reason, started_ms, expires_at_ms } => {
                self.warm.facts.change(|facts| facts.tombstone(cut.clone(), expires_at_ms));
                self.cut(cut, reason, started_ms);
                self.report(stream)?;
            }
            Command::Policy(policy) => {
                let (version, policy) = (policy.version, Arc::new(policy));
                self.warm.facts.change(|facts| facts.policy = Some(policy.clone()));
                let count = self.mesh.policy(policy, "policy_reload");
                if count > 0 {
                    self.log(false, &format!("{count} streams cut by policy version {version}"));
                }
                self.report(stream)?;
            }
            Command::FastPathConfig(config) => self.warm.facts.change(|facts| facts.configure(*config)),
            Command::Jwks(jwks) => self.warm.facts.change(|facts| facts.jwks = jwks),
            Command::RouteSnapshot(routes) => self.warm.facts.change(|facts| facts.replace_routes(routes)),
            Command::RouteUpsert(route) => self.warm.facts.change(|facts| facts.put_route(*route)),
            Command::RouteDelete { route_id } => drop(self.warm.facts.change(|facts| facts.routes.remove(&route_id))),
            Command::CallerCachePut { digest, caller } => {
                let now = self.mesh.wall_ms();
                self.warm.facts.change(|facts| facts.put_caller(digest, caller, now));
            }
            Command::LookupHandle { req_id, handle } => {
                let found = self.mesh.lookup(&handle);
                self.write(stream, &protocol::handle_result(req_id, found.as_ref()))?;
            }
            Command::Stats => self.report(stream)?,
            Command::Unknown(kind) => self.log(true, &format!("unknown command {kind:?} ignored")),
        }
        Ok(())
    }

    fn cut(&self, cut: Cut, reason: Option<String>, since: Option<u64>) {
        let text = format!("{cut:?}");
        let reason = reason.as_deref().unwrap_or("revoked");
        let count = self.mesh.cut_since(cut, reason, since);
        if count > 0 {
            self.log(false, &format!("{count} streams cut, {text}, reason {reason:?}"));
        }
    }

    /// Only the control thread sends stats. The cuts of the watchdog thread
    /// wait for the next report.
    fn report(&self, stream: &mut UnixStream) -> io::Result<()> {
        let stats = self.mesh.take_stats();
        let sent = self.write(stream, &protocol::stats(&stats));
        if sent.is_err() {
            self.mesh.restore_stats(stats);
        }
        sent
    }
}

fn peer_uid(stream: &UnixStream) -> io::Result<u32> {
    let mut peer = libc::ucred { pid: 0, uid: 0, gid: 0 };
    let mut length = size_of::<libc::ucred>() as libc::socklen_t;
    // Safety: the pointers are valid for this call, and `length` is the size.
    let result = unsafe {
        libc::getsockopt(
            stream.as_raw_fd(),
            libc::SOL_SOCKET,
            libc::SO_PEERCRED,
            (&raw mut peer).cast(),
            &raw mut length,
        )
    };
    if result == 0 {
        Ok(peer.uid)
    } else {
        Err(io::Error::last_os_error())
    }
}

/// The user of this process.
pub fn own_uid() -> u32 {
    // Safety: geteuid has no arguments and cannot fail.
    unsafe { libc::geteuid() }
}

/// The bytes of one call to the kernel: 32 requests of 48 bytes.
const RANDOM_BYTES: usize = 1536;

/// Bumped in the child of any `fork`, so buffered bytes are never reused.
static FORK_GEN: AtomicU64 = AtomicU64::new(1);
static FORK_HOOK: Once = Once::new();
static FORK_HOOK_OK: AtomicBool = AtomicBool::new(false);

extern "C" fn after_fork_child() {
    FORK_GEN.fetch_add(1, Ordering::Relaxed);
}

fn ensure_fork_hook() -> bool {
    FORK_HOOK.call_once(|| {
        // Safety: `after_fork_child` only performs an async-signal-safe atomic add.
        if unsafe { libc::pthread_atfork(None, None, Some(after_fork_child)) } == 0 {
            FORK_HOOK_OK.store(true, Ordering::Release);
        }
    });
    FORK_HOOK_OK.load(Ordering::Acquire)
}

struct Random {
    fork_gen: u64,
    bytes: [u8; RANDOM_BYTES],
    /// The bytes before this place are fresh. The others are used.
    fresh: usize,
}

thread_local! {
    static RANDOM: RefCell<Random> = const { RefCell::new(Random { fork_gen: 0, bytes: [0; RANDOM_BYTES], fresh: 0 }) };
}

/// Fresh random bytes from the kernel. None if it has none.
///
/// A system call for each request is slow, so each thread reads some bytes ahead.
/// A `pthread_atfork` hook invalidates buffered bytes in any forked child without
/// a hot-path system call.
pub fn random<const N: usize>() -> Option<[u8; N]> {
    const { assert!(N <= RANDOM_BYTES) };
    RANDOM.with_borrow_mut(|random| {
        let fork_gen = FORK_GEN.load(Ordering::Relaxed);
        if random.fork_gen != fork_gen || random.fresh < N {
            if !ensure_fork_hook() {
                let mut bytes = [0; N];
                // Safety: the pointer and the size name `bytes`.
                let got = unsafe { libc::getrandom(bytes.as_mut_ptr().cast(), N, 0) };
                return (got == N as isize).then_some(bytes);
            }
            let fork_gen = FORK_GEN.load(Ordering::Relaxed);
            // Safety: the pointer and the size name `random.bytes`.
            let got = unsafe { libc::getrandom(random.bytes.as_mut_ptr().cast(), RANDOM_BYTES, 0) };
            // An error is negative, and a signal can make the read short.
            random.fresh = usize::try_from(got).unwrap_or(0);
            random.fork_gen = fork_gen;
        }
        let start = random.fresh.checked_sub(N)?;
        let bytes: [u8; N] = random.bytes[start..random.fresh].try_into().ok()?;
        random.fresh = start;
        Some(bytes)
    })
}

#[cfg(test)]
mod random_tests {
    use super::*;

    #[test]
    fn a_fork_discards_buffered_bytes() {
        let _: [u8; 24] = random().expect("charge handle");
        let before = RANDOM.with_borrow(|random| {
            assert!(random.fresh > 0);
            (random.fork_gen, random.fresh)
        });
        after_fork_child();
        let _: [u8; 24] = random().expect("charge handle after fork");
        RANDOM.with_borrow(|random| {
            assert_ne!(random.fork_gen, before.0);
            assert_eq!(random.fresh, RANDOM_BYTES - 24);
        });
    }

    #[test]
    fn no_random_bytes_come_twice() {
        // More than one read ahead on each thread, and sizes that do not divide it.
        let draw = || {
            let draws = (0..200).flat_map(|_| {
                let long: [u8; 48] = random().expect("random bytes");
                let short: [u8; 17] = random().expect("random bytes");
                [long[..16].to_vec(), long[16..32].to_vec(), long[32..].to_vec(), short[..16].to_vec()]
            });
            draws.collect::<Vec<_>>()
        };
        let other = std::thread::spawn(draw).join().expect("the other thread");
        let all: Vec<Vec<u8>> = draw().into_iter().chain(other).collect();
        assert_eq!(all.iter().collect::<HashSet<_>>().len(), 2 * 200 * 4);
    }
}

#[cfg(test)]
#[path = "control_test.rs"]
mod tests;
