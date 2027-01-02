//! An exact clinical calculation engine with no external dependency.
//!
//! The same source gives two products. The WebAssembly module serves the web
//! page through [`wasm_abi`]. The generator of the verification bundle runs every
//! Gherkin scenario ([`gherkin`]) and every invariant ([`invariants`]) against
//! that same source. It also checks the certificate of the Lean 4 proofs
//! ([`verification`]). The build stops when one of them fails.

#![deny(missing_docs)]
#![deny(unsafe_code)]

pub mod api_docs;
pub mod bdd_steps;
pub mod engine;
pub mod error;
pub mod gherkin;
pub mod invariants;
pub mod json;
pub mod local_anaesthetic;
pub mod rational;
pub mod verification;
pub mod wasm_abi;
