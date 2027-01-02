//! Writes the verification bundle, or fails when a scenario, an invariant or a proof fails.
//!
//! Usage: `generate_verification_bundle --proof-certificate <certificate.json>
//! <output.json> <file.feature>...`

use clinical_calc::verification;
use std::process::ExitCode;

const USAGE: &str = "usage: generate_verification_bundle --proof-certificate <certificate.json> \
                     <output.json> <file.feature>...";

fn main() -> ExitCode {
    match run() {
        Ok(()) => ExitCode::SUCCESS,
        Err(error) => {
            eprintln!("{error}");
            ExitCode::FAILURE
        }
    }
}

fn read(path: &str) -> Result<String, String> {
    std::fs::read_to_string(path).map_err(|error| format!("{path}: {error}"))
}

fn run() -> Result<(), String> {
    let mut arguments = std::env::args().skip(1);
    if arguments.next().as_deref() != Some("--proof-certificate") {
        return Err(USAGE.to_owned());
    }
    let certificate = read(&arguments.next().ok_or(USAGE)?)?;
    let output = arguments.next().ok_or(USAGE)?;
    let mut files = Vec::new();
    for path in arguments {
        let source = read(&path)?;
        let name = path.rsplit('/').next().unwrap_or(&path).to_owned();
        files.push((name, source));
    }
    let bundle = verification::build(&files, &certificate);
    if !bundle.failures.is_empty() {
        return Err(format!(
            "The verification failed, so there is no bundle:\n{}",
            bundle.failures.join("\n")
        ));
    }
    std::fs::write(&output, bundle.json.to_pretty_string())
        .map_err(|error| format!("{output}: {error}"))
}
