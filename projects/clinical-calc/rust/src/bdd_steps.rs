//! The plain-English steps of the local anaesthetic specifications.
//!
//! Each step goes through `LocalAnaestheticCalculator::evaluate_json`, the same
//! path that the web page uses. The steps pass the text of the specification on
//! unchanged, so a scenario can also test text that is not a number.

use crate::engine::ClinicalCalculator;
use crate::error::CalcError;
use crate::gherkin::{capture, ScenarioWorld, Step, StepKind, StepOutcome};
use crate::json::{self, Value};
use crate::local_anaesthetic::{LocalAnaestheticCalculator, FORMULARY};

/// Creates the steps for the calculator id in a feature file.
pub fn world_for(calculator_id: &str) -> Option<Box<dyn ScenarioWorld>> {
    match calculator_id {
        "local_anaesthetic" => Some(Box::new(LocalAnaestheticWorld::default())),
        _ => None,
    }
}

/// The patient, the doses and the last answer of one scenario.
#[derive(Default)]
struct LocalAnaestheticWorld {
    weight: String,
    /// The drug, the strength and the volume of each dose, as text.
    doses: Vec<[String; 3]>,
    /// The answer to the 4-hour question, when the scenario states it. It stays
    /// as stated, so that a scenario can contradict its doses.
    answer: Option<bool>,
    first: Option<Value>,
    latest: Option<Result<Value, CalcError>>,
}

/// A step that ran, or the reason that it could not.
type StepResult = Result<StepOutcome, String>;

fn unquoted(text: &str) -> &str {
    text.strip_prefix('"')
        .and_then(|rest| rest.strip_suffix('"'))
        .unwrap_or(text)
}

/// Returns the formulary id for a drug name, or the name itself for an unknown drug.
fn drug_id(name: &str) -> String {
    FORMULARY
        .iter()
        .find(|drug| drug.name.eq_ignore_ascii_case(name))
        .map_or(name, |drug| drug.id)
        .to_owned()
}

fn member<'a>(value: &'a Value, key: &str) -> Result<&'a Value, String> {
    value
        .get(key)
        .ok_or_else(|| format!("the answer has no {key}"))
}

fn member_text(value: &Value, key: &str) -> Result<String, String> {
    let text = member(value, key)?.as_str();
    Ok(text.ok_or_else(|| format!("{key} is not text"))?.to_owned())
}

/// Returns `[drug name, strength, value]` for each strength of each drug.
fn volume_rows(result: &Value, key: &str) -> Result<Vec<[String; 3]>, String> {
    let mut rows = Vec::new();
    for drug in member(result, "drugs")?.as_array().unwrap_or_default() {
        let strengths = member(drug, "concentrations")?.as_array();
        for strength in strengths.unwrap_or_default() {
            rows.push([
                member_text(drug, "name")?,
                format!("{}%", member_text(strength, "concentration_percent")?),
                member_text(strength, key)?,
            ]);
        }
    }
    match rows.is_empty() {
        true => Err("the answer has no volumes".to_owned()),
        false => Ok(rows),
    }
}

fn one_volume(result: &Value, key: &str, percent: &str, drug: &str) -> Result<String, String> {
    volume_rows(result, key)?
        .into_iter()
        .find(|[name, strength, _]| name == drug && *strength == format!("{percent}%"))
        .map(|[_, _, volume]| volume)
        .ok_or_else(|| format!("the answer has no {percent}% {drug}"))
}

/// Returns the rows below the header, after a check of the header.
fn table_rows<'a>(step: &'a Step, header: &[&str]) -> Result<&'a [Vec<String>], String> {
    match step.table.split_first() {
        Some((first, rows)) if first == header && !rows.is_empty() => Ok(rows),
        _ => Err(format!("the table needs the columns {}", header.join(", "))),
    }
}

fn compare_rows(expected: &[Vec<String>], actual: &[Vec<String>]) -> StepOutcome {
    let show = |rows: &[Vec<String>]| {
        let lines: Vec<String> = rows.iter().map(|row| row.join(" ")).collect();
        lines.join("; ")
    };
    StepOutcome::compare(show(expected), show(actual))
}

/// Returns everything in an answer that the order of the doses must not change.
fn without_dose_list(result: &Value) -> String {
    match result {
        Value::Object(pairs) => {
            let kept = pairs.iter().filter(|(key, _)| key != "prior_doses");
            Value::Object(kept.cloned().collect()).to_string()
        }
        other => other.to_string(),
    }
}

impl LocalAnaestheticWorld {
    fn evaluate(&mut self) {
        let request = self.try_in_calculator().to_string();
        let answer = LocalAnaestheticCalculator
            .evaluate_json(&request)
            .map(|text| json::parse(&text).expect("a calculator returns valid JSON"));
        if let (None, Ok(result)) = (&self.first, &answer) {
            self.first = Some(result.clone());
        }
        self.latest = Some(answer);
    }

    fn result(&self) -> Result<&Value, String> {
        match &self.latest {
            Some(Ok(result)) => Ok(result),
            Some(Err(error)) => Err(format!("the calculator refused: {}", error.message)),
            None => Err("the calculator has not run".to_owned()),
        }
    }

    fn add_dose(&mut self, volume: &str, percent: &str, drug: &str) {
        self.doses.push([
            drug_id(unquoted(drug)),
            unquoted(percent).to_owned(),
            unquoted(volume).to_owned(),
        ]);
    }

    fn given(&mut self, step: &Step) -> Option<StepResult> {
        let text = step.text.as_str();
        if let Some(part) = capture("the patient weighs {} kg", text) {
            self.weight = unquoted(part[0]).to_owned();
        } else if let Some(part) = capture("the weight box contains {}", text) {
            self.weight = unquoted(part[0]).to_owned();
        } else if text == "no local anaesthetic was given in the last 4 hours" {
            self.answer = Some(false);
        } else if text == "local anaesthetic was given in the last 4 hours, but no dose is recorded"
        {
            self.answer = Some(true);
        } else if text == "these doses were given in the last 4 hours:" {
            let rows = match table_rows(step, &["drug", "strength", "volume"]) {
                Ok(rows) => rows,
                Err(error) => return Some(Err(error)),
            };
            for row in rows {
                let (Some(percent), Some(volume)) =
                    (row[1].strip_suffix('%'), row[2].strip_suffix(" ml"))
                else {
                    return Some(Err(
                        "write the strength as 1% and the volume as 10 ml".into()
                    ));
                };
                self.add_dose(volume, percent, &row[0]);
            }
        } else {
            let part = capture("{} ml of {}% {} was given in the last 4 hours", text)?;
            self.add_dose(part[0], part[1], part[2]);
        }
        Some(Ok(StepOutcome::done()))
    }

    fn when(&mut self, text: &str) -> Option<StepResult> {
        if text == "the most recent dose is removed" {
            if self.doses.pop().is_none() {
                return Some(Err("there is no dose to remove".to_owned()));
            }
        } else if text == "the same doses are entered in the opposite order" {
            if self.doses.len() < 2 {
                return Some(Err("this step needs two doses".to_owned()));
            }
            self.doses.reverse();
        } else if let Some(part) =
            capture("the whole remaining volume of {}% {} is then given", text)
        {
            let shown = self
                .result()
                .and_then(|result| one_volume(result, "remaining_ml", part[0], part[1]));
            match shown {
                Ok(volume) => self.add_dose(&volume, part[0], part[1]),
                Err(error) => return Some(Err(error)),
            }
        } else if let Some(part) = capture("{} ml of {}% {} is then given", text) {
            self.add_dose(part[0], part[1], part[2]);
        } else if text != "the calculator works out the volumes" {
            return None;
        }
        self.evaluate();
        Some(Ok(StepOutcome::done()))
    }

    fn then(&self, step: &Step) -> Option<StepResult> {
        let text = step.text.as_str();
        if let Some(part) = capture("the calculator refuses and says {}", text) {
            return Some(match &self.latest {
                Some(Err(error)) => Ok(StepOutcome::compare(unquoted(part[0]), &error.message)),
                Some(Ok(_)) => Err("the calculator gave an answer".to_owned()),
                None => Err("the calculator has not run".to_owned()),
            });
        }
        if text == "the calculator offers exactly these drugs:" {
            return Some(self.check_formulary(step));
        }
        self.check_result(step)
    }

    fn check_formulary(&self, step: &Step) -> StepResult {
        let expected = table_rows(step, &["drug", "maximum dose", "strengths"])?;
        let data = LocalAnaestheticCalculator.reference_data();
        let mut actual = Vec::new();
        for drug in member(&data, "formulary")?.as_array().unwrap_or_default() {
            let strengths = member(drug, "concentrations_percent")?.as_array();
            let strengths: Vec<String> = strengths
                .unwrap_or_default()
                .iter()
                .map(|percent| format!("{}%", percent.as_str().unwrap_or_default()))
                .collect();
            actual.push(vec![
                member_text(drug, "name")?,
                format!("{} mg/kg", member_text(drug, "max_mg_per_kg")?),
                strengths.join(", "),
            ]);
        }
        Ok(compare_rows(expected, &actual))
    }

    /// Runs a step that needs an answer from the calculator.
    fn check_result(&self, step: &Step) -> Option<StepResult> {
        let text = step.text.as_str();
        let result = self.result();
        let volume = |key: &str, part: &[&str]| -> StepResult {
            let actual = one_volume(result.clone()?, key, part[0], part[1])?;
            Ok(StepOutcome::compare(part[2], actual))
        };
        let volume_table = |key: &str| -> StepResult {
            let expected = table_rows(step, &["drug", "strength", "volume"])?;
            let actual: Vec<Vec<String>> = volume_rows(result.clone()?, key)?
                .into_iter()
                .map(|[drug, strength, volume]| vec![drug, strength, format!("{volume} ml")])
                .collect();
            Ok(compare_rows(expected, &actual))
        };
        let field = |key: &str, expected: &str| -> StepResult {
            Ok(StepOutcome::compare(
                expected,
                member_text(result.clone()?, key)?,
            ))
        };
        // The status and the two flags must agree, so a step checks all three.
        let limit = |status: &str, reached: bool, exceeded: bool| -> StepResult {
            let result = result.clone()?;
            let flag = |key: &str| {
                let value = member(result, key)?.as_bool();
                value.ok_or_else(|| format!("{key} is not true or false"))
            };
            let show = |status: &str, reached: bool, exceeded: bool| {
                format!("{status}, reached: {reached}, exceeded: {exceeded}")
            };
            Ok(StepOutcome::compare(
                show(status, reached, exceeded),
                show(
                    &member_text(result, "limit_status")?,
                    flag("max_dose_reached")?,
                    flag("max_dose_exceeded")?,
                ),
            ))
        };

        Some(match text {
            "the largest weight-based volumes are:" => volume_table("max_ml"),
            "the remaining weight-based volumes are:" => volume_table("remaining_ml"),
            "the maximum dose has not been reached" => limit("below_limit", false, false),
            "the maximum dose has been reached exactly" => limit("at_limit", true, false),
            "the maximum dose has been exceeded" => limit("exceeded", true, true),
            "every remaining volume equals the largest weight-based volume" => self.nothing_used(),
            "no more than 100% of the maximum dose has been used in total" => self.within_maximum(),
            "the answer is the same as the first answer" => self.same_as_first(),
            _ => {
                if let Some(part) =
                    capture("the largest weight-based volume of {}% {} is {} ml", text)
                {
                    volume("max_ml", &part)
                } else if let Some(part) =
                    capture("the remaining weight-based volume of {}% {} is {} ml", text)
                {
                    volume("remaining_ml", &part)
                } else if let Some(part) =
                    capture("the exact remaining volume of {}% {} is {} ml", text)
                {
                    volume("remaining_ml_exact", &part)
                } else if let Some(part) =
                    capture("exactly {} of the maximum dose has been used", text)
                {
                    field("used_fraction_exact", part[0])
                } else if let Some(part) = capture("{}% of the maximum dose has been used", text) {
                    field("percent_used", part[0])
                } else {
                    let part = capture("every drug at every strength shows {} ml remaining", text)?;
                    self.every_volume(part[0])
                }
            }
        })
    }

    fn every_volume(&self, expected: &str) -> StepResult {
        let rows = volume_rows(self.result()?, "remaining_ml")?;
        let wrong = rows.iter().find(|[_, _, volume]| volume != expected);
        Ok(StepOutcome::compare(
            expected,
            wrong.map_or(expected.to_owned(), |row| row.join(" ")),
        ))
    }

    fn nothing_used(&self) -> StepResult {
        let result = self.result()?;
        let rows = |key: &str| -> Result<Vec<Vec<String>>, String> {
            Ok(volume_rows(result, key)?
                .into_iter()
                .map(Vec::from)
                .collect())
        };
        Ok(compare_rows(&rows("max_ml")?, &rows("remaining_ml")?))
    }

    fn within_maximum(&self) -> StepResult {
        let used = member_text(self.result()?, "used_fraction_exact")?;
        let parts = used
            .split_once('/')
            .and_then(|(num, den)| Some((num.parse::<i128>().ok()?, den.parse::<i128>().ok()?)));
        let (num, den) = parts.ok_or("the used fraction is not a fraction")?;
        Ok(match num <= den {
            true => StepOutcome::compare(used.as_str(), used.as_str()),
            false => StepOutcome::compare("1/1 or less", used),
        })
    }

    fn same_as_first(&self) -> StepResult {
        let first = self.first.as_ref().ok_or("there is no first answer")?;
        Ok(StepOutcome::compare(
            without_dose_list(first),
            without_dose_list(self.result()?),
        ))
    }
}

impl ScenarioWorld for LocalAnaestheticWorld {
    fn run_step(&mut self, step: &Step) -> Option<StepOutcome> {
        let outcome = match step.kind {
            StepKind::Given => self.given(step),
            StepKind::When => self.when(&step.text),
            StepKind::Then => self.then(step),
        };
        outcome.map(|result| result.unwrap_or_else(StepOutcome::failed))
    }

    fn try_in_calculator(&self) -> Value {
        Value::object([
            ("weight_kg", Value::string(&self.weight)),
            (
                "local_anaesthetic_in_last_4_hours",
                Value::Bool(self.answer.unwrap_or(!self.doses.is_empty())),
            ),
            (
                "prior_doses",
                Value::array(self.doses.iter().map(|[drug, percent, volume]| {
                    Value::object([
                        ("drug", Value::string(drug)),
                        ("concentration_percent", Value::string(percent)),
                        ("volume_ml", Value::string(volume)),
                    ])
                })),
            ),
        ])
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::gherkin::{run, StepStatus};

    fn last_status(steps: &str) -> StepStatus {
        let source = format!("@calculator:local_anaesthetic\nFeature: F\nScenario: S\n{steps}");
        let result = run("f.feature", &source, &world_for).unwrap();
        result.scenarios[0].outcomes.last().unwrap().status
    }

    const SETUP: &str = "Given the patient weighs 70 kg\n\
                         And 30 ml of 1% Lidocaine was given in the last 4 hours\n\
                         When the calculator works out the volumes\n";

    #[test]
    fn a_wrong_expectation_fails() {
        // 30 ml of 1% lidocaine is 300 mg, and the maximum for 70 kg is 210 mg.
        for (step, status) in [
            (
                "every drug at every strength shows 0.00 ml remaining",
                StepStatus::Passed,
            ),
            (
                "the remaining weight-based volume of 0.5% Levobupivacaine is 1.00 ml",
                StepStatus::Failed,
            ),
            (
                "the remaining weight-based volume of 9% Levobupivacaine is 0.00 ml",
                StepStatus::Failed,
            ),
            ("the maximum dose has not been reached", StepStatus::Failed),
            (
                "the maximum dose has been reached exactly",
                StepStatus::Failed,
            ),
            ("the maximum dose has been exceeded", StepStatus::Passed),
            (
                "no more than 100% of the maximum dose has been used in total",
                StepStatus::Failed,
            ),
            (
                "every remaining volume equals the largest weight-based volume",
                StepStatus::Failed,
            ),
            ("the calculator refuses and says \"no\"", StepStatus::Failed),
            (
                "142.85% of the maximum dose has been used",
                StepStatus::Failed,
            ),
            (
                "142.86% of the maximum dose has been used",
                StepStatus::Passed,
            ),
            ("everything is fine", StepStatus::Unrecognized),
        ] {
            assert_eq!(
                last_status(&format!("{SETUP}Then {step}")),
                status,
                "{step}"
            );
        }
    }

    #[test]
    fn a_table_must_list_every_strength() {
        let steps = "Given the patient weighs 70 kg\n\
                     When the calculator works out the volumes\n\
                     Then the largest weight-based volumes are:\n\
                     | drug | strength | volume |\n\
                     | Lidocaine | 1% | 21.00 ml |";
        assert_eq!(last_status(steps), StepStatus::Failed);
    }

    #[test]
    fn a_result_step_needs_a_calculation() {
        let steps = "Given the patient weighs 70 kg\n\
                     Then the maximum dose has not been reached";
        assert_eq!(last_status(steps), StepStatus::Failed);
    }
}
