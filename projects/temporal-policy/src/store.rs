//! One writer per volume. A successful Check is durable before the response.
use crate::{
    clock::SECOND,
    policy::{Attributes, Bundle, Record, Verdict},
    Result,
};
use serde::{Deserialize, Serialize};
use std::{
    collections::HashMap,
    fs::{self, File, OpenOptions},
    io::{BufWriter, ErrorKind, Write},
    os::unix::fs::OpenOptionsExt,
    path::{Path, PathBuf},
};

#[derive(Clone, Copy)]
pub struct Limits {
    pub seconds: i64,
    pub per_principal: usize,
    pub total: usize,
    pub bytes: usize,
}

#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
struct Snapshot {
    seconds: i64,
    watermark: i64,
    events: Vec<Record>,
}

pub struct Store {
    pub bundle: Bundle,
    dir: PathBuf,
    _lock: File,
    limits: Limits,
    snapshot: Snapshot,
    failed: bool,
}

impl Store {
    pub fn open(dir: &Path, bundle: Bundle, limits: Limits, now: i64) -> Result<Self> {
        if limits.seconds <= 0
            || limits.seconds.checked_mul(SECOND).is_none()
            || limits.per_principal == 0
            || limits.total == 0
            || limits.bytes == 0
        {
            return Err("invalid history bounds".into());
        }
        let max_file = limits
            .bytes
            .checked_add(1)
            .and_then(|n| n.checked_mul(limits.total))
            .and_then(|n| n.checked_add(256))
            .ok_or("snapshot bound overflow")?;
        fs::create_dir_all(dir)?;
        let lock_path = dir.join("writer.lock");
        let (lock, first) = match File::create_new(&lock_path) {
            Ok(file) => (file, true),
            Err(e) if e.kind() == ErrorKind::AlreadyExists => (File::open(lock_path)?, false),
            Err(e) => return Err(e.into()),
        };
        lock.try_lock()?;
        let path = dir.join("history.json");
        let snapshot: Snapshot = match fs::metadata(&path) {
            Err(e) if first && e.kind() == ErrorKind::NotFound => Snapshot {
                seconds: limits.seconds,
                watermark: 0,
                events: vec![],
            },
            Ok(meta) if meta.is_file() && meta.len() <= max_file as u64 => {
                serde_json::from_slice(&fs::read(path)?)?
            }
            _ => return Err("missing, unreadable or oversized snapshot".into()),
        };
        // An older writer may already have discarded part of a longer window.
        if snapshot.seconds < limits.seconds || snapshot.watermark < 0 || snapshot.watermark > now {
            return Err("incomplete history or clock rollback".into());
        }
        if snapshot.events.len() > limits.total {
            return Err("snapshot exceeds total count".into());
        }
        let mut previous = 0;
        let mut counts = HashMap::new();
        for record in &snapshot.events {
            if record.at <= previous
                || record.at > snapshot.watermark
                || serde_json::to_vec(record)?.len() > limits.bytes
            {
                return Err("invalid persisted event".into());
            }
            previous = record.at;
            bundle.event(record)?;
            let count = counts.entry(&record.principal).or_insert(0);
            *count += 1;
            if *count > limits.per_principal {
                return Err("snapshot exceeds count limit".into());
            }
        }
        let mut store = Self {
            bundle,
            dir: dir.to_owned(),
            _lock: lock,
            limits,
            snapshot,
            failed: false,
        };
        store.snapshot.seconds = limits.seconds;
        store.prune(now)?;
        store.save(now)?;
        Ok(store)
    }

    // Dogwood intervals include both endpoints.
    fn prune(&mut self, now: i64) -> Result<bool> {
        if self.failed || now < self.snapshot.watermark {
            return Err("store unavailable or clock rollback".into());
        }
        let cutoff = now - self.limits.seconds * SECOND;
        let expired = self.snapshot.events.partition_point(|r| r.at < cutoff);
        self.snapshot.events.drain(..expired);
        Ok(expired != 0)
    }

    pub fn expire(&mut self, now: i64) -> Result<()> {
        if self.prune(now)? {
            self.save(now)?;
        }
        Ok(())
    }

    pub fn check(&mut self, attrs: Attributes, now: i64) -> Result<Verdict> {
        self.expire(now)?;
        let record = self.bundle.record(attrs, now)?;
        let history = &self.snapshot.events;
        if history.last().is_some_and(|r| r.at >= now) {
            return Err("non-increasing timestamp".into());
        }
        // Never evict an unexpired event to admit a new one.
        if history.len() >= self.limits.total
            || history
                .iter()
                .filter(|r| r.principal == record.principal)
                .count()
                >= self.limits.per_principal
            || serde_json::to_vec(&record)?.len() > self.limits.bytes
        {
            return Err("history limit".into());
        }
        let verdict = self.bundle.evaluate(&record, history)?;
        if verdict.allow {
            self.snapshot.events.push(record);
            self.save(now)?;
        }
        Ok(verdict)
    }

    fn save(&mut self, now: i64) -> Result<()> {
        // A failed sync after rename has an uncertain outcome. Stop serving
        // allows until restart, even if a later write would succeed.
        self.failed = true;
        self.snapshot.watermark = now;
        let tmp = self.dir.join("history.tmp");
        let file = OpenOptions::new()
            .write(true)
            .create(true)
            .truncate(true)
            .mode(0o600)
            .open(&tmp)?;
        let mut writer = BufWriter::new(file);
        serde_json::to_writer(&mut writer, &self.snapshot)?;
        writer.flush()?;
        writer.get_ref().sync_all()?;
        fs::rename(tmp, self.dir.join("history.json"))?;
        File::open(&self.dir)?.sync_all()?;
        self.failed = false;
        Ok(())
    }
}
