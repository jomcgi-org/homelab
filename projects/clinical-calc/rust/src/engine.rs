//! The contract for every calculator, and the registry that finds one by its id.
//!
//! A new calculator implements [`ClinicalCalculator`] and joins the list in
//! [`CalculatorRegistry::default`]. The WebAssembly functions, the catalogue and
//! the Gherkin runner need no change to their interface.

use crate::error::{CalcError, ErrorCode};
use crate::json::Value;
use crate::local_anaesthetic::LocalAnaestheticCalculator;

/// The version of the engine, in the catalogue and in the verification bundle.
pub const ENGINE_VERSION: &str = "0.1.0";

/// A published source that a clinician can read.
#[derive(Clone, Copy, Debug)]
pub struct Reference {
    /// The title of the publication.
    pub title: &'static str,
    /// The body that publishes it.
    pub publisher: &'static str,
    /// The web address.
    pub url: &'static str,
}

/// What a calculator is, for whom, and what it does not do.
#[derive(Clone, Copy, Debug)]
pub struct CalculatorMetadata {
    /// The permanent id, for example `local_anaesthetic`.
    pub id: &'static str,
    /// The full name.
    pub name: &'static str,
    /// The name for a menu or a tab.
    pub short_name: &'static str,
    /// The clinical area, for grouping.
    pub category: &'static str,
    /// The version of the clinical rules.
    pub version: &'static str,
    /// One or two sentences about the result.
    pub summary: &'static str,
    /// The clinical rules and the model behind them, in plain English.
    pub clinical_basis: &'static str,
    /// The limits that a clinician must know before use.
    pub warnings: &'static [&'static str],
    /// The published sources.
    pub references: &'static [Reference],
    /// The statement of responsibility.
    pub disclaimer: &'static str,
    /// The address for clinical feedback.
    pub feedback_email: &'static str,
}

impl CalculatorMetadata {
    /// Returns the metadata as a JSON object with one key for each field.
    pub fn to_json(&self) -> Value {
        Value::object([
            ("id", Value::string(self.id)),
            ("name", Value::string(self.name)),
            ("short_name", Value::string(self.short_name)),
            ("category", Value::string(self.category)),
            ("version", Value::string(self.version)),
            ("summary", Value::string(self.summary)),
            ("clinical_basis", Value::string(self.clinical_basis)),
            ("warnings", Value::strings(self.warnings)),
            (
                "references",
                Value::array(self.references.iter().map(|reference| {
                    Value::object([
                        ("title", Value::string(reference.title)),
                        ("publisher", Value::string(reference.publisher)),
                        ("url", Value::string(reference.url)),
                    ])
                })),
            ),
            ("disclaimer", Value::string(self.disclaimer)),
            ("feedback_email", Value::string(self.feedback_email)),
        ])
    }
}

/// Where a reader finds the Rust code of a calculator.
#[derive(Clone, Copy, Debug)]
pub struct RustInterfaceDoc {
    /// The module, for example `local_anaesthetic`.
    pub module: &'static str,
    /// The type that implements [`ClinicalCalculator`].
    pub calculator_type: &'static str,
    /// The type of a checked request.
    pub input_type: &'static str,
    /// The type of an exact result.
    pub output_type: &'static str,
    /// The function that calculates the result.
    pub entry_point: &'static str,
}

impl RustInterfaceDoc {
    /// Returns the names as a JSON object with one key for each field.
    pub fn to_json(&self) -> Value {
        Value::object([
            ("module", Value::string(self.module)),
            ("calculator_type", Value::string(self.calculator_type)),
            ("input_type", Value::string(self.input_type)),
            ("output_type", Value::string(self.output_type)),
            ("entry_point", Value::string(self.entry_point)),
        ])
    }
}

/// One clinical calculator.
///
/// An implementation is a pure function of its input: no clock, no network and
/// no stored state. It uses [`crate::rational::Rational`] for each clinical
/// value, and it returns an error when it cannot give a safe answer.
pub trait ClinicalCalculator {
    /// Returns the name, warnings and sources of the calculator.
    fn metadata(&self) -> CalculatorMetadata;

    /// Returns a JSON object with the JSON Schemas `input` and `output`.
    fn schema_json(&self) -> String;

    /// Returns the fixed tables that a page needs before the first calculation,
    /// for example a formulary. The default is an empty object.
    fn reference_data(&self) -> Value {
        Value::object([])
    }

    /// Checks `input_json`, calculates, and returns the result as JSON.
    ///
    /// The input and the result follow [`ClinicalCalculator::schema_json`].
    fn evaluate_json(&self, input_json: &str) -> Result<String, CalcError>;

    /// Returns the names of the Rust items behind the calculator.
    fn rust_interface_doc(&self) -> RustInterfaceDoc;
}

/// The calculators that a build offers, in display order.
pub struct CalculatorRegistry {
    calculators: Vec<Box<dyn ClinicalCalculator>>,
}

impl Default for CalculatorRegistry {
    /// Returns the registry of the published build. Add a new calculator here.
    fn default() -> Self {
        CalculatorRegistry {
            calculators: vec![Box::new(LocalAnaestheticCalculator)],
        }
    }
}

impl CalculatorRegistry {
    /// Returns a registry with no calculators.
    pub fn empty() -> Self {
        CalculatorRegistry {
            calculators: Vec::new(),
        }
    }

    /// Adds a calculator.
    ///
    /// # Panics
    ///
    /// Panics if a calculator with the same id is present, because a request
    /// must never reach the wrong calculator.
    pub fn register(&mut self, calculator: Box<dyn ClinicalCalculator>) {
        let id = calculator.metadata().id;
        assert!(self.get(id).is_none(), "duplicate calculator id {id}");
        self.calculators.push(calculator);
    }

    /// Returns the calculator with this id.
    pub fn get(&self, id: &str) -> Option<&dyn ClinicalCalculator> {
        self.iter()
            .find(|calculator| calculator.metadata().id == id)
    }

    /// Returns the calculators in display order.
    pub fn iter(&self) -> impl Iterator<Item = &dyn ClinicalCalculator> {
        self.calculators.iter().map(Box::as_ref)
    }

    /// Runs the calculator `id` on `input_json`.
    pub fn evaluate_json(&self, id: &str, input_json: &str) -> Result<String, CalcError> {
        self.get(id)
            .ok_or_else(|| {
                CalcError::general(
                    ErrorCode::UnknownCalculator,
                    format!("There is no calculator with the id \"{id}\"."),
                )
            })?
            .evaluate_json(input_json)
    }

    /// Returns the catalogue: each calculator with its metadata, tables and schemas.
    pub fn catalog(&self) -> Value {
        Value::object([
            ("engine_version", Value::string(ENGINE_VERSION)),
            (
                "calculators",
                Value::array(self.iter().map(|calculator| {
                    let schema = crate::json::parse(&calculator.schema_json())
                        .expect("a calculator returns its schema as valid JSON");
                    let Value::Object(mut entry) = calculator.metadata().to_json() else {
                        unreachable!("metadata is an object")
                    };
                    entry.push(("reference_data".to_owned(), calculator.reference_data()));
                    entry.push(("schema".to_owned(), schema));
                    entry.push((
                        "rust_interface".to_owned(),
                        calculator.rust_interface_doc().to_json(),
                    ));
                    Value::Object(entry)
                })),
            ),
        ])
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_catalogue_describes_the_calculator() {
        let catalog = CalculatorRegistry::default().catalog();
        let calculators = catalog.get("calculators").unwrap().as_array().unwrap();
        assert_eq!(calculators.len(), 1);
        let entry = &calculators[0];
        assert_eq!(entry.get("id").unwrap().as_str(), Some("local_anaesthetic"));
        assert_eq!(
            entry.get("feedback_email").unwrap().as_str(),
            Some("annawilkinson@doctors.org.uk")
        );
        for key in ["reference_data", "schema", "rust_interface"] {
            assert!(entry.get(key).is_some(), "{key}");
        }
    }

    #[test]
    fn an_unknown_id_is_refused() {
        let error = CalculatorRegistry::default()
            .evaluate_json("ibuprofen", "{}")
            .unwrap_err();
        assert_eq!(error.code, ErrorCode::UnknownCalculator);
    }

    #[test]
    #[should_panic(expected = "duplicate calculator id local_anaesthetic")]
    fn a_duplicate_id_is_refused() {
        CalculatorRegistry::default().register(Box::new(LocalAnaestheticCalculator));
    }
}
