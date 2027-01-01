// Compile the editable module and its original tests at crate::table.
include!("../src/table.rs");

mod audit {
    use super::*;
    use serde_json::json;

    #[test]
    fn table_size_limits() {
        let accepts = |body: Value| svg(body.to_string().as_bytes()).is_some();
        for (columns, valid) in [(12, true), (13, false)] {
            assert_eq!(accepts(json!({"columns":vec!["x"; columns],"rows":[]})), valid);
        }
        for (rows, valid) in [(100, true), (101, false)] {
            assert_eq!(accepts(json!({"columns":["x"],"rows":vec![["x"]; rows]})), valid);
        }
        for (chars, valid) in [(1000, true), (1001, false)] {
            let text = "é".repeat(chars);
            assert_eq!(accepts(json!({"columns":["x"],"rows":[[text]]})), valid);
        }
        assert!(!accepts(json!({"columns":["a","b"],"align":["left"],"rows":[]})));
    }

    #[test]
    fn dates_numbers_and_words_at_the_break_point() {
        assert!(is_number("12ms"));
        assert!(!is_number("1ms"));
        assert!(is_number("1T2:3"));
        assert!(!is_number("1T2"));
        assert!(!is_number("1A2:3"));
        assert_eq!(words("Sept 8; 2 Sep"), ["Sept 8;", "2 Sep"]);
        assert_eq!(words("Jan, 5"), ["Jan,", "5"]);
        assert_eq!(narrowest(&"W".repeat(12)), text_width(&"W".repeat(12)));
        assert_eq!(narrowest(&"W".repeat(13)), 0.0);
        assert_eq!(wrap_words("… …", text_width("… …")), ["… …"]);
        assert_eq!(wrap("………", 28.0), ["……", "…"]);
        assert_eq!(wrap("-………", 34.0), ["-……", "…"]);
        assert_eq!(wrap("a-………", 42.0), ["a-", "………"]);
    }

    #[test]
    fn column_search_includes_both_ends_and_spends_spare_width() {
        assert_eq!(cap(0), 300.0);
        assert_eq!(cap(CAPS - 1), 64.0);
        for n in 0..=CAPS {
            assert_eq!(widest_cap(CAPS, |width| width <= cap(n)), n);
        }
        let mut table = Table {
            columns: vec!["A".repeat(7), "…".repeat(36), "A".repeat(31)],
            align: vec![Align::Left; 3],
            rows: vec![],
        };
        // At a shared cap of 104 px the first two columns can grow. The
        // third would need another letter's width.
        assert_eq!(limits(&table), Some(vec![300.0, 108.0, 104.0]));

        // At 68 px the first column still needs all seven letters. The next
        // cap admits one more narrow letter, which takes the table over 380.
        table.columns = vec![format!("AAAAAAA\n{}", "i".repeat(40)), "界".repeat(9), "AAAA".into()];
        assert_eq!(limits(&table), Some(vec![text_width("AAAAAAA"), 300.0, 300.0]));
    }

    #[test]
    fn row_layout_keeps_headers_and_wraps_beside_the_widest_name() {
        let mut table = Table {
            columns: vec!["Service".into(), "1".repeat(24), "City".into()],
            align: vec![Align::Left; 3],
            rows: vec![],
        };
        // Half of the 328 px inner width fits 21 digits. The remaining
        // three digits start a second line below the column name.
        let empty = draw_rows(&table);
        assert!(empty.contains(r#"<text x="26.0" y="37.0" font-weight="600""#));
        assert!(empty.split_once("</text>").unwrap().0.ends_with(">Service"));
        assert!(empty.contains(&format!(">{}</text>", "1".repeat(21))));
        assert!(empty.contains(r#"<text x="26.0" y="77.0" "#));
        assert!(empty.contains(">111</text>"));
        table.rows.push(vec!["…".repeat(24), "…".repeat(12), "Oban".into()]);
        let drawing = draw_rows(&table);
        // 23 ellipses fit the title. At x = 26 + 14 + 21 * 7.56,
        // only 11 fit beside the name.
        assert!(drawing.contains(&format!(">{}</text>", "…".repeat(23))));
        assert!(drawing.contains(&format!(">{}</text>", "…".repeat(11))));
        assert!(drawing.contains(r#"<text x="198.8" y="97.0" "#));
        table.columns[0] = "W".repeat(12);
        table.columns[1] = "Key".into();
        assert!(draw_rows(&table).contains(r#"<text x="67.6" "#));
    }
}
