//! The verification bundle: one JSON document with every specification, every
//! invariant, every formal proof and the interface reference, for the
//! documentation page.
//!
//! The scenarios and the invariants run here. The proofs do not: the Lean 4 build
//! writes a certificate, and [`build`] checks it before it copies the theorems.

use crate::api_docs;
use crate::bdd_steps;
use crate::engine::{CalculatorRegistry, ENGINE_VERSION};
use crate::gherkin;
use crate::invariants;
use crate::json::{self, Value};

/// The version of the shape of the bundle.
pub const SCHEMA_VERSION: usize = 1;

/// What the formal proofs cover, and which checks connect them to the calculator.
pub const TRUST_BOUNDARY: &str =
    "Lean 4's kernel proves these nine theorems for a mathematical model of the calculator. Each \
     theorem holds under its stated conditions. No proof covers the Rust source or the \
     WebAssembly file. CI tests agreement with the model: the BDD scenarios run on the \
     WebAssembly file, a differential test compares its volumes, masses, shares, percentages, \
     limit status and refusal codes against the Lean model, mutation tests show that the safety \
     checks find a broken calculation, and a source lock on rational.rs and local_anaesthetic.rs \
     fails on non-test edits until the model is reviewed and the lock is updated.";

/// The only axioms that a Lean 4 proof certificate may permit or use.
const ALLOWED_AXIOMS: [&str; 3] = ["propext", "Classical.choice", "Quot.sound"];

/// The expected theorems in order: permanent id and full Lean symbol.
const EXPECTED_THEOREMS: [(&str, &str); 9] = [
    (
        "conservative_floor_safety",
        "ClinicalCalc.LocalAnaesthetic.conservative_floor_safety",
    ),
    (
        "exact_conservation",
        "ClinicalCalc.LocalAnaesthetic.exact_conservation",
    ),
    (
        "commutativity",
        "ClinicalCalc.LocalAnaesthetic.commutativity",
    ),
    (
        "monotonicity",
        "ClinicalCalc.LocalAnaesthetic.monotonicity",
    ),
    (
        "non_negativity",
        "ClinicalCalc.LocalAnaesthetic.non_negativity",
    ),
    (
        "dose_removal",
        "ClinicalCalc.LocalAnaesthetic.dose_removal",
    ),
    (
        "weight_domain",
        "ClinicalCalc.LocalAnaesthetic.weight_domain",
    ),
    (
        "zero_float_exactness",
        "ClinicalCalc.LocalAnaesthetic.zero_float_exactness",
    ),
    (
        "i128_overflow_freedom",
        "ClinicalCalc.LocalAnaesthetic.i128_overflow_freedom",
    ),
];

/// The bundle, and the reasons that the build must stop.
pub struct Bundle {
    /// The JSON document.
    pub json: Value,
    /// One line for each failed step, failed invariant, refused proof or unreadable file.
    pub failures: Vec<String>,
}

/// Runs every specification and every invariant, and collects the results.
///
/// Each file is a pair of its name and its text. The order of the files does not
/// change the bundle. `certificate` is the JSON text of the Lean proof certificate.
pub fn build(files: &[(String, String)], certificate: &str) -> Bundle {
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

    let formal_proofs = formal_proofs(certificate).unwrap_or_else(|faults| {
        let faults = faults.iter();
        failures.extend(faults.map(|fault| format!("proof certificate: {fault}")));
        Value::Null
    });
    let theorems = formal_proofs.get("theorems").and_then(Value::as_array);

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
                (
                    "formal_theorems",
                    Value::count(theorems.map_or(0, <[Value]>::len)),
                ),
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
        ("formal_proofs", formal_proofs),
        ("api_reference", api_docs::api_reference(&registry)),
    ]);
    Bundle { json, failures }
}

/// Checks a proof certificate. Returns its known fields, or each fault in it.
fn formal_proofs(certificate: &str) -> Result<Value, Vec<String>> {
    let root = json::parse(certificate).map_err(|error| vec![error])?;
    let mut faults = Vec::new();

    let prover = text(&root, "prover", "$", &mut faults);
    if !prover.trim().is_empty() && prover != "Lean 4" {
        faults.push(format!("$.prover is {prover:?}, expected \"Lean 4\""));
    }
    let prover_version = text(&root, "prover_version", "$", &mut faults);
    if root.get("sorry_free").and_then(Value::as_bool) != Some(true) {
        faults.push("$.sorry_free is not true".to_owned());
    }
    let allowed = strings(&root, "allowed_axioms", "$", &mut faults);
    let mut seen_allowed = Vec::new();
    for &axiom in &allowed {
        if seen_allowed.contains(&axiom) {
            faults.push(format!("$.allowed_axioms repeats {axiom:?}"));
        } else {
            seen_allowed.push(axiom);
        }
        if !ALLOWED_AXIOMS.contains(&axiom) {
            faults.push(format!("$.allowed_axioms has unexpected axiom {axiom:?}"));
        }
    }
    for &expected in &ALLOWED_AXIOMS {
        if !seen_allowed.contains(&expected) {
            faults.push(format!("$.allowed_axioms is missing {expected:?}"));
        }
    }

    let mut modules = Vec::new();
    for (at, module) in rows(&root, "modules", &mut faults) {
        let path = text(module, "path", &at, &mut faults);
        let sha256 = text(module, "sha256", &at, &mut faults);
        let hex = |c: char| matches!(c, '0'..='9' | 'a'..='f');
        if sha256.len() != 64 || !sha256.chars().all(hex) {
            faults.push(format!("{at}.sha256 is not a SHA-256 digest"));
        }
        modules.push(Value::object([
            ("path", Value::string(path)),
            ("sha256", Value::string(sha256)),
        ]));
    }

    let mut ids = Vec::new();
    let mut symbols = Vec::new();
    let mut theorems = Vec::new();
    let theorem_rows = rows(&root, "theorems", &mut faults);
    if theorem_rows.len() != EXPECTED_THEOREMS.len() {
        faults.push(format!(
            "$.theorems has {} items, expected {}",
            theorem_rows.len(),
            EXPECTED_THEOREMS.len()
        ));
    }
    for (index, (at, theorem)) in theorem_rows.into_iter().enumerate() {
        let fields = [
            "id",
            "name",
            "symbol",
            "plain_english_claim",
            "mathematical_statement",
            "lean_type",
        ]
        .map(|key| (key, text(theorem, key, &at, &mut faults)));
        let id = fields[0].1;
        let symbol = fields[2].1;
        if ids.contains(&id) {
            faults.push(format!("{at}.id repeats {id:?}"));
        }
        ids.push(id);
        if symbols.contains(&symbol) {
            faults.push(format!("{at}.symbol repeats {symbol:?}"));
        }
        symbols.push(symbol);
        if let Some(&(expected_id, expected_symbol)) = EXPECTED_THEOREMS.get(index) {
            if id != expected_id || symbol != expected_symbol {
                faults.push(format!(
                    "{at} is ({id:?}, {symbol:?}), expected ({expected_id:?}, {expected_symbol:?})"
                ));
            }
        }
        let axioms = strings(theorem, "axioms", &at, &mut faults);
        for axiom in axioms.iter().filter(|axiom| !ALLOWED_AXIOMS.contains(axiom)) {
            faults.push(format!("{at} ({id}) uses the axiom {axiom:?}"));
        }
        if theorem.get("passed").and_then(Value::as_bool) != Some(true) {
            faults.push(format!("{at} ({id}) did not pass"));
        }
        let [id, name, symbol, claim, statement, lean_type] =
            fields.map(|(key, value)| (key, Value::string(value)));
        theorems.push(Value::object([
            id,
            name,
            symbol,
            claim,
            statement,
            lean_type,
            ("axioms", Value::strings(axioms)),
            ("passed", Value::Bool(true)),
        ]));
    }

    if !faults.is_empty() {
        return Err(faults);
    }
    Ok(Value::object([
        ("prover", Value::string(prover)),
        ("prover_version", Value::string(prover_version)),
        ("sorry_free", Value::Bool(true)),
        ("allowed_axioms", Value::strings(allowed)),
        ("trust_boundary", Value::string(TRUST_BOUNDARY)),
        ("modules", Value::Array(modules)),
        ("theorems", Value::Array(theorems)),
    ]))
}

/// Returns a text that is not blank. `at` is the path of `value`, for a fault.
fn text<'a>(value: &'a Value, key: &str, at: &str, faults: &mut Vec<String>) -> &'a str {
    let found = value.get(key).and_then(Value::as_str).unwrap_or_default();
    if found.trim().is_empty() {
        faults.push(format!("{at}.{key} is not a text with content"));
    }
    found
}

/// Returns an array of texts that are not blank. The array can be empty.
fn strings<'a>(value: &'a Value, key: &str, at: &str, faults: &mut Vec<String>) -> Vec<&'a str> {
    let items = value.get(key).and_then(Value::as_array);
    let found: Option<Vec<&str>> = items.and_then(|items| {
        let texts = items.iter().map(Value::as_str);
        texts
            .map(|text| text.filter(|text| !text.trim().is_empty()))
            .collect()
    });
    found.unwrap_or_else(|| {
        faults.push(format!("{at}.{key} is not an array of texts"));
        Vec::new()
    })
}

/// Returns the items of an array that must not be empty, each with its path.
fn rows<'a>(root: &'a Value, key: &str, faults: &mut Vec<String>) -> Vec<(String, &'a Value)> {
    let items = root.get(key).and_then(Value::as_array).unwrap_or_default();
    if items.is_empty() {
        faults.push(format!("$.{key} is not an array with items"));
    }
    let paths = items.iter().enumerate();
    paths
        .map(|(index, item)| (format!("$.{key}[{index}]"), item))
        .collect()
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

    fn valid_certificate() -> String {
        let theorems: Vec<String> = EXPECTED_THEOREMS
            .iter()
            .map(|(id, symbol)| {
                format!(
                    r#"{{
                        "id": "{id}",
                        "name": "Theorem {id}",
                        "symbol": "{symbol}",
                        "plain_english_claim": "Claim for {id}.",
                        "mathematical_statement": "stmt({id})",
                        "lean_type": "∀ x, True",
                        "axioms": ["propext"],
                        "passed": true
                    }}"#
                )
            })
            .collect();
        format!(
            r#"{{
                "prover": "Lean 4",
                "prover_version": "4.37.1",
                "sorry_free": true,
                "allowed_axioms": ["propext", "Classical.choice", "Quot.sound"],
                "modules": [{{
                    "path": "ClinicalCalc/Theorems.lean",
                    "sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
                }}],
                "theorems": [{}]
            }}"#,
            theorems.join(",\n")
        )
    }

    /// The failures for the certificate with one text replaced.
    fn refused(from: &str, to: &str) -> Vec<String> {
        let cert = valid_certificate();
        assert_eq!(cert.matches(from).count(), 1, "{from}");
        refused_raw(&cert.replace(from, to))
    }

    fn refused_raw(certificate: &str) -> Vec<String> {
        let bundle = build(&[file("a.feature", "21.00")], certificate);
        if !bundle.failures.is_empty() {
            let summary = bundle.json.get("summary").unwrap();
            assert_eq!(summary.get("all_passed").unwrap().as_bool(), Some(false));
            assert_eq!(summary.get("formal_theorems"), Some(&Value::count(0)));
            assert_eq!(bundle.json.get("formal_proofs"), Some(&Value::Null));
        }
        bundle.failures
    }

    #[test]
    fn a_valid_certificate_is_in_the_bundle() {
        let cert = valid_certificate();
        let bundle = build(&[file("a.feature", "21.00")], &cert);
        assert_eq!(bundle.failures, Vec::<String>::new());
        let proofs = bundle.json.get("formal_proofs").unwrap();
        let source = json::parse(&cert).unwrap();
        for key in [
            "prover",
            "prover_version",
            "sorry_free",
            "allowed_axioms",
            "modules",
            "theorems",
        ] {
            assert_eq!(proofs.get(key), source.get(key), "{key}");
        }
        assert_eq!(
            proofs.get("trust_boundary"),
            Some(&Value::string(TRUST_BOUNDARY))
        );
        let summary = bundle.json.get("summary").unwrap();
        assert_eq!(summary.get("formal_theorems"), Some(&Value::count(9)));
        // A theorem can need no axiom.
        let empty_axioms = cert.replacen(r#""axioms": ["propext"]"#, r#""axioms": []"#, 1);
        assert_eq!(refused_raw(&empty_axioms), Vec::<String>::new());
    }

    #[test]
    fn a_certificate_with_sorry_is_refused() {
        assert_eq!(
            refused(r#""sorry_free": true"#, r#""sorry_free": false"#),
            ["proof certificate: $.sorry_free is not true"]
        );
    }

    #[test]
    fn an_axiom_that_is_not_allowed_is_refused() {
        let cert = valid_certificate();
        for axiom in ["sorryAx", "Lean.ofReduceBool", "Custom.cheat"] {
            let bad = cert.replacen(
                r#""axioms": ["propext"]"#,
                &format!(r#""axioms": ["propext", "{axiom}"]"#),
                1,
            );
            assert_eq!(
                refused_raw(&bad),
                [format!(
                    "proof certificate: $.theorems[0] (conservative_floor_safety) uses the axiom {axiom:?}"
                )]
            );
        }
        // Adding an invented axiom to both allowed_axioms and a theorem must still fail.
        let invented = cert
            .replace(
                r#""allowed_axioms": ["propext", "Classical.choice", "Quot.sound"]"#,
                r#""allowed_axioms": ["propext", "Classical.choice", "Quot.sound", "Custom.cheat"]"#,
            )
            .replacen(
                r#""axioms": ["propext"]"#,
                r#""axioms": ["propext", "Custom.cheat"]"#,
                1,
            );
        let faults = refused_raw(&invented);
        assert!(
            faults
                .iter()
                .any(|f| f.contains(r#"$.allowed_axioms has unexpected axiom "Custom.cheat""#)),
            "{faults:?}"
        );
        assert!(
            faults
                .iter()
                .any(|f| f.contains(r#"uses the axiom "Custom.cheat""#)),
            "{faults:?}"
        );
        // Duplicate or missing entries in allowed_axioms fail.
        assert!(!refused(
            r#""allowed_axioms": ["propext", "Classical.choice", "Quot.sound"]"#,
            r#""allowed_axioms": ["propext", "propext", "Classical.choice", "Quot.sound"]"#
        )
        .is_empty());
        assert!(!refused(
            r#""allowed_axioms": ["propext", "Classical.choice", "Quot.sound"]"#,
            r#""allowed_axioms": ["propext", "Quot.sound"]"#
        )
        .is_empty());
    }

    #[test]
    fn a_failed_theorem_is_refused() {
        let cert = valid_certificate().replacen(r#""passed": true"#, r#""passed": false"#, 1);
        assert_eq!(
            refused_raw(&cert),
            ["proof certificate: $.theorems[0] (conservative_floor_safety) did not pass"]
        );
    }

    #[test]
    fn wrong_prover_or_theorem_manifest_is_refused() {
        assert_eq!(
            refused(r#""prover": "Lean 4""#, r#""prover": "Other""#),
            [r#"proof certificate: $.prover is "Other", expected "Lean 4""#]
        );
        // Substituted theorem id / symbol fails.
        assert!(!refused(
            r#""id": "conservative_floor_safety""#,
            r#""id": "other_theorem""#
        )
        .is_empty());
        // Duplicate symbol with different id fails.
        let dup_symbol = valid_certificate().replace(
            r#""symbol": "ClinicalCalc.LocalAnaesthetic.exact_conservation""#,
            r#""symbol": "ClinicalCalc.LocalAnaesthetic.conservative_floor_safety""#,
        );
        let faults = refused_raw(&dup_symbol);
        assert!(
            faults
                .iter()
                .any(|f| f.contains(r#"$.theorems[1].symbol repeats"#)),
            "{faults:?}"
        );
        // Reordered theorems fail.
        let swapped = valid_certificate()
            .replace("conservative_floor_safety", "__TMP__")
            .replace("exact_conservation", "conservative_floor_safety")
            .replace("__TMP__", "exact_conservation");
        assert!(!refused_raw(&swapped).is_empty());
        // Missing theorem fails.
        let cert = valid_certificate();
        let last_start = cert.rfind(r#""id": "i128_overflow_freedom""#).unwrap();
        let brace = cert[..last_start].rfind('{').unwrap();
        let comma = cert[..brace].rfind(',').unwrap();
        let end = cert.rfind(']').unwrap();
        let truncated = format!("{}{}", &cert[..comma], &cert[end..]);
        assert!(
            refused_raw(&truncated)
                .iter()
                .any(|f| f.contains("$.theorems has 8 items, expected 9"))
        );
    }

    #[test]
    fn an_incomplete_certificate_is_refused() {
        let cert = valid_certificate();
        for (from, to) in [
            (r#""Lean 4""#, r#""""#),
            (r#""4.37.1""#, "4"),
            (r#""sorry_free": true,"#, ""),
            (
                r#"["propext", "Classical.choice", "Quot.sound"]"#,
                "[]",
            ),
            (r#""Quot.sound""#, "1"),
            (r#""modules": ["#, r#""modules": [], "other": ["#),
            (r#""path""#, r#""file""#),
            (r#"0123456789abcdef""#, r#"""#),
            (r#""theorems": ["#, r#""theorems": [], "other": ["#),
            (
                r#""id": "conservative_floor_safety""#,
                r#""id": " ""#,
            ),
            (r#""name": "Theorem conservative_floor_safety""#, r#""title": "x""#),
            (
                r#""symbol": "ClinicalCalc.LocalAnaesthetic.conservative_floor_safety""#,
                r#""title": "x""#,
            ),
            (
                r#""plain_english_claim": "Claim for conservative_floor_safety.""#,
                r#""title": "x""#,
            ),
            (r#""stmt(conservative_floor_safety)""#, "null"),
            (r#""theorems""#, r#""modules""#),
        ] {
            assert!(!refused(from, to).is_empty(), "{from}");
        }
        assert!(
            !refused_raw(&cert.replacen(r#""lean_type": "∀ x, True""#, r#""lean_type": " ""#, 1))
                .is_empty()
        );
        assert!(
            !refused_raw(&cert.replacen(r#""axioms": ["propext"],"#, "", 1)).is_empty()
        );
        assert!(
            !refused_raw(&cert.replacen(r#""passed": true"#, r#""passed": "true""#, 1))
                .is_empty()
        );
    }

    #[test]
    fn the_bundle_does_not_depend_on_the_order_of_files() {
        let cert = valid_certificate();
        let files = [file("a.feature", "21.00"), file("b.feature", "21.00")];
        let bundle = build(&files, &cert);
        assert_eq!(bundle.failures, Vec::<String>::new());
        let [a, b] = files;
        assert_eq!(build(&[b, a], &cert).json, bundle.json);
    }

    #[test]
    fn a_failure_reaches_the_bundle() {
        let cert = valid_certificate();
        for files in [
            vec![file("a.feature", "31.50")],
            vec![
                file("a.feature", "21.00"),
                ("b.feature".to_owned(), "nonsense".to_owned()),
            ],
            vec![],
        ] {
            let bundle = build(&files, &cert);
            assert_eq!(bundle.failures.len(), 1, "{:?}", bundle.failures);
            let summary = bundle.json.get("summary").unwrap();
            assert_eq!(summary.get("all_passed").unwrap().as_bool(), Some(false));
        }
    }
}
