//! Runs every specification file. An unknown, skipped or false step fails the test.

use clinical_calc::{bdd_steps, gherkin};

#[test]
fn every_scenario_passes() {
    let files = std::env::var("FEATURE_FILES").expect("Bazel sets FEATURE_FILES");
    let mut scenarios = 0;
    let mut failures = Vec::new();
    for path in files.split_whitespace() {
        let source = std::fs::read_to_string(path).expect(path);
        let file = path.rsplit('/').next().unwrap();
        match gherkin::run(file, &source, &bdd_steps::world_for) {
            Ok(result) => {
                scenarios += result.scenarios.len();
                failures.extend(result.failures());
            }
            Err(error) => failures.push(error),
        }
    }
    assert!(failures.is_empty(), "\n{}", failures.join("\n"));
    assert_eq!(files.split_whitespace().count(), 4, "{files}");
    assert!(scenarios >= 30, "only {scenarios} scenarios ran");
}
