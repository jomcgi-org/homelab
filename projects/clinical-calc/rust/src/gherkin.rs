//! A strict reader and runner for plain-English Gherkin specifications.
//!
//! It reads `Feature`, `Background`, `Scenario`, `Scenario Outline` with
//! `Examples`, the steps `Given`, `When`, `Then`, `And` and `But`, data tables,
//! tags, comments and free descriptions. A line that it does not understand is an
//! error, and a step that no calculator knows is a failure. Nothing is ignored.

use crate::json::Value;

/// The part of a scenario that a step belongs to. `And` and `But` take the kind of the step before.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum StepKind {
    /// The state before the calculation.
    Given,
    /// An action of the clinician.
    When,
    /// An expected result.
    Then,
}

/// One step of a scenario.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Step {
    /// The word in the file: `Given`, `When`, `Then`, `And` or `But`.
    pub keyword: String,
    /// The part of the scenario.
    pub kind: StepKind,
    /// The text after the keyword.
    pub text: String,
    /// The rows of the data table below the step, with the header row first.
    pub table: Vec<Vec<String>>,
    /// The line in the file.
    pub line: usize,
    /// True for a step of the `Background`.
    pub from_background: bool,
}

/// One scenario, or one row of the examples of an outline.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Scenario {
    /// The title, with the values of the example filled in.
    pub title: String,
    /// The free text below the title.
    pub description: String,
    /// The tags of the scenario, with their `@`.
    pub tags: Vec<String>,
    /// The column names and values of the example, for a row of an outline.
    pub example: Vec<(String, String)>,
    /// The steps, with the steps of the background first.
    pub steps: Vec<Step>,
    /// The line of the title in the file.
    pub line: usize,
}

/// One specification file.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Feature {
    /// The title.
    pub title: String,
    /// The free text below the title.
    pub description: String,
    /// The tags of the feature, with their `@`.
    pub tags: Vec<String>,
    /// The scenarios, with every outline already filled in.
    pub scenarios: Vec<Scenario>,
}

/// A scenario before its examples are filled in.
#[derive(Default)]
struct Draft {
    title: String,
    description: Vec<String>,
    tags: Vec<String>,
    steps: Vec<Step>,
    line: usize,
    outline: bool,
    examples: Vec<Vec<Vec<String>>>,
}

#[derive(Clone, Copy, PartialEq)]
enum Section {
    Start,
    Feature,
    Background,
    Scenario,
    Examples,
}

/// Reads one specification file.
pub fn parse(source: &str) -> Result<Feature, String> {
    let mut feature = Draft::default();
    let mut background = Draft::default();
    let mut drafts: Vec<Draft> = Vec::new();
    let mut section = Section::Start;
    let mut tags: Vec<String> = Vec::new();

    for (index, raw) in source.lines().enumerate() {
        let line = index + 1;
        let fault = |what: &str| Err(format!("line {line}: {what}: {}", raw.trim()));
        let text = raw.trim();
        if text.starts_with('#') {
            continue;
        }
        if text.starts_with('@') {
            if !text.split_whitespace().all(|tag| tag.starts_with('@')) {
                return fault("a tag must start with @");
            }
            tags.extend(text.split_whitespace().map(str::to_owned));
            continue;
        }

        let heading = [
            ("Feature:", Section::Feature, false),
            ("Background:", Section::Background, false),
            ("Scenario Outline:", Section::Scenario, true),
            ("Scenario:", Section::Scenario, false),
            ("Examples:", Section::Examples, false),
        ]
        .into_iter()
        .find_map(|(word, next, outline)| {
            text.strip_prefix(word)
                .map(|title| (title.trim(), next, outline))
        });
        if let Some((title, next, outline)) = heading {
            let draft = Draft {
                title: title.to_owned(),
                tags: std::mem::take(&mut tags),
                line,
                outline,
                ..Draft::default()
            };
            match next {
                Section::Feature if section != Section::Start => {
                    return fault("a file has one Feature");
                }
                _ if next != Section::Feature && section == Section::Start => {
                    return fault("the file must start with Feature:");
                }
                Section::Feature | Section::Scenario if title.is_empty() => {
                    return fault("a title is missing");
                }
                Section::Background if section != Section::Feature => {
                    return fault("Background must come once, before the first scenario");
                }
                Section::Background | Section::Examples if !draft.tags.is_empty() => {
                    return fault("tags belong to a Feature or a Scenario");
                }
                Section::Feature => feature = draft,
                Section::Background => background = draft,
                Section::Scenario => drafts.push(draft),
                Section::Examples => match drafts.last_mut() {
                    Some(last) if last.outline => last.examples.push(Vec::new()),
                    _ => return fault("Examples need a Scenario Outline"),
                },
                Section::Start => unreachable!("no heading leads to the start"),
            }
            section = next;
            continue;
        }

        if !tags.is_empty() && !text.is_empty() {
            return fault("tags must stand before a Feature or a Scenario");
        }
        let current = match section {
            Section::Start if text.is_empty() => continue,
            Section::Start => return fault("the file must start with Feature:"),
            Section::Feature => &mut feature,
            Section::Background => &mut background,
            Section::Scenario | Section::Examples => {
                drafts.last_mut().expect("the section has a scenario")
            }
        };

        if text.starts_with('|') {
            let Some(row) = table_row(text) else {
                return fault("a table row must end with |");
            };
            let table = match section {
                Section::Examples => current.examples.last_mut(),
                _ => current.steps.last_mut().map(|step| &mut step.table),
            };
            let Some(table) = table else {
                return fault("a table needs a step");
            };
            if table
                .first()
                .is_some_and(|header| header.len() != row.len())
            {
                return fault("a table row has the wrong number of cells");
            }
            table.push(row);
            continue;
        }

        let step = ["Given", "When", "Then", "And", "But"]
            .into_iter()
            .find_map(|word| {
                let rest = text.strip_prefix(word)?.strip_prefix(' ')?.trim();
                Some((word, rest))
            });
        if let Some((keyword, rest)) = step {
            if !matches!(section, Section::Background | Section::Scenario) {
                return fault("a step needs a Scenario or a Background");
            }
            let kind = match (keyword, current.steps.last()) {
                ("Given", _) => StepKind::Given,
                ("When", _) => StepKind::When,
                ("Then", _) => StepKind::Then,
                (_, Some(before)) => before.kind,
                (_, None) => return fault("the first step cannot be And or But"),
            };
            current.steps.push(Step {
                keyword: keyword.to_owned(),
                kind,
                text: rest.to_owned(),
                table: Vec::new(),
                line,
                from_background: section == Section::Background,
            });
        } else if current.steps.is_empty() && section != Section::Examples {
            current.description.push(text.to_owned());
        } else if !text.is_empty() {
            return fault("this line is not a step, a table or a heading");
        }
    }

    if section == Section::Start {
        return Err("the file has no Feature".to_owned());
    }
    if !tags.is_empty() {
        return Err("the file ends with tags that belong to nothing".to_owned());
    }
    let mut scenarios = Vec::new();
    for draft in &drafts {
        expand(draft, &background.steps, &mut scenarios)?;
    }
    if scenarios.is_empty() {
        return Err("the file has no Scenario".to_owned());
    }
    Ok(Feature {
        title: feature.title,
        description: prose(&feature.description),
        tags: feature.tags,
        scenarios,
    })
}

/// Joins the lines of a description. An empty line starts a new paragraph.
fn prose(lines: &[String]) -> String {
    lines
        .split(|line| line.is_empty())
        .filter(|paragraph| !paragraph.is_empty())
        .map(|paragraph| paragraph.join(" "))
        .collect::<Vec<_>>()
        .join("\n\n")
}

fn table_row(text: &str) -> Option<Vec<String>> {
    let inner = text.strip_prefix('|')?.strip_suffix('|')?;
    Some(
        inner
            .split('|')
            .map(|cell| cell.trim().to_owned())
            .collect(),
    )
}

/// Adds the scenario, or one scenario for each row of its examples.
fn expand(draft: &Draft, background: &[Step], out: &mut Vec<Scenario>) -> Result<(), String> {
    let fault = |what: &str| Err(format!("line {}: {what}: {}", draft.line, draft.title));
    if !draft.steps.iter().any(|step| step.kind == StepKind::Then) {
        return fault("a scenario without a Then step checks nothing");
    }
    let mut rows: Vec<Vec<(String, String)>> = Vec::new();
    for table in &draft.examples {
        let Some((header, values)) = table.split_first().filter(|(_, rest)| !rest.is_empty())
        else {
            return fault("Examples need a header and a row");
        };
        rows.extend(values.iter().map(|row| {
            let pairs = header.iter().cloned().zip(row.iter().cloned());
            pairs.collect()
        }));
    }
    if draft.outline && rows.is_empty() {
        return fault("a Scenario Outline needs Examples");
    }
    if !draft.outline {
        rows.push(Vec::new());
    }
    for example in rows {
        let fill = |text: &str| -> Result<String, String> {
            let filled = example.iter().fold(text.to_owned(), |text, (name, value)| {
                text.replace(&format!("<{name}>"), value)
            });
            match filled.contains('<') {
                true => Err(format!("line {}: no example value: {filled}", draft.line)),
                false => Ok(filled),
            }
        };
        let mut steps = background.to_vec();
        for step in &draft.steps {
            let mut step = step.clone();
            step.text = fill(&step.text)?;
            for cell in step.table.iter_mut().flatten() {
                *cell = fill(cell)?;
            }
            steps.push(step);
        }
        out.push(Scenario {
            title: fill(&draft.title)?,
            description: fill(&prose(&draft.description))?,
            tags: draft.tags.clone(),
            example,
            steps,
            line: draft.line,
        });
    }
    Ok(())
}

/// Matches `text` against a pattern with `{}` for each captured part.
///
/// The words around each `{}` must be equal, and no captured part can be empty.
pub fn capture<'a>(pattern: &str, text: &'a str) -> Option<Vec<&'a str>> {
    let mut words = pattern.split("{}");
    let mut rest = text.strip_prefix(words.next()?)?;
    let mut captured = Vec::new();
    let mut words = words.peekable();
    while let Some(word) = words.next() {
        let end = match words.peek() {
            Some(_) => rest.find(word)?,
            None => rest.len().checked_sub(word.len())?,
        };
        if end == 0 || !rest.is_char_boundary(end) || !rest[end..].starts_with(word) {
            return None;
        }
        captured.push(&rest[..end]);
        rest = &rest[end + word.len()..];
    }
    rest.is_empty().then_some(captured)
}

/// The result of one step.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum StepStatus {
    /// The step ran, and its check was true.
    Passed,
    /// The step ran, and its check was false.
    Failed,
    /// No calculator knows the words of the step.
    Unrecognized,
    /// An earlier step did not pass.
    Skipped,
}

impl StepStatus {
    /// Returns the text of the status in JSON.
    pub fn as_str(self) -> &'static str {
        match self {
            StepStatus::Passed => "passed",
            StepStatus::Failed => "failed",
            StepStatus::Unrecognized => "unrecognized",
            StepStatus::Skipped => "skipped",
        }
    }
}

/// The status of a step, with the compared values.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct StepOutcome {
    /// The status.
    pub status: StepStatus,
    /// The value in the specification, for a `Then` step.
    pub expected: Option<String>,
    /// The value from the calculator, or the reason for a failure.
    pub actual: Option<String>,
}

impl StepOutcome {
    /// The step has no value to compare, and it passed.
    pub fn done() -> Self {
        StepOutcome {
            status: StepStatus::Passed,
            expected: None,
            actual: None,
        }
    }

    /// The step passes if both texts are equal.
    pub fn compare(expected: impl Into<String>, actual: impl Into<String>) -> Self {
        let (expected, actual) = (expected.into(), actual.into());
        StepOutcome {
            status: match expected == actual {
                true => StepStatus::Passed,
                false => StepStatus::Failed,
            },
            expected: Some(expected),
            actual: Some(actual),
        }
    }

    /// The step could not run.
    pub fn failed(reason: impl Into<String>) -> Self {
        StepOutcome {
            status: StepStatus::Failed,
            expected: None,
            actual: Some(reason.into()),
        }
    }

    fn without_values(status: StepStatus) -> Self {
        StepOutcome {
            status,
            expected: None,
            actual: None,
        }
    }
}

/// The steps that one calculator understands, with the state of one scenario.
pub trait ScenarioWorld {
    /// Runs a step. It returns `None` if the calculator does not know the words.
    fn run_step(&mut self, step: &Step) -> Option<StepOutcome>;

    /// Returns the request that opens the state of this scenario in the calculator.
    fn try_in_calculator(&self) -> Value;
}

/// A scenario with the outcome of each step.
#[derive(Clone, Debug)]
pub struct ScenarioResult {
    /// The scenario.
    pub scenario: Scenario,
    /// One outcome for each step, in order.
    pub outcomes: Vec<StepOutcome>,
    /// The request that opens the last state of the scenario in the calculator.
    pub try_in_calculator: Value,
}

impl ScenarioResult {
    /// Reports whether every step passed.
    pub fn passed(&self) -> bool {
        self.outcomes
            .iter()
            .all(|outcome| outcome.status == StepStatus::Passed)
    }
}

/// A specification file with the result of each scenario.
#[derive(Clone, Debug)]
pub struct FeatureResult {
    /// The name of the file, without its directory.
    pub file: String,
    /// The calculator that the tag `@calculator:<id>` names.
    pub calculator_id: String,
    /// The feature.
    pub feature: Feature,
    /// One result for each scenario, in order.
    pub scenarios: Vec<ScenarioResult>,
}

/// Creates the world of a new scenario for a calculator id.
pub type WorldFactory = dyn Fn(&str) -> Option<Box<dyn ScenarioWorld>>;

/// Reads a specification file and runs each of its scenarios in a new world.
pub fn run(file: &str, source: &str, new_world: &WorldFactory) -> Result<FeatureResult, String> {
    let feature = parse(source).map_err(|error| format!("{file}: {error}"))?;
    let calculator_id = feature
        .tags
        .iter()
        .find_map(|tag| tag.strip_prefix("@calculator:"))
        .ok_or_else(|| format!("{file}: the feature needs a tag @calculator:<id>"))?
        .to_owned();
    let mut scenarios = Vec::new();
    for scenario in &feature.scenarios {
        let mut world = new_world(&calculator_id)
            .ok_or_else(|| format!("{file}: no steps for the calculator {calculator_id}"))?;
        let mut stopped = false;
        let mut outcomes = Vec::new();
        for step in &scenario.steps {
            let outcome = match stopped {
                true => StepOutcome::without_values(StepStatus::Skipped),
                false => world
                    .run_step(step)
                    .unwrap_or_else(|| StepOutcome::without_values(StepStatus::Unrecognized)),
            };
            stopped |= outcome.status != StepStatus::Passed;
            outcomes.push(outcome);
        }
        scenarios.push(ScenarioResult {
            scenario: scenario.clone(),
            outcomes,
            try_in_calculator: world.try_in_calculator(),
        });
    }
    Ok(FeatureResult {
        file: file.to_owned(),
        calculator_id,
        feature,
        scenarios,
    })
}

impl FeatureResult {
    /// Reports whether every scenario passed.
    pub fn passed(&self) -> bool {
        self.scenarios.iter().all(ScenarioResult::passed)
    }

    /// Returns one line for each step that did not pass.
    pub fn failures(&self) -> Vec<String> {
        let mut lines = Vec::new();
        for result in &self.scenarios {
            for (step, outcome) in result.scenario.steps.iter().zip(&result.outcomes) {
                if outcome.status != StepStatus::Passed {
                    lines.push(format!(
                        "{}:{}: {} [{}] {} {}: expected {:?}, got {:?}",
                        self.file,
                        step.line,
                        result.scenario.title,
                        outcome.status.as_str(),
                        step.keyword,
                        step.text,
                        outcome.expected,
                        outcome.actual,
                    ));
                }
            }
        }
        lines
    }

    /// Returns the feature and its results as JSON.
    pub fn to_json(&self) -> Value {
        let stem = self.file.trim_end_matches(".feature");
        Value::object([
            ("id", Value::string(stem)),
            ("file", Value::string(&self.file)),
            ("calculator_id", Value::string(&self.calculator_id)),
            ("title", Value::string(&self.feature.title)),
            ("description", Value::string(&self.feature.description)),
            ("tags", Value::strings(&self.feature.tags)),
            ("passed", Value::Bool(self.passed())),
            (
                "scenarios",
                Value::array(
                    self.scenarios
                        .iter()
                        .enumerate()
                        .map(|(index, result)| result.to_json(&format!("{stem}-{}", index + 1))),
                ),
            ),
        ])
    }
}

impl ScenarioResult {
    fn to_json(&self, id: &str) -> Value {
        let scenario = &self.scenario;
        let optional = |text: &Option<String>| text.as_ref().map_or(Value::Null, Value::string);
        Value::object([
            ("id", Value::string(id)),
            ("title", Value::string(&scenario.title)),
            ("description", Value::string(&scenario.description)),
            ("tags", Value::strings(&scenario.tags)),
            ("line", Value::count(scenario.line)),
            (
                "example",
                Value::array(scenario.example.iter().map(|(name, value)| {
                    Value::object([
                        ("name", Value::string(name)),
                        ("value", Value::string(value)),
                    ])
                })),
            ),
            ("passed", Value::Bool(self.passed())),
            (
                "steps",
                Value::array(
                    scenario
                        .steps
                        .iter()
                        .zip(&self.outcomes)
                        .map(|(step, outcome)| {
                            Value::object([
                                ("keyword", Value::string(&step.keyword)),
                                ("text", Value::string(&step.text)),
                                ("table", Value::array(step.table.iter().map(Value::strings))),
                                ("line", Value::count(step.line)),
                                ("from_background", Value::Bool(step.from_background)),
                                ("status", Value::string(outcome.status.as_str())),
                                ("expected", optional(&outcome.expected)),
                                ("actual", optional(&outcome.actual)),
                            ])
                        }),
                ),
            ),
            ("try_in_calculator", self.try_in_calculator.clone()),
        ])
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const SOURCE: &str = "
# a comment
@calculator:toy @safety
Feature: Counting
  Some prose
  on two lines.

  A second paragraph.

  Background:
    Given a count of 1

  @slow
  Scenario: One
    Why it matters.
    When I add 1
    And I add:
      | n | note |
      | 1 | x    |
    Then the count is 3
    But the sky is blue

  Scenario Outline: Add <n>
    When I add <n>
    Then the count is <total>

    Examples:
      | n | total |
      | 1 | 2     |
      | 5 | 7     |
";

    struct Toy(u32);

    impl ScenarioWorld for Toy {
        fn run_step(&mut self, step: &Step) -> Option<StepOutcome> {
            if let Some(n) = capture("a count of {}", &step.text) {
                self.0 = n[0].parse().unwrap();
            } else if step.text == "I add:" {
                self.0 += step.table[1][0].parse::<u32>().unwrap();
            } else if let Some(n) = capture("I add {}", &step.text) {
                self.0 += n[0].parse::<u32>().unwrap();
            } else {
                let n = capture("the count is {}", &step.text)?;
                return Some(StepOutcome::compare(n[0], self.0.to_string()));
            }
            Some(StepOutcome::done())
        }

        fn try_in_calculator(&self) -> Value {
            Value::Null
        }
    }

    fn toy(id: &str) -> Option<Box<dyn ScenarioWorld>> {
        (id == "toy").then(|| Box::new(Toy(0)) as Box<dyn ScenarioWorld>)
    }

    #[test]
    fn reads_every_part_of_a_file() {
        let feature = parse(SOURCE).unwrap();
        assert_eq!(feature.title, "Counting");
        assert_eq!(
            feature.description,
            "Some prose on two lines.\n\nA second paragraph."
        );
        assert_eq!(feature.tags, ["@calculator:toy", "@safety"]);
        let titles: Vec<_> = feature.scenarios.iter().map(|s| &s.title).collect();
        assert_eq!(titles, ["One", "Add 1", "Add 5"]);
        let one = &feature.scenarios[0];
        assert_eq!(one.tags, ["@slow"]);
        assert_eq!(one.description, "Why it matters.");
        assert!(one.steps[0].from_background);
        assert_eq!(one.steps[2].kind, StepKind::When);
        assert_eq!(one.steps[2].table, [["n", "note"], ["1", "x"]]);
        assert_eq!(one.steps[4].kind, StepKind::Then);
        assert_eq!(
            feature.scenarios[2].example,
            [("n".into(), "5".into()), ("total".into(), "7".into())]
        );
    }

    #[test]
    fn unknown_and_false_steps_fail_and_stop_the_scenario() {
        let result = run("toy.feature", SOURCE, &toy).unwrap();
        let statuses: Vec<Vec<_>> = result
            .scenarios
            .iter()
            .map(|scenario| scenario.outcomes.iter().map(|o| o.status).collect())
            .collect();
        use StepStatus::*;
        assert_eq!(
            statuses,
            [
                vec![Passed, Passed, Passed, Passed, Unrecognized],
                vec![Passed, Passed, Passed],
                vec![Passed, Passed, Failed],
            ]
        );
        assert!(!result.passed());
        assert_eq!(result.failures().len(), 2);

        let source = "@calculator:toy\nFeature: F\nScenario: S\nGiven what\nThen the count is 0";
        let result = run("toy.feature", source, &toy).unwrap();
        assert_eq!(result.scenarios[0].outcomes[1].status, Skipped);
        assert!(!result.passed());
    }

    #[test]
    fn refuses_a_file_that_it_does_not_fully_understand() {
        let scenario = "Feature: F\nScenario: S\nThen x\n";
        for source in [
            "",
            "Scenario: S\nThen x",
            "Feature: F",
            "Feature:\nScenario: S\nThen x",
            "Feature: F\nScenario: S\nGiven x",
            "Feature: F\nScenario: S\nAnd x\nThen y",
            "Feature: F\nGiven x\nScenario: S\nThen x",
            "Feature: F\n| a |\nScenario: S\nThen x",
            "Feature: F\nScenario Outline: S\nThen <x>",
            "Feature: F\nScenario Outline: S\nThen <x>\nExamples:\n| x |",
            "Feature: F\nScenario Outline: S\nThen <x>\nExamples:\n| y |\n| 1 |",
            &format!("{scenario}Whatever this is"),
            &format!("{scenario}| a | b |\n| 1 |"),
            &format!("{scenario}| a | b"),
            &format!("{scenario}Examples:\n| a |\n| 1 |"),
            &format!("{scenario}Background:\nGiven x"),
            &format!("{scenario}Feature: G"),
            &format!("{scenario}@orphan"),
            &format!("{scenario}@orphan\nAnd y"),
            &format!("@tag other\n{scenario}"),
        ] {
            assert!(parse(source).is_err(), "{source:?}");
        }
        assert!(parse(scenario).is_ok());
        assert!(run("f", scenario, &toy).is_err());
        assert!(run("f", &format!("@calculator:x\n{scenario}"), &toy).is_err());
    }

    #[test]
    fn captures_the_parts_of_a_sentence() {
        assert_eq!(
            capture(
                "{} ml of {}% {} was given",
                "10 ml of 1% A with B was given"
            ),
            Some(vec!["10", "1", "A with B"])
        );
        assert_eq!(capture("a {} b", "a  b"), None);
        assert_eq!(capture("a {}", "b 1"), None);
        assert_eq!(capture("a {} b", "a 1 bc"), None);
        assert_eq!(capture("same", "same"), Some(vec![]));
        assert_eq!(capture("same", "same not"), None);
    }
}
