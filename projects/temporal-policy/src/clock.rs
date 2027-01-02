//! Dogwood compares integer timestamps with windows in seconds. Use microseconds
//! on both sides so that bursts have distinct instants without advancing time.
use dogwood_language::{
    cedar::Schema,
    temporal_ast::{AggExprKind, Condition, ConditionKind, Term, TimeUnit, WithinSpec},
    Error, Event, EventSignature, InMemoryTemporalEngine, TemporalBindings, TemporalEngine,
    TemporalField,
};
use std::time::{SystemTime, UNIX_EPOCH};

pub const SECOND: i64 = 1_000_000;

pub fn now() -> crate::Result<i64> {
    Ok(SystemTime::now()
        .duration_since(UNIX_EPOCH)?
        .as_micros()
        .try_into()?)
}

#[derive(Default)]
pub struct Timeline(InMemoryTemporalEngine);

impl TemporalEngine for Timeline {
    fn prepare(
        &mut self,
        fields: &[TemporalField],
        schema: &Schema,
        events: &[EventSignature],
    ) -> Result<(), Error> {
        let mut scaled = fields.to_vec();
        for field in &mut scaled {
            scale(&mut field.condition.condition).ok_or_else(|| Error::Leaf {
                id: field.id.clone(),
                message: "unsupported temporal window".into(),
            })?;
        }
        self.0.prepare(&scaled, schema, events)
    }

    fn observe(&mut self, event: &Event) {
        self.0.observe(event);
    }

    fn evaluate(&mut self) -> Result<TemporalBindings, String> {
        self.0.evaluate()
    }
}

// Work on validated, macro-expanded conditions. Aggregations can contain
// further temporal operators. Never rewrite policy text or numeric literals.
fn scale(condition: &mut Condition) -> Option<()> {
    use ConditionKind::*;
    match &mut condition.kind {
        And { left, right } | Or { left, right } => {
            scale(left)?;
            scale(right)
        }
        Not { inner } | Exists { body: inner, .. } => scale(inner),
        Formerly { within, body } | Previous { within, body } => {
            scale_window(within)?;
            scale(body)
        }
        Since {
            within,
            left,
            right,
        } => {
            scale_window(within)?;
            scale(left)?;
            scale(right)
        }
        Comparison { left, right, .. } => {
            scale_term(left)?;
            scale_term(right)
        }
        Predicate(_) | Tp { .. } => Some(()),
        Call(_) | SigilRef { .. } | Refine { .. } => None,
    }
}

fn scale_window(window: &mut WithinSpec) -> Option<()> {
    let WithinSpec::Concrete(interval) = window else {
        return None;
    };
    interval.amount = interval.checked_seconds()?.checked_mul(SECOND)?;
    interval.unit = TimeUnit::Seconds;
    Some(())
}

fn scale_term(term: &mut Term) -> Option<()> {
    match term {
        Term::Agg(agg) => match &mut agg.kind {
            AggExprKind::Sum { body, .. } | AggExprKind::Count { body, .. } => scale(body),
            AggExprKind::Call(_) => None,
        },
        Term::Arith { left, right, .. } => {
            scale_term(left)?;
            scale_term(right)
        }
        _ => Some(()),
    }
}
