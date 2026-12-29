//! The published calculation keeps every invariant, and each invariant can fail.

use clinical_calc::error::CalcError;
use clinical_calc::invariants::{prove_all, run_all, Engine};
use clinical_calc::local_anaesthetic::{calculate, Calculation, CalculationInput, LimitStatus};
use clinical_calc::rational::Rational;

#[test]
fn the_published_calculation_keeps_every_invariant() {
    let results = prove_all();
    assert_eq!(results.len(), 8);
    for result in &results {
        println!("{}: {} cases", result.id, result.cases_checked);
        assert!(result.passed, "{result:#?}");
        assert!(result.cases_checked >= 1_000, "{result:#?}");
    }
    assert_eq!(results, prove_all(), "the cases are not deterministic");
}

type Answer = Result<Calculation, CalcError>;

fn edit(input: &CalculationInput, change: impl Fn(&mut Calculation)) -> Answer {
    let mut result = calculate(input)?;
    change(&mut result);
    Ok(result)
}

/// Rounds the volume on the screen up.
fn rounds_up(input: &CalculationInput) -> Answer {
    edit(input, |result| {
        for volume in result.drugs.iter_mut().flat_map(|d| &mut d.volumes) {
            volume.remaining_ml = volume.remaining_ml_exact.ceil_hundredths().unwrap();
        }
    })
}

/// Repeats the fault of the old page: levobupivacaine goes below zero.
fn negative_levobupivacaine(input: &CalculationInput) -> Answer {
    edit(input, |result| {
        let left = Rational::ONE.sub(result.used_fraction).unwrap();
        for volume in &mut result.drugs[2].volumes[2..] {
            volume.remaining_ml_exact = volume.max_ml_exact.mul(left).unwrap();
            volume.remaining_ml = volume.remaining_ml_exact.floor_hundredths().unwrap();
        }
    })
}

/// Counts only the dose with the largest share, and does not add across drugs.
fn does_not_add_doses(input: &CalculationInput) -> Answer {
    edit(input, |result| {
        let shares = result.prior_doses.iter().map(|dose| dose.fraction);
        result.used_fraction = shares.max().unwrap_or(Rational::ZERO);
    })
}

/// Gives a different answer when the first dose has a smaller share than the last.
fn depends_on_order(input: &CalculationInput) -> Answer {
    edit(input, |result| {
        if let [first, .., last] = &result.prior_doses[..] {
            if first.fraction < last.fraction {
                result.used_fraction = result.used_fraction.sub(first.fraction).unwrap();
            }
        }
    })
}

/// Uses the old 4.5 mg/kg limit for lidocaine.
fn wrong_lidocaine_limit(input: &CalculationInput) -> Answer {
    edit(input, |result| {
        for volume in &mut result.drugs[0].volumes {
            let factor = Rational::new(3, 2).unwrap();
            volume.max_ml_exact = volume.max_ml_exact.mul(factor).unwrap();
            volume.remaining_ml_exact = volume.remaining_ml_exact.mul(factor).unwrap();
            volume.remaining_ml = volume.remaining_ml_exact.floor_hundredths().unwrap();
        }
    })
}

/// Says that exactly 100% is still below the maximum.
fn reached_only_above_the_maximum(input: &CalculationInput) -> Answer {
    edit(input, |result| {
        result.max_dose_reached = result.used_fraction > Rational::ONE;
    })
}

/// Says that exactly 100% is already above the maximum.
fn exceeded_at_the_maximum(input: &CalculationInput) -> Answer {
    edit(input, |result| {
        result.max_dose_exceeded = result.used_fraction >= Rational::ONE;
    })
}

/// Gives exactly 100% the status of a larger dose.
fn no_status_at_the_maximum(input: &CalculationInput) -> Answer {
    edit(input, |result| {
        if result.limit_status == LimitStatus::AtLimit {
            result.limit_status = LimitStatus::Exceeded;
        }
    })
}

/// Treats a weight outside the limits as the nearest limit.
fn clamps_the_weight(input: &CalculationInput) -> Answer {
    let mut input = input.clone();
    let (low, high) = (Rational::from_int(5), Rational::from_int(120));
    input.weight_kg = input.weight_kg.max(low).min(high);
    calculate(&input)
}

/// Refuses the two limits themselves.
fn excludes_the_limits(input: &CalculationInput) -> Answer {
    let mut input = input.clone();
    if input.weight_kg == Rational::from_int(120) {
        input.weight_kg = Rational::from_int(121);
    }
    calculate(&input)
}

/// Ignores doses below 0.001 ml.
fn ignores_small_doses(input: &CalculationInput) -> Answer {
    let mut input = input.clone();
    let small = Rational::new(1, 1000).unwrap();
    input.prior_doses.retain(|dose| dose.volume_ml >= small);
    calculate(&input)
}

/// Rounds each share to nine decimal places before it adds them.
fn rounds_the_shares(input: &CalculationInput) -> Answer {
    edit(input, |result| {
        let places = 1_000_000_000;
        let rounded = result.prior_doses.iter().map(|dose| {
            let share = dose.fraction;
            Rational::new(share.numerator() * places / share.denominator(), places).unwrap()
        });
        result.used_fraction = Rational::sum(rounded).unwrap();
        result.limit_status = LimitStatus::of(result.used_fraction);
        result.max_dose_reached = result.used_fraction >= Rational::ONE;
        result.max_dose_exceeded = result.used_fraction > Rational::ONE;
    })
}

#[test]
fn every_invariant_finds_its_fault() {
    let faults: [(&str, Engine, &str); 12] = [
        ("rounds_up", rounds_up, "conservative_floor_safety"),
        (
            "negative_levobupivacaine",
            negative_levobupivacaine,
            "non_negativity",
        ),
        ("does_not_add_doses", does_not_add_doses, "dose_removal"),
        ("depends_on_order", depends_on_order, "commutativity"),
        (
            "wrong_lidocaine_limit",
            wrong_lidocaine_limit,
            "exact_conservation",
        ),
        (
            "reached_only_above_the_maximum",
            reached_only_above_the_maximum,
            "non_negativity",
        ),
        (
            "exceeded_at_the_maximum",
            exceeded_at_the_maximum,
            "non_negativity",
        ),
        (
            "no_status_at_the_maximum",
            no_status_at_the_maximum,
            "non_negativity",
        ),
        ("clamps_the_weight", clamps_the_weight, "weight_domain"),
        ("excludes_the_limits", excludes_the_limits, "weight_domain"),
        ("ignores_small_doses", ignores_small_doses, "monotonicity"),
        (
            "rounds_the_shares",
            rounds_the_shares,
            "zero_float_exactness",
        ),
    ];
    for (name, engine, invariant) in faults {
        let results = run_all(engine);
        let result = results.iter().find(|r| r.id == invariant).unwrap();
        assert!(!result.passed, "{invariant} accepts {name}");
        assert!(result.counterexample.is_some(), "{name}");
    }
}
