// Ask rustc to tokenize the source without expanding any candidate macros.
// Comments disappear and strings (including raw strings) stay opaque.
extern crate proc_macro;

use proc_macro::{Delimiter, Spacing, TokenStream, TokenTree};
use std::{env, fs};

const SURVEY_PREFIX: &str = "\"../../../../shared/design-system/tokens/survey/\"";

fn is_allowed_macro(name: &str) -> bool {
    matches!(
        name,
        "assert"
            | "assert_eq"
            | "assert_ne"
            | "concat"
            | "eprintln"
            | "format"
            | "matches"
            | "panic"
            | "println"
            | "todo"
            | "unimplemented"
            | "unreachable"
            | "vec"
            | "write"
            | "writeln"
    )
}

fn check_tokens(file: &str, stream: TokenStream, in_custom_macro_arg: bool) {
    let mut tokens = stream.into_iter().peekable();
    let mut prev_dollar = false;
    let mut prev_colon_colon = false;
    let mut prev_colon = false;
    while let Some(token) = tokens.next() {
        match token {
            TokenTree::Punct(p) if p.as_char() == '#' => {
                if let Some(TokenTree::Group(g)) = tokens.peek() {
                    if g.delimiter() == Delimiter::Bracket && test_only(g.stream()) {
                        tokens.next();
                    }
                }
                prev_dollar = false;
                prev_colon_colon = false;
                prev_colon = false;
            }
            TokenTree::Punct(p) => {
                let c = p.as_char();
                prev_colon_colon = prev_colon && c == ':';
                prev_colon = c == ':' && p.spacing() == Spacing::Joint;
                prev_dollar = c == '$';
            }
            TokenTree::Group(g) => {
                check_tokens(file, g.stream(), in_custom_macro_arg);
                prev_dollar = false;
                prev_colon_colon = false;
                prev_colon = false;
            }
            TokenTree::Ident(id) => {
                let raw = id.to_string();
                let name = raw.strip_prefix("r#").unwrap_or(&raw);
                let bang = matches!(
                    tokens.peek(),
                    Some(TokenTree::Punct(p)) if p.as_char() == '!' && p.spacing() == Spacing::Alone
                );
                let alias =
                    matches!(tokens.peek(), Some(TokenTree::Ident(id)) if id.to_string() == "as");

                if name == "include_str" {
                    if file == "theme.rs" && bang {
                        tokens.next();
                        if matches!(tokens.peek(), Some(TokenTree::Group(_))) {
                            if let Some(TokenTree::Group(g)) = tokens.next() {
                                if allowed_theme_include(g.stream()) {
                                    prev_dollar = false;
                                    prev_colon_colon = false;
                                    prev_colon = false;
                                    continue;
                                }
                            }
                        }
                    }
                    panic!("{file}: forbidden Rust token {name}");
                }

                let forbidden = matches!(
                    name,
                    "kani"
                        | "oracle"
                        | "cfg"
                        | "cfg_attr"
                        | "cfg_select"
                        | "crate_name"
                        | "option_env"
                        | "module_path"
                        | "env"
                        | "type_name"
                        | "type_name_of_val"
                        | "fs"
                        | "process"
                        | "include"
                        | "include_bytes"
                        | "extern"
                        | "asm"
                        | "global_asm"
                        | "naked_asm"
                        | "debug_assert"
                        | "debug_assert_eq"
                        | "debug_assert_ne"
                        | "read_link"
                        | "read_dir"
                        | "metadata"
                        | "symlink_metadata"
                        | "canonicalize"
                        | "exists"
                        | "try_exists"
                        | "is_file"
                        | "is_dir"
                        | "is_symlink"
                        | "track_caller"
                        | "Location"
                        | "Path"
                        | "PathBuf"
                        | "OpenOptions"
                ) || (name == "file"
                    && !prev_dollar
                    && (bang || alias || prev_colon_colon || in_custom_macro_arg));

                if forbidden {
                    panic!("{file}: forbidden Rust token {name}");
                }

                let custom_macro_call = bang && !is_allowed_macro(name);
                if custom_macro_call {
                    tokens.next();
                    if matches!(tokens.peek(), Some(TokenTree::Group(_))) {
                        if let Some(TokenTree::Group(g)) = tokens.next() {
                            check_tokens(file, g.stream(), true);
                        }
                    }
                }
                prev_dollar = false;
                prev_colon_colon = false;
                prev_colon = false;
            }
            _ => {
                prev_dollar = false;
                prev_colon_colon = false;
                prev_colon = false;
            }
        }
    }
}

fn allowed_theme_include(args: TokenStream) -> bool {
    let mut tokens = args.into_iter();
    let Some(TokenTree::Ident(macro_name)) = tokens.next() else {
        return false;
    };
    let Some(TokenTree::Punct(bang)) = tokens.next() else {
        return false;
    };
    let Some(TokenTree::Group(concat_args)) = tokens.next() else {
        return false;
    };
    if tokens.next().is_some()
        || macro_name.to_string() != "concat"
        || bang.as_char() != '!'
        || concat_args.delimiter() != Delimiter::Parenthesis
    {
        return false;
    }
    let mut inner = concat_args.stream().into_iter();
    let Some(TokenTree::Literal(prefix)) = inner.next() else {
        return false;
    };
    let Some(TokenTree::Punct(comma)) = inner.next() else {
        return false;
    };
    if prefix.to_string() != SURVEY_PREFIX || comma.as_char() != ',' {
        return false;
    }
    match (inner.next(), inner.next(), inner.next()) {
        (Some(TokenTree::Punct(d)), Some(TokenTree::Ident(var)), None)
            if d.as_char() == '$' && var.to_string() == "file" =>
        {
            true
        }
        (Some(TokenTree::Literal(lit)), None, None) => {
            let text = lit.to_string();
            text.starts_with('"')
                && text.ends_with('"')
                && !text.contains("..")
                && !text.contains('/')
        }
        _ => false,
    }
}

fn test_only(attr: TokenStream) -> bool {
    let mut tokens = attr.into_iter();
    matches!((tokens.next(), tokens.next(), tokens.next()),
        (Some(TokenTree::Ident(name)), Some(TokenTree::Group(args)), None)
        if name.to_string() == "cfg" && args.delimiter() == Delimiter::Parenthesis
            && args.stream().to_string() == "test")
}

#[proc_macro]
pub fn check(_: TokenStream) -> TokenStream {
    let root = env::var("RENDER_ROOT").unwrap();
    for file in ["chart.rs", "table.rs", "theme.rs"] {
        let source = fs::read_to_string(format!("{root}/src/{file}")).unwrap();
        check_tokens(file, source.parse().expect("invalid Rust tokens"), false);
    }
    TokenStream::new()
}
