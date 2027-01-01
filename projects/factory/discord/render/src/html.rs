// HTML pictures: the check of a source, the house style and the commands that
// draw it. takumi runs no script, has no network code and reads no file for a
// document from standard input. The check refuses such a source before that.

use crate::{fragment_only, theme, INTERNAL};
use std::path::{Path, PathBuf};
use std::process::Command;

// The layout width and the scale of a picture: 1140 pixels stay sharp on a
// phone, and MAX_SIDE then leaves 1365 px of height.
const WIDTH: &str = "380";
pub const SCALE: &str = "3";

// The address space of one takumi process in KiB. A usual page maps under 64
// MiB. The pod has 512 MiB, so a hostile page ends its own process and not
// the server.
const MEMORY_KIB: &str = "262144";

// takumi reads no system font and no fonts.conf. It takes a missing glyph from
// the first of these files that has it.
const FONTS: [&str; 9] = [
    "source/SourceSans3-Regular.ttf",
    "source/SourceSans3-Medium.ttf",
    "source/SourceSans3-Semibold.ttf",
    "source/SourceSerif4-Semibold.ttf",
    "noto/NotoColorEmoji.ttf",
    "dejavu/DejaVuSans.ttf",
    "dejavu/DejaVuSans-Bold.ttf",
    "dejavu/DejaVuSansMono.ttf",
    "dejavu/DejaVuSansMono-Bold.ttf",
];

// Tags that load, run or embed something.
const TAGS: [&str; 19] = [
    "applet",
    "base",
    "embed",
    "feimage",
    "foreignobject",
    "form",
    "frame",
    "frameset",
    "iframe",
    "image",
    "img",
    "include",
    "link",
    "meta",
    "object",
    "picture",
    "script",
    "source",
    "video",
];

// allowed reports whether a source refers to nothing outside itself. It reads
// the tags as written, and the rest also behind character references and CSS
// escapes.
// invariant: HOME-585-2
pub fn allowed(input: &str) -> bool {
    let lower = input.to_ascii_lowercase();
    let refused_tag = lower.split('<').skip(1).any(|tag| {
        let name = tag.split(|c: char| !c.is_ascii_alphanumeric() && c != ':');
        let name = name.into_iter().next().unwrap_or_default();
        TAGS.contains(&name.rsplit(':').next().unwrap_or_default())
    });
    let text = unescape(&unescape(&lower, "&#x", 16), "&#", 10);
    let compact: String = unescape(&text, "\\", 16).split_whitespace().collect();
    let refused = [
        "<!entity",
        "&lpar;",
        "&bsol;",
        "src=",
        "srcset=",
        "src(",
        "background=",
        "image-set(",
    ];
    // A scheme matters only at the start of a value, and not in prose.
    let refused_scheme = ["javascript:", "data:", "file:"].iter().any(|scheme| {
        compact
            .match_indices(scheme)
            .any(|(at, _)| compact[..at].ends_with(['"', '\'', '=', '(']))
    });
    let follows = |marker: &str, allowed: &[&str]| {
        compact.match_indices(marker).all(|(at, _)| {
            let rest = &compact[at + marker.len()..];
            allowed.iter().any(|text| rest.starts_with(text))
        })
    };
    !refused_tag
        && !refused_scheme
        && !refused.iter().any(|token| compact.contains(token))
        && follows("<!doctype", &["html>"])
        // takumi has this sheet built in.
        && follows("@import", &["\"tailwindcss\"", "'tailwindcss'"])
        && fragment_only(&compact, "href=")
        && fragment_only(&compact, "url(")
}

// unescape replaces the escapes that start with marker by their characters. A
// CSS escape has at most six digits, and without a digit it is the next
// character.
fn unescape(text: &str, marker: &str, radix: u32) -> String {
    let css = marker == "\\";
    let mut parts = text.split(marker);
    let mut out = parts.next().unwrap_or_default().to_string();
    for part in parts {
        let digits = part.chars().take_while(|c| c.is_digit(radix)).count();
        let (code, rest) = part.split_at(if css { digits.min(6) } else { digits });
        match u32::from_str_radix(code, radix).ok().and_then(char::from_u32) {
            Some(character) => {
                out.push(character.to_ascii_lowercase());
                out.push_str(rest.strip_prefix(';').filter(|_| !css).unwrap_or(rest));
            }
            None => {
                out.push_str(if css { "" } else { marker });
                out.push_str(part);
            }
        }
    }
    out
}

// An offline frame needs no browser hint about which layers to prepare.
// view-box is already the SVG default. Other boxes (notably fill-box) change
// the pivot, so leave them for --deny-warnings.
fn redundant_hint(declaration: &str) -> bool {
    let Some((name, value)) = declaration.split_once(':') else {
        return false;
    };
    match name.trim().to_ascii_lowercase().as_str() {
        "transform-box" => value.trim().eq_ignore_ascii_case("view-box"),
        "will-change" => value.split(',').all(|part| {
            let part = part.trim();
            part.eq_ignore_ascii_case("transform") || part.eq_ignore_ascii_case("opacity")
        }),
        _ => false,
    }
}

// Only rewrite whole declarations in a style sheet. Skip strings, comments
// and function arguments, which can contain the same punctuation.
fn animation_css(css: &str, out: &mut String) {
    let mut chars = css.char_indices().peekable();
    let (mut start, mut depth, mut parens) = (0, 0usize, 0usize);
    while let Some((at, ch)) = chars.next() {
        match ch {
            '\\' => {
                chars.next();
            }
            '"' | '\'' => {
                while let Some((_, next)) = chars.next() {
                    if next == '\\' {
                        chars.next();
                    } else if next == ch {
                        break;
                    }
                }
            }
            '/' if chars.next_if(|(_, c)| *c == '*').is_some() => {
                while let Some((_, next)) = chars.next() {
                    if next == '*' && chars.next_if(|(_, c)| *c == '/').is_some() {
                        break;
                    }
                }
            }
            '(' => parens += 1,
            ')' => parens = parens.saturating_sub(1),
            '{' | '}' | ';' if parens == 0 => {
                let part = &css[start..at];
                if depth == 0 || ch == '{' || !redundant_hint(part) {
                    out.push_str(part);
                    out.push(ch);
                } else if ch == '}' {
                    out.push(ch);
                }
                if ch == '{' {
                    depth += 1;
                } else if ch == '}' {
                    depth = depth.saturating_sub(1);
                }
                start = at + 1;
            }
            _ => {}
        }
    }
    out.push_str(&css[start..]);
}

// styles_first moves each style element before the rest, in their order. takumi
// applies the rules of a style element inside an SVG to that SVG only, and its
// keyframes to nothing.
pub fn styles_first(source: &str) -> String {
    // The bytes keep their places, because only ASCII letters change.
    let lower = source.to_ascii_lowercase();
    let (mut styles, mut rest, mut last) = (String::new(), String::new(), 0);
    for (start, _) in lower.match_indices("<style") {
        let named = lower[start + 6..].starts_with(|c: char| c == '>' || c.is_ascii_whitespace());
        let Some(end) = lower[start..].find("</style>").filter(|_| named) else {
            continue;
        };
        if start >= last {
            rest.push_str(&source[last..start]);
            last = start + end + "</style>".len();
            let style = &source[start..start + end];
            if let Some((tag, css)) = style.split_once('>') {
                styles.push_str(tag);
                styles.push('>');
                animation_css(css, &mut styles);
                styles.push_str(&source[start + end..last]);
            } else {
                styles.push_str(&source[start..last]);
            }
        }
    }
    styles + &rest + &source[last..]
}

// themed puts the house style before the source. Its rules have the lowest
// specificity, so each rule of the source wins. The border reset is that of
// Tailwind, whose border utilities set only a width. Fit each box to the
// space inside its parent, which can be narrower than the page after padding.
pub fn themed(source: &str) -> String {
    let sans = theme::text_font().replacen("cursive", "\"Source Sans 3\"", 1);
    let colours: String = [
        ("surface", "surface"),
        ("band", "band"),
        ("ink", "ink"),
        ("ink2", "ink2"),
        ("edge", "edge"),
        ("hairline", "hairline"),
        ("good", "good"),
        ("bad", "bad"),
        ("warn", "warn"),
        ("focal", "focal"),
        ("comparison", "comparison"),
        ("third", "third"),
        ("tint-focal", "tintFocal"),
        ("tint-comparison", "tintComparison"),
        ("tint-third", "tintThird"),
        ("ground", "ground"),
        ("line", "line"),
        ("context", "context"),
        ("highlight", "highlight"),
        ("overprint", "overprint"),
    ]
    .iter()
    .map(|(name, role)| format!("--color-{name}:{};", theme::colour(role)))
    .collect();
    format!(
        "<!doctype html><style>\
         :where(:root){{{colours}--font-sans:{sans};--font-serif:\"Source Serif 4\",{sans};\
         --font-mono:\"DejaVu Sans Mono\",{sans}}}\
         *,::before,::after{{box-sizing:border-box;border:0 solid}}\
         :where(html,body){{margin:0;padding:0;overflow-wrap:anywhere}}\
         :where(body,body *){{max-width:100%;min-width:0}}\
         :where(html){{background:var(--color-surface);color:var(--color-ink);font-family:var(--font-sans)}}\
         :where(hr){{border-top:1px solid var(--color-hairline)}}\
         :where(code,kbd,pre,samp){{font-family:var(--font-mono)}}\
         </style>{source}"
    )
}

// limited adds a program with its limit of memory.
fn limited(process: &mut Command, program: &str) {
    process.args([
        "sh",
        "-c",
        "ulimit -v \"$0\" && exec \"$@\"",
        MEMORY_KIB,
        program,
    ]);
}

// fonts are the font files. The image and fidelity_test have them beside the
// server.
fn fonts() -> Result<Vec<PathBuf>, crate::Failure> {
    let server = std::env::current_exe().map_err(|_| INTERNAL)?;
    let folder = server.with_file_name("../../share/fonts/truetype");
    Ok(FONTS.iter().map(|font| folder.join(font)).collect())
}

// draw adds the command that reads the document from standard input and writes
// the PNG.
pub fn draw(process: &mut Command, scale: &str, png: &Path) -> Result<(), crate::Failure> {
    limited(process, "takumi");
    // The server classifies the warnings privately, including on /gif.
    process.args(["--deny-warnings", "image", "-"]);
    process.args(["--format", "png", "--width", WIDTH, "--dpr", scale]);
    for font in fonts()? {
        process.arg("--font").arg(font);
    }
    process.arg("-o").arg(png);
    Ok(())
}

// animate adds the command that reads the document from standard input and
// writes the GIF (../gif/main.rs).
pub fn animate(process: &mut Command, gif: &Path) -> Result<(), crate::Failure> {
    limited(process, "page-gif");
    process.arg(gif).arg(WIDTH).args(fonts()?);
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn refuses_what_is_outside_the_source() {
        for source in [
            "<script>1</script>",
            "<SCRIPT src=x>",
            "<p><iframe></iframe>",
            "<object></object>",
            "<embed>",
            "<applet>",
            "<form>",
            "<base>",
            r#"<link rel="stylesheet">"#,
            r#"<meta http-equiv="refresh">"#,
            r#"<img alt="x">"#,
            r##"<svg><image href="#a"/></svg>"##,
            r##"<svg><svg:feImage href="#a"/></svg>"##,
            "<svg><foreignObject/></svg>",
            r#"<input type="image" src = "a.png">"#,
            r#"<p srcset="a.png 1x">"#,
            r#"<a href="https://example.org">x</a>"#,
            r#"<a href=//example.org>x</a>"#,
            r#"<a href="javascript:alert(1)">x</a>"#,
            r#"<a href="&#106;avascript:alert(1)">x</a>"#,
            r#"<svg><use xlink:href = 'file:///etc/hostname'/></svg>"#,
            r#"<table background="data:image/png;base64,AAAA">"#,
            r#"<table background="file:///etc/hostname">"#,
            r#"<table background="https://example.org/a.png">"#,
            r#"<body background="a.png">"#,
            r#"<p style="background:url(https://example.org/a.png)">"#,
            r#"<p style="background:URL( 'data:image/png;base64,AAAA')">"#,
            r#"<p style="background:u\72l(/etc/hostname)">"#,
            r#"<p style="background:u\000072 l(/etc/hostname)">"#,
            r#"<p style="background:\u\r\l(/etc/hostname)">"#,
            r#"<p style="background:u&#114;l(/etc/hostname)">"#,
            r#"<p style="background:u&#X0072;l(/etc/hostname)">"#,
            r#"<p style="background:u&#92;72l(/etc/hostname)">"#,
            r#"<p style="background:url&lpar;/etc/hostname)">"#,
            r#"<p style="background:u&bsol;72l(/etc/hostname)">"#,
            r#"<p style='background:image-set("a.png" 1x)'>"#,
            r#"<style>@font-face{font-family:x;src:url(x.woff2)}</style>"#,
            r#"<style>@import "x.css";</style>"#,
            r#"<style>@\69mport url(tailwindcss);</style>"#,
            r#"<!DOCTYPE html SYSTEM "x.dtd"><p>"#,
            r#"<!DOCTYPE x [<!ENTITY y SYSTEM "file:///etc/hostname">]><p>"#,
        ] {
            assert!(!allowed(source), "{source}");
        }
    }

    #[test]
    fn allows_a_page_that_holds_all_it_draws() {
        for source in [
            "",
            "<p>plain</p>",
            r#"<!DOCTYPE html><html lang="en"><head><title>x</title></head><body>x</body></html>"#,
            r#"<style>@import "tailwindcss"; p{display:grid;box-shadow:0 1px 2px #0003}</style>"#,
            r#"<p tw="flex w-[10px] bg-linear-to-r">x</p>"#,
            r#"<style>p::before{content:"\201C\1F600"}.w-\[1px\]{width:1px}</style>"#,
            r##"<svg xmlns="http://www.w3.org/2000/svg"><metadata/><rect fill="url(#g)"/><use xlink:href="#g"/></svg>"##,
            "<p>JavaScript: 40%, data: 3 &lt;script&gt; &#8226; https://example.org &#x; &#99999999999;</p>",
        ] {
            assert!(allowed(source), "{source}");
        }
    }

    #[test]
    fn styles_move_before_the_rest() {
        for (source, want) in [
            ("<p>x</p>", "<p>x</p>"),
            ("<style>a", "<style>a"),
            ("<styled>a</style>", "<styled>a</style>"),
            (
                "<p>\u{e9}<svg><STYLE type='x'>a</Style><g/></svg><style>b</style>c",
                "<STYLE type='x'>a</Style><style>b</style><p>\u{e9}<svg><g/></svg>c",
            ),
            ("<style>a<style>b</style>c", "<style>a<style>b</style>c"),
        ] {
            assert_eq!(styles_first(source), want);
        }
        // What the move joins needs the check too.
        let split = "<scr<style></style>ipt>1</script>";
        assert!(allowed(split) && !allowed(&styles_first(split)));
    }

    #[test]
    fn only_redundant_animation_hints_leave_the_sheet() {
        let page = r#"<svg><style>
            .hop { will-change: transform, opacity;animation:hop 1.6s infinite}
            .wave{transform-origin:250px 180px; TRANSFORM-BOX: view-box }
            @keyframes hop{50%{transform:translateY(-12px)}}
        </style></svg><p>will-change:transform;</p>"#;
        assert_eq!(
            styles_first(page),
            r#"<style>
            .hop {animation:hop 1.6s infinite}
            .wave{transform-origin:250px 180px;}
            @keyframes hop{50%{transform:translateY(-12px)}}
        </style><svg></svg><p>will-change:transform;</p>"#
        );
        for css in [
            ".wave{transform-box:fill-box;transform-origin:center}",
            ".hop{will-change:transform,unknown;transform-box:wrong}",
            r#"p::after{content:"a;will-change:opacity;b"}"#,
            r"p{--label:a\;will-change:opacity;b:1}",
            "p{color:red;/*;will-change:transform;*/}",
            "p{color:var(--x,;will-change:opacity;)}",
        ] {
            let page = format!("<style>{css}</style>");
            assert_eq!(styles_first(&page), page);
        }
    }

    #[test]
    fn the_house_style_comes_first_and_has_the_tokens() {
        let page = themed("<p>heron</p>");
        assert!(page.starts_with("<!doctype html><style>:where(:root){--color-surface:"));
        assert!(page.ends_with("</style><p>heron</p>"));
        assert!(page.contains(&format!("--color-ink:{};", theme::colour("ink"))));
        assert!(page.contains("--font-sans:\"Source Sans 3\", "));
        assert!(!page.contains("cursive"));
    }
}
