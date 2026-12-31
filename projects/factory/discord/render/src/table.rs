// The /table route: a table as JSON becomes an SVG in the house theme.
// The renderer writes every element itself and escapes all text, so the
// drawing holds no reference to anything outside it. It is LAYOUT_WIDTH wide
// or less: the widest columns wrap first, and a table whose columns do not
// fit becomes one group of lines for each row.

use crate::{theme, LAYOUT_WIDTH};
use serde_json::Value;

const MAX_COLUMNS: usize = 12;
const MAX_ROWS: usize = 100;
const MAX_CELL_CHARS: usize = 1000;

pub const SIZE: f64 = 14.0;
const LINE: f64 = 20.0;
const PAD_X: f64 = 14.0;
const PAD_Y: f64 = 10.0;
const MARGIN: f64 = 12.0;
// A cell wraps at this text width, also when the table has room.
const MAX_TEXT: f64 = 300.0;
// A cell does not wrap at a smaller text width than this.
pub const MIN_TEXT: f64 = 64.0;
// A word of this many characters does not break inside.
const WHOLE_WORD: usize = 12;
// How much narrower each try to fit the columns is. It ends at MIN_TEXT.
const CAP_STEP: f64 = 4.0;
// How many caps there are, from MAX_TEXT to MIN_TEXT.
const CAPS: usize = ((MAX_TEXT - MIN_TEXT) / CAP_STEP) as usize + 1;
// The widest column of names in a table that drops to rows.
const MAX_NAME: f64 = 120.0;

#[derive(Clone, Copy, PartialEq, Debug)]
enum Align {
    Left,
    Center,
    Right,
}

struct Table {
    columns: Vec<String>,
    align: Vec<Align>,
    rows: Vec<Vec<String>>,
}

fn strings(value: &Value) -> Option<Vec<String>> {
    value
        .as_array()?
        .iter()
        .map(|cell| {
            let text = cell.as_str()?;
            (text.chars().count() <= MAX_CELL_CHARS).then(|| text.to_string())
        })
        .collect()
}

fn parse(body: &[u8]) -> Option<Table> {
    let value: Value = serde_json::from_slice(body).ok()?;
    let object = value.as_object()?;
    if object
        .keys()
        .any(|key| !matches!(key.as_str(), "columns" | "align" | "rows"))
    {
        return None;
    }
    let columns = strings(object.get("columns")?)?;
    if columns.is_empty() || columns.len() > MAX_COLUMNS {
        return None;
    }
    let align = match object.get("align") {
        None => vec![Align::Left; columns.len()],
        Some(value) => strings(value)?
            .iter()
            .map(|name| match name.as_str() {
                "left" | "" => Some(Align::Left),
                "center" => Some(Align::Center),
                "right" => Some(Align::Right),
                _ => None,
            })
            .collect::<Option<Vec<_>>>()?,
    };
    let rows = object
        .get("rows")?
        .as_array()?
        .iter()
        .map(strings)
        .collect::<Option<Vec<_>>>()?;
    if align.len() != columns.len()
        || rows.len() > MAX_ROWS
        || rows.iter().any(|row| row.len() != columns.len())
    {
        return None;
    }
    Some(Table {
        columns,
        align,
        rows,
    })
}

// width estimates a character's advance in Source Sans 3 at SIZE px, from the
// wider of its weights 400 and 600. It errs wide, so text stays inside its cell.
pub fn width(c: char) -> f64 {
    #[cfg(test)]
    tests::MEASURED.with(|count| count.set(count.get() + 1));
    let em = match c {
        '\u{200D}' | '\u{FE00}'..='\u{FE0F}' | '\u{0300}'..='\u{036F}' => 0.0,
        '\u{1F000}'..='\u{1FAFF}'
        | '\u{2600}'..='\u{27BF}'
        | '\u{2B00}'..='\u{2BFF}'
        | '\u{1100}'..='\u{115F}'
        | '\u{2E80}'..='\u{A4CF}'
        | '\u{AC00}'..='\u{D7A3}'
        | '\u{F900}'..='\u{FAFF}'
        | '\u{FF00}'..='\u{FF60}' => 1.3,
        ' ' => 0.22,
        'i' | 'l' | 'j' | 'I' | '.' | ',' | ':' | ';' | '\'' | '|' => 0.3,
        'f' | 'r' | 't' | '(' | ')' | '[' | ']' | '-' | '!' | '/' => 0.39,
        'm' | 'w' | 'M' | 'W' | '@' | '%' | '\u{2014}' => 0.92,
        '\u{2026}' => 1.0,
        'A'..='Z' | '&' => 0.7,
        '0'..='9' => 0.54,
        c if c.is_ascii() => 0.58,
        _ => 0.7,
    };
    em * SIZE
}

pub fn text_width(text: &str) -> f64 {
    text.chars().map(width).sum()
}

// is_number tells whether at least half of a word is digits, with no letter
// between them, as in 12,431, 40% and 2026-12-25. The T of a time such as
// 2026-12-25T07:02:11Z is no such letter.
pub fn is_number(word: &str) -> bool {
    let is_digit = |c: char| c.is_ascii_digit();
    let (Some(first), Some(last)) = (word.find(is_digit), word.rfind(is_digit)) else {
        return false;
    };
    let inside = &word[first..=last];
    let letters: String = inside.chars().filter(|c| c.is_alphabetic()).collect();
    let digits = inside.chars().filter(char::is_ascii_digit).count();
    2 * digits >= word.chars().count()
        && (letters.is_empty() || (letters == "T" && inside.contains(':')))
}

fn is_month(word: &str) -> bool {
    let word = word.trim_end_matches([',', ';', '.']).to_ascii_lowercase();
    [
        "january", "february", "march", "april", "may", "june", "july", "august", "september",
        "october", "november", "december",
    ]
    .iter()
    .any(|month| word == *month || word == month[..3] || word == "sept")
}

// words splits text at its spaces. A month and the day or the year beside it
// are one word, as in 25 December or Dec 25. A comma or a semicolon ends a word,
// so a list of dates can break between them.
fn words(text: &str) -> Vec<String> {
    let mut words: Vec<String> = Vec::new();
    // The word before, when it can still become a date.
    let mut open = "";
    for word in text.split(' ').filter(|word| !word.is_empty()) {
        let date = (is_month(open) && is_number(word)) || (is_number(open) && is_month(word));
        match words.last_mut() {
            Some(before) if date => *before = format!("{before} {word}"),
            _ => words.push(word.to_string()),
        }
        open = if date || word.ends_with([',', ';']) {
            ""
        } else {
            word
        };
    }
    words
}

// wrap breaks text into lines no wider than limit: at spaces where it can,
// inside a word where it must, after a hyphen if the word has one there. A
// newline in the text always breaks.
fn wrap(text: &str, limit: f64) -> Vec<String> {
    fill(text, limit, false)
}

// wrap_words is wrap for a title: a word wider than limit has its own line.
pub fn wrap_words(text: &str, limit: f64) -> Vec<String> {
    fill(text, limit, true)
}

fn fill(text: &str, limit: f64, whole_words: bool) -> Vec<String> {
    let mut lines = Vec::new();
    for paragraph in text.split('\n') {
        let mut line = String::new();
        let mut used = 0.0;
        for word in words(paragraph) {
            let needed = text_width(&word);
            if !line.is_empty() && used + width(' ') + needed <= limit {
                line.push(' ');
                line += &word;
                used += width(' ') + needed;
                continue;
            }
            if !line.is_empty() {
                lines.push(std::mem::take(&mut line));
                used = 0.0;
            }
            if needed <= limit || whole_words {
                line = word;
                used = needed;
                continue;
            }
            // Only a word that is wider than a line breaks inside. hyphen is the
            // end of the last hyphen in the line, in bytes and in px.
            let mut hyphen = None;
            for c in word.chars() {
                let needed = width(c);
                if used + needed > limit && !line.is_empty() {
                    let (end, before) = hyphen.take().unwrap_or((line.len(), used));
                    let rest = line.split_off(end);
                    lines.push(std::mem::replace(&mut line, rest));
                    used -= before;
                }
                line.push(c);
                used += needed;
                if c == '-' && line.len() > 1 {
                    hyphen = Some((line.len(), used));
                }
            }
        }
        lines.push(line);
    }
    lines
}

fn widest(lines: &[String]) -> f64 {
    lines.iter().map(|line| text_width(line)).fold(0.0, f64::max)
}

// narrowest returns the text width that a cell needs, so that no number, date
// or short word breaks inside.
fn narrowest(text: &str) -> f64 {
    text.split('\n')
        .flat_map(words)
        .filter(|word| {
            word.chars().count() <= WHOLE_WORD || word.contains(' ') || is_number(word)
        })
        .map(|word| text_width(&word))
        .fold(0.0, f64::max)
}

fn cap(n: usize) -> f64 {
    MAX_TEXT - CAP_STEP * n as f64
}

// widest_cap returns the number of the first cap that fits, or count when
// none of the first count caps does. It halves the caps each time, because
// each try wraps the whole table.
fn widest_cap(count: usize, fits: impl Fn(f64) -> bool) -> usize {
    let (mut low, mut high) = (0, count);
    while low < high {
        let middle = (low + high) / 2;
        if fits(cap(middle)) {
            high = middle;
        } else {
            low = middle + 1;
        }
    }
    low
}

// limits returns the text width at which the cells of each column wrap, or
// None when the columns do not fit.
fn limits(table: &Table) -> Option<Vec<f64>> {
    let columns = table.columns.len();
    let room = LAYOUT_WIDTH - 2.0 * MARGIN - 2.0 * PAD_X * columns as f64;
    let cells = |column: usize| {
        std::iter::once(&table.columns[column])
            .chain(table.rows.iter().map(move |row| &row[column]))
    };
    // The width that a column takes when its cells wrap at a limit.
    let taken = |column: usize, limit: f64| {
        cells(column)
            .map(|cell| widest(&wrap(cell, limit)))
            .fold(SIZE, f64::max)
    };
    let floors: Vec<f64> = (0..columns)
        .map(|column| {
            cells(column)
                .map(|cell| narrowest(cell))
                .fold(MIN_TEXT, f64::max)
        })
        .collect();
    // Lower one cap for all columns until they fit, so the widest wrap first.
    let limit = |column: usize, cap: f64| floors[column].max(cap);
    let shared = widest_cap(CAPS, |cap| {
        (0..columns).map(|n| taken(n, limit(n, cap))).sum::<f64>() <= room
    });
    if shared == CAPS {
        return None;
    }
    let mut limits: Vec<f64> = (0..columns).map(|n| limit(n, cap(shared))).collect();
    // Lines end before the cap, so give the room that is left to each column
    // in turn.
    let mut widths: Vec<f64> = (0..columns).map(|n| taken(n, limits[n])).collect();
    for n in 0..columns {
        let left = room - widths.iter().sum::<f64>() + widths[n];
        let wider = (0..shared).take_while(|m| cap(*m) > limits[n]).count();
        let widest = widest_cap(wider, |cap| taken(n, cap) <= left);
        if widest < wider {
            limits[n] = cap(widest);
            widths[n] = taken(n, limits[n]);
        }
    }
    Some(limits)
}

pub fn escape(text: &str) -> String {
    text.chars()
        .filter(|c| !c.is_control())
        .map(|c| match c {
            '&' => "&amp;".to_string(),
            '<' => "&lt;".to_string(),
            '>' => "&gt;".to_string(),
            '"' => "&quot;".to_string(),
            '\'' => "&apos;".to_string(),
            c => c.to_string(),
        })
        .collect()
}

// svg returns the drawing for a table spec, or None for a spec it refuses.
pub fn svg(body: &[u8]) -> Option<String> {
    let table = parse(body)?;
    Some(match limits(&table) {
        Some(limits) => draw_columns(&table, &limits),
        None => draw_rows(&table),
    })
}

fn text(x: f64, top: f64, line: &str, style: &str) -> String {
    let baseline = top + 15.0;
    format!(
        r#"<text x="{x:.1}" y="{baseline:.1}" {style}>{}</text>"#,
        escape(line)
    )
}

fn rule(y: f64, width: f64) -> String {
    let hairline = theme::colour("hairline");
    format!(r#"<rect x="{MARGIN}" y="{y:.1}" width="{width:.1}" height="1" fill="{hairline}"/>"#)
}

// page puts the content of a table on the ground, with a margin around it.
fn page(width: f64, height: f64, content: &str) -> String {
    let (w, h) = (width + 2.0 * MARGIN, height + 2.0 * MARGIN);
    let ground = theme::colour("surface");
    format!(
        r#"<svg xmlns="http://www.w3.org/2000/svg" width="{w:.0}" height="{h:.0}" viewBox="0 0 {w:.0} {h:.0}"><rect width="100%" height="100%" fill="{ground}"/><g font-family="{}" font-size="{SIZE}">{content}</g></svg>"#,
        escape(theme::text_font())
    )
}

fn draw_columns(table: &Table, limits: &[f64]) -> String {
    let wrapped = |cells: &[String]| -> Vec<Vec<String>> {
        cells
            .iter()
            .zip(limits)
            .map(|(cell, limit)| wrap(cell, *limit))
            .collect()
    };
    let header = wrapped(&table.columns);
    let rows: Vec<Vec<Vec<String>>> = table.rows.iter().map(|row| wrapped(row)).collect();
    let widths: Vec<f64> = (0..table.columns.len())
        .map(|column| {
            std::iter::once(&header[column])
                .chain(rows.iter().map(|row| &row[column]))
                .map(|lines| widest(lines))
                .fold(SIZE, f64::max)
                + 2.0 * PAD_X
        })
        .collect();
    let height = |cells: &[Vec<String>]| {
        cells.iter().map(Vec::len).max().unwrap_or(1) as f64 * LINE + 2.0 * PAD_Y
    };
    let table_width: f64 = widths.iter().sum();
    let header_height = height(&header);
    let row_heights: Vec<f64> = rows.iter().map(|row| height(row)).collect();

    let (ink, ink2) = (theme::colour("ink"), theme::colour("ink2"));
    let mut out = String::new();
    // One line under the header and under each row.
    let mut y = MARGIN;
    for row_height in std::iter::once(&header_height).chain(&row_heights) {
        y += row_height;
        out += &rule(y, table_width);
    }
    let mut draw = |cells: &[Vec<String>], top: f64, header: bool| {
        let mut x = MARGIN;
        for (column, lines) in cells.iter().enumerate() {
            let (anchor, at) = match table.align[column] {
                Align::Left => ("start", x + PAD_X),
                Align::Center => ("middle", x + widths[column] / 2.0),
                Align::Right => ("end", x + widths[column] - PAD_X),
            };
            let (weight, color) = if header {
                ("600", ink2)
            } else {
                ("400", ink)
            };
            let style = format!(r#"text-anchor="{anchor}" font-weight="{weight}" fill="{color}""#);
            for (n, line) in lines.iter().enumerate() {
                out += &text(at, top + PAD_Y + LINE * n as f64, line, &style);
            }
            x += widths[column];
        }
    };
    draw(&header, MARGIN, true);
    let mut top = MARGIN + header_height;
    for (row, row_height) in rows.iter().zip(&row_heights) {
        draw(row, top, false);
        top += row_height;
    }
    page(table_width, top - MARGIN, &out)
}

// draw_rows makes one group of each row: its first cell is the title, and
// each other cell stands on its own line after the name of its column.
fn draw_rows(table: &Table) -> String {
    let room = LAYOUT_WIDTH - 2.0 * MARGIN - 2.0 * PAD_X;
    let limit = table
        .columns
        .iter()
        .map(|name| narrowest(name))
        .fold(MAX_NAME, f64::max)
        .min(room / 2.0);
    let names: Vec<Vec<String>> = table.columns.iter().map(|name| wrap(name, limit)).collect();
    let beside = PAD_X + names[1..].iter().map(|name| widest(name)).fold(0.0, f64::max);
    // A table with no rows still shows the names of its columns.
    let mut only_names = vec![String::new(); table.columns.len()];
    only_names[0].clone_from(&table.columns[0]);
    let rows = if table.rows.is_empty() {
        std::slice::from_ref(&only_names)
    } else {
        &table.rows[..]
    };

    let (ink, ink2) = (theme::colour("ink"), theme::colour("ink2"));
    let title = format!(r#"font-weight="600" fill="{ink}""#);
    let name_style = format!(r#"fill="{ink2}""#);
    let value_style = format!(r#"fill="{ink}""#);
    let x = MARGIN + PAD_X;
    let mut out = String::new();
    let mut top = MARGIN;
    for (n, row) in rows.iter().enumerate() {
        if n > 0 {
            out += &rule(top, LAYOUT_WIDTH - 2.0 * MARGIN);
        }
        top += PAD_Y;
        for line in wrap(&row[0], room) {
            out += &text(x, top, &line, &title);
            top += LINE;
        }
        for (name, cell) in names.iter().zip(row).skip(1) {
            let value = wrap(cell, room - beside);
            for (n, line) in name.iter().enumerate() {
                out += &text(x, top + LINE * n as f64, line, &name_style);
            }
            for (n, line) in value.iter().enumerate() {
                out += &text(x + beside, top + LINE * n as f64, line, &value_style);
            }
            top += LINE * name.len().max(value.len()) as f64;
        }
        top += PAD_Y;
    }
    page(LAYOUT_WIDTH - 2.0 * MARGIN, top - MARGIN, &out)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::cell::Cell;

    thread_local! {
        // How many characters this thread measured.
        pub static MEASURED: Cell<usize> = const { Cell::new(0) };
    }

    #[test]
    fn draws_an_escaped_table() {
        let spec = r#"{"columns":["Tool","Status"],"align":["left","center"],"rows":[["<b>x</b> & y","✅"]]}"#;
        let drawing = svg(spec.as_bytes()).unwrap();
        assert!(drawing.contains("&lt;b&gt;x&lt;/b&gt; &amp; y"));
        assert!(drawing.contains("✅"));
        assert!(!drawing.contains("<b>"));
        assert!(drawing.contains(r#"text-anchor="middle""#));
    }

    #[test]
    fn refuses_malformed_tables() {
        for spec in [
            r#"{"columns":[],"rows":[]}"#,
            r#"{"columns":["a"],"rows":[["1","2"]]}"#,
            r#"{"columns":["a"],"rows":[[1]]}"#,
            r#"{"columns":["a"],"align":["up"],"rows":[]}"#,
            r#"{"columns":["a"],"rows":[],"href":"x"}"#,
            r#"["a"]"#,
        ] {
            assert!(svg(spec.as_bytes()).is_none(), "{spec}");
        }
    }

    #[test]
    fn long_cells_wrap() {
        let long = "word ".repeat(80);
        assert!(wrap(&long, MAX_TEXT).len() > 3);
        assert!(wrap(&"x".repeat(200), MAX_TEXT).len() > 1);
        assert_eq!(wrap("a\nb", MAX_TEXT), vec!["a", "b"]);
        assert_eq!(
            wrap("Due 25 December 2026, late", 130.0),
            vec!["Due 25 December", "2026, late"]
        );
    }

    fn table(columns: &[&str], rows: &[&[&str]]) -> Table {
        let cells = |cells: &[&str]| cells.iter().map(|cell| cell.to_string()).collect();
        Table {
            columns: cells(columns),
            align: vec![Align::Left; columns.len()],
            rows: rows.iter().map(|row| cells(row)).collect(),
        }
    }

    fn layout_width(table: &Table) -> f64 {
        let drawing = match limits(table) {
            Some(limits) => draw_columns(table, &limits),
            None => draw_rows(table),
        };
        let width = drawing.split(r#"width=""#).nth(1).unwrap();
        width[..width.find('"').unwrap()].parse().unwrap()
    }

    const NOTE: &str = "The disk filled in the night and the job stopped before it wrote its file";

    #[test]
    fn a_table_that_fits_keeps_its_natural_widths() {
        let table = table(&["Tool", "Status"], &[&["Web search", "Waits"]]);
        assert_eq!(limits(&table), Some(vec![MAX_TEXT; 2]));
        assert!(layout_width(&table) < LAYOUT_WIDTH);
    }

    #[test]
    fn the_widest_column_wraps_first() {
        let table = table(&["Job", "Runs", "Note"], &[&["Backup", "12,431", NOTE]]);
        let limits = limits(&table).unwrap();
        assert!(limits[0] >= text_width("Backup"));
        assert!(limits[1] >= text_width("12,431"));
        assert!(limits[2] < text_width(NOTE));
        assert!(layout_width(&table) <= LAYOUT_WIDTH);
    }

    #[test]
    fn a_wrapped_column_keeps_its_floor() {
        // Short words need less than the floor, a number or a date needs more.
        assert!(narrowest("a b c") < MIN_TEXT);
        for whole in ["1,234,567,890.12", "2026-12-25T07:02:11Z", "25 September"] {
            assert_eq!(narrowest(&format!("{whole} or so")), text_width(whole));
            let table = table(&["A", "B", "C"], &[&[whole, NOTE, "yes"]]);
            let limits = limits(&table).unwrap();
            assert_eq!(wrap(whole, limits[0]), vec![whole]);
            assert!(limits[1] >= MIN_TEXT);
            assert!(layout_width(&table) <= LAYOUT_WIDTH);
        }
        // Only a longer word breaks inside.
        assert_eq!(narrowest("reconciliation"), 0.0);
        assert_eq!(wrap("deployment", narrowest("deployment")).len(), 1);
    }

    #[test]
    fn a_list_of_dates_breaks_between_its_dates() {
        let dates = "Jan 5, Feb 9, Mar 2, Apr 6, May 4, Jun 1, Jul 6, Aug 3";
        let table = table(&["Route", "Sailings"], &[&["Oban", dates]]);
        let limits = limits(&table).unwrap();
        let lines = wrap(dates, limits[1]);
        assert!(lines.len() > 1);
        for line in &lines[..lines.len() - 1] {
            assert!(line.ends_with(','), "{line}");
        }
        for (text, whole) in [
            ("5 Jan 9 Feb", vec!["5 Jan", "9 Feb"]),
            ("Dec 25, 2026", vec!["Dec 25,", "2026"]),
            ("12 May; 3 June", vec!["12 May;", "3 June"]),
            ("May 2026 or so", vec!["May 2026", "or", "so"]),
        ] {
            assert_eq!(words(text), whole);
        }
    }

    #[test]
    fn a_word_with_letters_between_its_digits_is_no_number() {
        for number in ["92%", "4", "1,204,331", "\u{2212}4.5", "2026-12-25", "12ms"] {
            assert!(is_number(number), "{number}");
        }
        let id = "550e8400-e29b-41d4-a716-446655440000";
        assert!(!is_number(id));
        assert_eq!(wrap(id, 200.0), vec!["550e8400-e29b-41d4-a716-", "446655440000"]);
        assert_eq!(wrap(id, 1000.0), vec![id]);
    }

    #[test]
    fn columns_that_do_not_fit_drop_to_rows() {
        let columns = ["Service", "Owner", "Region", "Requests", "Errors", "Note"];
        let row = ["bridge", "Platform", "Edinburgh", "1,204,331", "0.02%", NOTE];
        let mut table = table(&columns, &[&row, &row]);
        assert_eq!(limits(&table), None);
        assert_eq!(layout_width(&table), LAYOUT_WIDTH);
        let drawing = draw_rows(&table);
        // Two groups: one hairline, two titles, and the names before the values.
        assert_eq!(drawing.matches(theme::colour("hairline")).count(), 1);
        assert_eq!(drawing.matches(r#"font-weight="600""#).count(), 2);
        assert!(!drawing.contains(">Service<"));
        assert!(drawing.find(">Owner<") < drawing.find(">Platform<"));
        assert!(drawing.contains(">1,204,331<"));
        table.rows.clear();
        assert!(draw_rows(&table).contains(">Service<"));
    }

    // The server draws a table with no deadline, so the layout must stay
    // linear in the size of the request.
    #[test]
    fn the_largest_table_is_measured_a_fixed_number_of_times() {
        // One pass a try: a search for all columns, then one for each column,
        // and a few passes for the floors and the drawing. A pass measures a
        // character three times: in its word, in its line and in the widest.
        let tries = CAPS.ilog2() as usize + 1;
        let most = 3 * (2 * tries + 5);
        let mut largest = 0;
        for (what, unit) in [
            ("long words", "i"),
            ("short words", "a "),
            ("words of twelve", "abcdefghijkl "),
            ("numbers", "1"),
            ("lines", "a\n"),
        ] {
            for columns in [1, 2, 3, 4, 6, 12] {
                // As many cells as the request can hold, each as long as it can be.
                let bytes = crate::LIMIT - 1000;
                let rows = (bytes / columns / 1010).clamp(1, MAX_ROWS);
                for rows in [rows, MAX_ROWS] {
                    let unit_bytes = unit.len() + unit.matches('\n').count();
                    let units = (bytes / rows / columns - 4) / unit_bytes;
                    let cell = unit.repeat(units.min(MAX_CELL_CHARS / unit.len()));
                    let body = serde_json::json!({
                        "columns": vec!["a"; columns],
                        "rows": vec![vec![&cell; columns]; rows],
                    });
                    let body = body.to_string();
                    assert!(body.len() <= crate::LIMIT);
                    MEASURED.with(|count| count.set(0));
                    let start = std::time::Instant::now();
                    assert!(svg(body.as_bytes()).is_some());
                    let passes = MEASURED.with(Cell::get) / (rows * columns * cell.len());
                    println!(
                        "{what}, {rows} x {columns} of {}, {} bytes: {passes} measures a character, {:?}",
                        cell.len(),
                        body.len(),
                        start.elapsed()
                    );
                    assert!(passes <= most, "{what}, {rows} x {columns}: {passes} > {most}");
                    largest = largest.max(passes);
                }
            }
        }
        // The cases reach both searches.
        assert!(largest > 3 * tries);
    }
}
