//! The one error type that every calculator returns.
//!
//! An error always says what the clinician must change. It never carries a
//! partial answer: a calculation returns a complete result or a [`CalcError`].

use crate::json::Value;
use std::fmt;

/// The machine-readable reason for a refusal.
///
/// The text of each code is part of the JSON contract with the web page.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ErrorCode {
    /// The input is not valid JSON, or a field is missing, unknown or of the wrong type.
    InvalidInput,
    /// The patient weight is not a number from 5 to 120 kg.
    InvalidWeight,
    /// A dose names a drug that is not in the formulary.
    UnknownDrug,
    /// A dose has a strength that the formulary does not list for its drug.
    InvalidConcentration,
    /// A dose volume is not a number greater than zero.
    InvalidVolume,
    /// The answer to the 4-hour question does not agree with the list of doses.
    InconsistentHistory,
    /// No calculator has the requested id.
    UnknownCalculator,
    /// The exact arithmetic does not fit in 128 bits. The engine refuses and never rounds.
    ArithmeticOverflow,
}

impl ErrorCode {
    /// Returns the text of the code in JSON, for example `invalid_weight`.
    pub fn as_str(self) -> &'static str {
        match self {
            ErrorCode::InvalidInput => "invalid_input",
            ErrorCode::InvalidWeight => "invalid_weight",
            ErrorCode::UnknownDrug => "unknown_drug",
            ErrorCode::InvalidConcentration => "invalid_concentration",
            ErrorCode::InvalidVolume => "invalid_volume",
            ErrorCode::InconsistentHistory => "inconsistent_history",
            ErrorCode::UnknownCalculator => "unknown_calculator",
            ErrorCode::ArithmeticOverflow => "arithmetic_overflow",
        }
    }
}

/// A structured refusal: a code, the input field at fault and a plain-English message.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct CalcError {
    /// The machine-readable reason.
    pub code: ErrorCode,
    /// The path of the input field at fault, for example `prior_doses[0].volume_ml`.
    pub field: Option<String>,
    /// The message for the clinician.
    pub message: String,
}

impl CalcError {
    /// Creates an error about one input field.
    pub fn field(code: ErrorCode, field: impl Into<String>, message: impl Into<String>) -> Self {
        CalcError {
            code,
            field: Some(field.into()),
            message: message.into(),
        }
    }

    /// Creates an error about the whole request.
    pub fn general(code: ErrorCode, message: impl Into<String>) -> Self {
        CalcError {
            code,
            field: None,
            message: message.into(),
        }
    }

    /// Returns the error as a JSON object with `code`, `field` and `message`.
    pub fn to_json(&self) -> Value {
        Value::object([
            ("code", Value::string(self.code.as_str())),
            (
                "field",
                self.field.as_deref().map_or(Value::Null, Value::string),
            ),
            ("message", Value::string(&self.message)),
        ])
    }
}

impl fmt::Display for CalcError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}: {}", self.code.as_str(), self.message)
    }
}

impl std::error::Error for CalcError {}
