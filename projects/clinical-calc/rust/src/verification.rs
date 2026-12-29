//! The verification bundle: one JSON document with every specification, every
//! invariant and the interface reference, for the documentation page.

use crate::api_docs;
use crate::bdd_steps;
use crate::engine::{CalculatorRegistry, ENGINE_VERSION};
use crate::gherkin;
use crate::invariants;
use crate::json::Value;

/// The version of the shape of the bundle.
pub const SCHEMA_VERSION: usize = 1;

/// The bundle, and the reasons that the build must stop.
pub struct Bundle {
    /// The JSON document.
    pub json: Value,
    /// One line for each failed step, failed invariant or unreadable file.
    pub failures: Vec<String>,
}

/// Runs every specification and every invariant, and collects the results.
///
/// Each file is a pair of its name and its text. The order of the files does not
/// change the bundle.
pub fn build(files: &[(String, String)]) -> Bundle {
    let mut failures = Vec::new();
    let mut features = Vec::new();
    let mut files: Vec<_> = files.iter().collect();
    files.sort();
    for (file, source) in files {
        match gherkin::run(file, source, &bdd_steps::world_for) {
            Ok(result) => {
                failures.extend(result.failures());
                features.push(result);
            }
            Err(error) => failures.push(error),
        }
    }
    let registry = CalculatorRegistry::default();
    for calculator in registry.iter() {
        let id = calculator.metadata().id;
        if !features.iter().any(|feature| feature.calculator_id == id) {
            failures.push(format!("the calculator {id} has no specification"));
        }
    }

    let proofs = invariants::prove_all();
    for proof in proofs.iter().filter(|proof| !proof.passed) {
        failures.push(format!(
            "invariant {} failed: {}",
            proof.id,
            proof.counterexample.as_deref().unwrap_or("no case ran")
        ));
    }

    let scenarios = || features.iter().flat_map(|feature| &feature.scenarios);
    let steps = scenarios().map(|result| result.outcomes.len()).sum();
    let cases = proofs.iter().map(|proof| proof.cases_checked).sum();
    let json = Value::object([
        ("schema_version", Value::count(SCHEMA_VERSION)),
        (
            "generated_by",
            Value::string("//projects/clinical-calc/rust:verification_bundle"),
        ),
        ("engine_version", Value::string(ENGINE_VERSION)),
        (
            "summary",
            Value::object([
                ("features", Value::count(features.len())),
                ("scenarios", Value::count(scenarios().count())),
                ("steps", Value::count(steps)),
                ("invariants", Value::count(proofs.len())),
                ("invariant_cases_checked", Value::count(cases)),
                ("all_passed", Value::Bool(failures.is_empty())),
            ]),
        ),
        ("catalog", registry.catalog()),
        (
            "features",
            Value::array(features.iter().map(gherkin::FeatureResult::to_json)),
        ),
        ("invariant_method", Value::string(invariants::METHOD)),
        (
            "invariants",
            Value::array(proofs.iter().map(invariants::InvariantProofResult::to_json)),
        ),
        ("api_reference", api_docs::api_reference(&registry)),
    ]);
    Bundle { json, failures }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn file(name: &str, expected: &str) -> (String, String) {
        let source = format!(
            "@calculator:local_anaesthetic\nFeature: F\nScenario: S\n\
             Given the patient weighs 70 kg\n\
             When the calculator works out the volumes\n\
             Then the largest weight-based volume of 1% Lidocaine is {expected} ml\n"
        );
        (name.to_owned(), source)
    }

    #[test]
    fn the_bundle_does_not_depend_on_the_order_of_files() {
        let files = [file("a.feature", "21.00"), file("b.feature", "21.00")];
        let bundle = build(&files);
        assert_eq!(bundle.failures, Vec::<String>::new());
        let [a, b] = files;
        assert_eq!(build(&[b, a]).json, bundle.json);
    }

    #[test]
    fn a_failure_reaches_the_bundle() {
        for files in [
            vec![file("a.feature", "31.50")],
            vec![
                file("a.feature", "21.00"),
                ("b.feature".to_owned(), "nonsense".to_owned()),
            ],
            vec![],
        ] {
            let bundle = build(&files);
            assert_eq!(bundle.failures.len(), 1, "{:?}", bundle.failures);
            let summary = bundle.json.get("summary").unwrap();
            assert_eq!(summary.get("all_passed").unwrap().as_bool(), Some(false));
        }
    }
}
