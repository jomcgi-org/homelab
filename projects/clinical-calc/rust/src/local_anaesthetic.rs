//! The local anaesthetic dose calculator: UK formulary, exact rules and JSON interface.
//!
//! The model is additive. Each earlier dose uses a share of the maximum dose of
//! its own drug, and the shares add up across drugs. The share that is left sets
//! the weight-based volume of every drug at every strength.
//!
//! The limits are in mg/kg only. No fixed maximum dose for an adult is applied:
//! see [`FIXED_LIMIT_WARNING`].

use crate::engine::{CalculatorMetadata, ClinicalCalculator, Reference, RustInterfaceDoc};
use crate::error::{CalcError, ErrorCode};
use crate::json::{self, Value};
use crate::rational::{Rational, RationalError};
use std::cmp::Ordering;

/// The lowest accepted patient weight, in kg.
pub const MIN_WEIGHT_KG: Rational = Rational::from_int(5);

/// The highest accepted patient weight, in kg.
pub const MAX_WEIGHT_KG: Rational = Rational::from_int(120);

/// The answer to every weight that the calculator does not accept.
pub const WEIGHT_MESSAGE: &str = "Please enter a weight between 5 and 120 kg";

/// The limits that the calculator does not apply. The page shows it beside every volume.
pub const FIXED_LIMIT_WARNING: &str =
    "These figures reflect weight-based mg/kg limits only. They do not enforce fixed adult \
     single-dose product limits, for example levobupivacaine 150 mg, lidocaine with adrenaline \
     500 mg and plain lidocaine 200 mg. Check local guidelines, the BNF and the product \
     information (SmPC) before you give a dose.";

/// The most earlier doses in one request.
pub const MAX_PRIOR_DOSES: usize = 100;

/// A strength of 1% w/v is 10 mg in each ml.
const MG_PER_ML_PER_PERCENT: Rational = Rational::from_int(10);

/// A local anaesthetic of the formulary.
#[derive(Debug, PartialEq, Eq)]
pub struct Drug {
    /// The permanent id, for example `lidocaine_with_adrenaline`.
    pub id: &'static str,
    /// The name on the page.
    pub name: &'static str,
    /// The maximum dose, in mg for each kg of patient weight.
    pub max_mg_per_kg: Rational,
    /// The strengths on offer, in % w/v.
    pub concentrations_percent: &'static [Rational],
}

/// The UK formulary, in display order.
pub static FORMULARY: [Drug; 4] = [
    Drug {
        id: "lidocaine",
        name: "Lidocaine",
        max_mg_per_kg: Rational::from_int(3),
        concentrations_percent: &[Rational::from_int(1), Rational::from_int(2)],
    },
    Drug {
        id: "lidocaine_with_adrenaline",
        name: "Lidocaine with Adrenaline",
        max_mg_per_kg: Rational::from_int(7),
        concentrations_percent: &[Rational::from_int(1), Rational::from_int(2)],
    },
    Drug {
        id: "levobupivacaine",
        name: "Levobupivacaine",
        max_mg_per_kg: Rational::from_int(2),
        concentrations_percent: &[
            Rational::from_thousandths(100),
            Rational::from_thousandths(125),
            Rational::from_thousandths(250),
            Rational::from_thousandths(500),
        ],
    },
    Drug {
        id: "ropivacaine",
        name: "Ropivacaine",
        max_mg_per_kg: Rational::from_int(3),
        concentrations_percent: &[Rational::from_thousandths(200)],
    },
];

/// Returns the drug with this id.
pub fn find_drug(id: &str) -> Option<&'static Drug> {
    FORMULARY.iter().find(|drug| drug.id == id)
}

/// Converts a strength in % w/v to mg in each ml.
pub fn mg_per_ml(concentration_percent: Rational) -> Result<Rational, RationalError> {
    concentration_percent.mul(MG_PER_ML_PER_PERCENT)
}

impl Drug {
    /// Returns the maximum dose for this weight, in mg.
    pub fn max_mg(&self, weight_kg: Rational) -> Result<Rational, RationalError> {
        weight_kg.mul(self.max_mg_per_kg)
    }

    /// Returns the volume that holds the maximum dose for this weight, in ml.
    pub fn max_ml(
        &self,
        weight_kg: Rational,
        concentration_percent: Rational,
    ) -> Result<Rational, RationalError> {
        self.max_mg(weight_kg)?
            .div(mg_per_ml(concentration_percent)?)
    }
}

/// A dose that the patient had in the last 4 hours.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PriorDose {
    /// The drug.
    pub drug: &'static Drug,
    /// The strength, in % w/v.
    pub concentration_percent: Rational,
    /// The volume, in ml.
    pub volume_ml: Rational,
}

impl PriorDose {
    /// Returns the mass of drug in the dose, in mg.
    pub fn dose_mg(&self) -> Result<Rational, RationalError> {
        self.volume_ml.mul(mg_per_ml(self.concentration_percent)?)
    }

    /// Returns the share of the maximum dose of its own drug. The value 1 is the maximum.
    pub fn dose_fraction(&self, weight_kg: Rational) -> Result<Rational, RationalError> {
        self.dose_mg()?.div(self.drug.max_mg(weight_kg)?)
    }
}

/// A request to the calculator.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct CalculationInput {
    /// The patient weight, in kg.
    pub weight_kg: Rational,
    /// The doses of the last 4 hours, in the order that the clinician gave them.
    pub prior_doses: Vec<PriorDose>,
}

/// An earlier dose and its share of the maximum dose.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct DoseUse {
    /// The dose.
    pub dose: PriorDose,
    /// The mass of drug, in mg.
    pub dose_mg: Rational,
    /// The share of the maximum dose.
    pub fraction: Rational,
}

/// The weight-based volumes of one strength of a drug.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct StrengthVolume {
    /// The strength, in % w/v.
    pub concentration_percent: Rational,
    /// The strength, in mg in each ml.
    pub mg_per_ml: Rational,
    /// The exact maximum volume for a patient with no earlier dose.
    pub max_ml_exact: Rational,
    /// The exact volume that is left after the earlier doses.
    pub remaining_ml_exact: Rational,
    /// `max_ml_exact` with two decimal places, never rounded up.
    pub max_ml: String,
    /// `remaining_ml_exact` with two decimal places, never rounded up.
    pub remaining_ml: String,
}

/// The weight-based amounts of one drug.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct DrugVolumes {
    /// The drug.
    pub drug: &'static Drug,
    /// The maximum dose for this weight, in mg.
    pub max_mg: Rational,
    /// The dose that is left after the earlier doses, in mg.
    pub remaining_mg: Rational,
    /// One entry for each strength in the formulary.
    pub volumes: Vec<StrengthVolume>,
}

/// The used share of the maximum dose against the limit, compared as an exact fraction.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum LimitStatus {
    /// The used share is less than 1.
    BelowLimit,
    /// The used share is exactly 1.
    AtLimit,
    /// The used share is greater than 1.
    Exceeded,
}

impl LimitStatus {
    /// Returns the status of a used share.
    pub fn of(used_fraction: Rational) -> Self {
        match used_fraction.cmp(&Rational::ONE) {
            Ordering::Less => LimitStatus::BelowLimit,
            Ordering::Equal => LimitStatus::AtLimit,
            Ordering::Greater => LimitStatus::Exceeded,
        }
    }

    /// Returns the text of the status in JSON.
    pub fn as_str(self) -> &'static str {
        match self {
            LimitStatus::BelowLimit => "below_limit",
            LimitStatus::AtLimit => "at_limit",
            LimitStatus::Exceeded => "exceeded",
        }
    }
}

/// The exact result for one patient.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Calculation {
    /// The patient weight, in kg.
    pub weight_kg: Rational,
    /// The earlier doses, in the order of the request.
    pub prior_doses: Vec<DoseUse>,
    /// The sum of the shares. It can be greater than 1.
    pub used_fraction: Rational,
    /// `1 - used_fraction`, and never less than 0.
    pub remaining_fraction: Rational,
    /// The used share against the limit.
    pub limit_status: LimitStatus,
    /// True when `used_fraction` is 1 or more. Every remaining volume is then 0.
    pub max_dose_reached: bool,
    /// True when `used_fraction` is greater than 1.
    pub max_dose_exceeded: bool,
    /// One entry for each drug in the formulary.
    pub drugs: Vec<DrugVolumes>,
}

impl From<RationalError> for CalcError {
    fn from(error: RationalError) -> Self {
        CalcError::general(
            ErrorCode::ArithmeticOverflow,
            format!("The calculator cannot work this out exactly ({error:?}). Check the numbers."),
        )
    }
}

fn weight_error() -> CalcError {
    CalcError::field(ErrorCode::InvalidWeight, "weight_kg", WEIGHT_MESSAGE)
}

fn dose_error(code: ErrorCode, index: usize, key: &str, message: String) -> CalcError {
    let dose = index + 1;
    CalcError::field(
        code,
        format!("prior_doses[{index}].{key}"),
        format!("Dose {dose}: {message}"),
    )
}

fn concentration_error(index: usize, drug: &Drug) -> CalcError {
    let strengths: Vec<String> = drug
        .concentrations_percent
        .iter()
        .map(|percent| format!("{}%", decimal(*percent)))
        .collect();
    dose_error(
        ErrorCode::InvalidConcentration,
        index,
        "concentration_percent",
        format!(
            "{} is available here only as {}.",
            drug.name,
            strengths.join(", ")
        ),
    )
}

fn volume_error(index: usize) -> CalcError {
    dose_error(
        ErrorCode::InvalidVolume,
        index,
        "volume_ml",
        "please enter a volume greater than 0 ml.".to_owned(),
    )
}

/// Checks the request and calculates the weight-based volumes of every drug at every strength.
///
/// The function repeats every check itself, so no caller can skip one. It refuses
/// a [`Drug`] that is not equal to the entry of [`FORMULARY`] with the same id, so
/// a Rust caller cannot bring its own limits or strengths.
pub fn calculate(input: &CalculationInput) -> Result<Calculation, CalcError> {
    let weight = input.weight_kg;
    if weight < MIN_WEIGHT_KG || weight > MAX_WEIGHT_KG {
        return Err(weight_error());
    }
    if input.prior_doses.len() > MAX_PRIOR_DOSES {
        return Err(CalcError::field(
            ErrorCode::InvalidInput,
            "prior_doses",
            format!("Please enter no more than {MAX_PRIOR_DOSES} doses."),
        ));
    }

    let mut prior_doses = Vec::with_capacity(input.prior_doses.len());
    for (index, dose) in input.prior_doses.iter().enumerate() {
        let drug = find_drug(dose.drug.id)
            .filter(|drug| *drug == dose.drug)
            .ok_or_else(|| {
                dose_error(
                    ErrorCode::UnknownDrug,
                    index,
                    "drug",
                    format!(
                        "{} does not match a drug in this calculator.",
                        dose.drug.name
                    ),
                )
            })?;
        let dose = PriorDose { drug, ..*dose };
        if !drug
            .concentrations_percent
            .contains(&dose.concentration_percent)
        {
            return Err(concentration_error(index, drug));
        }
        if !dose.volume_ml.is_positive() {
            return Err(volume_error(index));
        }
        prior_doses.push(DoseUse {
            dose,
            dose_mg: dose.dose_mg()?,
            fraction: dose.dose_fraction(weight)?,
        });
    }

    let used_fraction = Rational::sum(prior_doses.iter().map(|dose| dose.fraction))?;
    let remaining_fraction = Rational::ONE.sub(used_fraction)?.max(Rational::ZERO);

    let mut drugs = Vec::with_capacity(FORMULARY.len());
    for drug in &FORMULARY {
        let max_mg = drug.max_mg(weight)?;
        let mut volumes = Vec::with_capacity(drug.concentrations_percent.len());
        for &concentration_percent in drug.concentrations_percent {
            let max_ml_exact = drug.max_ml(weight, concentration_percent)?;
            let remaining_ml_exact = max_ml_exact.mul(remaining_fraction)?;
            volumes.push(StrengthVolume {
                concentration_percent,
                mg_per_ml: mg_per_ml(concentration_percent)?,
                max_ml_exact,
                remaining_ml_exact,
                max_ml: max_ml_exact.floor_hundredths()?,
                remaining_ml: remaining_ml_exact.floor_hundredths()?,
            });
        }
        drugs.push(DrugVolumes {
            drug,
            max_mg,
            remaining_mg: max_mg.mul(remaining_fraction)?,
            volumes,
        });
    }

    Ok(Calculation {
        weight_kg: weight,
        prior_doses,
        used_fraction,
        remaining_fraction,
        limit_status: LimitStatus::of(used_fraction),
        max_dose_reached: used_fraction >= Rational::ONE,
        max_dose_exceeded: used_fraction > Rational::ONE,
        drugs,
    })
}

/// Returns the exact decimal text of a value, or its fraction if the decimals never end.
fn decimal(value: Rational) -> String {
    value
        .to_exact_decimal()
        .unwrap_or_else(|| value.to_fraction_string())
}

fn text(value: Rational) -> Value {
    Value::String(decimal(value))
}

fn fraction(value: Rational) -> Value {
    Value::String(value.to_fraction_string())
}

impl Calculation {
    /// Returns the result as JSON, in the shape of the `output` schema.
    pub fn to_json(&self) -> Result<Value, CalcError> {
        let hundred = Rational::from_int(100);
        let percent_used = self.used_fraction.mul(hundred)?;
        let mut doses = Vec::new();
        for DoseUse {
            dose,
            dose_mg,
            fraction: share,
        } in &self.prior_doses
        {
            doses.push(Value::object([
                ("drug", Value::string(dose.drug.id)),
                ("drug_name", Value::string(dose.drug.name)),
                ("concentration_percent", text(dose.concentration_percent)),
                ("volume_ml", text(dose.volume_ml)),
                ("dose_mg", text(*dose_mg)),
                (
                    "percent_of_max",
                    Value::String(share.mul(hundred)?.ceil_hundredths()?),
                ),
                ("fraction_of_max_exact", fraction(*share)),
            ]));
        }
        let mut drugs = Vec::new();
        for entry in &self.drugs {
            drugs.push(Value::object([
                ("id", Value::string(entry.drug.id)),
                ("name", Value::string(entry.drug.name)),
                ("max_mg_per_kg", text(entry.drug.max_mg_per_kg)),
                ("max_mg", Value::String(entry.max_mg.floor_hundredths()?)),
                ("max_mg_exact", fraction(entry.max_mg)),
                (
                    "remaining_mg",
                    Value::String(entry.remaining_mg.floor_hundredths()?),
                ),
                ("remaining_mg_exact", fraction(entry.remaining_mg)),
                (
                    "concentrations",
                    Value::array(entry.volumes.iter().map(|volume| {
                        Value::object([
                            ("concentration_percent", text(volume.concentration_percent)),
                            ("mg_per_ml", text(volume.mg_per_ml)),
                            ("max_ml", Value::string(&volume.max_ml)),
                            ("max_ml_exact", fraction(volume.max_ml_exact)),
                            ("remaining_ml", Value::string(&volume.remaining_ml)),
                            ("remaining_ml_exact", fraction(volume.remaining_ml_exact)),
                        ])
                    })),
                ),
            ]));
        }
        Ok(Value::object([
            ("calculator_id", Value::string(METADATA.id)),
            ("calculator_version", Value::string(METADATA.version)),
            ("weight_kg", text(self.weight_kg)),
            ("prior_doses", Value::Array(doses)),
            ("used_fraction_exact", fraction(self.used_fraction)),
            (
                "remaining_fraction_exact",
                fraction(self.remaining_fraction),
            ),
            (
                "percent_used",
                Value::String(percent_used.ceil_hundredths()?),
            ),
            ("percent_used_exact", fraction(percent_used)),
            (
                "percent_remaining",
                Value::String(self.remaining_fraction.mul(hundred)?.floor_hundredths()?),
            ),
            ("limit_status", Value::string(self.limit_status.as_str())),
            ("max_dose_reached", Value::Bool(self.max_dose_reached)),
            ("max_dose_exceeded", Value::Bool(self.max_dose_exceeded)),
            ("drugs", Value::Array(drugs)),
        ]))
    }
}

/// Reads the text of a decimal field. JSON numbers keep their source text.
fn field_text(value: Option<&Value>) -> &str {
    match value {
        Some(Value::String(text) | Value::Number(text)) => text,
        _ => "",
    }
}

/// Refuses a field that the calculator does not know.
///
/// A misspelt `prior_doses` must not look like a patient with no earlier dose.
fn check_keys(value: &Value, path: &str, known: &[&str]) -> Result<(), CalcError> {
    let Value::Object(pairs) = value else {
        return Err(CalcError::general(
            ErrorCode::InvalidInput,
            format!("{path} must be a JSON object."),
        ));
    };
    match pairs.iter().find(|(key, _)| !known.contains(&key.as_str())) {
        Some((key, _)) => Err(CalcError::field(
            ErrorCode::InvalidInput,
            key,
            format!("{path} has an unknown field \"{key}\"."),
        )),
        None => Ok(()),
    }
}

impl CalculationInput {
    /// Reads and checks a request in the shape of the `input` schema.
    pub fn from_json(input_json: &str) -> Result<Self, CalcError> {
        let request = json::parse(input_json).map_err(|error| {
            CalcError::general(
                ErrorCode::InvalidInput,
                format!("The request is not valid JSON: {error}."),
            )
        })?;
        check_keys(
            &request,
            "The request",
            &[
                "weight_kg",
                "local_anaesthetic_in_last_4_hours",
                "prior_doses",
            ],
        )?;
        let weight_kg = Rational::parse_decimal(field_text(request.get("weight_kg")))
            .map_err(|_| weight_error())?;

        let doses = match request.get("prior_doses") {
            None => &[],
            Some(value) => value.as_array().ok_or_else(|| {
                CalcError::field(
                    ErrorCode::InvalidInput,
                    "prior_doses",
                    "The doses must be a list.",
                )
            })?,
        };
        let given_field = "local_anaesthetic_in_last_4_hours";
        let given = match request.get(given_field) {
            None => !doses.is_empty(),
            Some(value) => value.as_bool().ok_or_else(|| {
                CalcError::field(
                    ErrorCode::InvalidInput,
                    given_field,
                    "The answer to the 4-hour question must be true or false.",
                )
            })?,
        };
        if given == doses.is_empty() {
            return Err(CalcError::field(
                ErrorCode::InconsistentHistory,
                given_field,
                if given {
                    "Please enter each local anaesthetic dose given in the last 4 hours"
                } else {
                    "The answer is no local anaesthetic in the last 4 hours, but doses are recorded"
                },
            ));
        }

        let prior_doses = doses
            .iter()
            .enumerate()
            .map(|(index, dose)| read_dose(index, dose))
            .collect::<Result<_, _>>()?;
        Ok(CalculationInput {
            weight_kg,
            prior_doses,
        })
    }
}

fn read_dose(index: usize, dose: &Value) -> Result<PriorDose, CalcError> {
    check_keys(
        dose,
        &format!("Dose {}", index + 1),
        &["drug", "concentration_percent", "volume_ml"],
    )?;
    let id = field_text(dose.get("drug"));
    let drug = find_drug(id).ok_or_else(|| {
        dose_error(
            ErrorCode::UnknownDrug,
            index,
            "drug",
            match id {
                "" => "please choose a drug.".to_owned(),
                _ => format!("{id} is not a drug in this calculator."),
            },
        )
    })?;
    let concentration_percent =
        Rational::parse_decimal(field_text(dose.get("concentration_percent")))
            .map_err(|_| concentration_error(index, drug))?;
    let volume_ml = Rational::parse_decimal(field_text(dose.get("volume_ml"))).map_err(
        |error| match error {
            RationalError::TooManyDigits => dose_error(
                ErrorCode::InvalidVolume,
                index,
                "volume_ml",
                "please enter a volume with fewer digits.".to_owned(),
            ),
            _ => volume_error(index),
        },
    )?;
    Ok(PriorDose {
        drug,
        concentration_percent,
        volume_ml,
    })
}

const METADATA: CalculatorMetadata = CalculatorMetadata {
    id: "local_anaesthetic",
    name: "Local Anaesthetic Dosing Calculator",
    short_name: "Local anaesthetic",
    category: "Anaesthesia",
    version: "1.0.0",
    summary: "Shows the largest volume of each local anaesthetic that its mg/kg limit allows, and \
              how much of it is left when the patient had other doses in the last 4 hours.",
    clinical_basis: "Each drug has a maximum dose in mg for each kg of patient weight: lidocaine \
                     3 mg/kg, lidocaine with adrenaline 7 mg/kg, levobupivacaine 2 mg/kg and \
                     ropivacaine 3 mg/kg. A strength of 1% is 10 mg in each ml. The toxicity of \
                     different local anaesthetics is treated as additive: a dose that is half of \
                     the maximum for one drug leaves half of the maximum for every other drug. \
                     Volumes are cut to two decimal places and are never rounded up.",
    warnings: &[
        "For patients who weigh 5 to 120 kg. The calculator refuses every other weight.",
        "Record every local anaesthetic dose of the last 4 hours, by any route.",
        FIXED_LIMIT_WARNING,
        "The calculator does not adjust for age, frailty, pregnancy, liver, kidney or heart \
         disease, other medicines or the site of injection. A lower dose can be necessary.",
        "Toxicity can occur below the maximum dose. Follow local guidelines for monitoring and \
         for the treatment of local anaesthetic toxicity.",
    ],
    references: &[
        Reference {
            title: "British National Formulary: drug monographs",
            publisher: "BNF, NICE",
            url: "https://bnf.nice.org.uk/drugs/",
        },
        Reference {
            title: "Management of severe local anaesthetic toxicity",
            publisher: "Association of Anaesthetists (AAGBI)",
            url: "https://anaesthetists.org/Home/Resources-publications/Guidelines/Management-of-severe-local-anaesthetic-toxicity-1",
        },
        Reference {
            title: "Local anaesthetic toxicity, Patient Safety Update October 2023 to March 2024",
            publisher: "Safe Anaesthesia Liaison Group (RCoA and Association of Anaesthetists)",
            url: "https://www.salg.ac.uk/salg-publications/patient-safety-update/patient-safety-update-october-2023-march-2024/local-anaesthetic-toxicity/",
        },
    ],
    disclaimer: "This calculator supports the judgement of a qualified clinician and does not \
                 replace it. The prescriber is responsible for each dose. Check every result \
                 against the current BNF, the product information and local guidelines.",
    feedback_email: "annawilkinson@doctors.org.uk",
};

/// The registered calculator. It holds no state.
#[derive(Clone, Copy, Debug, Default)]
pub struct LocalAnaestheticCalculator;

impl ClinicalCalculator for LocalAnaestheticCalculator {
    fn metadata(&self) -> CalculatorMetadata {
        METADATA
    }

    fn schema_json(&self) -> String {
        include_str!("local_anaesthetic.schema.json").to_owned()
    }

    fn reference_data(&self) -> Value {
        Value::object([
            ("min_weight_kg", text(MIN_WEIGHT_KG)),
            ("max_weight_kg", text(MAX_WEIGHT_KG)),
            ("weight_message", Value::string(WEIGHT_MESSAGE)),
            ("fixed_limit_warning", Value::string(FIXED_LIMIT_WARNING)),
            ("prior_dose_window_hours", Value::count(4)),
            ("max_prior_doses", Value::count(MAX_PRIOR_DOSES)),
            (
                "formulary",
                Value::array(FORMULARY.iter().map(|drug| {
                    Value::object([
                        ("id", Value::string(drug.id)),
                        ("name", Value::string(drug.name)),
                        ("max_mg_per_kg", text(drug.max_mg_per_kg)),
                        (
                            "concentrations_percent",
                            Value::array(drug.concentrations_percent.iter().copied().map(text)),
                        ),
                    ])
                })),
            ),
        ])
    }

    fn evaluate_json(&self, input_json: &str) -> Result<String, CalcError> {
        let input = CalculationInput::from_json(input_json)?;
        Ok(calculate(&input)?.to_json()?.to_string())
    }

    fn rust_interface_doc(&self) -> RustInterfaceDoc {
        RustInterfaceDoc {
            module: "local_anaesthetic",
            calculator_type: "LocalAnaestheticCalculator",
            input_type: "CalculationInput",
            output_type: "Calculation",
            entry_point: "calculate",
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn evaluate(input: &str) -> Result<Value, CalcError> {
        LocalAnaestheticCalculator
            .evaluate_json(input)
            .map(|output| json::parse(&output).unwrap())
    }

    fn refusal(input: &str) -> (ErrorCode, String) {
        let error = evaluate(input).unwrap_err();
        (error.code, error.field.unwrap_or_default())
    }

    #[test]
    fn numbers_and_strings_give_the_same_exact_result() {
        let dose = |n: &str| {
            format!(
                r#"{{"weight_kg":{n}70.5{n},"prior_doses":[{{"drug":"levobupivacaine","concentration_percent":{n}0.125{n},"volume_ml":{n}10.1{n}}}]}}"#
            )
        };
        let result = evaluate(&dose("")).unwrap();
        assert_eq!(result, evaluate(&dose("\"")).unwrap());
        // 10.1 ml * 1.25 mg/ml / (70.5 kg * 2 mg/kg) = 12.625 / 141 = 101/1128
        assert_eq!(
            result.get("used_fraction_exact").unwrap().as_str(),
            Some("101/1128")
        );
        assert_eq!(result.get("percent_used").unwrap().as_str(), Some("8.96"));
        assert_eq!(
            result.get("percent_remaining").unwrap().as_str(),
            Some("91.04")
        );
    }

    #[test]
    fn the_same_strength_has_more_than_one_spelling() {
        let input = r#"{"weight_kg":"70","prior_doses":[{"drug":"ropivacaine","concentration_percent":"0.20","volume_ml":"1"}]}"#;
        let result = evaluate(input).unwrap();
        let dose = &result.get("prior_doses").unwrap().as_array().unwrap()[0];
        assert_eq!(
            dose.get("concentration_percent").unwrap().as_str(),
            Some("0.2")
        );
    }

    #[test]
    fn every_bad_weight_gets_the_same_message() {
        for weight in [
            "\"4.99\"",
            "\"120.01\"",
            "\"0\"",
            "\"-70\"",
            "\"\"",
            "\"NaN\"",
            "\"inf\"",
            "\"seventy\"",
            "null",
            "true",
            "[70]",
            "7e1",
            "1e999",
            "\"99999999999999999999999999999999999999999\"",
        ] {
            let error = evaluate(&format!("{{\"weight_kg\":{weight}}}")).unwrap_err();
            assert_eq!(error, weight_error(), "{weight}");
        }
        assert_eq!(evaluate("{}").unwrap_err(), weight_error());
    }

    #[test]
    fn bad_requests_are_refused() {
        let dose = |drug: &str, percent: &str, volume: &str| {
            format!(
                r#"{{"weight_kg":"70","prior_doses":[{{"drug":"lidocaine","concentration_percent":"1","volume_ml":"1"}},{{"drug":"{drug}","concentration_percent":"{percent}","volume_ml":"{volume}"}}]}}"#
            )
        };
        let at = |key: &str| format!("prior_doses[1].{key}");
        for (input, code, field) in [
            (
                "nonsense".to_owned(),
                ErrorCode::InvalidInput,
                String::new(),
            ),
            ("[]".to_owned(), ErrorCode::InvalidInput, String::new()),
            (
                r#"{"weight_kg":"70","prior_dose":[]}"#.to_owned(),
                ErrorCode::InvalidInput,
                "prior_dose".to_owned(),
            ),
            (
                r#"{"weight_kg":"70","prior_doses":null}"#.to_owned(),
                ErrorCode::InvalidInput,
                "prior_doses".to_owned(),
            ),
            (
                dose("bupivacaine", "0.25", "1"),
                ErrorCode::UnknownDrug,
                at("drug"),
            ),
            (
                dose("ropivacaine", "0.75", "1"),
                ErrorCode::InvalidConcentration,
                at("concentration_percent"),
            ),
            (
                dose("lidocaine", "0", "1"),
                ErrorCode::InvalidConcentration,
                at("concentration_percent"),
            ),
            (
                dose("lidocaine", "", "1"),
                ErrorCode::InvalidConcentration,
                at("concentration_percent"),
            ),
            (
                dose("lidocaine", "1", "0"),
                ErrorCode::InvalidVolume,
                at("volume_ml"),
            ),
            (
                dose("lidocaine", "1", "-1"),
                ErrorCode::InvalidVolume,
                at("volume_ml"),
            ),
            (
                dose("lidocaine", "1", ""),
                ErrorCode::InvalidVolume,
                at("volume_ml"),
            ),
            (
                dose("lidocaine", "1", "0.0000001"),
                ErrorCode::InvalidVolume,
                at("volume_ml"),
            ),
        ] {
            assert_eq!(refusal(&input), (code, field), "{input}");
        }
    }

    #[test]
    fn the_answer_to_the_four_hour_question_must_match_the_doses() {
        let field = "local_anaesthetic_in_last_4_hours".to_owned();
        let dose = r#"{"drug":"lidocaine","concentration_percent":"1","volume_ml":"1"}"#;
        assert_eq!(
            refusal(r#"{"weight_kg":"70","local_anaesthetic_in_last_4_hours":true}"#),
            (ErrorCode::InconsistentHistory, field.clone())
        );
        assert_eq!(
            refusal(&format!(
                r#"{{"weight_kg":"70","local_anaesthetic_in_last_4_hours":false,"prior_doses":[{dose}]}}"#
            )),
            (ErrorCode::InconsistentHistory, field)
        );
        assert!(evaluate(
            r#"{"weight_kg":"70","local_anaesthetic_in_last_4_hours":false,"prior_doses":[]}"#
        )
        .is_ok());
    }

    #[test]
    fn the_largest_accepted_request_stays_exact() {
        // Awkward weights and volumes at the digit limits, 100 times over.
        let dose = PriorDose {
            drug: &FORMULARY[1],
            concentration_percent: Rational::from_int(2),
            volume_ml: Rational::parse_decimal("999999999.999999").unwrap(),
        };
        let mut input = CalculationInput {
            weight_kg: Rational::parse_decimal("119.999999").unwrap(),
            prior_doses: vec![dose; MAX_PRIOR_DOSES],
        };
        for (index, dose) in input.prior_doses.iter_mut().enumerate() {
            let drug = &FORMULARY[index % FORMULARY.len()];
            dose.drug = drug;
            dose.concentration_percent = drug.concentrations_percent[0];
        }
        assert_eq!(
            calculate(&input).unwrap().limit_status,
            LimitStatus::Exceeded
        );
        assert!(calculate(&input).unwrap().to_json().is_ok());
        input.prior_doses.push(dose);
        assert_eq!(calculate(&input).unwrap_err().code, ErrorCode::InvalidInput);
    }

    #[test]
    fn the_limit_status_compares_the_exact_share() {
        // 21 ml of 1% lidocaine is the maximum for 70 kg.
        for (volume, status, reached, exceeded, percent) in [
            ("20.99", "below_limit", false, false, "99.96"),
            ("20.999", "below_limit", false, false, "100.00"),
            ("21", "at_limit", true, false, "100.00"),
            ("21.000001", "exceeded", true, true, "100.01"),
        ] {
            let result = evaluate(&format!(
                r#"{{"weight_kg":"70","prior_doses":[{{"drug":"lidocaine","concentration_percent":"1","volume_ml":"{volume}"}}]}}"#
            ))
            .unwrap();
            let get = |key: &str| result.get(key).unwrap();
            assert_eq!(get("limit_status").as_str(), Some(status), "{volume}");
            assert_eq!(get("max_dose_reached").as_bool(), Some(reached));
            assert_eq!(get("max_dose_exceeded").as_bool(), Some(exceeded));
            assert_eq!(get("percent_used").as_str(), Some(percent));
        }
    }

    #[test]
    fn a_drug_that_is_not_the_formulary_entry_is_refused() {
        static OWN_STRENGTH: [Rational; 1] = [Rational::from_int(4)];
        let copy = |id, max_mg_per_kg, concentrations_percent| Drug {
            id,
            name: "Lidocaine",
            max_mg_per_kg,
            concentrations_percent,
        };
        let strengths = FORMULARY[0].concentrations_percent;
        let check = |drug: Drug| {
            let drug: &'static Drug = Box::leak(Box::new(drug));
            calculate(&CalculationInput {
                weight_kg: Rational::from_int(70),
                prior_doses: vec![PriorDose {
                    drug,
                    concentration_percent: drug.concentrations_percent[0],
                    volume_ml: Rational::ONE,
                }],
            })
        };
        for tampered in [
            copy("lidocaine", Rational::from_int(300), strengths),
            copy("lidocaine", Rational::from_int(3), &OWN_STRENGTH),
            copy("bupivacaine", Rational::from_int(3), strengths),
        ] {
            let error = check(tampered).unwrap_err();
            assert_eq!(error.code, ErrorCode::UnknownDrug);
            assert_eq!(error.field.as_deref(), Some("prior_doses[0].drug"));
        }
        // An equal copy gives the answer of the formulary entry itself.
        let answer = check(copy("lidocaine", Rational::from_int(3), strengths)).unwrap();
        assert!(std::ptr::eq(answer.prior_doses[0].dose.drug, &FORMULARY[0]));
    }

    #[test]
    fn the_schema_lists_the_formulary() {
        let schema = json::parse(&LocalAnaestheticCalculator.schema_json()).unwrap();
        let defs = |side: &str| schema.get(side).unwrap().get("$defs").unwrap().clone();
        let ids = Value::strings(FORMULARY.iter().map(|drug| drug.id));
        for side in ["input", "output"] {
            assert_eq!(
                defs(side).get("drug_id").unwrap().get("enum"),
                Some(&ids),
                "{side}"
            );
        }
    }
}
