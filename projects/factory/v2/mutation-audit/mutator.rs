//! Emit byte edits for one UTF-8 source on stdin. Only the runner writes files.
use serde_json::{json, Value};
use std::io::{self, Read};
use tree_sitter::{Node, Parser};

fn mutations(language: &str, source: &str) -> Result<Vec<Value>, String> {
    let grammar = match language {
        "go" => tree_sitter_go::LANGUAGE,
        "rs" => tree_sitter_rust::LANGUAGE,
        _ => return Err(format!("unsupported language: {language}")),
    };
    let mut parser = Parser::new();
    parser
        .set_language(&grammar.into())
        .map_err(|e| e.to_string())?;
    let tree = parser.parse(source, None).ok_or("parse cancelled")?;
    let root = tree.root_node();
    if root.has_error() {
        return Err("tree-sitter could not parse the source".into());
    }
    let mut edits = Vec::new();
    visit(root, source, false, &mut edits);
    Ok(edits)
}

fn edit(edits: &mut Vec<Value>, node: Node, kind: &str, replacement: &str) {
    edits.push(json!({
        "start": node.start_byte(), "end": node.end_byte(),
        "kind": kind, "replacement": replacement,
    }));
}

fn operator(op: &str) -> Option<(&'static str, &'static str)> {
    Some(match op {
        "==" => ("comparison", "!="),
        "!=" => ("comparison", "=="),
        "<" => ("comparison", "<="),
        "<=" => ("comparison", "<"),
        ">" => ("comparison", ">="),
        ">=" => ("comparison", ">"),
        "&&" => ("boolean", "||"),
        "||" => ("boolean", "&&"),
        "+" => ("arithmetic", "-"),
        "-" => ("arithmetic", "+"),
        "*" => ("arithmetic", "/"),
        "/" => ("arithmetic", "*"),
        "%" => ("arithmetic", "*"),
        "+=" => ("arithmetic", "-="),
        "-=" => ("arithmetic", "+="),
        "*=" => ("arithmetic", "/="),
        "/=" | "%=" => ("arithmetic", "*="),
        "++" => ("arithmetic", "--"),
        "--" => ("arithmetic", "++"),
        _ => return None,
    })
}

fn visit(node: Node, source: &str, mut conditional: bool, edits: &mut Vec<Value>) {
    let text = &source[node.byte_range()];
    match node.kind() {
        "import_declaration" | "use_declaration" | "extern_crate_declaration"
        | "comment" | "line_comment" | "block_comment" | "string_literal"
        | "raw_string_literal" | "interpreted_string_literal" | "char_literal"
        | "rune_literal" | "attribute_item" | "inner_attribute_item"
        | "macro_definition" | "token_tree" => return,
        "function_item" | "closure_expression" | "func_literal" => conditional = false,
        "binary_expression" | "assignment_statement" | "compound_assignment_expr"
        | "inc_statement" | "dec_statement" => {
            // A Go increment and a Rust compound assignment have anonymous
            // operators. Inspect direct children only, never nested tokens.
            let mut cursor = node.walk();
            for op in node.children(&mut cursor).filter(|n| !n.is_named()) {
                if let Some((kind, to)) = operator(&source[op.byte_range()]) {
                    edit(edits, op, kind, to);
                }
            }
        }
        "unary_expression" => {
            if let Some(op) = node.child(0).filter(|n| n.kind() == "!") {
                edit(edits, op, "boolean", "");
            }
        }
        "true" | "false" | "boolean_literal" => {
            let flipped = if text == "true" { "false" } else { "true" };
            edit(edits, node, "boolean", flipped);
            return;
        }
        "int_literal" | "integer_literal" => {
            for sign in ["+", "-"] {
                edit(edits, node, "boundary", &format!("({text} {sign} 1)"));
            }
        }
        "if_statement" | "if_expression" | "while_expression" | "for_clause"
        | "for_statement" | "match_pattern" => {
            conditional = true;
            let condition = node.child_by_field_name("condition").or_else(|| {
                // A Go "for x {}" has an expression instead of a for_clause.
                let mut cursor = node.walk();
                let first = node.named_children(&mut cursor).find(|n| !n.is_extra());
                first.filter(|n| {
                    node.kind() == "for_statement"
                        && !matches!(n.kind(), "block" | "range_clause" | "for_clause")
                })
            });
            if let Some(c) = condition {
                if !matches!(
                    c.kind(),
                    "let_condition" | "let_chain" | "boolean_literal" | "true" | "false"
                ) {
                    edit(edits, c, "condition", &format!("!({})", &source[c.byte_range()]));
                }
            }
        }
        "match_arm" | "expression_case" | "type_case" | "default_case"
        | "for_expression" | "loop_expression" | "communication_case" => conditional = true,
        "let_declaration" if node.child_by_field_name("alternative").is_some() => conditional = true,
        "return_statement" if conditional => edit(edits, node, "drop-return", ""),
        "return_expression" if conditional => edit(edits, node, "drop-return", "()"),
        _ => {}
    }

    // Rust puts outer attributes beside the item they guard. Other attributes
    // and doc comments between cfg(test) and the item do not consume the guard.
    let mut skip_next = false;
    let mut cursor = node.walk();
    for child in node.named_children(&mut cursor) {
        if child.is_extra() || matches!(child.kind(), "line_comment" | "block_comment") {
            continue;
        }
        if matches!(child.kind(), "attribute_item" | "inner_attribute_item") {
            let attr: String = source[child.byte_range()].split_whitespace().collect();
            if attr == "#![cfg(test)]" {
                return;
            }
            skip_next |= matches!(attr.as_str(), "#[cfg(test)]" | "#[test]");
        } else if skip_next {
            skip_next = false;
        } else {
            visit(child, source, conditional, edits);
        }
    }
}

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let language = std::env::args().nth(1).ok_or("expected go or rs")?;
    let mut source = String::new();
    io::stdin().read_to_string(&mut source)?;
    serde_json::to_writer(io::stdout().lock(), &mutations(&language, &source)?)?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn assert_kinds(language: &str, src: &str) {
        let edits = mutations(language, src).unwrap();
        let mut kinds: Vec<_> = edits.iter().map(|e| e["kind"].as_str().unwrap()).collect();
        kinds.sort_unstable();
        assert_eq!(
            kinds,
            [
                "arithmetic", "boolean", "boundary", "boundary", "comparison", "condition",
                "drop-return"
            ]
        );
        for e in edits {
            assert!(e["start"].as_u64().unwrap() < src.find("untouched").unwrap() as u64);
        }
    }

    #[test]
    fn go() {
        assert_kinds(
            "go",
            r#"package p
import _ "x/1+2"
func f(x int, b bool) int {
    if b && x < 3 { return x + x }
    return x
}
// untouched: if x != 4
const s = "5 + 6"
"#,
        );
    }

    #[test]
    fn rust() {
        assert_kinds(
            "rs",
            r#"use a::*;
fn f(x: i32, b: bool) -> i32 {
    if b && x < 3 { return x + x; }
    x
}
// untouched: if x != 4
const S: &str = "5 + 6";
#[cfg (test)]
// This whole module is a test.
#[allow(dead_code)]
mod tests { fn f() -> bool { 1 > 2 } }
#[test]
fn example() { let a = 2; }
"#,
        );
        assert!(mutations("rs", "#![cfg(test)]\nfn f() -> i32 { 1 }")
            .unwrap()
            .is_empty());
    }
}
