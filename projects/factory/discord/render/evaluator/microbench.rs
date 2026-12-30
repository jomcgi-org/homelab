//! Measure the Rust part of the renderer, before any external command.
//! The gate checks the SHA-256 of the length-prefixed outputs from verify.

use serde_json::Value;
use std::alloc::{GlobalAlloc, Layout, System};
use std::hint::black_box;
use std::io::{self, Write};
use std::sync::atomic::{AtomicU64, Ordering::Relaxed};
use std::time::Instant;

struct Counting;

static ALLOCATIONS: AtomicU64 = AtomicU64::new(0);
static ALLOCATED: AtomicU64 = AtomicU64::new(0);

fn allocated(size: usize) {
    ALLOCATIONS.fetch_add(1, Relaxed);
    ALLOCATED.fetch_add(size as u64, Relaxed);
}

// Safety: each call goes to `System` without a change.
unsafe impl GlobalAlloc for Counting {
    unsafe fn alloc(&self, layout: Layout) -> *mut u8 {
        allocated(layout.size());
        System.alloc(layout)
    }

    unsafe fn alloc_zeroed(&self, layout: Layout) -> *mut u8 {
        allocated(layout.size());
        System.alloc_zeroed(layout)
    }

    /// A growth can copy the bytes, so it counts as an allocation.
    unsafe fn realloc(&self, old: *mut u8, layout: Layout, size: usize) -> *mut u8 {
        allocated(size);
        System.realloc(old, layout, size)
    }

    unsafe fn dealloc(&self, old: *mut u8, layout: Layout) {
        System.dealloc(old, layout)
    }
}

#[global_allocator]
static ALLOCATOR: Counting = Counting;

static SEED: AtomicU64 = AtomicU64::new(0x9e37_79b9_7f4a_7c15);

// Use repeatable keys for the HashSets of chart.rs in this process only.
// Otherwise different probe sequences change the instruction count.
#[no_mangle]
unsafe extern "C" fn getrandom(bytes: *mut u8, size: usize, _flags: u32) -> isize {
    for at in 0..size {
        let mut seed = SEED.load(Relaxed);
        seed ^= seed << 13;
        seed ^= seed >> 7;
        seed ^= seed << 17;
        SEED.store(seed, Relaxed);
        *bytes.add(at) = (seed >> 32) as u8;
    }
    size as isize
}

/// `CACHEGRIND_START_INSTRUMENTATION` and `CACHEGRIND_STOP_INSTRUMENTATION` of
/// cachegrind.h. Without Valgrind, these instructions do nothing.
fn cachegrind(on: bool) {
    let request = [0x4347_0000 + u64::from(!on), 0, 0, 0, 0, 0];
    // Safety: the rotations add up to 128 bits, and the exchange has one operand.
    unsafe {
        std::arch::asm!(
            "rol rdi, 3",
            "rol rdi, 13",
            "rol rdi, 61",
            "rol rdi, 51",
            "xchg rbx, rbx",
            in("rax") request.as_ptr(),
            inout("rdx") 0u64 => _,
        );
    }
}

macro_rules! golden {
    ($name:literal) => {
        include_bytes!(concat!(env!("RENDER_ROOT"), "/goldens/", $name))
    };
}

const CHART: &str = "/vega-lite";
const TABLE: &str = "/table";

const CASES: &[(&str, &[u8])] = &[
    (CHART, golden!("bar.json")),
    (CHART, golden!("five-series.json")),
    (CHART, golden!("legend-title.json")),
    (CHART, golden!("long-names.json")),
    (CHART, golden!("long-rows.json")),
    (CHART, golden!("made-names.json")),
    (CHART, golden!("titled-bar.json")),
    (CHART, golden!("wide-bar.json")),
    (CHART, br#"{
        "data":{"values":[{"job":"build","n":12},{"job":"review","n":8}]},
        "encoding":{"y":{"field":"job","type":"nominal"},
                    "x":{"field":"n","type":"quantitative"}},
        "layer":[{"mark":"bar"},{"mark":"text","encoding":{"text":{"field":"n"}}}]
    }"#),
    (CHART, br#"{
        "data":{"values":[{"n":4},{"n":7}]},
        "hconcat":[{"width":130,"mark":"bar","encoding":{"x":{"field":"n","type":"quantitative"}}},
                   {"width":200,"mark":"point","encoding":{"y":{"field":"n","type":"quantitative"}}}]
    }"#),
    (CHART, br#"{"mark":"point","data":{"values":[]},"config":{"axis":null}}"#),
    (TABLE, golden!("capabilities.table.json")),
    (TABLE, golden!("dates.table.json")),
    (TABLE, golden!("long-column.table.json")),
    (TABLE, golden!("six-columns.table.json")),
    (TABLE, golden!("symbols.table.json")),
    (TABLE, br#"{"columns":["A & B","<tag>"],"rows":[["\"quotes\"","it's > 5\n"],["","<>&"]]}"#),
    (TABLE, br#"{"columns":["No results"],"rows":[]}"#),
];

// Build unique request bodies before measurement starts so a whole-result cache
// in chart.rs or table.rs misses across warmup and measured rounds, while
// static theme reuse still counts as a win.
fn vary_body(route: &str, body: &[u8], round: usize) -> Vec<u8> {
    let mut doc: Value = serde_json::from_slice(body).expect("valid corpus JSON");
    let tag = format!("r{round:04}");
    match route {
        CHART => {
            if let Some(obj) = doc.as_object_mut() {
                match obj.get_mut("title") {
                    Some(Value::String(text)) => {
                        text.push(' ');
                        text.push_str(&tag);
                    }
                    Some(Value::Object(title)) => {
                        if let Some(Value::String(text)) = title.get_mut("text") {
                            text.push(' ');
                            text.push_str(&tag);
                        } else {
                            title.insert("subtitle".into(), Value::String(tag.clone()));
                        }
                    }
                    _ => {
                        obj.insert("title".into(), Value::String(tag.clone()));
                    }
                }
                obj.insert("description".into(), Value::String(tag));
            }
        }
        TABLE => {
            if let Some(cols) = doc.get_mut("columns").and_then(Value::as_array_mut) {
                if let Some(Value::String(last)) = cols.last_mut() {
                    last.push(' ');
                    last.push_str(&tag);
                }
            }
            if let Some(first_row) = doc
                .get_mut("rows")
                .and_then(Value::as_array_mut)
                .and_then(|rows| rows.first_mut())
                .and_then(Value::as_array_mut)
            {
                if let Some(Value::String(first_cell)) = first_row.first_mut() {
                    first_cell.push(' ');
                    first_cell.push_str(&tag);
                }
            }
        }
        _ => unreachable!("unknown route"),
    }
    serde_json::to_vec(&doc).expect("serialize varied JSON")
}

fn build_rounds(start_round: usize, rounds: usize) -> Vec<(&'static str, Vec<u8>)> {
    let mut out = Vec::with_capacity(rounds * CASES.len());
    for round in start_round..start_round + rounds {
        for &(route, body) in CASES {
            out.push((route, vary_body(route, body, round)));
        }
    }
    out
}

fn run(inputs: &[(&str, Vec<u8>)]) {
    for (route, body) in inputs {
        black_box(renderer::prepare(black_box(route), black_box(body)));
    }
}

fn verify() {
    let mut out = io::stdout().lock();
    for &(route, body) in CASES {
        let bytes = renderer::prepare(route, body);
        out.write_all(&(bytes.len() as u64).to_le_bytes()).unwrap();
        out.write_all(&bytes).unwrap();
    }
    // Check that varied rounds produce distinct outputs.
    for &(route, body) in CASES {
        let a = renderer::prepare(route, &vary_body(route, body, 0));
        let b = renderer::prepare(route, &vary_body(route, body, 1));
        assert_ne!(a, b, "varied inputs must produce distinct outputs");
    }
}

fn count() {
    const WARMUP: usize = 2;
    const ROUNDS: usize = 32;
    let warmup = build_rounds(0, WARMUP);
    let measured = build_rounds(WARMUP, ROUNDS);
    run(&warmup);
    cachegrind(true);
    run(&measured);
    cachegrind(false);
    println!("count: {}", measured.len());
}

fn time() {
    const ROUNDS: usize = 8;
    const BATCHES: usize = 101;
    let requests = (ROUNDS * CASES.len()) as f64;
    let warmup = build_rounds(0, ROUNDS);
    let measured: Vec<_> = (0..BATCHES)
        .map(|i| build_rounds((i + 1) * ROUNDS, ROUNDS))
        .collect();
    let mut batches = [0.0; BATCHES];
    run(&warmup);
    let counters = || [&ALLOCATIONS, &ALLOCATED].map(|c| c.load(Relaxed));
    let before = counters();
    for (batch, inputs) in batches.iter_mut().zip(&measured) {
        let start = Instant::now();
        run(inputs);
        *batch = start.elapsed().as_nanos() as f64 / requests;
    }
    let after = counters();
    batches.sort_by(f64::total_cmp);
    let mean = |i: usize| (after[i] - before[i]) as f64 / (BATCHES as f64 * requests);
    println!("microbench: METRIC render_ns={:.1}", batches[BATCHES / 2]);
    println!("microbench: METRIC render_allocs={:.4}", mean(0));
    println!("microbench: METRIC render_alloc_bytes={:.2}", mean(1));
}

fn main() {
    match std::env::args().nth(1).as_deref() {
        Some("--mode=verify") => verify(),
        Some("--mode=count") => count(),
        Some("--mode=time") => time(),
        _ => std::process::exit(64),
    }
}
