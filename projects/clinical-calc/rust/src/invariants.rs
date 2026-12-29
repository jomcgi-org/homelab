//! The safety rules of the calculator, checked over thousands of cases.
//!
//! Each check runs on a fixed grid, on boundary values and on pseudo-random cases
//! from a fixed seed, so every build checks the same cases. This is exhaustive
//! testing over a finite set. It is not a mathematical proof for every input, and
//! the bundle says so.
//!
//! [`run_all`] takes the calculation as a function. The tests give it a broken
//! calculation, to show that each check can fail.

use crate::error::{CalcError, ErrorCode};
use crate::json::Value;
use crate::local_anaesthetic::{
    calculate, find_drug, Calculation, CalculationInput, Drug, LimitStatus, PriorDose,
    StrengthVolume, FORMULARY, MAX_PRIOR_DOSES, WEIGHT_MESSAGE,
};
use crate::rational::{Rational, RationalError};

/// The calculation under test. The published one is [`calculate`].
pub type Engine = fn(&CalculationInput) -> Result<Calculation, CalcError>;

/// How the cases are chosen, in plain English.
pub const METHOD: &str = "Every build checks the same cases: a grid of weights and doses, values \
                          on and beside each limit, and pseudo-random dose histories from a fixed \
                          seed. A history has up to 100 doses, and a weight or a volume has up to \
                          six decimal places. All arithmetic is exact. This is systematic testing \
                          over the listed number of cases, and not a mathematical proof for every \
                          input.";

/// The result of one invariant.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct InvariantProofResult {
    /// The permanent id.
    pub id: &'static str,
    /// The short name.
    pub name: &'static str,
    /// The rule in the words of a clinician.
    pub plain_english_claim: &'static str,
    /// The rule as a formula.
    pub mathematical_statement: &'static str,
    /// The number of checked cases.
    pub cases_checked: usize,
    /// True if the rule was true in every case.
    pub passed: bool,
    /// The first case that breaks the rule.
    pub counterexample: Option<String>,
}

impl InvariantProofResult {
    /// Returns the result as a JSON object with one key for each field.
    pub fn to_json(&self) -> Value {
        Value::object([
            ("id", Value::string(self.id)),
            ("name", Value::string(self.name)),
            (
                "plain_english_claim",
                Value::string(self.plain_english_claim),
            ),
            (
                "mathematical_statement",
                Value::string(self.mathematical_statement),
            ),
            ("cases_checked", Value::count(self.cases_checked)),
            ("passed", Value::Bool(self.passed)),
            (
                "counterexample",
                self.counterexample
                    .as_ref()
                    .map_or(Value::Null, Value::string),
            ),
        ])
    }
}

/// The reason that a check stopped: the first case that breaks the rule.
struct Broken(String);

impl From<CalcError> for Broken {
    fn from(error: CalcError) -> Self {
        Broken(format!("the calculator refused a valid case: {error}"))
    }
}

impl From<RationalError> for Broken {
    fn from(error: RationalError) -> Self {
        Broken(format!("the check could not run exactly: {error:?}"))
    }
}

type Check = fn(Engine, &[CalculationInput], &mut usize) -> Result<(), Broken>;

/// Counts one case, and stops the check if the rule is false.
fn require(
    cases: &mut usize,
    holds: bool,
    describe: impl FnOnce() -> String,
) -> Result<(), Broken> {
    *cases += 1;
    match holds {
        true => Ok(()),
        false => Err(Broken(describe())),
    }
}

/// Runs every invariant against `engine`.
pub fn run_all(engine: Engine) -> Vec<InvariantProofResult> {
    let histories = histories();
    CHECKS
        .iter()
        .map(|(id, name, claim, statement, check)| {
            let mut cases_checked = 0;
            let outcome = check(engine, &histories, &mut cases_checked);
            InvariantProofResult {
                id,
                name,
                plain_english_claim: claim,
                mathematical_statement: statement,
                cases_checked,
                passed: outcome.is_ok() && cases_checked > 0,
                counterexample: outcome.err().map(|Broken(case)| case),
            }
        })
        .collect()
}

/// Runs every invariant against the published calculation.
pub fn prove_all() -> Vec<InvariantProofResult> {
    run_all(calculate)
}

type CheckRow = (
    &'static str,
    &'static str,
    &'static str,
    &'static str,
    Check,
);

const CHECKS: [CheckRow; 8] = [
    (
        "conservative_floor_safety",
        "Rounding never passes the maximum",
        "If a clinician gives exactly the remaining volume on the screen, the total never passes \
         100% of the maximum dose. The volume on the screen is at most 0.01 ml below the exact one.",
        "∀ w, D, d, c: used(D ∪ {(d, c, ⌊remaining_ml⌋₀.₀₁)}) ≤ 1  ∧  0 ≤ remaining_ml − ⌊remaining_ml⌋₀.₀₁ < 0.01",
        conservative_floor_safety,
    ),
    (
        "exact_conservation",
        "Every drug keeps the same share",
        "When part of the maximum dose is used, the same share is left for every drug at every \
         strength, and the milligrams agree with the maximum mg/kg of that drug.",
        "used(D) < 1 ⇒ ∀ d, c: remaining_ml(d, c) / max_ml(d, c) = 1 − used(D)  ∧  max_ml(d, c) · 10c = w · max_mg_per_kg(d)",
        exact_conservation,
    ),
    (
        "commutativity",
        "The order of doses does not matter",
        "The same doses in any order give exactly the same answer.",
        "∀ permutation π: result(w, π(D)) = result(w, D)",
        commutativity,
    ),
    (
        "monotonicity",
        "More weight allows more, more drug leaves less",
        "A heavier patient always has a larger maximum volume. Each further dose always uses more \
         of the maximum, and never leaves a larger volume of any drug.",
        "w₁ < w₂ ⇒ max_ml(w₁) < max_ml(w₂)  ∧  v > 0 ⇒ used(D ∪ {v}) > used(D) ∧ remaining_ml(D ∪ {v}) ≤ remaining_ml(D)",
        monotonicity,
    ),
    (
        "non_negativity",
        "No negative volume, and zero at the maximum",
        "No volume is ever below zero. The calculator tells exactly 100% of the maximum dose from \
         more than 100%, and from both on it shows 0.00 ml for every drug at every strength.",
        "∀ d, c: remaining_ml(d, c) ≥ 0  ∧  (used(D) ≥ 1 ⇔ max_dose_reached)  ∧  (used(D) > 1 ⇔ max_dose_exceeded)  ∧  (used(D) ≥ 1 ⇒ remaining_ml(d, c) = 0.00)",
        non_negativity,
    ),
    (
        "dose_removal",
        "A removed dose leaves no trace",
        "If a dose is added by mistake and then removed, the answer is exactly the answer from \
         before the mistake.",
        "result(w, (D ∪ {x}) ∖ {x}) = result(w, D)  ∧  used(D ∪ {x}) − fraction(x) = used(D)",
        dose_removal,
    ),
    (
        "weight_domain",
        "Only weights from 5 to 120 kg",
        "The calculator accepts 5 kg, 120 kg and the weights between them. It refuses every other \
         weight and all text that is not a number.",
        "result(w, D) is defined ⇔ 5 ≤ w ≤ 120",
        weight_domain,
    ),
    (
        "zero_float_exactness",
        "No rounding error in the arithmetic",
        "Three doses of one third are exactly the maximum dose, and 0.1% plus 0.2% is exactly \
         0.3%. A computer that uses ordinary decimal approximations gets some of these wrong.",
        "n · (1/n) = 1  ∧  0.1 + 0.2 = 0.3  ∧  parse(print(k / 1000)) = k / 1000",
        zero_float_exactness,
    ),
];

// ---------------------------------------------------------------- the cases

/// SplitMix64, a small generator with a fixed sequence for each seed.
struct SplitMix64(u64);

impl SplitMix64 {
    fn next(&mut self) -> u64 {
        self.0 = self.0.wrapping_add(0x9E37_79B9_7F4A_7C15);
        let mut z = self.0;
        z = (z ^ (z >> 30)).wrapping_mul(0xBF58_476D_1CE4_E5B9);
        z = (z ^ (z >> 27)).wrapping_mul(0x94D0_49BB_1331_11EB);
        z ^ (z >> 31)
    }

    /// Returns a whole number from `low` to `high`, both included.
    fn between(&mut self, low: i128, high: i128) -> i128 {
        low + i128::from(self.next()) % (high - low + 1)
    }
}

const SEED: u64 = 0x416E_6E61_2031_3230;
const MICRO: i128 = 1_000_000;

/// The number of histories of each length from 10 doses up.
const LONG_HISTORIES: usize = 24;

/// The largest volume that a request can hold: 999999999.999999 ml, in millionths.
const MAX_VOLUME_MICRO: i128 = 1_000_000_000 * MICRO - 1;

fn ratio(num: i128, den: i128) -> Rational {
    Rational::new(num, den).expect("a constant ratio of a test case is valid")
}

/// Every drug at every strength.
fn agents() -> impl Iterator<Item = (&'static Drug, Rational)> {
    FORMULARY.iter().flat_map(|drug| {
        let strengths = drug.concentrations_percent.iter();
        strengths.map(move |percent| (drug, *percent))
    })
}

/// A weight every 2.5 kg, and weights beside the limits or with awkward decimals.
fn weights() -> Vec<Rational> {
    let mut weights: Vec<Rational> = (2..=48).map(|step| ratio(step * 5, 2)).collect();
    weights.extend(
        [
            5_000_001,
            7_000_000,
            11_300_000,
            12_700_000,
            33_333_333,
            70_550_000,
            97_000_000,
            119_999_999,
        ]
        .map(|micro| ratio(micro, MICRO)),
    );
    weights.sort();
    weights
}

/// Creates a dose that is `share` of the maximum for the weight.
fn dose_of_share(
    weight: Rational,
    (drug, concentration_percent): (&'static Drug, Rational),
    share: Rational,
) -> Result<PriorDose, RationalError> {
    Ok(PriorDose {
        drug,
        concentration_percent,
        volume_ml: drug.max_ml(weight, concentration_percent)?.mul(share)?,
    })
}

/// Creates a dose of about `share` of the maximum, cut to `1 / places` ml.
fn measured_dose(
    weight: Rational,
    agent: (&'static Drug, Rational),
    share: Rational,
    places: i128,
) -> PriorDose {
    let exact = dose_of_share(weight, agent, share).expect("a random case fits in 128 bits");
    let steps = exact.volume_ml.numerator() * places / exact.volume_ml.denominator();
    PriorDose {
        volume_ml: ratio(steps.max(1), places),
        ..exact
    }
}

/// The dose histories that most checks use.
fn histories() -> Vec<CalculationInput> {
    let mut histories = Vec::new();
    let shares = [
        ratio(1, 3),
        ratio(MICRO - 1, MICRO),
        Rational::ONE,
        ratio(MICRO + 1, MICRO),
        ratio(5, 2),
    ];
    for weight_kg in weights() {
        histories.push(CalculationInput {
            weight_kg,
            prior_doses: Vec::new(),
        });
        for agent in agents() {
            for share in shares {
                let dose =
                    dose_of_share(weight_kg, agent, share).expect("a grid case fits in 128 bits");
                histories.push(CalculationInput {
                    weight_kg,
                    prior_doses: vec![dose],
                });
            }
        }
    }

    let agents: Vec<_> = agents().collect();
    let mut random = SplitMix64(SEED);
    for _ in 0..2_000 {
        // A clinician types a weight with up to three decimal places.
        let weight_kg = ratio(random.between(5_000, 120_000), 1_000);
        let count = random.between(1, 6);
        let mut prior_doses = Vec::new();
        for _ in 0..count {
            let agent = agents[random.between(0, 8) as usize];
            // On average the doses together use about 70% of the maximum.
            let share = ratio(random.between(1, 1_400), 1_000 * count);
            let places = [1, 10, 100, 1_000][random.between(0, 3) as usize];
            prior_doses.push(measured_dose(weight_kg, agent, share, places));
        }
        histories.push(CalculationInput {
            weight_kg,
            prior_doses,
        });
    }
    histories.extend(extreme_volumes(&agents));
    histories.extend(precise_histories(&agents, &mut random));
    histories
}

/// The smallest and the largest volumes that a request can hold, alone and together.
fn extreme_volumes(agents: &[(&'static Drug, Rational)]) -> Vec<CalculationInput> {
    let mut histories = Vec::new();
    for weight_micro in [5 * MICRO, 5 * MICRO + 1, 120 * MICRO - 1, 120 * MICRO] {
        for (index, first) in agents.iter().enumerate() {
            let second = &agents[(index + 1) % agents.len()];
            let dose = |agent: &(&'static Drug, Rational), micro| PriorDose {
                drug: agent.0,
                concentration_percent: agent.1,
                volume_ml: ratio(micro, MICRO),
            };
            for prior_doses in [
                vec![dose(first, 1)],
                vec![dose(first, MAX_VOLUME_MICRO)],
                vec![dose(first, 1), dose(second, MAX_VOLUME_MICRO)],
            ] {
                histories.push(CalculationInput {
                    weight_kg: ratio(weight_micro, MICRO),
                    prior_doses,
                });
            }
        }
    }
    histories
}

/// Histories of up to [`MAX_PRIOR_DOSES`] doses, with six decimal places everywhere.
fn precise_histories(
    agents: &[(&'static Drug, Rational)],
    random: &mut SplitMix64,
) -> Vec<CalculationInput> {
    let short = (0..500).map(|index| index % 6 + 1);
    // The long ones are slow. A check that adds a dose takes 99 doses to 100.
    let long = [10, 25, 50, MAX_PRIOR_DOSES - 1, MAX_PRIOR_DOSES];
    let long = long.into_iter().flat_map(|count| [count; LONG_HISTORIES]);
    let mut histories = Vec::new();
    for (round, count) in short.chain(long).enumerate() {
        let weight_kg = ratio(random.between(5 * MICRO, 120 * MICRO), MICRO);
        let prior_doses = (0..count)
            .map(|index| {
                // A long history has every drug at every strength.
                let agent = agents[(round + index) % agents.len()];
                // One history in eight has volumes of any size up to the digit limit.
                if round % 8 == 7 {
                    return PriorDose {
                        drug: agent.0,
                        concentration_percent: agent.1,
                        volume_ml: ratio(random.between(1, MAX_VOLUME_MICRO), MICRO),
                    };
                }
                let share = ratio(random.between(1, 1_400), 1_000 * count as i128);
                measured_dose(weight_kg, agent, share, MICRO)
            })
            .collect();
        histories.push(CalculationInput {
            weight_kg,
            prior_doses,
        });
    }
    histories
}

/// Reports whether a request can hold one more dose.
fn has_room(input: &CalculationInput) -> bool {
    input.prior_doses.len() < MAX_PRIOR_DOSES
}

fn describe(input: &CalculationInput) -> String {
    let doses: Vec<String> = input
        .prior_doses
        .iter()
        .map(|dose| {
            format!(
                "{} ml of {}% {}",
                dose.volume_ml, dose.concentration_percent, dose.drug.name
            )
        })
        .collect();
    format!("{} kg after [{}]", input.weight_kg, doses.join(", "))
}

fn with_dose(input: &CalculationInput, dose: PriorDose) -> CalculationInput {
    let mut longer = input.clone();
    longer.prior_doses.push(dose);
    longer
}

/// Returns `(drug, volume)` for each strength of each drug in a result.
fn volumes(
    result: &Calculation,
) -> impl Iterator<Item = (&'static Drug, &StrengthVolume)> {
    result.drugs.iter().flat_map(|entry| {
        let drug = entry.drug;
        entry.volumes.iter().map(move |volume| (drug, volume))
    })
}

// --------------------------------------------------------------- the checks

fn conservative_floor_safety(
    engine: Engine,
    histories: &[CalculationInput],
    cases: &mut usize,
) -> Result<(), Broken> {
    let hundredth = ratio(1, 100);
    for input in histories {
        let result = engine(input)?;
        for (drug, volume) in volumes(&result) {
            let case = |what: &str| {
                format!(
                    "{}: {what} for {} ml of {}% {}",
                    describe(input),
                    volume.remaining_ml,
                    volume.concentration_percent,
                    drug.name
                )
            };
            let Ok(shown) = Rational::parse_decimal(&volume.remaining_ml) else {
                return Err(Broken(case("the screen shows no plain decimal")));
            };
            let hidden = volume.remaining_ml_exact.sub(shown)?;
            let close = hidden >= Rational::ZERO && hidden < hundredth;
            let within = if shown.is_positive() {
                let dose = PriorDose {
                    drug,
                    concentration_percent: volume.concentration_percent,
                    volume_ml: shown,
                };
                let used = match has_room(input) {
                    true => engine(&with_dose(input, dose))?.used_fraction,
                    // The engine accepts no further dose, so add the share here.
                    false => result
                        .used_fraction
                        .add(dose.dose_fraction(input.weight_kg)?)?,
                };
                used <= Rational::ONE
            } else {
                true
            };
            require(cases, close && within, || {
                case(match within {
                    true => "the display is not the exact volume rounded down",
                    false => "the total passes 100%",
                })
            })?;
        }
    }
    Ok(())
}

/// The clinical limits, written a second time so that a changed formulary fails.
/// Each row has the id, the maximum mg/kg and the strengths in thousandths of 1%.
const EXPECTED_LIMITS: [(&str, i128, &[i128]); 4] = [
    ("lidocaine", 3, &[1000, 2000]),
    ("lidocaine_with_adrenaline", 7, &[1000, 2000]),
    ("levobupivacaine", 2, &[100, 125, 250, 500]),
    ("ropivacaine", 3, &[200]),
];

fn exact_conservation(
    engine: Engine,
    histories: &[CalculationInput],
    cases: &mut usize,
) -> Result<(), Broken> {
    for input in histories {
        let result = engine(input)?;
        if result.used_fraction >= Rational::ONE {
            continue;
        }
        let left = Rational::ONE.sub(result.used_fraction)?;
        let expected = EXPECTED_LIMITS
            .iter()
            .flat_map(|(id, limit, strengths)| strengths.iter().map(move |s| (*id, *limit, *s)));
        let shown: Vec<_> = volumes(&result).collect();
        let expected: Vec<_> = expected.collect();
        require(cases, shown.len() == expected.len(), || {
            format!("{}: a drug or a strength is missing", describe(input))
        })?;
        for ((drug, volume), (id, limit, strength)) in shown.into_iter().zip(expected) {
            // 1% is 10 mg in each ml, so a thousandth of 1% is 1/100 mg in each ml.
            let max_mg = volume.max_ml_exact.mul(ratio(strength, 100))?;
            let holds = drug.id == id
                && volume.concentration_percent == ratio(strength, 1000)
                && max_mg == input.weight_kg.mul(Rational::from_int(limit))?
                && volume.remaining_ml_exact.div(volume.max_ml_exact)? == left
                && result.remaining_fraction == left;
            require(cases, holds, || {
                format!(
                    "{}: {}% {} keeps {} of {} ml",
                    describe(input),
                    volume.concentration_percent,
                    drug.name,
                    volume.remaining_ml_exact,
                    volume.max_ml_exact
                )
            })?;
        }
    }
    Ok(())
}

/// Reports whether two results agree in everything but the list of doses.
fn same_answer(a: &Calculation, b: &Calculation) -> bool {
    a.used_fraction == b.used_fraction
        && a.remaining_fraction == b.remaining_fraction
        && a.limit_status == b.limit_status
        && a.max_dose_reached == b.max_dose_reached
        && a.max_dose_exceeded == b.max_dose_exceeded
        && a.drugs == b.drugs
}

/// Returns every order of `items` (Heap's algorithm).
fn permutations(items: &[PriorDose]) -> Vec<Vec<PriorDose>> {
    fn visit(count: usize, items: &mut Vec<PriorDose>, out: &mut Vec<Vec<PriorDose>>) {
        if count <= 1 {
            out.push(items.clone());
            return;
        }
        for index in 0..count {
            visit(count - 1, items, out);
            let other = if count % 2 == 0 { index } else { 0 };
            items.swap(other, count - 1);
        }
    }
    let mut out = Vec::new();
    visit(items.len(), &mut items.to_vec(), &mut out);
    out
}

fn commutativity(
    engine: Engine,
    histories: &[CalculationInput],
    cases: &mut usize,
) -> Result<(), Broken> {
    for input in histories {
        let doses = &input.prior_doses;
        let orders = match doses.len() {
            0 | 1 => continue,
            2..=4 => permutations(doses),
            // Longer lists have too many orders: rotations and their reverses. Up to
            // 9 doses this is every rotation, and then a sample of 5 to 7.
            count => (0..count)
                .step_by((count / 5).max(1))
                .flat_map(|start| {
                    let mut order = doses.clone();
                    order.rotate_left(start);
                    let mut reverse = order.clone();
                    reverse.reverse();
                    [order, reverse]
                })
                .collect(),
        };
        let first = engine(input)?;
        for prior_doses in orders {
            let other = CalculationInput {
                weight_kg: input.weight_kg,
                prior_doses,
            };
            require(cases, same_answer(&first, &engine(&other)?), || {
                format!("{} differs from {}", describe(&other), describe(input))
            })?;
        }
    }
    Ok(())
}

fn monotonicity(
    engine: Engine,
    histories: &[CalculationInput],
    cases: &mut usize,
) -> Result<(), Broken> {
    let at = |weight_kg: Rational| {
        engine(&CalculationInput {
            weight_kg,
            prior_doses: Vec::new(),
        })
    };
    // Every 0.1 kg, and the two smallest steps at the limits.
    let mut grid: Vec<Rational> = (50..=1200).map(|tenths| ratio(tenths, 10)).collect();
    grid.push(ratio(5 * MICRO + 1, MICRO));
    grid.push(ratio(120 * MICRO - 1, MICRO));
    grid.sort();
    for pair in grid.windows(2) {
        let (lighter, heavier) = (at(pair[0])?, at(pair[1])?);
        for ((drug, less), (_, more)) in volumes(&lighter).zip(volumes(&heavier)) {
            require(cases, less.max_ml_exact < more.max_ml_exact, || {
                format!(
                    "{}% {}: {} kg allows {} ml and {} kg allows {} ml",
                    less.concentration_percent,
                    drug.name,
                    pair[0],
                    less.max_ml_exact,
                    pair[1],
                    more.max_ml_exact
                )
            })?;
        }
    }

    let agents: Vec<_> = agents().collect();
    for (index, input) in histories.iter().enumerate() {
        if !has_room(input) {
            continue;
        }
        let (drug, concentration_percent) = agents[index % agents.len()];
        let before = engine(input)?;
        // A normal dose, and the smallest dose that the page accepts.
        for volume_ml in [Rational::ONE, ratio(1, MICRO)] {
            let longer = with_dose(
                input,
                PriorDose {
                    drug,
                    concentration_percent,
                    volume_ml,
                },
            );
            let after = engine(&longer)?;
            let less_left = volumes(&before)
                .zip(volumes(&after))
                .all(|((_, old), (_, new))| {
                    new.remaining_ml_exact < old.remaining_ml_exact
                        || (new.remaining_ml_exact == old.remaining_ml_exact
                            && old.remaining_ml_exact == Rational::ZERO)
                });
            require(
                cases,
                after.used_fraction > before.used_fraction && less_left,
                || format!("the last dose changes nothing: {}", describe(&longer)),
            )?;
        }
    }
    Ok(())
}

fn non_negativity(
    engine: Engine,
    histories: &[CalculationInput],
    cases: &mut usize,
) -> Result<(), Broken> {
    for input in histories {
        let result = engine(input)?;
        let reached = result.used_fraction >= Rational::ONE;
        let exceeded = result.used_fraction > Rational::ONE;
        let status = match (reached, exceeded) {
            (_, true) => LimitStatus::Exceeded,
            (true, false) => LimitStatus::AtLimit,
            (false, false) => LimitStatus::BelowLimit,
        };
        for (drug, volume) in volumes(&result) {
            let zero = volume.remaining_ml == "0.00" && volume.remaining_ml_exact == Rational::ZERO;
            let holds = volume.remaining_ml_exact >= Rational::ZERO
                && !volume.remaining_ml.starts_with('-')
                && result.limit_status == status
                && result.max_dose_reached == reached
                && result.max_dose_exceeded == exceeded
                && (zero || !reached);
            require(cases, holds, || {
                format!(
                    "{}: the status is {} and {} ml of {}% {} remains",
                    describe(input),
                    result.limit_status.as_str(),
                    volume.remaining_ml,
                    volume.concentration_percent,
                    drug.name
                )
            })?;
        }
    }
    Ok(())
}

fn dose_removal(
    engine: Engine,
    histories: &[CalculationInput],
    cases: &mut usize,
) -> Result<(), Broken> {
    let agents: Vec<_> = agents().collect();
    for (index, input) in histories.iter().enumerate() {
        if !has_room(input) {
            continue;
        }
        let before = engine(input)?;
        let (drug, concentration_percent) = agents[index % agents.len()];
        let mistake = PriorDose {
            drug,
            concentration_percent,
            volume_ml: ratio(index as i128 + 1, 7),
        };
        let fraction = mistake.dose_fraction(input.weight_kg)?;
        // The mistake can be at any place in the list. A long list has a sample of
        // the places, always with the first and the last one.
        let last = input.prior_doses.len();
        let step = (last / 5).max(1);
        for place in (0..last).step_by(step).chain([last]) {
            let mut edited = input.clone();
            edited.prior_doses.insert(place, mistake);
            let during = engine(&edited)?;
            // A broken engine can lose a dose, so the place may not exist.
            let share = during.prior_doses.get(place).map(|dose| dose.fraction);
            edited.prior_doses.remove(place);
            let after = engine(&edited)?;
            let holds = after == before
                && share == Some(fraction)
                && during.used_fraction.sub(fraction)? == before.used_fraction;
            require(cases, holds, || {
                format!(
                    "{}: {} ml of {}% {} at place {place}",
                    describe(input),
                    mistake.volume_ml,
                    mistake.concentration_percent,
                    drug.name
                )
            })?;
        }
    }
    Ok(())
}

fn weight_domain(
    engine: Engine,
    _histories: &[CalculationInput],
    cases: &mut usize,
) -> Result<(), Broken> {
    // Every 0.01 kg from -10 kg to 200 kg, and the smallest steps at the limits.
    let grid = (-1_000..=20_000).map(|step| step * MICRO / 100);
    let limits = [5 * MICRO, 120 * MICRO];
    let beside = limits.into_iter().flat_map(|l| [l - 1, l, l + 1]);
    for micro in grid.chain(beside).chain([i128::MAX, -i128::MAX]) {
        let input = CalculationInput {
            weight_kg: ratio(micro, MICRO),
            prior_doses: Vec::new(),
        };
        let valid = (5 * MICRO..=120 * MICRO).contains(&micro);
        let holds = match engine(&input) {
            Ok(_) => valid,
            Err(error) => {
                !valid && error.code == ErrorCode::InvalidWeight && error.message == WEIGHT_MESSAGE
            }
        };
        require(cases, holds, || {
            format!("the wrong answer for {} kg", input.weight_kg)
        })?;
    }
    for text in [
        "", " ", "NaN", "inf", "-inf", "-5", "7e1", "70kg", "70,5", "5..0", "0x46",
    ] {
        let request = Value::object([("weight_kg", Value::string(text))]).to_string();
        let refused = CalculationInput::from_json(&request)
            .is_err_and(|error| error.message == WEIGHT_MESSAGE);
        require(cases, refused, || {
            format!("the weight {text:?} is accepted")
        })?;
    }
    Ok(())
}

fn zero_float_exactness(
    engine: Engine,
    _histories: &[CalculationInput],
    cases: &mut usize,
) -> Result<(), Broken> {
    let decimal = Rational::parse_decimal;
    require(
        cases,
        decimal("0.1")?.add(decimal("0.2")?)? == decimal("0.3")?,
        || "0.1 + 0.2 is not 0.3".to_owned(),
    )?;
    for thousandths in 0..=20_000 {
        let value = ratio(thousandths, 1000);
        let printed = value.to_exact_decimal();
        let holds = printed.as_deref().map(decimal) == Some(Ok(value));
        require(cases, holds, || format!("{value} prints as {printed:?}"))?;
    }
    // Equal parts of the maximum dose, across every drug, add up to exactly 1.
    let agents: Vec<_> = agents().collect();
    for weight_kg in weights() {
        for parts in [1, 2, 3, 6, 7, 9, 10, 11, 13, 49] {
            let mut prior_doses = Vec::new();
            for index in 0..parts as usize {
                let agent = agents[index % agents.len()];
                prior_doses.push(dose_of_share(weight_kg, agent, ratio(1, parts))?);
            }
            let mut input = CalculationInput {
                weight_kg,
                prior_doses,
            };
            let full = engine(&input)?;
            input.prior_doses.pop();
            let almost = engine(&input)?;
            let holds = full.used_fraction == Rational::ONE
                && full.limit_status == LimitStatus::AtLimit
                && almost.limit_status == LimitStatus::BelowLimit
                && almost.remaining_fraction == ratio(1, parts);
            require(cases, holds, || {
                format!("{parts} doses of 1/{parts} for {weight_kg} kg do not add up to 1")
            })?;
        }
    }
    // 0.125% is exactly 1.25 mg in each ml: 4 ml hold 5 mg.
    let drug = find_drug("levobupivacaine")
        .ok_or_else(|| Broken("levobupivacaine is not in the formulary".to_owned()))?;
    let dose = PriorDose {
        drug,
        concentration_percent: decimal("0.125")?,
        volume_ml: Rational::from_int(4),
    };
    require(cases, dose.dose_mg()? == Rational::from_int(5), || {
        "4 ml of 0.125% is not 5 mg".to_owned()
    })
}
