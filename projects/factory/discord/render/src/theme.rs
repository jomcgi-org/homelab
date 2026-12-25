// The house theme: the files that the token source generates
// (projects/shared/design-system/), embedded as they are.

use serde_json::Value;
use std::sync::LazyLock;

macro_rules! generated {
    ($file:literal) => {
        include_str!(concat!(
            "../../../../shared/design-system/tokens/survey/",
            $file
        ))
    };
}

static TOKENS: LazyLock<Value> = LazyLock::new(|| parse(generated!("tokens.flat.json")));
pub static VEGA_LITE: LazyLock<Value> =
    LazyLock::new(|| parse(&for_engines(generated!("vega-lite.json"))));
pub static MERMAID: LazyLock<String> = LazyLock::new(|| for_engines(generated!("mermaid.json")));

fn parse(file: &str) -> Value {
    serde_json::from_str(file).expect("a generated theme file")
}

// for_engines gives the text and the title family the generic names cursive
// and fantasy, which fonts.conf maps back to them. Both engines remove the
// quotes from a font list, and usvg then refuses a family such as Source
// Sans 3, because an unquoted word cannot start with a digit.
fn for_engines(theme: &str) -> String {
    let house = parse(generated!("vega-lite.json"));
    let mut theme = theme.to_string();
    for (list, generic) in [
        (&house["font"], "cursive"),
        (&house["title"]["font"], "fantasy"),
    ] {
        let family = list.as_str().and_then(|list| list.split(',').next());
        let family = family.expect("a font list").replace('"', "\\\"");
        theme = theme.replace(&family, generic);
    }
    theme
}

// colour returns the light value of a role of the token source.
pub fn colour(role: &str) -> &'static str {
    TOKENS[role]["light"].as_str().expect("a colour role")
}

// text_font returns the font list of labels and tables.
pub fn text_font() -> &'static str {
    VEGA_LITE["font"].as_str().expect("a font list")
}

// mermaid_classes returns the definitions of the two marks, focal and compare,
// for a source that names one of them. Only these diagram types of mmdr take
// a classDef. The last definition of a class wins, so these go after the
// source.
pub fn mermaid_classes(source: &str) -> String {
    let kind = source
        .lines()
        .map(str::trim)
        .find(|line| !line.is_empty() && !line.starts_with("%%"))
        .unwrap_or_default()
        .to_ascii_lowercase();
    let takes_classes = ["flowchart", "graph", "statediagram", "requirementdiagram"]
        .iter()
        .any(|name| kind.starts_with(name));
    let marked = source
        .split(|c: char| !c.is_alphanumeric() && c != '_')
        .any(|word| matches!(word, "focal" | "compare"));
    if !takes_classes || !marked {
        return String::new();
    }
    let ink = colour("ink");
    [
        ("focal", "highlight", "focal"),
        ("compare", "tintComparison", "comparison"),
    ]
    .map(|(class, fill, stroke)| {
        let (fill, stroke) = (colour(fill), colour(stroke));
        format!("\nclassDef {class} fill:{fill},stroke:{stroke},color:{ink}")
    })
    .concat()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn marks_get_their_colours_from_the_tokens() {
        let classes = mermaid_classes("%% note\nflowchart TD\nA:::focal --> B");
        assert!(classes.contains(&format!("classDef focal fill:{}", colour("highlight"))));
        assert!(classes.contains(&format!("stroke:{}", colour("comparison"))));
        assert!(!mermaid_classes("stateDiagram-v2\nclass A compare").is_empty());
        // No mark, and a type that takes no classDef.
        assert_eq!(mermaid_classes("flowchart TD\nA --> B"), "");
        assert_eq!(mermaid_classes("pie\n\"focal\" : 1"), "");
    }

    #[test]
    fn engines_get_generic_font_names() {
        assert!(text_font().starts_with("cursive, "));
        let title = VEGA_LITE["title"]["font"].as_str().unwrap();
        assert!(title.starts_with("fantasy, "));
        assert!(parse(&MERMAID)["themeVariables"]["fontFamily"] == text_font());
    }
}
