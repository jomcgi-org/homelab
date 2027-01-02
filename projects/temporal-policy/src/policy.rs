use crate::{clock::Timeline, Result};
use dogwood_language::{
    Authorizer, Event, IdSource, LoweredPolicySet, MirrorRule, ParsedPolicySet, PolicySchema,
    ServiceSchema, SpecCedarType, SpecFieldType, TemporalEngine, Validator, Value,
};
use serde::{Deserialize, Serialize};
use std::{collections::BTreeMap, fs, path::Path};

// Each authorizer sees just one principal's trace. Only the bundle chooses
// which actions are observations, so a caller cannot turn a check into a write.
const EVENTS: &str = r#"
decision event <A>::request {
    ...inputs(A),
    pin callerPrincipal: principalType(A) = principal,
    callerResource: resourceType(A),
}
event <A>::history {
    ...inputs(A),
    pin callerPrincipal: principalType(A) = principal,
    callerResource: resourceType(A),
}
"#;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Kinds {
    request: Vec<String>,
    history: Vec<String>,
}

struct Action {
    mode: &'static str,
    fields: BTreeMap<String, SpecCedarType>,
}

pub struct Bundle {
    policies: LoweredPolicySet,
    actions: BTreeMap<String, Action>,
}

pub type Attributes = BTreeMap<String, String>;

#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Record {
    pub at: i64,
    pub principal: String,
    kind: String,
    mode: String,
    fields: Attributes,
}

#[derive(Default, Debug)]
pub struct Verdict {
    pub allow: bool,
    pub policies: Vec<String>,
}

impl Bundle {
    pub fn load(dir: &Path, seconds: i64) -> Result<Self> {
        let mut files = fs::read_dir(dir)?
            .map(|entry| entry.map(|e| e.path()))
            .collect::<std::io::Result<Vec<_>>>()?;
        files.retain(|path| path.extension().is_some_and(|ext| ext == "dw"));
        files.sort();
        let mut source = String::new();
        for file in files {
            source.push_str(&fs::read_to_string(file)?);
            source.push('\n');
        }
        let service = ServiceSchema::builder()
            .event_schema_str(&format!("max_horizon = {seconds}s\n{EVENTS}"))
            .build()?;
        let schema = PolicySchema::from_cedarschema_str(&fs::read_to_string(
            dir.join("schema.cedarschema"),
        )?)?;
        let policies = ParsedPolicySet::parse(&source, &service)?
            .with_ids(IdSource::Annotation)?
            .lower(&schema)?;
        if policies.rules().next().is_none()
            || !Validator::new().validate(&policies).validation_passed()
        {
            return Err("empty or invalid policies, or window exceeds retention".into());
        }
        let kinds: Kinds = serde_json::from_slice(&fs::read(dir.join("events.json"))?)?;
        if kinds.request.is_empty() {
            return Err("no decision actions".into());
        }
        let mut actions = BTreeMap::new();
        for (mode, names) in [("request", kinds.request), ("history", kinds.history)] {
            for name in names {
                let signature = policies
                    .event_signatures()
                    .find(|s| {
                        s.namespace() == ["Policy", "Action"]
                            && s.action() == name
                            && s.kind() == mode
                    })
                    .ok_or("unknown action")?;
                let mut fields = BTreeMap::new();
                for field in signature.spec_fields(policies.cedar_schema()) {
                    match (field.path.as_slice(), field.ty?) {
                        ([group, key], SpecFieldType::Cedar(ty)) if group == "input" => {
                            if !matches!(
                                ty,
                                SpecCedarType::String | SpecCedarType::Long | SpecCedarType::Bool
                            ) {
                                return Err("unsupported input type".into());
                            }
                            fields.insert(key.clone(), ty);
                        }
                        ([key], SpecFieldType::EntityTypes(types)) => {
                            let expected = match key.as_str() {
                                "callerPrincipal" => "Policy::Principal",
                                "callerResource" => "Policy::Service",
                                _ => return Err("unexpected scope".into()),
                            };
                            if !types.iter().any(|t| t == expected) {
                                return Err("unsupported action scope".into());
                            }
                        }
                        _ => return Err("expected flat inputs".into()),
                    }
                }
                if name.trim().is_empty() || actions.insert(name, Action { mode, fields }).is_some()
                {
                    return Err("empty or duplicate kind".into());
                }
            }
        }
        let bundle = Self { policies, actions };
        bundle.authorizer(Timeline::default())?;
        Ok(bundle)
    }

    pub fn known_kind<'a>(&'a self, attrs: &Attributes) -> Option<&'a str> {
        Some(self.actions.get_key_value(attrs.get("kind")?)?.0)
    }

    pub fn record(&self, mut attrs: Attributes, at: i64) -> Result<Record> {
        let kind = attrs.remove("kind").ok_or("missing kind")?;
        let action = self.actions.get(&kind).ok_or("unknown kind")?;
        Ok(Record {
            at,
            principal: attrs.remove("principal").ok_or("missing principal")?,
            kind,
            mode: action.mode.to_owned(),
            fields: attrs,
        })
    }

    pub fn event(&self, record: &Record) -> Result<Event> {
        let action = self.actions.get(&record.kind).ok_or("unknown kind")?;
        let principal = &record.principal;
        if record.mode != action.mode
            || principal.trim().is_empty()
            || principal.trim() != principal.as_str()
            || principal.chars().any(char::is_control)
        {
            return Err("invalid event".into());
        }
        let mut input = BTreeMap::new();
        for (key, raw) in &record.fields {
            let key = key.strip_prefix("input.").ok_or("unknown attribute")?;
            let value = match action.fields.get(key) {
                Some(SpecCedarType::String) if !raw.trim().is_empty() => Value::String(raw.clone()),
                Some(SpecCedarType::Bool) => Value::Bool(raw.parse()?),
                Some(SpecCedarType::Long) => Value::Int(raw.parse()?),
                _ => return Err("invalid field".into()),
            };
            input.insert(key.to_owned(), value);
        }
        let input = Value::Object(input);
        let event = Event::builder_for(&["Policy", "Action"], &record.kind, action.mode)
            .timestamp(record.at)
            .principal_for("Policy::Principal", principal)
            .resource_for("Policy::Service", "gateway")
            .logged_field("input", input.clone())
            .request_context_field("input", input)
            .build();
        self.policies
            .check_event_conformance(&event, MirrorRule::Strict)
            .map_err(|_| "nonconforming event")?;
        Ok(event)
    }

    fn authorizer(&self, timeline: Timeline) -> Result<Authorizer> {
        Ok(Authorizer::builder(self.policies.clone())
            .temporal_engine(timeline)
            .build()?)
    }

    pub fn evaluate(&self, record: &Record, history: &[Record]) -> Result<Verdict> {
        let event = self.event(record)?;
        let mut timeline = Timeline::default();
        for past in history.iter().filter(|r| r.principal == record.principal) {
            timeline.observe(&self.event(past)?);
        }
        let mut authorizer = self.authorizer(timeline)?;
        match authorizer.submit(&event).map_err(|_| "event rejected")? {
            None if record.mode == "history" => Ok(Verdict {
                allow: true,
                policies: vec![],
            }),
            Some(response) if record.mode == "request" => {
                let diagnostics = response.diagnostics();
                let policies = diagnostics
                    .determining()
                    .chain(diagnostics.erroring().map(|e| e.policy()))
                    .map(|p| p.id().to_owned())
                    .collect();
                Ok(Verdict {
                    allow: response.allowed() && diagnostics.errors().next().is_none(),
                    policies,
                })
            }
            _ => Err("wrong decision mode".into()),
        }
    }
}
