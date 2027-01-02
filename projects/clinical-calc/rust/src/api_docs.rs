//! The interface documentation in the verification bundle, taken from the source.
//!
//! The build embeds each source file. [`document_module`] reads the public items
//! with their signatures and their `///` comments, so the published reference
//! cannot name an item that does not exist. The pipeline and the walkthrough are
//! written by hand, and the tests check the names in them.

use crate::engine::CalculatorRegistry;
use crate::json::Value;
use crate::wasm_abi;

/// Each public module: its name, its file and its source text.
pub const MODULES: [(&str, &str, &str); 11] = [
    ("rational", "src/rational.rs", include_str!("rational.rs")),
    ("engine", "src/engine.rs", include_str!("engine.rs")),
    (
        "local_anaesthetic",
        "src/local_anaesthetic.rs",
        include_str!("local_anaesthetic.rs"),
    ),
    ("error", "src/error.rs", include_str!("error.rs")),
    ("wasm_abi", "src/wasm_abi.rs", include_str!("wasm_abi.rs")),
    ("gherkin", "src/gherkin.rs", include_str!("gherkin.rs")),
    (
        "bdd_steps",
        "src/bdd_steps.rs",
        include_str!("bdd_steps.rs"),
    ),
    (
        "invariants",
        "src/invariants.rs",
        include_str!("invariants.rs"),
    ),
    (
        "verification",
        "src/verification.rs",
        include_str!("verification.rs"),
    ),
    ("api_docs", "src/api_docs.rs", include_str!("api_docs.rs")),
    ("json", "src/json.rs", include_str!("json.rs")),
];

/// The file of the worked example, which a test compiles and runs.
pub const EXAMPLE_PATH: &str = "tests/new_calculator_example.rs";

const EXAMPLE_CODE: &str = include_str!("../tests/new_calculator_example.rs");

/// The kind of a documented item.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ItemKind {
    /// A trait.
    Trait,
    /// A struct.
    Struct,
    /// An enum.
    Enum,
    /// A type alias.
    TypeAlias,
    /// A constant or a static.
    Constant,
    /// A function or a method.
    Function,
    /// A field of a struct.
    Field,
    /// A variant of an enum.
    Variant,
}

impl ItemKind {
    /// Returns the text of the kind in JSON.
    pub fn as_str(self) -> &'static str {
        match self {
            ItemKind::Trait => "trait",
            ItemKind::Struct => "struct",
            ItemKind::Enum => "enum",
            ItemKind::TypeAlias => "type",
            ItemKind::Constant => "constant",
            ItemKind::Function => "function",
            ItemKind::Field => "field",
            ItemKind::Variant => "variant",
        }
    }
}

/// A public item with its signature, its comment and its members.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Item {
    /// The kind.
    pub kind: ItemKind,
    /// The name.
    pub name: String,
    /// The declaration, on one line and without its body.
    pub signature: String,
    /// The `///` comment, in Markdown.
    pub docs: String,
    /// The fields, variants or methods.
    pub members: Vec<Item>,
}

/// A module with its `//!` comment and its public items.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ModuleDoc {
    /// The name.
    pub name: String,
    /// The path of the file, from the crate folder.
    pub path: String,
    /// The `//!` comment, in Markdown.
    pub docs: String,
    /// The public items, in the order of the file.
    pub items: Vec<Item>,
}

/// What the lines with an indent of four spaces belong to.
#[derive(Clone, PartialEq)]
enum Scope {
    None,
    /// The last item is a trait, a struct or an enum with an open body.
    Item(ItemKind),
    /// An `impl` block of the named type.
    Impl(String),
}

/// Reads the public items of a source file in the layout of `rustfmt`.
///
/// It reads up to the first `#[cfg(test)]`. Items sit at the start of a line, and
/// members have an indent of four spaces.
pub fn document_module(name: &str, path: &str, source: &str) -> ModuleDoc {
    let mut module_docs: Vec<&str> = Vec::new();
    let mut items: Vec<Item> = Vec::new();
    let mut methods: Vec<(String, Item)> = Vec::new();
    let mut docs: Vec<&str> = Vec::new();
    let mut scope = Scope::None;
    let mut lines = source.lines();

    while let Some(line) = lines.next() {
        if line == "#[cfg(test)]" {
            break;
        }
        if let Some(text) = line.strip_prefix("//!") {
            module_docs.push(text.trim());
            continue;
        }
        let member = line.starts_with("    ") && !line.starts_with("     ");
        let text = line.trim_start();
        if !member && text.len() != line.len() {
            continue;
        }
        if let Some(comment) = text.strip_prefix("///") {
            docs.push(comment.strip_prefix(' ').unwrap_or(comment));
            continue;
        }
        if text.starts_with("#[") {
            continue;
        }
        let comment = std::mem::take(&mut docs).join("\n");
        if text == "}" && !member {
            scope = Scope::None;
        }

        if member {
            let found = match &scope {
                Scope::None => None,
                Scope::Item(ItemKind::Trait) => declaration(text),
                Scope::Item(ItemKind::Enum) => identifier(text).map(|n| (ItemKind::Variant, n)),
                Scope::Item(_) => text
                    .strip_prefix("pub ")
                    .and_then(identifier)
                    .map(|n| (ItemKind::Field, n)),
                Scope::Impl(_) => text.strip_prefix("pub ").and_then(declaration),
            };
            if let Some((kind, name)) = found {
                let item = Item {
                    kind,
                    name: name.to_owned(),
                    signature: signature(kind, text, &mut lines),
                    docs: comment,
                    members: Vec::new(),
                };
                match &scope {
                    Scope::Impl(owner) => methods.push((owner.clone(), item)),
                    _ => items
                        .last_mut()
                        .expect("an open item is in the list")
                        .members
                        .push(item),
                }
            }
            continue;
        }

        if let Some(rest) = text.strip_prefix("impl ") {
            // The methods of a trait have their comments on the trait.
            if let Some(owner) = rest.strip_suffix(" {").filter(|o| !o.contains(" for ")) {
                scope = Scope::Impl(owner.to_owned());
            }
        } else if let Some((kind, name)) = text.strip_prefix("pub ").and_then(declaration) {
            items.push(Item {
                kind,
                name: name.to_owned(),
                signature: signature(kind, text, &mut lines),
                docs: comment,
                members: Vec::new(),
            });
            if text.ends_with('{') && kind != ItemKind::Function {
                scope = Scope::Item(kind);
            }
        }
    }

    for (owner, method) in methods {
        if let Some(item) = items.iter_mut().find(|item| item.name == owner) {
            item.members.push(method);
        }
    }
    ModuleDoc {
        name: name.to_owned(),
        path: path.to_owned(),
        docs: module_docs.join("\n"),
        items,
    }
}

/// Returns the identifier at the start of `text`.
fn identifier(text: &str) -> Option<&str> {
    let end = text
        .find(|c: char| !c.is_ascii_alphanumeric() && c != '_')
        .unwrap_or(text.len());
    (end > 0).then(|| &text[..end])
}

/// Returns the kind and the name of a declaration without its `pub`.
fn declaration(text: &str) -> Option<(ItemKind, &str)> {
    [
        ("trait ", ItemKind::Trait),
        ("struct ", ItemKind::Struct),
        ("enum ", ItemKind::Enum),
        ("type ", ItemKind::TypeAlias),
        ("unsafe extern \"C\" fn ", ItemKind::Function),
        ("extern \"C\" fn ", ItemKind::Function),
        ("const fn ", ItemKind::Function),
        ("fn ", ItemKind::Function),
        ("const ", ItemKind::Constant),
        ("static ", ItemKind::Constant),
    ]
    .into_iter()
    .find_map(|(word, kind)| Some((kind, identifier(text.strip_prefix(word)?)?)))
}

/// Returns a declaration on one line, and reads its other lines when it has more.
fn signature<'a>(kind: ItemKind, first: &str, lines: &mut impl Iterator<Item = &'a str>) -> String {
    if matches!(kind, ItemKind::Field | ItemKind::Variant) {
        return first.trim_end_matches(',').to_owned();
    }
    if kind == ItemKind::Constant {
        let end = first.find(" =").unwrap_or(first.len());
        return first[..end].to_owned();
    }
    let mut text = first.to_owned();
    while !text.ends_with(['{', ';', '}']) {
        let Some(next) = lines.next() else { break };
        if !text.ends_with('(') && !next.trim_start().starts_with(')') {
            text.push(' ');
        }
        text.push_str(next.trim());
    }
    text.trim_end_matches(['{', ';', ' '])
        .replace(",)", ")")
        .to_owned()
}

/// Returns the documentation of every module in [`MODULES`].
pub fn modules() -> Vec<ModuleDoc> {
    MODULES
        .iter()
        .map(|(name, path, source)| document_module(name, path, source))
        .collect()
}

fn item_json(module: Option<&str>, item: &Item) -> Value {
    let mut pairs = Vec::new();
    if let Some(module) = module {
        pairs.push(("module".to_owned(), Value::string(module)));
    }
    let Value::Object(rest) = Value::object([
        ("kind", Value::string(item.kind.as_str())),
        ("name", Value::string(&item.name)),
        ("signature", Value::string(&item.signature)),
        ("docs", Value::string(&item.docs)),
        (
            "members",
            Value::array(item.members.iter().map(|member| item_json(None, member))),
        ),
    ]) else {
        unreachable!("an item is an object")
    };
    pairs.extend(rest);
    Value::Object(pairs)
}

/// The stages from the clinical rule to the page: name, what happens, and where.
const PIPELINE: [(&str, &str, &str); 7] = [
    (
        "Specification",
        "A clinician reads and changes the rules as plain-English scenarios.",
        "projects/clinical-calc/specs",
    ),
    (
        "Exact engine",
        "Rust code calculates with exact fractions. It uses no external package and no \
         floating-point number.",
        "projects/clinical-calc/rust/src",
    ),
    (
        "Formal proofs",
        "Lean 4 proves the safety theorems for every valid input of a model of the engine. Tests \
         compare the model with the WebAssembly file and lock the Rust source that it describes.",
        "//projects/clinical-calc/lean:proof_certificate",
    ),
    (
        "Verification",
        "The build runs every scenario and every invariant, and checks the proof certificate. One \
         failure stops the build.",
        "//projects/clinical-calc/rust:verification_bundle",
    ),
    (
        "WebAssembly",
        "Bazel compiles the same source to one WebAssembly file for the browser.",
        "//projects/clinical-calc/rust:clinical_calc_wasm",
    ),
    (
        "Interface test",
        "A test loads that WebAssembly file and compares its answers with the scenarios.",
        "//projects/clinical-calc/rust:wasm_smoke_test",
    ),
    (
        "Web page",
        "The page sends JSON text to the WebAssembly file. No patient data leaves the browser.",
        "projects/clinical-calc",
    ),
];

/// How to add a calculator: the title and the instruction of each step.
const ADD_CALCULATOR: [(&str, &str); 6] = [
    (
        "Write the scenarios first",
        "Add a file to `specs/` with the tag `@calculator:<id>`. Agree the text with a clinician.",
    ),
    (
        "Create the module",
        "Add `src/<id>.rs` and declare it in `src/lib.rs`. Use `Rational` for every clinical value.",
    ),
    (
        "Implement the trait",
        "Implement `ClinicalCalculator`. Return a `CalcError` with a clear message for each input \
         that is not safe to calculate.",
    ),
    (
        "Register it",
        "Add the calculator to `CalculatorRegistry::default`. The catalogue and the WebAssembly \
         functions then offer it without a change.",
    ),
    (
        "Connect the scenarios",
        "Implement `ScenarioWorld` for the new steps and add the id to `world_for`.",
    ),
    (
        "Add the invariants",
        "State the safety rules as checks in `src/invariants.rs`, and add a broken calculation for \
         each one to `tests/invariants_test.rs`. Then run `ci test -- //projects/clinical-calc/...`.",
    ),
];

/// The rules for a caller of the WebAssembly functions, in order.
const CALLING_CONVENTION: [&str; 5] = [
    "Instantiate the module with no imports. It exports `memory` and the functions below.",
    "To send text, encode it as UTF-8, call `wasm_alloc` with its byte length, and write the \
     bytes at the returned pointer.",
    "A `u64` result is `(pointer << 32) | length`. JavaScript receives a signed BigInt: use \
     `BigInt.asUintN(64, value)` first.",
    "Create a new view of `memory.buffer` after each call, because a call can move the memory.",
    "Copy the text of the result, then call `wasm_dealloc` with the pointer and the length. Free \
     each request in the same way.",
];

/// Returns the `api_reference` section of the verification bundle.
pub fn api_reference(registry: &CalculatorRegistry) -> Value {
    let modules = modules();
    let select = |wanted: fn(&Item) -> bool| {
        Value::array(modules.iter().flat_map(|module| {
            let items = module.items.iter().filter(move |item| wanted(item));
            items.map(|item| item_json(Some(&module.name), item))
        }))
    };
    Value::object([
        (
            "modules",
            Value::array(modules.iter().map(|module| {
                Value::object([
                    ("name", Value::string(&module.name)),
                    ("path", Value::string(&module.path)),
                    ("docs", Value::string(&module.docs)),
                    (
                        "items",
                        Value::strings(module.items.iter().map(|item| &item.name)),
                    ),
                ])
            })),
        ),
        ("traits", select(|item| item.kind == ItemKind::Trait)),
        (
            "types",
            select(|item| {
                matches!(
                    item.kind,
                    ItemKind::Struct | ItemKind::Enum | ItemKind::TypeAlias
                )
            }),
        ),
        (
            "functions",
            select(|item| item.kind == ItemKind::Function && !is_export(item)),
        ),
        ("constants", select(|item| item.kind == ItemKind::Constant)),
        (
            "wasm_abi",
            Value::object([
                ("api_version", Value::count(wasm_abi::API_VERSION as usize)),
                ("max_input_bytes", Value::count(wasm_abi::MAX_INPUT_BYTES)),
                ("calling_convention", Value::strings(CALLING_CONVENTION)),
                ("exports", select(is_export)),
            ]),
        ),
        (
            "calculators",
            Value::array(registry.iter().map(|calculator| {
                Value::object([
                    ("id", Value::string(calculator.metadata().id)),
                    ("rust_interface", calculator.rust_interface_doc().to_json()),
                ])
            })),
        ),
        (
            "pipeline",
            Value::array(PIPELINE.iter().map(|(name, description, location)| {
                Value::object([
                    ("name", Value::string(name)),
                    ("description", Value::string(description)),
                    ("location", Value::string(location)),
                ])
            })),
        ),
        (
            "add_calculator",
            Value::object([
                (
                    "steps",
                    Value::array(ADD_CALCULATOR.iter().map(|(title, instruction)| {
                        Value::object([
                            ("title", Value::string(title)),
                            ("instruction", Value::string(instruction)),
                        ])
                    })),
                ),
                ("example_path", Value::string(EXAMPLE_PATH)),
                ("example_code", Value::string(EXAMPLE_CODE)),
            ]),
        ),
    ])
}

fn is_export(item: &Item) -> bool {
    item.signature.contains("extern \"C\"")
}

#[cfg(test)]
mod tests {
    use super::*;

    fn find<'a>(modules: &'a [ModuleDoc], module: &str, name: &str) -> &'a Item {
        let module = modules.iter().find(|m| m.name == module).unwrap();
        let item = module.items.iter().find(|item| item.name == name);
        item.unwrap_or_else(|| panic!("{}::{name} is not documented", module.name))
    }

    #[test]
    fn every_public_item_has_a_comment() {
        for module in modules() {
            assert!(!module.docs.is_empty(), "{}", module.name);
            assert!(!module.items.is_empty(), "{}", module.name);
            for item in &module.items {
                for documented in std::iter::once(item).chain(&item.members) {
                    assert!(
                        !documented.docs.is_empty(),
                        "{}::{} {}",
                        module.name,
                        item.name,
                        documented.signature
                    );
                }
            }
        }
    }

    #[test]
    fn every_module_of_the_crate_is_listed() {
        let declared: Vec<&str> = include_str!("lib.rs")
            .lines()
            .filter_map(|line| line.strip_prefix("pub mod ")?.strip_suffix(';'))
            .collect();
        let mut listed = MODULES.map(|(name, _, _)| name);
        listed.sort_unstable();
        assert_eq!(declared, listed);
    }

    #[test]
    fn reads_signatures_and_members() {
        let modules = modules();
        let calculator = find(&modules, "engine", "ClinicalCalculator");
        assert_eq!(calculator.kind, ItemKind::Trait);
        let methods: Vec<_> = calculator.members.iter().map(|m| &m.name).collect();
        assert_eq!(
            methods,
            [
                "metadata",
                "schema_json",
                "reference_data",
                "evaluate_json",
                "rust_interface_doc"
            ]
        );
        assert_eq!(
            calculator.members[3].signature,
            "fn evaluate_json(&self, input_json: &str) -> Result<String, CalcError>"
        );
        let drug = find(&modules, "local_anaesthetic", "Drug");
        let members: Vec<_> = drug.members.iter().map(|m| (m.kind, &*m.name)).collect();
        assert_eq!(members[0], (ItemKind::Field, "id"));
        assert!(members.contains(&(ItemKind::Function, "max_ml")));
        let status = find(&modules, "local_anaesthetic", "LimitStatus");
        assert_eq!(status.members[1].name, "AtLimit");
        let calculate = find(&modules, "local_anaesthetic", "calculate");
        assert!(calculate.docs.contains("[`FORMULARY`]"));
        let code = find(&modules, "error", "ErrorCode");
        assert_eq!(code.members[1].name, "InvalidWeight");
        assert_eq!(
            find(&modules, "wasm_abi", "wasm_evaluate_json").signature,
            "pub unsafe extern \"C\" fn wasm_evaluate_json(calc_id_ptr: *const u8, \
             calc_id_len: usize, input_ptr: *const u8, input_len: usize) -> u64"
        );
    }

    #[test]
    fn the_hand_written_names_exist() {
        let modules = modules();
        for calculator in CalculatorRegistry::default().iter() {
            let doc = calculator.rust_interface_doc();
            for name in [
                doc.calculator_type,
                doc.input_type,
                doc.output_type,
                doc.entry_point,
            ] {
                find(&modules, doc.module, name);
            }
        }
        find(&modules, "gherkin", "ScenarioWorld");
        find(&modules, "bdd_steps", "world_for");
        find(&modules, "engine", "CalculatorRegistry");
        for name in ["wasm_alloc", "wasm_dealloc"] {
            find(&modules, "wasm_abi", name);
        }
    }

    /// Removes comments, texts and character literals from Rust source.
    fn code_only(source: &str) -> String {
        let chars: Vec<char> = source.chars().collect();
        let mut out = String::new();
        let mut i = 0;
        while i < chars.len() {
            match chars[i] {
                '/' if chars.get(i + 1) == Some(&'/') => {
                    while i < chars.len() && chars[i] != '\n' {
                        i += 1;
                    }
                }
                '"' => {
                    i += 1;
                    while chars[i] != '"' {
                        i += if chars[i] == '\\' { 2 } else { 1 };
                    }
                    i += 1;
                }
                '\'' if chars[i + 1] == '\\' || chars[i + 2] == '\'' => {
                    i += if chars[i + 1] == '\\' { 3 } else { 2 };
                    while chars[i] != '\'' {
                        i += 1;
                    }
                    i += 1;
                }
                c => {
                    out.push(c);
                    i += 1;
                }
            }
        }
        out
    }

    fn float_in(code: &str) -> Option<&str> {
        for name in ["f16", "f32", "f64", "f128"] {
            let mut words = code.split(|c: char| !c.is_ascii_alphanumeric() && c != '_');
            if words.any(|word| word == name || word.ends_with(&format!("_{name}"))) {
                return Some(name);
            }
        }
        let bytes = code.as_bytes();
        let literal = bytes.windows(3).position(|w| {
            w[0].is_ascii_digit() && w[1] == b'.' && (w[2].is_ascii_digit() || w[2] == b' ')
        })?;
        Some(&code[literal..literal + 3])
    }

    #[test]
    fn no_module_uses_a_floating_point_number() {
        for (name, _, source) in MODULES {
            let source = source.split("#[cfg(test)]").next().unwrap();
            assert_eq!(float_in(&code_only(source)), None, "{name}");
        }
        for code in ["let x: f64 = y;", "let x = 1.5;", "y as f32", "2_f64"] {
            assert!(float_in(code).is_some(), "{code}");
        }
        assert_eq!(float_in(&code_only("0..=9; \"1.5\" // 1.5")), None);
    }
}
