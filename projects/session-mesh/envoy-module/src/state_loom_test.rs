//! Every interleaving of the pairs that must not miss each other. Build with
//! `--cfg=loom` and this file's parent as the crate root.

use super::*;
use loom::sync::atomic::{AtomicBool, AtomicUsize, Ordering::SeqCst};
use loom::sync::Arc;
use loom::thread;

struct Frozen;

impl Clock for Frozen {
    fn monotonic_ms(&self) -> u64 {
        0
    }

    fn wall_ms(&self) -> u64 {
        1_000
    }
}

fn mesh() -> Arc<Mesh<Frozen>> {
    let mesh = Mesh::with_clock(Frozen);
    mesh.lease(1, Duration::from_secs(1)).unwrap();
    Arc::new(mesh)
}

fn ticket() -> Ticket {
    Ticket { epoch: 1, jti: "j".into(), exp_ms: 1_000 + MAX_HANDOFF_MS }
}

fn identity() -> Identity {
    Identity {
        tenant_id: "t".into(),
        route_id: "r".into(),
        route_epoch: 1,
        owner_actor_uid: "o".into(),
        owner_zone: Some("oz".into()),
        activation_id: None,
        runtime_ref: None,
        actor_id: "i".into(),
        actor_uid: "a".into(),
        zone: "z".into(),
        expires_at_ms: u64::MAX,
        charge_handle: "h".into(),
    }
}

/// A request and a change run at the same time. Afterwards the request was
/// refused, or its stream got exactly one cancel.
fn never_missed(change: fn(&Mesh<Frozen>) -> usize) {
    loom::model(move || {
        let (mesh, cancels) = (mesh(), Arc::new(AtomicUsize::new(0)));
        let request = {
            let (mesh, cancels) = (mesh.clone(), cancels.clone());
            thread::spawn(move || {
                if mesh.redeem(&ticket()).is_err() {
                    return false;
                }
                let cancel: Cancel = Box::new(move |_| {
                    cancels.fetch_add(1, SeqCst);
                });
                match mesh.open(&ticket(), identity(), cancel) {
                    Ok(guard) => {
                        // Envoy still has the stream.
                        std::mem::forget(guard);
                        true
                    }
                    Err(_) => false,
                }
            })
        };
        change(&mesh);
        let opened = request.join().unwrap();
        assert_eq!(cancels.load(SeqCst), usize::from(opened));
        assert!(mesh.lookup("h").is_none());
        assert_eq!(mesh.open_streams(), 0);
    });
}

#[test]
fn insert_and_expiry() {
    never_missed(|mesh| mesh.expire());
}

#[test]
fn insert_and_expiry_with_a_new_lease() {
    never_missed(|mesh| {
        mesh.expire();
        mesh.lease(2, Duration::from_secs(1)).unwrap()
    });
}

#[test]
fn insert_and_new_epoch() {
    never_missed(|mesh| mesh.lease(2, Duration::from_secs(1)).unwrap());
}

#[test]
fn insert_and_route_cut() {
    never_missed(|mesh| mesh.cut(Cut::Route { tenant_id: Some("t".into()), route_id: "r".into() }, "test"));
}

#[test]
fn insert_and_principal_cut() {
    never_missed(|mesh| mesh.cut(Cut::Principal { tenant_id: None, actor_uid: "a".into() }, "test"));
}

#[test]
fn insert_and_tenant_cut() {
    never_missed(|mesh| mesh.cut(Cut::Tenant("t".into()), "test"));
}

#[test]
fn one_grant_opens_once() {
    loom::model(|| {
        let mesh = mesh();
        let other = {
            let mesh = mesh.clone();
            thread::spawn(move || mesh.redeem(&ticket()).is_ok())
        };
        let mine = mesh.redeem(&ticket()).is_ok();
        assert!(mine != other.join().unwrap());
    });
}

#[test]
fn an_end_and_a_cut_remove_the_stream_once() {
    loom::model(|| {
        let (mesh, cancels) = (mesh(), Arc::new(AtomicUsize::new(0)));
        let counter = cancels.clone();
        let cancel: Cancel = Box::new(move |_| {
            counter.fetch_add(1, SeqCst);
        });
        let guard = mesh.open(&ticket(), identity(), cancel).unwrap();
        let control = {
            let mesh = mesh.clone();
            thread::spawn(move || mesh.cut(Cut::All, "test") + mesh.expire())
        };
        drop(guard);
        let taken = control.join().unwrap();
        assert!(taken <= 1);
        assert_eq!(cancels.load(SeqCst), taken);
        assert_eq!(mesh.open_streams(), 0);
    });
}

/// Envoy destroys its dispatchers after `close`.
#[test]
fn no_cancel_after_close() {
    loom::model(|| {
        let (mesh, destroyed) = (mesh(), Arc::new(AtomicBool::new(false)));
        let seen = destroyed.clone();
        let cancel: Cancel = Box::new(move |_| assert!(!seen.load(SeqCst), "a cancel met a destroyed dispatcher"));
        let _guard = mesh.open(&ticket(), identity(), cancel).unwrap();
        let control = {
            let mesh = mesh.clone();
            thread::spawn(move || mesh.cut(Cut::All, "test"))
        };
        mesh.close();
        destroyed.store(true, SeqCst);
        control.join().unwrap();
    });
}

// ---- the warm path ----

/// The facts of these models: the route may open.
fn warm_request(mesh: &Mesh<Frozen>, facts: &Facts<bool>, cancels: &Arc<AtomicUsize>) -> bool {
    facts.read(|open| {
        let Some(epoch) = mesh.epoch().filter(|_| *open) else { return false };
        let cancels = cancels.clone();
        let cancel: Cancel = Box::new(move |_| {
            cancels.fetch_add(1, SeqCst);
        });
        match mesh.open_warm(epoch, identity(), cancel) {
            Ok(guard) => {
                std::mem::forget(guard);
                true
            }
            Err(_) => false,
        }
    })
}

/// As `never_missed`, for a warm request. The change is that of the control
/// thread: the facts first, then the cut.
fn never_missed_warm(change: fn(&Mesh<Frozen>, &Facts<bool>) -> usize) {
    loom::model(move || {
        let (mesh, facts) = (mesh(), Arc::new(Facts::new(true)));
        let cancels = Arc::new(AtomicUsize::new(0));
        let request = {
            let (mesh, facts, cancels) = (mesh.clone(), facts.clone(), cancels.clone());
            thread::spawn(move || warm_request(&mesh, &facts, &cancels))
        };
        change(&mesh, &facts);
        let opened = request.join().unwrap();
        assert_eq!(cancels.load(SeqCst), usize::from(opened));
        assert_eq!(mesh.open_streams(), 0);
        // The fact stays, so a later request finds it.
        assert!(!warm_request(&mesh, &facts, &cancels));
    });
}

#[test]
fn a_warm_insert_and_a_tombstone() {
    never_missed_warm(|mesh, facts| {
        facts.change(|open| *open = false);
        mesh.cut(Cut::Route { tenant_id: Some("t".into()), route_id: "r".into() }, "test")
    });
}

#[test]
fn a_warm_insert_and_the_end_of_the_lease() {
    never_missed_warm(|mesh, facts| {
        let cut = mesh.expire();
        facts.change(|open| *open = false);
        cut
    });
}

fn policy(edges: &[(&str, u8)]) -> std::sync::Arc<Policy> {
    let zones = edges.iter().map(|(from, bits)| (from.to_string(), HashMap::from([("oz".to_owned(), *bits)]))).collect();
    std::sync::Arc::new(Policy { version: 2, edges: HashMap::from([("t".to_owned(), zones)]) })
}

#[test]
fn a_warm_insert_and_a_policy_without_its_edge() {
    never_missed_warm(|mesh, _| mesh.policy(policy(&[("z", DISCOVER)]), "test"));
}

/// The stream that keeps its edges must live, in each order.
#[test]
fn a_warm_insert_and_a_policy_with_its_edge() {
    loom::model(|| {
        let (mesh, facts) = (mesh(), Arc::new(Facts::new(true)));
        let cancels = Arc::new(AtomicUsize::new(0));
        let request = {
            let (mesh, facts, cancels) = (mesh.clone(), facts.clone(), cancels.clone());
            thread::spawn(move || warm_request(&mesh, &facts, &cancels))
        };
        assert_eq!(mesh.policy(policy(&[("z", DISCOVER | ROUTE)]), "test"), 0);
        assert!(request.join().unwrap());
        assert_eq!((cancels.load(SeqCst), mesh.open_streams()), (0, 1));
    });
}

#[test]
fn insert_and_policy_without_its_edge() {
    never_missed(|mesh| mesh.policy(policy(&[]), "test"));
}
