// Run once per renderer. The parent compares every byte, including frame labels.
use renderer::*;
use serde_json::{json, Value};
use std::io::{self, BufWriter, Write};

struct Output<W>(W);

impl<W: Write> Output<W> {
    fn frame(&mut self, name: &str, data: impl AsRef<[u8]>) {
        let data = data.as_ref();
        for size in [name.len(), data.len()] {
            self.0
                .write_all(&u32::try_from(size).unwrap().to_le_bytes())
                .unwrap();
        }
        self.0.write_all(name.as_bytes()).unwrap();
        self.0.write_all(data).unwrap();
    }

    fn check_text(&mut self, text: &str) {
        self.frame(&format!("escape({text:?})"), escape(text));
        self.frame("is_number", [u8::from(is_number(text))]);
        let measured = text_width(text);
        self.frame("text_width", measured.to_le_bytes());
        for limit in [0.0, MIN_TEXT, 130.0, 300.0, measured] {
            self.frame(
                "wrap_words",
                serde_json::to_vec(&wrap_words(text, limit)).unwrap(),
            );
        }
    }

    fn check_strings(&mut self) {
        self.frame("MIN_TEXT", MIN_TEXT.to_le_bytes());
        self.frame("SIZE", SIZE.to_le_bytes());
        for c in '\0'..=char::MAX {
            self.frame(&format!("width U+{:04X}", c as u32), width(c).to_le_bytes());
        }
        for c in ('\0'..='\u{ff}').chain([
            '\u{100}',
            '\u{7ff}',
            '\u{800}',
            '\u{d7ff}',
            '\u{e000}',
            '\u{ffff}',
            '\u{10000}',
            char::MAX,
        ]) {
            self.check_text(c.encode_utf8(&mut [0; 4]));
        }
        for text in [
            "",
            " \t  ",
            "1T2:3",
            "1TT2:3",
            "1:2T3",
            "92%",
            "−4.5",
            "1é2",
            "1中2",
            "550e8400-e29b-41d4-a716-446655440000",
            "12m",
            "12ms",
            "12mss",
            "１２",
            "٣",
            "2026-12-25T07:02:11Z",
            "25 December 2026",
            "Sept 9,",
            "Jan 5, Feb 9",
            "a\n\nb\n",
            "a  b-c --- d",
            "🚀 漢字 e\u{301}",
            "&<>\"'\0\u{80}\u{9f}",
        ] {
            self.check_text(text);
        }
        for unit in ["i", "W-", "1", "漢", "&", "🧑‍💻"] {
            self.check_text(&unit.repeat(1000));
        }

        // Fixed xorshift seed. Include both arbitrary ASCII and frequent edge cases.
        let mut seed = 0x5eed_2827_u32;
        let mut next = || {
            seed ^= seed << 13;
            seed ^= seed >> 17;
            seed ^= seed << 5;
            seed as usize
        };
        let special = [
            '&', '<', '>', '"', '\'', ' ', ' ', '-', '\n', 'T', ':', '1', '2', '\u{301}', '漢',
            '🚀',
        ];
        for case in 0..2048 {
            let mut text = String::new();
            if case % 16 == 0 {
                text.push_str(&"W".repeat(next() % 1000));
            }
            for _ in 0..next() % 128 {
                text.push(match next() % 8 {
                    0..=2 => (next() % 128) as u8 as char,
                    3 => (0x80 + next() % 32) as u8 as char,
                    _ => special[next() % special.len()],
                });
            }
            self.check_text(&text);
        }
    }

    fn check_svg(&mut self, label: &str, body: &[u8]) {
        self.frame(label, serde_json::to_vec(&svg(body)).unwrap());
    }

    fn check_tables(&mut self) {
        for body in [
            r#"{"columns":["x"],"rows":[["a"],[""]]}"#,
            r#"{"columns":["Name","Count"],"align":["center","right"],"rows":[["A < B","92%"]]}"#,
            r#"{"columns":["empty"],"rows":[]}"#,
            r#"{"columns":["\u0000&"],"rows":[["\u0080\n\u009f\""]]}"#,
            r#"{"columns":[],"rows":[]}"#,
            r#"{"columns":["a"],"rows":[[]]}"#,
            r#"{"columns":["a"],"rows":[[1]]}"#,
            r#"{"columns":["a"],"rows":[],"align":["bad"]}"#,
            "null",
            "{",
        ] {
            self.check_svg("table", body.as_bytes());
        }
        for n in [1, 3, 6, 12, 13] {
            let row = vec!["25 December 2026\nlong-hyphenated-name 文"; n];
            let body = json!({"columns": vec!["Column"; n], "rows": [row]}).to_string();
            self.check_svg("columns", body.as_bytes());
        }
        // Two full cycles through 0..=100 rows. Keep early rows narrow so
        // a late date, number or long word can change the layout by itself.
        let late = [
            "25 December 2026",
            "Sept 9,",
            "Jan 5, Feb 9",
            "2026-12-25T07:02:11Z",
            "WWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWW",
            "one-very-long-hyphenated-word-with-a-tail",
            "12,431,123,456,789,123",
        ];
        let short = [
            "",
            "a",
            "92%",
            "12,431",
            "漢🚀",
            "&<>'\"",
            "\0\u{1f}\u{80}\u{9f}",
            "a\nb",
        ];
        let mut seed = 0x2827_2026_u32;
        for case in 0..202 {
            let cols = case % 12 + 1;
            let count = case % 101;
            let wide_row = if count == 0 {
                0
            } else if case % 3 == 0 {
                count - 1
            } else {
                seed = seed.wrapping_mul(1664525).wrapping_add(1013904223);
                if count > 25 {
                    25 + (seed >> 16) as usize % (count - 25)
                } else {
                    (seed >> 16) as usize % count
                }
            };
            let mut rows = Vec::new();
            for row in 0..count {
                let mut cells = Vec::new();
                for col in 0..cols {
                    seed = seed.wrapping_mul(1664525).wrapping_add(1013904223);
                    cells.push(if row == wide_row {
                        late[(case + col) % late.len()]
                    } else {
                        short[(seed >> 16) as usize % short.len()]
                    });
                }
                rows.push(cells);
            }
            let mut body = json!({"columns": vec!["Col"; cols], "rows": rows});
            if case % 5 != 0 {
                let align = ["left", "center", "right", ""];
                body["align"] = json!((0..cols).map(|n| align[(case + n) % 4]).collect::<Vec<_>>());
            }
            self.check_svg(
                &format!("seeded table {case} ({cols}x{count})"),
                &serde_json::to_vec(&body).unwrap(),
            );
        }
    }

    fn check_theme(&mut self) {
        let tokens: Value = serde_json::from_str(include_str!(concat!(
            env!("RENDER_ROOT"),
            "/../../../shared/design-system/tokens/survey/tokens.flat.json"
        )))
        .unwrap();
        let mut roles: Vec<_> = tokens.as_object().unwrap().keys().collect();
        roles.sort();
        for role in roles {
            self.frame(&format!("colour({role:?})"), colour(role));
        }
        self.frame("text_font", text_font());
        self.frame("VEGA_LITE", serde_json::to_vec(&*VEGA_LITE).unwrap());
        self.frame("MERMAID", MERMAID.as_bytes());

        for kind in [
            "flowchart TD",
            "Graph LR",
            "STATEDIAGRAM-v2",
            "requirementDiagram",
            "sequenceDiagram",
            "pie",
            "%% flowchart",
            "",
        ] {
            for mark in [
                "focal",
                "compare",
                "FOCAL",
                "nonfocal",
                "compare_x",
                "écompare",
                "",
            ] {
                let source = format!("  %% comment\n\n  {kind}\nA:::{mark} --> B");
                self.frame("mermaid_classes", mermaid_classes(&source));
            }
        }
    }

    fn check_chart(&mut self, body: &[u8]) {
        let mut spec: Value = serde_json::from_slice(body).unwrap();
        fit(&mut spec);
        self.frame("fit", serde_json::to_vec(&spec).unwrap());
        self.frame("/vega-lite", prepare("/vega-lite", body));
    }
}

fn main() {
    let mut out = Output(BufWriter::new(io::stdout().lock()));
    out.check_strings();
    out.check_tables();
    out.check_theme();
    let mut paths: Vec<_> = std::fs::read_dir(concat!(env!("RENDER_ROOT"), "/goldens"))
        .unwrap()
        .map(|entry| entry.unwrap().path())
        .collect();
    paths.sort();
    for path in paths {
        let name = path.file_name().unwrap().to_str().unwrap();
        if name.ends_with(".table.json") {
            out.check_svg(name, &std::fs::read(&path).unwrap());
        } else if name.ends_with(".json") && !name.ends_with(".figure.json") {
            out.check_chart(&std::fs::read(&path).unwrap());
        }
    }
    for spec in [
        json!({}),
        json!({"mark": "point", "config": {"axis": null}, "background": "red"}),
        json!({"mark": "bar", "width": 800, "title": "漢字 🚀 e\u{301}"}),
        json!({"layer": [{"mark": "bar"}, {"mark": "text"}]}),
        json!({"hconcat": [{"mark": "bar", "width": 130}, {"mark": "point"}]}),
        json!({"mark": "point", "data": {"values": []}}),
        json!({"mark": "line", "data": {"values": [{"job": "build"}, {"job": "test"}]},
            "encoding": {"color": {"field": "job", "type": "nominal", "legend": {"title": "Job"}}}}),
    ] {
        out.check_chart(&serde_json::to_vec(&spec).unwrap());
    }
    out.0.flush().unwrap();
}
