//! A complete small calculator, to copy as a start. It converts a dose to a volume.
//!
//! It is not in the published registry. This test keeps the example correct.

use clinical_calc::engine::{
    CalculatorMetadata, CalculatorRegistry, ClinicalCalculator, RustInterfaceDoc,
};
use clinical_calc::error::{CalcError, ErrorCode};
use clinical_calc::json::{self, Value};
use clinical_calc::rational::Rational;
use clinical_calc::wasm_abi;

struct DoseToVolume;

/// Reads a field as an exact number greater than zero, or refuses it by name.
fn positive(input: &Value, field: &str) -> Result<Rational, CalcError> {
    input
        .get(field)
        .and_then(Value::as_str)
        .and_then(|text| Rational::parse_decimal(text).ok())
        .filter(Rational::is_positive)
        .ok_or_else(|| {
            CalcError::field(
                ErrorCode::InvalidInput,
                field,
                format!("Please enter a number greater than 0 for {field}"),
            )
        })
}

impl ClinicalCalculator for DoseToVolume {
    fn metadata(&self) -> CalculatorMetadata {
        CalculatorMetadata {
            id: "dose_to_volume",
            name: "Dose to volume",
            short_name: "Volume",
            category: "Example",
            version: "1.0.0",
            summary: "Converts a dose in mg to a volume in ml.",
            clinical_basis: "volume = dose / strength",
            warnings: &["This is an example for developers."],
            references: &[],
            disclaimer: "Not for clinical use.",
            feedback_email: "annawilkinson@doctors.org.uk",
        }
    }

    fn schema_json(&self) -> String {
        r#"{
            "input": {"type": "object", "required": ["dose_mg", "mg_per_ml"]},
            "output": {"type": "object", "required": ["volume_ml"]}
        }"#
        .to_owned()
    }

    fn evaluate_json(&self, input_json: &str) -> Result<String, CalcError> {
        let input = json::parse(input_json)
            .map_err(|error| CalcError::general(ErrorCode::InvalidInput, error))?;
        let volume = positive(&input, "dose_mg")?.div(positive(&input, "mg_per_ml")?)?;
        // A volume to give is always cut, and never rounded up.
        let result = Value::object([("volume_ml", Value::string(volume.floor_hundredths()?))]);
        Ok(result.to_string())
    }

    fn rust_interface_doc(&self) -> RustInterfaceDoc {
        RustInterfaceDoc {
            module: "dose_to_volume",
            calculator_type: "DoseToVolume",
            input_type: "Value",
            output_type: "Value",
            entry_point: "evaluate_json",
        }
    }
}

#[test]
fn a_registered_calculator_works_through_the_same_interface() {
    let mut registry = CalculatorRegistry::default();
    registry.register(Box::new(DoseToVolume));

    let answer =
        |input: &str| wasm_abi::evaluate_response(&registry, b"dose_to_volume", input.as_bytes());
    assert_eq!(
        answer(r#"{"dose_mg": "20", "mg_per_ml": "3"}"#),
        r#"{"ok":true,"result":{"volume_ml":"6.66"}}"#
    );
    assert_eq!(
        answer(r#"{"dose_mg": "20", "mg_per_ml": "0"}"#),
        r#"{"ok":false,"error":{"code":"invalid_input","field":"mg_per_ml","message":"Please enter a number greater than 0 for mg_per_ml"}}"#
    );
    let catalog = wasm_abi::catalog_response(&registry);
    assert!(catalog.contains("local_anaesthetic") && catalog.contains("dose_to_volume"));
}
