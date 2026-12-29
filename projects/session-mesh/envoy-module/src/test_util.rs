use crate::state::{Clock, Identity, Mesh};
use std::sync::atomic::{AtomicU64, Ordering::SeqCst};

/// Both clocks move only when a test moves them.
#[derive(Default)]
pub struct TestClock {
    pub monotonic: AtomicU64,
    pub wall: AtomicU64,
}

impl Clock for TestClock {
    fn monotonic_ms(&self) -> u64 {
        self.monotonic.load(SeqCst)
    }

    fn wall_ms(&self) -> u64 {
        self.wall.load(SeqCst)
    }
}

pub fn mesh_at(wall: u64) -> &'static Mesh<TestClock> {
    Box::leak(Box::new(Mesh::with_clock(TestClock { monotonic: 0.into(), wall: wall.into() })))
}

pub fn identity(tenant: &str, route: &str, actor: &str, handle: &str, expires_at_ms: u64) -> Identity {
    Identity {
        tenant_id: tenant.into(),
        route_id: route.into(),
        route_epoch: 1,
        owner_actor_uid: "owner".into(),
        owner_zone: Some("oz".into()),
        activation_id: Some("activation".into()),
        runtime_ref: None,
        actor_id: format!("id-{actor}"),
        actor_uid: actor.into(),
        zone: "zone".into(),
        expires_at_ms,
        charge_handle: handle.into(),
    }
}
