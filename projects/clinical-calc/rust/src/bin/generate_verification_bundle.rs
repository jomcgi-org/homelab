//! Writes the verification bundle, or fails when a scenario or an invariant fails.
//!
//! Usage: `generate_verification_bundle <output.json> <file.feature>...`

use clinical_calc::verification;
use std::process::ExitCode;

fn main() -> ExitCode {
    match run() {
        Ok(()) => ExitCode::SUCCESS,
        Err(error) => {
            eprintln!("{error}");
            ExitCode::FAILURE
        }
    }
}

fn run() -> Result<(), String> {
    let mut arguments = std::env::args().skip(1);
    let output = arguments
        .next()
        .ok_or("usage: generate_verification_bundle <output.json> <file.feature>...")?;
    let mut files = Vec::new();
    for path in arguments {
        let source = std::fs::read_to_string(&path).map_err(|error| format!("{path}: {error}"))?;
        let name = path.rsplit('/').next().unwrap_or(&path).to_owned();
        files.push((name, source));
    }
    let bundle = verification::build(&files);
    if !bundle.failures.is_empty() {
        return Err(format!(
            "The verification failed, so there is no bundle:\n{}",
            bundle.failures.join("\n")
        ));
    }
    std::fs::write(&output, bundle.json.to_pretty_string())
        .map_err(|error| format!("{output}: {error}"))
}
