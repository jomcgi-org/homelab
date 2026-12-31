// The /figure route: a claim and its data as JSON become a page in the house
// language Survey, which takumi draws as it draws an HTML page. The agent gives
// no colour, size or place. The renderer writes each element itself and escapes
// all text, so the page refers to nothing outside it. The forms follow those of
// the house kit (projects/shared/design-system/kit/src/script/).

use crate::table;
use crate::theme::colour;
use serde_json::{Map, Value};
use std::fmt::Write;

type Fields = Map<String, Value>;

// The most characters of a text, by its job.
const SENTENCE: usize = 240;
const NAME: usize = 80;
const SHORT: usize = 40;
const UNIT: usize = 24;

// The width of a drawing: the page of 380 px without its padding (16 px a side)
// and without the neatline and its padding (16 px a side).
const WIDTH: f64 = 316.0;
// The height of the part of a plot that holds the data.
const TALL: f64 = 180.0;
const SIZE: f64 = 14.0;
const TICK: f64 = 12.0;
// The share of its slot that a column fills, and the widest column.
const FILL: f64 = 0.72;
const WIDEST: f64 = 64.0;
const NO_DATA: &str = "no data";
const NO_BREAK: char = '\u{a0}';

// The fields of each figure. Each form adds its own.
const COMMON: [&str; 5] = ["claim", "comment", "stats", "form", "source"];

const STYLE: &str = "<style>\
body{margin:0}\
.page{padding:16px;font-size:14px;line-height:1.4;overflow-wrap:anywhere;font-variant-numeric:tabular-nums}\
.claim{font:600 18px/1.3 var(--font-serif);text-wrap:balance}\
.claim em{font-style:normal;margin-inline:-2px;padding-inline:2px;box-decoration-break:clone;\
background:linear-gradient(to top,transparent 15%,var(--color-highlight) 15% 58%,transparent 58%)}\
.comment{margin-top:6px;color:var(--color-ink2);text-wrap:pretty}\
.source{margin-top:10px;font-size:12px;color:var(--color-ink2);text-wrap:pretty}\
.neatline{margin-top:14px;padding:14px;background:var(--color-surface);\
border:2px solid var(--color-ink);border-radius:2px;outline:1px solid var(--color-line);outline-offset:-6px}\
.neatline svg{display:block}\
.stats{margin-top:8px}\
.stat{display:flex;align-items:center;gap:8px;padding:7px 0}\
.stat+.stat{border-top:1px solid var(--color-hairline)}\
.stat svg{flex:none}\
.stat .value{flex:none;font-weight:600;font-size:20px;line-height:1.15}\
.stat.lead .value{font-size:24px}\
.stat .name{font-weight:600;line-height:1.3}\
.stat .delta{color:var(--color-ink2);line-height:1.3}\
.meter{margin-top:10px;display:flex;justify-content:space-between;gap:12px}\
.meter b{flex:none;font-weight:600}\
.table{line-height:20px}\
.row{display:flex;gap:12px;padding:6px 0;border-top:1px solid var(--color-hairline)}\
.row.head{padding-top:0;border-top:0;font-weight:600;color:var(--color-ink2)}\
.row.head+.row{border-color:var(--color-edge)}\
.row.focal,.group .title{font-weight:600}\
.row>div{flex:none}\
.bar{flex:none;height:12px;margin-top:4px;background:var(--color-context)}\
.bar.focal{background:var(--color-focal)}\
.group+.group{margin-top:8px;padding-top:8px;border-top:1px solid var(--color-hairline)}\
.group .pair{display:flex;gap:12px}\
.group .pair>div:first-child{flex:none;color:var(--color-ink2)}\
.cell{display:flex;gap:8px}\
.node{display:flex;align-items:center;gap:10px;min-height:42px;padding:7px 12px;line-height:1.35;\
border:1px solid var(--color-line);border-radius:2px;background:var(--color-surface)}\
.node.focal{border:2px solid var(--color-focal)}\
.node.focal .name{font-weight:600}\
.node.future{border-style:dashed}\
.node .note{color:var(--color-ink2)}\
.no{flex:none;display:flex;align-items:center;justify-content:center;min-width:22px;height:22px;padding:0 4px;\
font-weight:600;font-size:12px;line-height:1;border:1px solid var(--color-ink);border-radius:11px}\
.edge{display:flex;align-items:center;gap:10px;min-height:34px;padding-left:18px;line-height:1.2;color:var(--color-ink2)}\
.edge svg{flex:none}\
.boundary{padding:8px 11px 12px;border:1px solid var(--color-edge);border-radius:2px}\
.boundary>.name{margin-bottom:8px;font-weight:600;color:var(--color-ink2);line-height:1.35}\
.key{margin-top:10px}\
.key>div{display:flex;align-items:center;gap:8px;padding:3px 0}\
</style>";

// page returns the document for a figure, or None for a spec it refuses.
pub fn page(body: &[u8]) -> Option<String> {
    let spec: Value = serde_json::from_slice(body).ok()?;
    let spec = spec.as_object()?;
    let stats = optional(spec, "stats", stats)?;
    let form = optional(spec, "form", |form| form.as_str())?;
    type Form = fn(&Fields) -> Option<String>;
    let (own, draw): (&[&str], Form) = match form {
        Some("line") => (
            &["series", "focal", "unit", "rows", "target", "note"],
            |spec| Some(line(spec)?.svg()),
        ),
        Some("bars") => (&["focal", "unit", "rows"], |spec| Some(bars(spec)?.svg())),
        Some("hbars") => (&["focal", "unit", "rows"], |spec| Some(hbars(spec)?.svg())),
        Some("paired") => (&["series", "focal", "focal_at", "unit", "rows"], |spec| {
            Some(paired(spec)?.svg())
        }),
        Some("multiples") => (&["series", "focal", "unit", "rows"], |spec| {
            Some(multiples(spec)?.svg())
        }),
        Some("meter") => (&["value", "max", "label", "unit"], meter),
        Some("table") => (
            &["columns", "rows", "align", "bars", "focal_row"],
            numbers_table,
        ),
        Some("flow") => (&["items", "key"], flow),
        None if stats.is_some() => (&[], |_| Some(String::new())),
        _ => return None,
    };
    if spec
        .keys()
        .any(|key| !COMMON.contains(&key.as_str()) && !own.contains(&key.as_str()))
    {
        return None;
    }
    let claim = marked(&required(spec, "claim", SENTENCE)?);
    let comment = optional(spec, "comment", |value| text(value, SENTENCE))?;
    let source = optional(spec, "source", |value| text(value, SENTENCE))?;
    if source.is_none() && form != Some("flow") {
        return None;
    }
    let drawing = draw(spec)?;
    let mut page = format!("{STYLE}<div class=\"page\"><div class=\"claim\">{claim}</div>");
    if let Some(comment) = comment {
        page += &div("comment", &table::escape(&comment));
    }
    page += &stats.unwrap_or_default();
    // The key of a flow stands under its frame.
    let (drawing, key) = drawing.split_once(KEY).unwrap_or((&drawing, ""));
    if !drawing.is_empty() {
        page += &div("neatline", drawing);
    }
    page += key;
    if let Some(source) = source {
        page += &div("source", &table::escape(&source));
    }
    Some(page + "</div>")
}

// ---------------------------------------------------------------------------
// The fields of a spec. Each reader returns None for a value it refuses.

fn fields<'a>(value: &'a Value, allowed: &[&str]) -> Option<&'a Fields> {
    let fields = value.as_object()?;
    fields
        .keys()
        .all(|key| allowed.contains(&key.as_str()))
        .then_some(fields)
}

// optional returns Some(None) for a field that is not there or that is null.
fn optional<'a, T>(
    fields: &'a Fields,
    name: &str,
    read: impl FnOnce(&'a Value) -> Option<T>,
) -> Option<Option<T>> {
    match fields.get(name) {
        None | Some(Value::Null) => Some(None),
        Some(value) => read(value).map(Some),
    }
}

// text returns a text of one line. A control character is a space or nothing.
fn text(value: &Value, most: usize) -> Option<String> {
    let spaced = value.as_str()?.replace(['\n', '\r', '\t'], " ");
    let clean: String = spaced.chars().filter(|c| !c.is_control()).collect();
    let clean = clean.split(' ').filter(|word| !word.is_empty());
    let clean = clean.collect::<Vec<_>>().join(" ");
    (!clean.is_empty() && clean.chars().count() <= most).then_some(clean)
}

fn required(fields: &Fields, name: &str, most: usize) -> Option<String> {
    text(fields.get(name)?, most)
}

// number refuses what is too large to print. JSON has no NaN and no infinity.
fn number(value: &Value) -> Option<f64> {
    value.as_f64().filter(|v| v.abs() <= 1e15)
}

// gap reads a number, or null for a value that is missing.
fn gap(value: &Value) -> Option<Option<f64>> {
    match value {
        Value::Null => Some(None),
        value => number(value).map(Some),
    }
}

fn list<'a, T>(
    value: &'a Value,
    least: usize,
    most: usize,
    read: impl FnMut(&'a Value) -> Option<T>,
) -> Option<Vec<T>> {
    let items = value.as_array()?;
    if !(least..=most).contains(&items.len()) {
        return None;
    }
    items.iter().map(read).collect()
}

// names reads the names of the series, each a different one.
fn names(value: &Value, least: usize, most: usize) -> Option<Vec<String>> {
    let names = list(value, least, most, |name| text(name, SHORT))?;
    let twice = |(n, name): (usize, &String)| names[..n].contains(name);
    (!names.iter().enumerate().any(twice)).then_some(names)
}

// only returns the place of a name. It refuses a name that stands there twice,
// because the author can mean either one.
fn only<'a>(names: impl IntoIterator<Item = &'a String>, name: &str) -> Option<usize> {
    let places = names.into_iter().enumerate();
    let mut places = places.filter(|(_, each)| *each == name).map(|(n, _)| n);
    let place = places.next()?;
    places.next().is_none().then_some(place)
}

// focal_of returns the place of the name that a field gives.
fn focal_of(fields: &Fields, field: &str, names: &[String]) -> Option<Option<usize>> {
    optional(fields, field, |value| only(names, &text(value, NAME)?))
}

// marked escapes a claim, and puts what stands between two stars in an em.
fn marked(claim: &str) -> String {
    let claim = claim.replace("**", "*");
    let (mut out, mut rest) = (String::new(), claim.as_str());
    while let Some((before, after)) = rest.split_once('*') {
        out += &table::escape(before);
        match after.split_once('*') {
            Some((key, more)) if !key.is_empty() && key.trim() == key => {
                let _ = write!(out, "<em>{}</em>", table::escape(key));
                rest = more;
            }
            _ => {
                out.push('*');
                rest = after;
            }
        }
    }
    out + &table::escape(rest)
}

fn div(class: &str, content: &str) -> String {
    format!("<div class=\"{class}\">{content}</div>")
}

// ---------------------------------------------------------------------------
// Numbers

// Numbers prints the values of one figure in one way.
struct Numbers {
    decimals: usize,
    prefix: String,
    suffix: String,
    // A unit that is a word, as in "12 messages".
    word: String,
}

// The most decimals of a number. A smaller number prints as a power of ten.
const DECIMALS: usize = 9;

// decimals returns how many decimals print all values, at most those that a
// reader needs for the largest one.
fn decimals(values: &[f64]) -> usize {
    let max = values.iter().fold(0.0, |max: f64, v| max.max(v.abs()));
    let most = match max {
        max if max >= 1000.0 => 1,
        max if max >= 1.0 => 2,
        max if max > 0.0 => (2.0 - max.log10().floor()).min(DECIMALS as f64) as usize,
        _ => 0,
    };
    let exact = |decimals: usize| {
        let same = |v: &f64| (fixed(*v, decimals) - v).abs() <= max * 1e-9;
        values.iter().all(same)
    };
    (0..most).find(|n| exact(*n)).unwrap_or(most)
}

fn fixed(v: f64, decimals: usize) -> f64 {
    format!("{v:.decimals$}").parse().unwrap_or(v)
}

// power prints a number that is not negative as 1.2e-12, with at most this many
// digits after the point.
fn power(v: f64, digits: usize) -> String {
    let text = format!("{v:.digits$e}");
    let (number, power) = text.split_once('e').unwrap_or((&text, "0"));
    let number = if number.contains('.') {
        number.trim_end_matches('0').trim_end_matches('.')
    } else {
        number
    };
    format!("{number}e{power}")
}

// grouped prints a number that is not negative, with commas.
fn grouped(v: f64, decimals: usize) -> String {
    let digits = format!("{v:.decimals$}");
    let (whole, part) = match digits.split_once('.') {
        Some((whole, part)) => (whole, format!(".{part}")),
        None => (digits.as_str(), String::new()),
    };
    let mut out = String::new();
    for (n, digit) in whole.chars().enumerate() {
        if n > 0 && (whole.len() - n) % 3 == 0 {
            out.push(',');
        }
        out.push(digit);
    }
    out + &part
}

impl Numbers {
    fn new(fields: &Fields, values: &[f64]) -> Option<Numbers> {
        let unit = optional(fields, "unit", |unit| text(unit, UNIT))?.unwrap_or_default();
        let mut numbers = Numbers {
            decimals: decimals(values),
            prefix: String::new(),
            suffix: String::new(),
            word: String::new(),
        };
        match unit.as_str() {
            "$" | "\u{a3}" | "\u{20ac}" | "\u{a5}" => {
                // Money has no single decimal.
                if numbers.decimals == 1 {
                    numbers.decimals = 2;
                }
                numbers.prefix = unit;
            }
            "%" | "k" | "x" | "\u{d7}" | "\u{b0}" | "\u{b0}C" | "\u{b0}F" => numbers.suffix = unit,
            _ => numbers.word = unit,
        }
        Some(numbers)
    }

    fn dress_with(&self, v: f64, digits: &str, suffix: &str) -> String {
        let sign = if v < 0.0 { "\u{2212}" } else { "" };
        format!("{sign}{}{digits}{suffix}", self.prefix)
    }

    fn dress(&self, v: f64, digits: &str) -> String {
        self.dress_with(v, digits, &self.suffix)
    }

    // precise formats v with enough decimals for v itself, without changing row labels.
    fn precise(&self, v: f64) -> String {
        let mut d = self.decimals.max(decimals(&[v]));
        if !self.prefix.is_empty() && d == 1 {
            d = 2;
        }
        Numbers {
            decimals: d,
            prefix: self.prefix.clone(),
            suffix: self.suffix.clone(),
            word: self.word.clone(),
        }
        .text(v)
    }

    fn text(&self, v: f64) -> String {
        let size = v.abs();
        let digits = match size {
            0.0 if self.decimals >= DECIMALS => "0".to_string(),
            size if size >= 1e6 => {
                let (size, letter) = if size >= 1e9 {
                    (size / 1e9, if self.suffix == "k" { "T" } else { "B" })
                } else {
                    (size / 1e6, if self.suffix == "k" { "B" } else { "M" })
                };
                let decimals = if size >= 100.0 {
                    0
                } else if size >= 10.0 {
                    1
                } else {
                    2
                };
                let digits = grouped(size, decimals) + letter;
                let suffix = if self.suffix == "k" { "" } else { &self.suffix };
                return self.dress_with(v, &digits, suffix);
            }
            size => {
                // A small value never prints as zero, or with a wrong digit.
                let zero = size > 0.0 && fixed(size, self.decimals) == 0.0;
                let decimals = if zero {
                    decimals(&[size])
                } else {
                    self.decimals
                };
                let off = (fixed(size, decimals) - size).abs();
                if decimals >= DECIMALS && off > size * 0.005 {
                    power(size, 2)
                } else {
                    grouped(size, decimals)
                }
            }
        };
        self.dress(v, &digits)
    }

    // full adds a unit that is a word.
    fn full(&self, v: f64) -> String {
        let text = self.text(v);
        if self.word.is_empty() {
            text
        } else {
            format!("{text} {}", self.word)
        }
    }
}

// Scale is the value axis: its ends and the step of its lines.
struct Scale {
    lo: f64,
    hi: f64,
    step: f64,
}

impl Scale {
    // new takes the step that wastes the least height, with three to five steps
    // from zero and up to six else. Whole numbers get no line between them. It
    // returns None for values so small or so near to each other that a float has
    // no such steps.
    fn new(min: f64, max: f64, zero: bool, whole: bool) -> Option<Scale> {
        let span = [if zero { max } else { max - min }, max.abs() / 2.0, 1.0];
        let span = span.into_iter().find(|span| *span > 0.0)?;
        let power = span.log10().floor() as i32;
        let steps = (power - 1..=power + 1)
            .flat_map(|power| [1.0, 2.0, 2.5, 5.0].map(|m| m * 10f64.powi(power)))
            .filter(|step| step.is_normal())
            .filter(|step| !whole || (*step >= 1.0 && step.fract() == 0.0));
        let scale = |step: f64| {
            // The lowest value stays clear of the names under the plot. No line
            // stands under zero for data that is never under zero.
            let under = ((min - step * 0.35) / step).floor() * step;
            let lo = if min < 0.0 { under } else { under.max(0.0) };
            let lo = if zero { 0.0 } else { lo };
            let hi = (max / step - 1e-9).ceil() * step;
            let hi = if hi > lo { hi } else { lo + step };
            Scale { lo, hi, step }
        };
        let most = if zero { 5.5 } else { 6.5 };
        let cost = |scale: &Scale| {
            let height = scale.hi - scale.lo;
            let count = height / scale.step;
            let few = if count < 2.5 { 1.0 } else { 0.0 };
            let many = if count > most { count } else { 0.0 };
            (few + many, height, count)
        };
        // The ends are finite, each line has its own value, and the lines are few.
        let valid = |scale: &Scale| {
            let Scale { lo, hi, step } = *scale;
            let count = (hi - lo) / step;
            (0.5..=12.0).contains(&count) && lo + step > lo && hi - step < hi
        };
        let scales = steps.map(scale).filter(valid);
        scales.min_by(|a, b| {
            let (a, b) = (cost(a), cost(b));
            let first = a.0.total_cmp(&b.0).then(a.1.total_cmp(&b.1));
            first.then(a.2.total_cmp(&b.2))
        })
    }

    // ticks returns the value and the name of each line. It returns None when the
    // names cannot tell the lines apart in the room that they have.
    fn ticks(&self, numbers: &Numbers) -> Option<Vec<(f64, String)>> {
        // The most digits of a power of ten after its point, and the widest name.
        const DIGITS: usize = 6;
        const ROOM: f64 = 96.0;
        let most = self.hi.abs().max(self.lo.abs());
        let (unit, letter, folded) = if numbers.suffix == "k" {
            match most {
                most if most >= 1e9 => (1e9, "T", true),
                most if most >= 1e6 => (1e6, "B", true),
                most if most >= 1e4 => (1e3, "M", true),
                _ => (1.0, "", false),
            }
        } else {
            match most {
                most if most >= 1e9 => (1e9, "B", false),
                most if most >= 1e6 => (1e6, "M", false),
                most if most >= 1e4 => (1e3, "k", false),
                _ => (1.0, "", false),
            }
        };
        let count = ((self.hi - self.lo) / self.step).round() as usize;
        let values: Vec<f64> = (0..=count)
            .map(|n| self.lo + self.step * n as f64)
            .collect();
        let step = self.step / unit;
        let decimals = (0..=DECIMALS).find(|n| (fixed(step, *n) - step).abs() < step * 1e-6);
        // Money has no single decimal.
        let cents = decimals == Some(1) && !numbers.prefix.is_empty() && letter.is_empty();
        let decimals = if cents { Some(2) } else { decimals };
        // A step that needs more decimals prints as a power of ten.
        let near = |digits: &usize| {
            values.iter().all(|v| {
                let printed: f64 = power(v.abs(), *digits).parse().unwrap_or(f64::NAN);
                (printed - v.abs()).abs() < self.step * 1e-3
            })
        };
        let digits = match decimals {
            Some(_) => 0,
            None => (0..=DIGITS).find(near)?,
        };
        let print = |v: f64| {
            // The sum of the steps can miss zero.
            let v = if v.abs() < self.step * 1e-6 { 0.0 } else { v };
            let (text, suffix) = match decimals {
                _ if v == 0.0 => (
                    "0".to_string(),
                    if folded { "" } else { numbers.suffix.as_str() },
                ),
                Some(decimals) => (
                    grouped(v.abs() / unit, decimals) + letter,
                    if folded { "" } else { numbers.suffix.as_str() },
                ),
                None => (power(v.abs(), digits), numbers.suffix.as_str()),
            };
            numbers.dress_with(v, &text, suffix)
        };
        let ticks: Vec<(f64, String)> = values.iter().map(|v| (*v, print(*v))).collect();
        let apart = ticks.windows(2).all(|pair| pair[0].1 != pair[1].1);
        let fits = widest(ticks.iter().map(|(_, name)| name), TICK, false) <= ROOM;
        (apart && fits).then_some(ticks)
    }
}

// ---------------------------------------------------------------------------
// Text in a drawing

// The advances of Source Sans 3 from the space to the tilde in 1/1000 em, for
// the weights 400 and 600. fidelity_test compares them with the font files.
#[rustfmt::skip]
const REGULAR: [u16; 95] = [
    200, 289, 426, 497, 497, 824, 609, 249, 303, 303, 418, 497, 249, 311, 249, 350, 497, 497, 497,
    497, 497, 497, 497, 497, 497, 497, 249, 249, 497, 497, 497, 425, 847, 544, 588, 571, 615, 527,
    494, 617, 652, 263, 480, 579, 486, 727, 647, 664, 566, 664, 569, 534, 536, 645, 515, 786, 513,
    476, 539, 303, 350, 303, 497, 500, 542, 504, 553, 456, 555, 496, 292, 504, 544, 246, 247, 495,
    255, 829, 547, 542, 555, 555, 347, 419, 338, 544, 467, 719, 446, 467, 425, 303, 241, 303, 497,
];
#[rustfmt::skip]
const SEMIBOLD: [u16; 95] = [
    200, 315, 482, 513, 513, 841, 639, 275, 324, 324, 438, 513, 275, 322, 275, 344, 513, 513, 513,
    513, 513, 513, 513, 513, 513, 513, 275, 275, 513, 513, 513, 444, 875, 558, 597, 576, 625, 538,
    510, 628, 663, 282, 494, 597, 502, 745, 657, 674, 582, 674, 592, 545, 546, 655, 536, 800, 541,
    501, 540, 324, 344, 324, 513, 500, 549, 516, 563, 462, 564, 507, 317, 520, 558, 262, 263, 522,
    271, 843, 560, 549, 564, 564, 373, 431, 361, 556, 495, 748, 481, 495, 443, 324, 255, 324, 513,
];

// width returns the width of a text. table.rs estimates what is not ASCII.
fn width(text: &str, size: f64, bold: bool) -> f64 {
    let advances = if bold { &SEMIBOLD } else { &REGULAR };
    let em = |c: char| match c {
        NO_BREAK => f64::from(advances[0]) / 1000.0,
        ' '..='~' => f64::from(advances[c as usize - 32]) / 1000.0,
        c => table::width(c) / table::SIZE,
    };
    text.chars().map(em).sum::<f64>() * size
}

// wrap breaks a text into lines of room px: at a space, and in a word that is
// wider than a line after a mark of a path, else anywhere. It cuts nothing off.
fn wrap(text: &str, room: f64, size: f64, bold: bool) -> Vec<String> {
    let fits = |text: &str| width(text, size, bold) <= room;
    let mut lines = vec![String::new()];
    for word in text.split(' ') {
        let line = lines.last_mut().unwrap();
        let longer = format!("{line} {word}");
        if line.is_empty() {
            *line = word.to_string();
        } else if fits(&longer) {
            *line = longer;
        } else {
            lines.push(word.to_string());
        }
        while let Some(line) = lines.last().filter(|line| !fits(line)).cloned() {
            let ends = line.char_indices().map(|(at, c)| (at + c.len_utf8(), c));
            let ends: Vec<_> = ends.take_while(|(end, _)| fits(&line[..*end])).collect();
            let mark = ends.iter().rfind(|(_, c)| "/.-_:".contains(*c));
            let first = line.chars().next().map_or(0, char::len_utf8);
            let end = mark.or(ends.last()).map_or(first, |(end, _)| *end);
            if end == line.len() {
                break;
            }
            *lines.last_mut().unwrap() = line[..end].to_string();
            lines.push(line[end..].to_string());
        }
    }
    lines
}

fn widest<'a>(lines: impl IntoIterator<Item = &'a String>, size: f64, bold: bool) -> f64 {
    let widths = lines.into_iter().map(|line| width(line, size, bold));
    widths.fold(0.0, f64::max)
}

#[derive(Clone, Copy, Debug, PartialEq)]
struct Rect {
    x0: f64,
    x1: f64,
    y0: f64,
    y1: f64,
}

impl Rect {
    // touches tells whether two boxes meet, or stand closer than room beside
    // each other.
    fn touches(&self, other: &Rect, room: f64) -> bool {
        self.x0 < other.x1 + room
            && other.x0 < self.x1 + room
            && self.y0 < other.y1
            && other.y0 < self.y1
    }
}

type Point = (f64, f64);

// Entry is a name in the key over a plot, for a mark that has no room beside it.
struct Entry {
    role: &'static str,
    lines: Vec<String>,
    bold: bool,
    // The mark is a dashed line.
    dashed: bool,
}

impl Entry {
    const LINE: f64 = 20.0;
    const LEFT: f64 = 18.0;

    fn new(role: &'static str, name: &str, bold: bool) -> Entry {
        Entry {
            role,
            lines: wrap(name, WIDTH - Entry::LEFT, SIZE, bold),
            bold,
            dashed: false,
        }
    }

    // height returns the height of a key.
    fn height(key: &[Entry]) -> f64 {
        let lines: usize = key.iter().map(|entry| entry.lines.len()).sum();
        if lines == 0 {
            0.0
        } else {
            Entry::LINE * lines as f64 + 4.0
        }
    }
}

// crosses tells whether a line from a to b goes through a box.
fn crosses((a, b): &(Point, Point), rect: &Rect) -> bool {
    let (from, to) = (rect.x0.max(a.0), rect.x1.min(b.0));
    if from >= to {
        return false;
    }
    let at = |x: f64| a.1 + (b.1 - a.1) * (x - a.0) / (b.0 - a.0);
    let (one, two) = (at(from), at(to));
    one.min(two) < rect.y1 && one.max(two) > rect.y0
}

// Label is one line of text. Its y is that of the baseline.
#[derive(Clone, Debug)]
struct Label {
    x: f64,
    y: f64,
    anchor: &'static str,
    size: f64,
    bold: bool,
    role: &'static str,
    text: String,
}

impl Label {
    fn new(x: f64, y: f64, text: impl Into<String>) -> Label {
        Label {
            x,
            y,
            anchor: "start",
            size: SIZE,
            bold: false,
            role: "ink",
            text: text.into(),
        }
    }

    fn tick(x: f64, y: f64, text: impl Into<String>) -> Label {
        Label {
            size: TICK,
            role: "ink2",
            ..Label::new(x, y, text)
        }
    }

    fn anchor(self, anchor: &'static str) -> Label {
        Label { anchor, ..self }
    }

    fn bold(self, bold: bool) -> Label {
        Label { bold, ..self }
    }

    fn rect(&self) -> Rect {
        let width = width(&self.text, self.size, self.bold);
        let x0 = match self.anchor {
            "middle" => self.x - width / 2.0,
            "end" => self.x - width,
            _ => self.x,
        };
        Rect {
            x0,
            x1: x0 + width,
            y0: self.y - 0.74 * self.size,
            y1: self.y + 0.22 * self.size,
        }
    }
}

// Drawing is a plot, from the back to the front.
#[derive(Default)]
struct Drawing {
    back: String,
    marks: String,
    labels: Vec<Label>,
    // A tint under the text takes the place of its white edge.
    tinted: bool,
    height: f64,
}

impl Drawing {
    fn line(&mut self, role: &str, a: Point, b: Point) {
        self.back += &stroke(role, 1.0, a, b);
    }

    fn rect(&mut self, role: &str, rect: &Rect) {
        let _ = write!(
            self.marks,
            r#"<rect x="{:.2}" y="{:.2}" width="{:.2}" height="{:.2}" fill="{}"/>"#,
            rect.x0,
            rect.y0,
            (rect.x1 - rect.x0).max(0.0),
            (rect.y1 - rect.y0).max(0.0),
            colour(role)
        );
    }

    fn dot(&mut self, role: &str, (x, y): Point, r: f64) {
        let _ = write!(
            self.marks,
            r#"<circle cx="{x:.2}" cy="{y:.2}" r="{r}" fill="{}" stroke="{}" stroke-width="1"/>"#,
            colour(role),
            colour("surface")
        );
    }

    fn series(&mut self, role: &str, weight: f64, runs: &[Vec<Point>]) {
        let path: String = runs.iter().map(|run| format!("M{}", path(run))).collect();
        let _ = write!(
            self.marks,
            r#"<path d="{path}" fill="none" stroke="{}" stroke-width="{weight}" stroke-linejoin="round" stroke-linecap="round"/>"#,
            colour(role)
        );
    }

    fn area(&mut self, role: &str, points: &[Point]) {
        let _ = write!(
            self.back,
            r#"<path d="M{}z" fill="{}"/>"#,
            path(points),
            colour(role)
        );
    }

    // axis draws the value lines from left to right, with their names, and the
    // unit over them when it is a word.
    fn axis(&mut self, ticks: &[(f64, String)], y: impl Fn(f64) -> f64, right: f64, unit: &str) {
        let left = axis_width(ticks);
        for (n, (value, name)) in ticks.iter().enumerate() {
            let at = y(*value).round() + 0.5;
            let role = if n == 0 { "edge" } else { "hairline" };
            self.line(role, (left, at), (right, at));
            let label = Label::tick(left - 8.0, at + 4.0, name);
            self.labels.push(label.anchor("end"));
        }
        if !unit.is_empty() {
            self.labels.push(Label::tick(0.0, 10.0, unit));
        }
    }

    // key writes the names of the marks, one under the other.
    fn key(&mut self, top: f64, key: Vec<Entry>) {
        let mut y = top + 13.0;
        for entry in key {
            if entry.dashed {
                let _ = write!(
                    self.marks,
                    r#"<path d="M0 {:.2}H12" stroke="{}" stroke-width="1.5" stroke-dasharray="5 2"/>"#,
                    y - 5.0,
                    colour(entry.role)
                );
            } else {
                let swatch = Rect {
                    x0: 0.0,
                    x1: 12.0,
                    y0: y - 11.0,
                    y1: y + 1.0,
                };
                self.rect(entry.role, &swatch);
            }
            for line in entry.lines {
                let label = Label::new(Entry::LEFT, y, line).bold(entry.bold);
                self.labels.push(Label {
                    role: if entry.dashed { "ink2" } else { "ink" },
                    ..label
                });
                y += Entry::LINE;
            }
        }
    }

    // names writes the names of the rows under the plot and returns their
    // height. When not all have room, it leaves names out at an even step, and
    // the first and the last one stay.
    fn names(&mut self, names: &[String], at: &[f64], top: f64) -> f64 {
        const LINE: f64 = 14.0;
        const APART: f64 = 6.0;
        let last = names.len() - 1;
        let place = |n: usize, room: f64| {
            let lines = wrap(&names[n], room, TICK, false);
            let half = widest(&lines, TICK, false) / 2.0;
            let x = at[n].max(half).min(WIDTH - half);
            (x, half, lines)
        };
        type Names = Vec<(f64, f64, Vec<String>)>;
        let pick = |step: usize, room: f64| -> Names {
            let end = place(last, room);
            let some = (0..last).step_by(step).map(|n| place(n, room));
            let mut some: Names = some.collect();
            while some.len() > 1
                && some.last().unwrap().0 + some.last().unwrap().1 + APART > end.0 - end.1
            {
                some.pop();
            }
            some.push(end);
            some
        };
        let fits = |some: &Names| {
            let apart = |pair: &[(f64, f64, Vec<String>)]| {
                pair[0].0 + pair[0].1 + APART <= pair[1].0 - pair[1].1
            };
            some.windows(2).all(apart)
        };
        let shown = if last == 0 {
            pick(1, WIDTH)
        } else {
            let slot = (at[last] - at[0]) / last as f64;
            // Two lines for each name come before a step that leaves names out.
            let room = (slot - APART).max(36.0);
            let word = |name: &String| name.split(' ').all(|word| width(word, TICK, false) <= room);
            let two = Some(pick(1, room)).filter(|some| {
                names.iter().all(word) && fits(some) && some.iter().all(|name| name.2.len() <= 2)
            });
            let single = |step: usize| Some(pick(step, WIDTH)).filter(fits);
            let least = (1..=last).find(|step| single(*step).is_some());
            match (least, two) {
                (Some(1), _) | (Some(_), None) => {
                    let least = least.unwrap_or(1);
                    // A step that ends on the last name is even.
                    let even = (least..=2 * least).find(|step| last % step == 0);
                    even.and_then(single).unwrap_or_else(|| pick(least, WIDTH))
                }
                (_, Some(two)) => two,
                (None, None) => {
                    let rooms = (3..20).rev().map(|n| pick(last, 8.0 * f64::from(n)));
                    rooms.clone().find(fits).or(rooms.last()).unwrap()
                }
            }
        };
        let mut most = 0;
        for (x, _, lines) in shown {
            most = most.max(lines.len());
            for (n, line) in lines.into_iter().enumerate() {
                let label = Label::tick(x, top + 16.0 + LINE * n as f64, line);
                self.labels.push(label.anchor("middle"));
            }
        }
        6.0 + LINE * most as f64
    }

    fn svg(&self) -> String {
        let height = self.height;
        let mut out = format!(
            r#"<svg xmlns="http://www.w3.org/2000/svg" width="{WIDTH}" height="{height:.0}" viewBox="0 0 {WIDTH} {height:.0}">{}{}"#,
            self.back, self.marks
        );
        for label in &self.labels {
            let edge = if self.tinted {
                String::new()
            } else {
                format!(
                    r#" stroke="{}" stroke-width="3" stroke-linejoin="round" paint-order="stroke""#,
                    colour("surface")
                )
            };
            let _ = write!(
                out,
                r#"<text x="{:.2}" y="{:.2}" text-anchor="{}" font-size="{}" font-weight="{}" fill="{}"{edge}>{}</text>"#,
                label.x,
                label.y,
                label.anchor,
                label.size,
                if label.bold { 600 } else { 400 },
                colour(label.role),
                table::escape(&label.text)
            );
        }
        out + "</svg>"
    }
}

fn stroke(role: &str, weight: f64, a: Point, b: Point) -> String {
    format!(
        r#"<line x1="{:.2}" y1="{:.2}" x2="{:.2}" y2="{:.2}" stroke="{}" stroke-width="{weight}"/>"#,
        a.0,
        a.1,
        b.0,
        b.1,
        colour(role)
    )
}

fn path(points: &[Point]) -> String {
    let points: Vec<_> = points
        .iter()
        .map(|(x, y)| format!("{x:.2} {y:.2}"))
        .collect();
    points.join("L")
}

// axis_width returns where the plot starts, after the names of the values.
fn axis_width(ticks: &[(f64, String)]) -> f64 {
    8.0 + widest(ticks.iter().map(|(_, name)| name), TICK, false)
}

// runs returns the numbers of the rows with a value, in runs with no gap.
fn runs(values: &[Option<f64>]) -> Vec<Vec<usize>> {
    let mut runs = vec![Vec::new()];
    for (n, value) in values.iter().enumerate() {
        match value {
            Some(_) => runs.last_mut().unwrap().push(n),
            None => runs.push(Vec::new()),
        }
    }
    runs.retain(|run: &Vec<usize>| !run.is_empty());
    runs
}

fn known(values: &[Option<f64>]) -> Vec<usize> {
    (0..values.len()).filter(|n| values[*n].is_some()).collect()
}

// key_rows returns the rows whose value prints when not all of them fit, the
// most important first.
fn key_rows(values: &[Option<f64>], focal: Option<usize>) -> Vec<usize> {
    let rows = known(values);
    let (Some(first), Some(last)) = (rows.first(), rows.last()) else {
        return Vec::new();
    };
    let best = |better: fn(f64, f64) -> bool| {
        // One label can say two things: the last value can also be the lowest.
        rows.iter().fold(*last, |best, row| {
            let (value, most) = (values[*row].unwrap(), values[best].unwrap());
            if better(value, most) {
                *row
            } else {
                best
            }
        })
    };
    let focal = focal.filter(|row| values[*row].is_some());
    let key = [
        Some(best(|a, b| a > b)),
        Some(*last),
        Some(*first),
        Some(best(|a, b| a < b)),
    ];
    let mut out: Vec<usize> = Vec::new();
    for row in focal.into_iter().chain(key.into_iter().flatten()) {
        if !out.contains(&row) {
            out.push(row);
        }
    }
    out
}

// place_values prints the value of each row of all if each one has room, and else
// those of key. spots gives the labels to try for a row, the best first.
fn place_values(
    all: &[usize],
    key: &[usize],
    spots: impl Fn(usize) -> Vec<Label>,
    free: impl Fn(usize, &Rect) -> bool,
) -> Vec<(usize, Label)> {
    let print = |rows: &[usize]| {
        let mut made: Vec<(usize, Label)> = Vec::new();
        for row in rows {
            let room = |label: &Label| {
                let rect = label.rect();
                free(*row, &rect) && !made.iter().any(|(_, each)| each.rect().touches(&rect, 4.0))
            };
            if let Some(label) = spots(*row).into_iter().find(room) {
                made.push((*row, label));
            }
        }
        made
    };
    let made = print(all);
    if made.len() == all.len() {
        made
    } else {
        print(key)
    }
}

// ---------------------------------------------------------------------------
// Forms with a drawing

// rows reads the rows of bars and hbars: a label and one value each.
fn rows(spec: &Fields, most: usize) -> Option<(Vec<String>, Vec<Option<f64>>)> {
    let rows = list(spec.get("rows")?, 1, most, |row| {
        let row = fields(row, &["label", "value"])?;
        Some((required(row, "label", NAME)?, gap(row.get("value")?)?))
    })?;
    let (labels, values): (Vec<String>, Vec<Option<f64>>) = rows.into_iter().unzip();
    from_zero(&values)?;
    Some((labels, values))
}

// matrix reads the rows of the forms with a value for each series.
fn matrix(spec: &Fields, series: usize, least: usize, most: usize) -> Option<Matrix> {
    let rows = list(spec.get("rows")?, least, most, |row| {
        let row = fields(row, &["label", "values"])?;
        let values = list(row.get("values")?, series, series, gap)?;
        Some((required(row, "label", NAME)?, values))
    })?;
    let (labels, rows): (Vec<String>, Vec<Vec<Option<f64>>>) = rows.into_iter().unzip();
    let columns: Vec<Vec<Option<f64>>> = (0..series)
        .map(|k| rows.iter().map(|row| row[k]).collect())
        .collect();
    columns.iter().try_for_each(|column| from_zero(column))?;
    Some(Matrix { labels, columns })
}

struct Matrix {
    labels: Vec<String>,
    // The values of each series.
    columns: Vec<Vec<Option<f64>>>,
}

// from_zero refuses values that a mark from zero cannot show, and a series with
// no value.
fn from_zero(values: &[Option<f64>]) -> Option<()> {
    let known: Vec<f64> = values.iter().flatten().copied().collect();
    (!known.is_empty() && known.iter().all(|v| *v >= 0.0)).then_some(())
}

fn largest(values: &[f64]) -> f64 {
    values.iter().copied().fold(0.0, f64::max)
}

fn whole(values: &[f64]) -> bool {
    values.iter().all(|v| v.fract() == 0.0)
}

// nanos reads a date or a time, 2026-12-31 or 2026-12-31T09:30:00.25Z, as whole
// nanoseconds, so two times that differ stay different.
fn nanos(text: &str) -> Option<i128> {
    const SECOND: i128 = 1_000_000_000;
    let part = |text: &str, from: usize, to: usize, least: i128, most: i128| {
        let digits = text.get(from..to)?;
        let all = digits.bytes().all(|b| b.is_ascii_digit());
        let value: i128 = digits.parse().ok().filter(|_| all)?;
        (least..=most).contains(&value).then_some(value)
    };
    let date = text.get(..10)?;
    if date.as_bytes()[4] != b'-' || date.as_bytes()[7] != b'-' {
        return None;
    }
    let (y, m) = (part(date, 0, 4, 1, 9999)?, part(date, 5, 7, 1, 12)?);
    let leap = y % 4 == 0 && (y % 100 != 0 || y % 400 == 0);
    let last = match m {
        2 if leap => 29,
        2 => 28,
        4 | 6 | 9 | 11 => 30,
        _ => 31,
    };
    let d = part(date, 8, 10, 1, last)?;
    // The number of the day, from a year that starts in March.
    let (y, m) = if m > 2 { (y, m - 3) } else { (y - 1, m + 9) };
    let day = 365 * y + y / 4 - y / 100 + y / 400 + (153 * m + 2) / 5 + d;
    let day = day * 86_400 * SECOND;
    let rest = &text[10..];
    if rest.is_empty() {
        return Some(day);
    }
    let clock = rest.strip_prefix(['T', ' '])?;
    let minutes = |clock: &str| {
        (clock.as_bytes().get(2) == Some(&b':'))
            .then(|| Some(60 * part(clock, 0, 2, 0, 23)? + part(clock, 3, 5, 0, 59)?))?
    };
    let mut at = minutes(clock)? * 60 * SECOND;
    let mut rest = clock.get(5..)?;
    if let Some(seconds) = rest.strip_prefix(':') {
        at += part(seconds, 0, 2, 0, 59)? * SECOND;
        rest = &seconds[2..];
        if let Some(fraction) = rest.strip_prefix('.') {
            let digits = fraction.bytes().take_while(u8::is_ascii_digit).count();
            // A finer time is refused, because it would lose its last digits.
            if !(1..=9).contains(&digits) {
                return None;
            }
            let value = part(fraction, 0, digits, 0, SECOND - 1)?;
            at += value * 10i128.pow(9 - digits as u32);
            rest = &fraction[digits..];
        }
    }
    let zone = match rest.as_bytes() {
        [] | [b'Z'] => 0,
        [b'+', ..] if rest.len() == 6 => minutes(&rest[1..])?,
        [b'-', ..] if rest.len() == 6 => -minutes(&rest[1..])?,
        _ => return None,
    };
    Some(day + at - zone * 60 * SECOND)
}

struct Moment {
    label: String,
    at: Option<i128>,
    values: Vec<Option<f64>>,
    range: Option<(f64, f64)>,
}

fn moment(row: &Value, series: usize) -> Option<Moment> {
    let row = fields(row, &["label", "at", "value", "values", "low", "high"])?;
    let values = match (row.get("value"), row.get("values")) {
        (Some(value), None) if series == 1 => vec![gap(value)?],
        (None, Some(values)) => list(values, series, series, gap)?,
        _ => return None,
    };
    let low = optional(row, "low", number)?;
    let high = optional(row, "high", number)?;
    let range = match (low, high) {
        (None, None) => None,
        (Some(low), Some(high)) if low <= high => Some((low, high)),
        _ => return None,
    };
    Some(Moment {
        label: required(row, "label", NAME)?,
        at: optional(row, "at", |at| nanos(at.as_str()?))?,
        values,
        range,
    })
}

// line draws one series or two over time. The label of a target goes into a key
// over the plot when it has no free place in the plot.
fn line(spec: &Fields) -> Option<Drawing> {
    match plot(spec, false)? {
        Some(drawing) => Some(drawing),
        None => plot(spec, true)?,
    }
}

// plot returns None for a spec it refuses, and Some(None) when the label of the
// target meets another text. With over, that label stands in the key.
fn plot(spec: &Fields, over: bool) -> Option<Option<Drawing>> {
    const POINT: f64 = 4.0;
    const LINE: f64 = 17.0;
    let series = optional(spec, "series", |value| names(value, 1, 2))?.unwrap_or_default();
    let count = series.len().max(1);
    let focal = focal_of(spec, "focal", &series)?.unwrap_or(0);
    let mut rows = list(spec.get("rows")?, 2, 100, |row| moment(row, count))?;
    // With a time for each row, the distance between two rows is true.
    let timed = rows.iter().filter(|row| row.at.is_some()).count();
    if timed != 0 && timed != rows.len() {
        return None;
    }
    rows.sort_by_key(|row| row.at);
    let time: Vec<i128> = (0..rows.len())
        .map(|n| rows[n].at.unwrap_or(n as i128))
        .collect();
    if time.windows(2).any(|pair| pair[0] >= pair[1]) {
        return None;
    }
    let columns: Vec<Vec<Option<f64>>> = (0..count)
        .map(|k| rows.iter().map(|row| row.values[k]).collect())
        .collect();
    if columns.iter().any(|column| known(column).is_empty()) {
        return None;
    }
    let target = optional(spec, "target", |target| {
        let target = fields(target, &["value", "label"])?;
        let label = optional(target, "label", |label| text(label, SHORT))?;
        Some((number(target.get("value")?)?, label))
    })?;
    let note = optional(spec, "note", |note| {
        let note = fields(note, &["at", "text"])?;
        let at = required(note, "at", NAME)?;
        let row = only(rows.iter().map(|row| &row.label), &at)?;
        columns[focal][row]?;
        let words = required(note, "text", SHORT)?;
        (width(&words, SIZE, false) <= WIDTH).then_some((row, words))
    })?;

    let mut all: Vec<f64> = columns.iter().flatten().flatten().copied().collect();
    let numbers = Numbers::new(spec, &all)?;
    all.extend(target.iter().map(|(value, _)| *value));
    all.extend(
        rows.iter()
            .filter_map(|row| row.range)
            .flat_map(|(low, high)| [low, high]),
    );
    let min = all.iter().copied().fold(f64::INFINITY, f64::min);
    let max = all.iter().copied().fold(f64::NEG_INFINITY, f64::max);
    let scale = Scale::new(min, max, false, whole(&all))?;
    let ticks = scale.ticks(&numbers)?;

    // The last value and the name of each series stand at the end of its line.
    // Names that are too high together go into a key over the plot.
    let role = |k: usize| if k == focal { "focal" } else { "comparison" };
    let mut ends: Vec<(usize, Vec<String>)> = (0..count)
        .map(|k| {
            let last = *known(&columns[k]).last().unwrap();
            let mut lines = series
                .get(k)
                .map(|name| wrap(name, 88.0, SIZE, true))
                .unwrap_or_default();
            lines.push(numbers.text(columns[k][last].unwrap()));
            (last, lines)
        })
        .collect();
    let mut key: Vec<Entry> = Vec::new();
    let lines: usize = ends.iter().map(|(_, lines)| lines.len()).sum();
    // The blocks have the plot, the 20 px over it and the 6 px under it.
    if LINE * lines as f64 + 4.0 > TALL + 26.0 {
        for (k, name) in series.iter().enumerate() {
            key.push(Entry::new(role(k), name, k == focal));
            let lines = &mut ends[k].1;
            lines.drain(..lines.len() - 1);
        }
    }
    let target = target.map(|(value, label)| {
        let label = label.unwrap_or_else(|| format!("target {}", numbers.precise(value)));
        (value, label)
    });
    if let (true, Some((_, label))) = (over, &target) {
        key.push(Entry {
            dashed: true,
            ..Entry::new("context", label, false)
        });
    }
    let room = widest(ends.iter().flat_map(|(_, lines)| lines), SIZE, true) + 12.0;
    let left = axis_width(&ticks);
    let right = WIDTH - room;
    let (first, span) = (time[0], (time[time.len() - 1] - time[0]) as f64);
    let from = left + 14.0;
    let x: Vec<f64> = time
        .iter()
        .map(|t| from + (t - first) as f64 / span * (right - from))
        .collect();

    let unit = if numbers.word.is_empty() { 0.0 } else { 14.0 };
    let head = unit + Entry::height(&key);
    // The words of a note stand over the lines, on a leader to their point. The
    // plot moves down when they have no room.
    let height = |v: f64| (scale.hi - v) / (scale.hi - scale.lo) * TALL;
    let mut top: f64 = head + 20.0;
    let note = note.map(|(row, words)| {
        let wide = width(&words, SIZE, false);
        // They end before the names of the series if they can.
        let start = (x[row] - 4.0).min(right + 6.0 - wide).max(0.0);
        let band = Rect {
            x0: start - 6.0,
            x1: start + wide + 6.0,
            y0: f64::NEG_INFINITY,
            y1: f64::INFINITY,
        };
        let mut highest = height(columns[focal][row].unwrap());
        // Long words stand over the names of the values and of the series.
        if start < left || start + wide > right + 6.0 {
            highest = highest.min(0.0);
        }
        for column in &columns {
            for run in runs(column) {
                let points: Vec<Point> = run
                    .iter()
                    .map(|n| (x[*n], height(column[*n].unwrap())))
                    .collect();
                for pair in points
                    .windows(2)
                    .filter(|pair| crosses(&(pair[0], pair[1]), &band))
                {
                    highest = highest.min(pair[0].1).min(pair[1].1);
                }
            }
        }
        top = top.max(head + 14.0 + 38.0 - highest);
        (row, Label::new(start, highest - 38.0, words))
    });
    let floor = top + TALL;
    let y = |v: f64| top + height(v);
    let mut out = Drawing::default();
    for run in runs(
        &rows
            .iter()
            .map(|row| row.range.map(|_| 0.0))
            .collect::<Vec<_>>(),
    ) {
        // One row between two gaps still has a width.
        let wide = if run.len() == 1 { 3.0 } else { 0.0 };
        let ends = |n: &usize| rows[*n].range.unwrap();
        let sides = run
            .iter()
            .flat_map(|n| [(x[*n] - wide, n), (x[*n] + wide, n)]);
        let high: Vec<Point> = sides.clone().map(|(x, n)| (x, y(ends(n).1))).collect();
        let low = sides.rev().map(|(x, n)| (x, y(ends(n).0)));
        out.area(
            "tintFocal",
            &high.into_iter().chain(low).collect::<Vec<_>>(),
        );
        out.tinted = true;
    }
    out.axis(&ticks, y, right + 6.0, &numbers.word);
    out.key(unit, key);

    // The data. Many points hide their line.
    let many = rows.len() > 20;
    let mut segments: Vec<(Point, Point)> = Vec::new();
    let mut taken: Vec<Rect> = Vec::new();
    let mut other: Vec<(Point, Point)> = Vec::new();
    for k in (0..count).rev().filter(|k| *k != focal).chain([focal]) {
        let at = |n: usize| (x[n], y(columns[k][n].unwrap()));
        let runs = runs(&columns[k]);
        let lines: Vec<Vec<Point>> = runs
            .iter()
            .map(|run| run.iter().map(|n| at(*n)).collect())
            .collect();
        out.series(role(k), if k == focal { 2.5 } else { 2.0 }, &lines);
        for line in &lines {
            let parts = line.windows(2).map(|pair| (pair[0], pair[1]));
            if k == focal {
                segments.extend(parts);
            } else {
                other.extend(parts);
            }
        }
        for run in &runs {
            for n in run {
                let last = *n == ends[k].0;
                if !many || last || run.len() == 1 {
                    let point = at(*n);
                    out.dot(role(k), point, if last { POINT + 1.0 } else { POINT });
                    if k != focal {
                        taken.push(around(point, POINT));
                    }
                }
            }
        }
    }
    let values = &columns[focal];
    let at = |n: usize| (x[n], y(values[n].unwrap()));

    // The blocks stay under the unit and the key, or a long note, and over the
    // names of the rows. Two blocks that meet move away from each other.
    let long = note.iter().find(|(_, label)| label.rect().x1 > right + 7.0);
    let highest = long.map_or(head, |(_, label)| top + label.y + 6.0);
    let lowest = floor + 6.0;
    let mut blocks: Vec<(usize, f64, f64)> = (0..count)
        .map(|k| {
            let (last, lines) = &ends[k];
            let height = lines.len() as f64 * LINE;
            let middle = y(columns[k][*last].unwrap());
            let middle = middle
                .min(lowest - height / 2.0)
                .max(highest + height / 2.0);
            (k, middle, height)
        })
        .collect();
    blocks.sort_by(|a, b| a.1.total_cmp(&b.1));
    if let [upper, lower] = &mut blocks[..] {
        let apart = (upper.2 + lower.2) / 2.0 + 4.0;
        let meet = (apart - (lower.1 - upper.1)).max(0.0);
        upper.1 = (upper.1 - meet / 2.0).max(highest + upper.2 / 2.0);
        lower.1 = lower.1.max(upper.1 + apart).min(lowest - lower.2 / 2.0);
        upper.1 = upper.1.min(lower.1 - apart);
    }
    for (k, middle, height) in blocks {
        let (last, lines) = &ends[k];
        // A series that ends before the last row keeps its name on a leader.
        if x[*last] < right - 1.0 {
            let from = (x[*last] + POINT + 3.0, y(columns[k][*last].unwrap()));
            out.marks += &stroke("edge", 1.0, from, (right + 7.0, middle));
        }
        for (n, line) in lines.iter().enumerate() {
            let base = middle - height / 2.0 + LINE * n as f64 + 13.0;
            let label = Label::new(right + 11.0, base, line).bold(k == focal);
            taken.push(label.rect());
            out.labels.push(label);
        }
    }

    let filled = known(values);
    let (first_row, end) = (filled[0], ends[focal].0);
    let every: Vec<(Point, Point)> = segments.iter().chain(&other).copied().collect();
    let mut leader = None;
    if let Some((row, mut label)) = note {
        label.y += top;
        taken.push(label.rect());
        leader = Some((row, label.y + 6.0));
        out.labels.push(label);
    }

    if let Some((value, label)) = target {
        let line = y(value).round() + 0.5;
        let _ = write!(
            out.back,
            r#"<path d="M{left:.2} {line}H{:.2}" stroke="{}" stroke-width="1.5" stroke-dasharray="7 5"/>"#,
            right + 6.0,
            colour("context")
        );
        // The label takes the place that the data leaves free, best at an end of
        // the line, and on the side where the data next to that end is not.
        let wide = width(&label, SIZE, false);
        let last = (right + 4.0 - wide).max(left + 6.0);
        let inner = (1..32).map(|n| left + 6.0 + 8.0 * f64::from(n));
        let inner = inner.filter(|x| *x < last).map(|x| (x, first_row));
        let sides = [(left + 6.0, first_row), (last, end)]
            .into_iter()
            .chain(inner);
        let spots = sides.flat_map(|(x, row)| {
            let (over, under) = (line - 7.0, line + 16.0);
            let bases = if at(row).1 < line {
                [under, over]
            } else {
                [over, under]
            };
            bases.map(|base| Label {
                role: "ink2",
                ..Label::new(x, base, &label)
            })
        });
        let spots: Vec<Label> = spots.collect();
        let hits = |label: &Label| {
            let rect = label.rect();
            let hits = every.iter().filter(|part| crosses(part, &rect)).count();
            hits + 9 * taken.iter().filter(|each| each.touches(&rect, 3.0)).count()
                + if rect.y1 > floor { 5 } else { 0 }
        };
        if !over {
            let best = spots.into_iter().min_by_key(|label| hits(label))?;
            let rect = best.rect();
            let meets = |each: &Label| each.rect().touches(&rect, 0.0);
            if rect.x1 > right + 6.0 || rect.y1 > lowest || out.labels.iter().any(meets) {
                return Some(None);
            }
            taken.push(rect);
            out.labels.push(best);
        }
        taken.push(Rect {
            x0: left,
            x1: right + 6.0,
            y0: line - 1.0,
            y1: line + 1.0,
        });
    }

    // The words of a gap stand on the way of the line.
    for pair in filled.windows(2).filter(|pair| pair[1] > pair[0] + 1) {
        let (a, b) = (at(pair[0]), at(pair[1]));
        let label = Label::tick((a.0 + b.0) / 2.0, (a.1 + b.1) / 2.0 + 4.0, NO_DATA);
        let label = label.anchor("middle");
        let rect = label.rect();
        let free = !taken.iter().any(|each| each.touches(&rect, 3.0))
            && !other.iter().any(|part| crosses(part, &rect));
        if free && rect.x1 - rect.x0 <= b.0 - a.0 - 2.0 * POINT - 6.0 {
            taken.push(rect);
            out.labels.push(label);
        }
    }

    // The leader is a mark too, and it can end on the value of its own point.
    let stem = leader.map(|(row, from)| {
        (
            row,
            Rect {
                x0: x[row] - 1.0,
                x1: x[row] + 1.0,
                y0: from,
                y1: at(row).1,
            },
        )
    });
    let inner: Vec<usize> = filled.iter().copied().filter(|n| *n != end).collect();
    let key: Vec<usize> = key_rows(values, None)
        .into_iter()
        .filter(|n| *n != end)
        .collect();
    let spots = |n: usize| {
        let (px, py) = at(n);
        let text = numbers.text(values[n].unwrap());
        let half = width(&text, SIZE, false) / 2.0;
        // In a dip the line comes down from both sides: the value goes under it.
        let next = |m: Option<usize>| m.and_then(|m| *values.get(m)?);
        let lower = |m: Option<f64>| m.is_none_or(|v| v > values[n].unwrap());
        let dip = lower(next(n.checked_sub(1))) && lower(next(Some(n + 1)));
        let (over, under) = (py - 9.0, py + 19.0);
        let ends = if dip { [under, over] } else { [over, under] };
        let sides = [0.0, -half * 0.7, half * 0.7, -half - 4.0, half + 4.0];
        let place = |base: f64| {
            let text = text.clone();
            sides.map(|side| {
                let x = (px + side).max(left - 2.0 + half).min(right + 4.0 - half);
                Label::new(x, base, text.clone()).anchor("middle")
            })
        };
        ends.map(place).concat()
    };
    let free = |n: usize, rect: &Rect| {
        let tight = Rect {
            x0: rect.x0 - 2.0,
            x1: rect.x1 + 2.0,
            y0: rect.y0 + 1.0,
            y1: rect.y1 - 1.0,
        };
        rect.y1 < floor
            && !every.iter().any(|part| crosses(part, &tight))
            && !taken.iter().any(|each| each.touches(rect, 3.0))
            && !filled
                .iter()
                .any(|m| *m != n && !many && around(at(*m), POINT).touches(rect, 0.0))
            && !stem.is_some_and(|(row, stem)| row != n && stem.touches(rect, 3.0))
    };
    let all = if filled.len() <= 12 { &inner } else { &key };
    let printed = place_values(all, &key, spots, free);
    if let Some((row, from)) = leader {
        let over = printed
            .iter()
            .find(|(n, _)| *n == row)
            .map(|(_, label)| label.rect());
        let over = over.filter(|rect| rect.y1 < at(row).1 && rect.x0 < x[row] && rect.x1 > x[row]);
        let foot = over.map_or(at(row).1 - POINT - 3.0, |rect| rect.y0 - 2.0);
        if foot > from {
            out.marks += &stroke("ink2", 1.0, (x[row], from), (x[row], foot));
        }
    }
    out.labels
        .extend(printed.into_iter().map(|(_, label)| label));
    let labels: Vec<String> = rows.into_iter().map(|row| row.label).collect();
    out.height = floor + out.names(&labels, &x, floor);
    Some(Some(out))
}

fn around((x, y): Point, r: f64) -> Rect {
    Rect {
        x0: x - r,
        x1: x + r,
        y0: y - r,
        y1: y + r,
    }
}

// bars draws a column from zero for each row.
fn bars(spec: &Fields) -> Option<Drawing> {
    let (labels, values) = rows(spec, 31)?;
    let focal = focal_of(spec, "focal", &labels)?;
    let known_values: Vec<f64> = values.iter().flatten().copied().collect();
    let numbers = Numbers::new(spec, &known_values)?;
    let scale = Scale::new(0.0, largest(&known_values), true, whole(&known_values))?;
    let ticks = scale.ticks(&numbers)?;
    let left = axis_width(&ticks);
    let top = if numbers.word.is_empty() { 20.0 } else { 34.0 };
    let floor = top + TALL;
    let y = |v: f64| floor - v / scale.hi * TALL;
    let slot = (WIDTH - left) / values.len() as f64;
    let half = (slot * FILL).min(WIDEST) / 2.0;
    let x: Vec<f64> = (0..values.len())
        .map(|n| left + slot * (n as f64 + 0.5))
        .collect();
    let mut out = Drawing::default();
    out.axis(&ticks, y, WIDTH, &numbers.word);
    let filled = known(&values);
    let column = |n: usize| Rect {
        x0: x[n] - half,
        x1: x[n] + half,
        y0: y(values[n].unwrap()),
        y1: floor,
    };
    for n in &filled {
        let role = if focal.is_none_or(|row| row == *n) {
            "focal"
        } else {
            "context"
        };
        out.rect(role, &column(*n));
    }
    let printed = place_values(
        &filled,
        &key_rows(&values, focal),
        |n| {
            let v = values[n].unwrap();
            let text = numbers.text(v);
            let bold = focal == Some(n);
            let wide = width(&text, SIZE, bold) / 2.0;
            let x = x[n].min(WIDTH - wide);
            let label = Label::new(x, y(v) - 6.0, text).anchor("middle").bold(bold);
            if !bold {
                return vec![label];
            }
            // The focal value goes over taller columns, on a leader to its own.
            let near = |m: &&usize| (column(**m).x0 - x).abs() < wide + 2.0 * half + 2.0;
            let tallest = filled
                .iter()
                .filter(near)
                .map(|m| column(*m).y0)
                .fold(floor, f64::min);
            let raised = Label {
                y: tallest - 10.0,
                ..label.clone()
            };
            vec![label, raised]
        },
        |n, rect| {
            rect.x0 > left - 5.0
                && !filled
                    .iter()
                    .any(|m| *m != n && column(*m).touches(rect, 1.0))
        },
    );
    for (n, label) in &printed {
        let (from, to) = (label.y + 5.0, column(*n).y0 - 2.0);
        if to > from {
            out.marks += &stroke("ink2", 1.0, (x[*n], from), (x[*n], to));
        }
    }
    out.labels
        .extend(printed.into_iter().map(|(_, label)| label));
    // A row with no value says so when its slot has room for the words.
    if slot >= width(NO_DATA, TICK, false) + 4.0 {
        for n in (0..values.len()).filter(|n| values[*n].is_none()) {
            let label = Label::tick(x[n], floor - 6.0, NO_DATA).anchor("middle");
            let taken = |each: &Label| each.rect().touches(&label.rect(), 4.0);
            if !out.labels.iter().any(taken) {
                out.labels.push(label);
            }
        }
    }
    out.height = floor + out.names(&labels, &x, floor);
    Some(out)
}

// hbars draws a bar from zero for each row, in the order of the author.
fn hbars(spec: &Fields) -> Option<Drawing> {
    const BAR: f64 = 18.0;
    const ROW: f64 = 32.0;
    const LINE: f64 = 18.0;
    // The least share of the width for the longest bar beside its name.
    const LEAST: f64 = 0.36;
    let (labels, values) = rows(spec, 20)?;
    let focal = focal_of(spec, "focal", &labels)?;
    let known_values: Vec<f64> = values.iter().flatten().copied().collect();
    let numbers = Numbers::new(spec, &known_values)?;
    let bold = |n: usize| focal == Some(n);
    let first = focal.or(known(&values).first().copied());
    let texts: Vec<String> = (0..values.len())
        .map(|n| match values[n] {
            None => NO_DATA.to_string(),
            Some(v) if first == Some(n) => numbers.full(v),
            Some(v) => numbers.text(v),
        })
        .collect();
    let most = |texts: &[String]| {
        let widths = texts
            .iter()
            .enumerate()
            .map(|(n, text)| width(text, SIZE, bold(n)));
        widths.fold(0.0, f64::max)
    };
    let longest = largest(&known_values);
    let beside = most(&labels).ceil() + 12.0;
    // Each bar leaves room for its own value, so a long unit takes the room of
    // one row only.
    let length = |from: f64| {
        let room = |n: usize| WIDTH - from - 8.0 - width(&texts[n], SIZE, bold(n));
        let share = |n: usize| match values[n] {
            Some(v) if v > 0.0 => room(n) * longest / v,
            _ => f64::INFINITY,
        };
        (0..values.len())
            .map(share)
            .fold(WIDTH - from, f64::min)
            .max(0.0)
    };
    // A long name stands over its bar, in one line or more.
    let over = length(beside) < WIDTH * LEAST;
    let from = if over { 0.0 } else { beside };
    let length = length(from);
    let mut out = Drawing::default();
    let mut top = 0.0;
    for (n, label) in labels.iter().enumerate() {
        let lines = if over {
            wrap(label, WIDTH, SIZE, bold(n))
        } else {
            vec![label.clone()]
        };
        let bar = if over {
            top + LINE * lines.len() as f64 + 2.0
        } else {
            top + (ROW - BAR) / 2.0
        };
        let base = bar + BAR / 2.0 + 5.0;
        for (m, line) in lines.into_iter().enumerate() {
            let y = if over {
                top + LINE * m as f64 + 13.0
            } else {
                base
            };
            out.labels.push(Label::new(0.0, y, line).bold(bold(n)));
        }
        let share = values[n].map_or(0.0, |v| if longest > 0.0 { v / longest } else { 0.0 });
        let rect = Rect {
            x0: from,
            x1: from + share * length,
            y0: bar,
            y1: bar + BAR,
        };
        let role = if focal.is_none_or(|row| row == n) {
            "focal"
        } else {
            "context"
        };
        out.rect(role, &rect);
        let value = Label::new(rect.x1 + 8.0, base, texts[n].clone());
        out.labels.push(if values[n].is_some() {
            value.bold(bold(n))
        } else {
            Label {
                role: "ink2",
                ..value
            }
        });
        let ends = if over {
            (bar - 2.0, bar + BAR + 2.0)
        } else {
            (top, top + ROW)
        };
        out.marks += &stroke("edge", 1.0, (from + 0.5, ends.0), (from + 0.5, ends.1));
        top = if over { bar + BAR + 12.0 } else { top + ROW };
    }
    out.height = if over { top - 9.0 } else { top };
    Some(out)
}

// One column of a pair: its row, its series and its place.
struct Column {
    row: usize,
    series: usize,
    rect: Rect,
}

// Place is where the name of a series can stand: its box and that of its leader.
struct Place {
    x: f64,
    base: f64,
    left: f64,
    rect: Rect,
    leader: Rect,
    cost: f64,
}

// paired draws two columns for each row, which print over each other.
fn paired(spec: &Fields) -> Option<Drawing> {
    // The share of a column that both print, and the room around a name.
    const OVERLAP: f64 = 0.42;
    const ROOM: f64 = 5.0;
    let series = names(spec.get("series")?, 2, 2)?;
    let focal = focal_of(spec, "focal", &series)?.unwrap_or(0);
    let Matrix { labels, columns } = matrix(spec, 2, 1, 14)?;
    let focal_at = focal_of(spec, "focal_at", &labels)?;
    let all: Vec<f64> = columns.iter().flatten().flatten().copied().collect();
    let numbers = Numbers::new(spec, &all)?;
    let scale = Scale::new(0.0, largest(&all), true, whole(&all))?;
    let ticks = scale.ticks(&numbers)?;
    let left = axis_width(&ticks);
    let slot = (WIDTH - left) / labels.len() as f64;
    let filled = (slot * FILL).min(WIDEST * 1.5);
    let wide = filled / (2.0 - OVERLAP);
    let x: Vec<f64> = (0..labels.len())
        .map(|n| left + slot * (n as f64 + 0.5))
        .collect();
    let values = &columns[focal];
    let role = |k: usize| if k == focal { "focal" } else { "comparison" };
    let unit = if numbers.word.is_empty() { 0.0 } else { 14.0 };
    let widths = [0, 1].map(|k| width(&series[k], SIZE, k == focal));

    // The names need more room over the columns when the values leave none.
    // Two long names can have no place at all. A key over the plot then has them.
    let tries = (0..10).flat_map(|n| [true, false].map(|all| (12.0 * f64::from(n), all, false)));
    let names = (0..2).map(|k| Entry::new(role(k), &series[k], k == focal));
    let names: Vec<Entry> = names.collect();
    let tries = tries.chain([(Entry::height(&names), false, true)]);
    let mut found = None;
    for (more, print_all, key_only) in tries {
        let top = unit + 20.0 + more;
        let floor = top + TALL;
        let y = |v: f64| floor - v / scale.hi * TALL;
        let mut bars: Vec<Column> = Vec::new();
        for (n, middle) in x.iter().enumerate() {
            for k in 0..2 {
                if let Some(v) = columns[k][n] {
                    let x0 = middle - filled / 2.0 + k as f64 * wide * (1.0 - OVERLAP);
                    let rect = Rect {
                        x0,
                        x1: x0 + wide,
                        y0: y(v),
                        y1: floor,
                    };
                    bars.push(Column {
                        row: n,
                        series: k,
                        rect,
                    });
                }
            }
        }
        let bar = |n: usize, k: usize| {
            let found = bars.iter().find(|bar| bar.row == n && bar.series == k);
            found.map(|bar| bar.rect)
        };
        // A value stands over its own column, clear of a taller one beside it.
        let spots = |n: usize| {
            let own = bar(n, focal).unwrap();
            let bold = focal_at.is_none_or(|row| row == n);
            let text = numbers.text(values[n].unwrap());
            let half = width(&text, SIZE, bold) / 2.0 + 2.0;
            let middle = (own.x0 + own.x1) / 2.0;
            let label = |x: f64, y: f64| Label::new(x, y, text.clone()).anchor("middle").bold(bold);
            let over = own.y0 - 6.0;
            match bar(n, 1 - focal) {
                Some(other) if other.y0 < over + 0.22 * SIZE => {
                    let beside = if focal == 1 {
                        middle.max(other.x1 + half)
                    } else {
                        middle.min(other.x0 - half)
                    };
                    let mut spots = Vec::new();
                    if (beside - middle).abs() + half - wide / 2.0 <= 8.0 {
                        spots.push(label(beside, over));
                    }
                    // On top of a much taller column, a value reads as that of
                    // the other series.
                    if own.y0 - other.y0 <= 8.0 {
                        spots.push(label(middle, other.y0 - 6.0));
                    }
                    spots
                }
                _ => vec![label(middle, over)],
            }
        };
        let rows = known(values);
        let key = key_rows(values, focal_at);
        let printed = place_values(
            if print_all { &rows } else { &key },
            &key,
            spots,
            |n, rect| {
                rect.x0 > left - 5.0
                    && rect.x1 <= WIDTH
                    && !bars
                        .iter()
                        .any(|bar| bar.row != n && bar.rect.touches(rect, 0.0))
            },
        );
        let numbers_of_axis: Vec<Rect> = (ticks.iter())
            .map(|(v, name)| {
                Label::tick(left - 8.0, y(*v) + 4.5, name)
                    .anchor("end")
                    .rect()
            })
            .collect();
        let boxes: Vec<(usize, Rect)> = printed.iter().map(|(n, l)| (*n, l.rect())).collect();
        // The places of a name, the best first. A leader goes from the name down
        // to one column, or to the value over that column.
        let places = |k: usize| {
            let mut places: Vec<Place> = Vec::new();
            for bar in bars.iter().filter(|bar| bar.series == k) {
                for share in [0.5, 0.3, 0.7] {
                    let x = bar.rect.x0 + wide * share;
                    let value = boxes.iter().find(|(n, rect)| {
                        k == focal && *n == bar.row && rect.x0 < x + ROOM && rect.x1 > x - ROOM
                    });
                    let foot = value.map_or(bar.rect.y0 - 3.0, |(_, rect)| rect.y0 - 2.0);
                    let starts = [x - 4.0, x - widths[k] / 2.0, x - widths[k] + 4.0];
                    for from in starts.into_iter().filter(|_| widths[k] <= WIDTH) {
                        let start = from.min(WIDTH - widths[k]).max(0.0);
                        if x < start + 2.0 || x > start + widths[k] - 2.0 {
                            continue;
                        }
                        let mut base = foot - 17.0;
                        while base - 0.74 * SIZE >= unit {
                            let rect = Rect {
                                x0: start - 2.0 * ROOM,
                                x1: start + widths[k] + 2.0 * ROOM,
                                y0: base - 0.74 * SIZE - 3.0,
                                y1: base + 0.22 * SIZE + 3.0,
                            };
                            let line = |half: f64| Rect {
                                x0: x - half,
                                x1: x + half,
                                y0: rect.y1,
                                y1: foot,
                            };
                            let free = !boxes.iter().any(|(n, each)| {
                                let own = value.is_some_and(|(m, _)| m == n);
                                each.touches(&rect, 0.0) || (!own && each.touches(&line(ROOM), 0.0))
                            }) && !bars.iter().any(|each| {
                                let own = each.row == bar.row && each.series == k;
                                each.rect.touches(&rect, 0.0)
                                    || (!own && each.rect.touches(&line(1.0), 0.0))
                            }) && !numbers_of_axis
                                .iter()
                                .any(|each| each.touches(&rect, 0.0));
                            if free {
                                let cost = foot - rect.y1
                                    + if value.is_some() { 40.0 } else { 0.0 }
                                    + if share == 0.5 { 0.0 } else { 2.0 };
                                let leader = line(ROOM);
                                places.push(Place {
                                    x,
                                    base,
                                    left: start,
                                    rect,
                                    leader,
                                    cost,
                                });
                            }
                            base -= 4.0;
                        }
                    }
                }
            }
            places.sort_by(|a, b| a.cost.total_cmp(&b.cost));
            places
        };
        // The two places with the shortest leaders that stay clear of each other.
        let (first, second) = (places(0), places(1));
        let mut best: Option<(f64, usize, usize)> = None;
        for (a, one) in first.iter().enumerate() {
            let least = second.first().map_or(f64::INFINITY, |two| two.cost);
            if best.is_some_and(|(cost, ..)| one.cost + least >= cost) {
                break;
            }
            let clear = |two: &Place| {
                !one.rect.touches(&two.rect, 0.0)
                    && !one.rect.touches(&two.leader, 0.0)
                    && !one.leader.touches(&two.rect, 0.0)
            };
            if let Some(b) = second.iter().position(clear) {
                let cost = one.cost + second[b].cost;
                if best.is_none_or(|(least, ..)| cost < least) {
                    best = Some((cost, a, b));
                }
            }
        }
        if key_only {
            found = Some((floor, bars, printed, None));
        } else if let Some((_, a, b)) = best {
            let (mut first, mut second) = (first, second);
            let places = [first.swap_remove(a), second.swap_remove(b)];
            found = Some((floor, bars, printed, Some(places)));
            break;
        }
    }
    let (floor, bars, printed, places) = found?;
    let mut out = Drawing::default();
    let y = |v: f64| floor - v / scale.hi * TALL;
    out.axis(&ticks, y, WIDTH, &numbers.word);
    for bar in &bars {
        out.rect(role(bar.series), &bar.rect);
    }
    for pair in bars.windows(2).filter(|pair| pair[0].row == pair[1].row) {
        let both = Rect {
            x0: pair[1].rect.x0,
            x1: pair[0].rect.x1,
            y0: pair[0].rect.y0.max(pair[1].rect.y0),
            y1: floor,
        };
        out.rect("overprint", &both);
    }
    if places.is_none() {
        out.key(unit, names);
    }
    for (k, place) in places.iter().flatten().enumerate() {
        let (from, to) = (place.leader.y0 - 1.0, place.leader.y1);
        out.marks += &stroke("ink2", 1.0, (place.x, from), (place.x, to));
        let name = Label::new(place.left, place.base, series[k].clone());
        out.labels.push(name.bold(k == focal));
    }
    out.labels
        .extend(printed.into_iter().map(|(_, label)| label));
    out.height = floor + out.names(&labels, &x, floor);
    Some(out)
}

// multiples draws a panel for each series, all on one scale from zero.
fn multiples(spec: &Fields) -> Option<Drawing> {
    const GAP: f64 = 20.0;
    const PANEL: f64 = 64.0;
    const LINE: f64 = 18.0;
    const POINT: f64 = 4.0;
    let series = names(spec.get("series")?, 2, 12)?;
    let focal = focal_of(spec, "focal", &series)?;
    let Matrix { labels, columns } = matrix(spec, series.len(), 2, 60)?;
    let all: Vec<f64> = columns.iter().flatten().flatten().copied().collect();
    let numbers = Numbers::new(spec, &all)?;
    let scale = Scale::new(0.0, largest(&all), true, whole(&all))?;
    let bold = |k: usize| focal == Some(k);
    let latest: Vec<(usize, String)> = columns
        .iter()
        .map(|values| {
            let last = *known(values).last().unwrap();
            (last, numbers.text(values[last].unwrap()))
        })
        .collect();
    // Two panels stand beside each other when each word of a name has room. More
    // than six under each other are too tall for a picture.
    let two = (WIDTH - GAP) / 2.0;
    let taken = |k: usize| width(&latest[k].1, SIZE, true) + 10.0;
    let fits = |k: usize| {
        let words = series[k].split_inclusive([' ', '/', '.', '-', '_', ':']);
        let word = words.map(|word| width(word.trim_end(), SIZE, bold(k)));
        word.fold(0.0, f64::max) + taken(k) <= two
    };
    let lanes = if series.len() > 6 || (0..series.len()).all(fits) {
        2
    } else {
        1
    };
    let wide = if lanes == 2 { two } else { WIDTH };
    let heads: Vec<Vec<String>> = (0..series.len())
        .map(|k| wrap(&series[k], wide - taken(k), SIZE, bold(k)))
        .collect();

    let mut out = Drawing::default();
    let mut top = 0.0;
    let rows = labels.len();
    for start in (0..series.len()).step_by(lanes) {
        let lane = start..(start + lanes).min(series.len());
        let lines = heads[lane.clone()].iter().map(Vec::len).max().unwrap();
        let floor = top + LINE * lines as f64 + 8.0 + PANEL;
        for k in lane {
            let left = (k - start) as f64 * (wide + GAP);
            let x = |n: usize| left + 1.0 + (wide - POINT - 2.0) * n as f64 / (rows - 1) as f64;
            let y = |v: f64| floor - v / scale.hi * PANEL;
            let hot = focal.is_none_or(|row| row == k);
            let (role, weight) = if hot {
                ("focal", 2.5)
            } else {
                ("context", 2.0)
            };
            for (n, line) in heads[k].iter().enumerate() {
                let label = Label::new(left, top + 13.0 + LINE * n as f64, line);
                out.labels.push(label.bold(bold(k)));
            }
            let (last, value) = &latest[k];
            let label = Label::new(left + wide, top + 13.0, value).anchor("end");
            out.labels.push(label.bold(hot));
            let runs = runs(&columns[k]);
            let mut lines = Vec::new();
            for run in &runs {
                let at = |n: &usize| (x(*n), y(columns[k][*n].unwrap()));
                let line: Vec<Point> = run.iter().map(at).collect();
                let mut area = vec![(line[0].0, floor)];
                area.extend(&line);
                area.push((line[line.len() - 1].0, floor));
                out.area(if hot { "tintFocal" } else { "band" }, &area);
                lines.push(line);
            }
            for (role, v) in [("hairline", scale.hi), ("edge", 0.0)] {
                let at = y(v).round() + 0.5;
                out.line(role, (left, at), (left + wide, at));
            }
            out.series(role, weight, &lines);
            for (run, line) in runs.iter().zip(&lines) {
                // One row between two gaps has no line, so it keeps a point.
                let end = run[run.len() - 1] == *last;
                if end || run.len() == 1 {
                    let r = if end { POINT } else { POINT - 1.0 };
                    out.dot(role, line[line.len() - 1], r);
                }
            }
            // The words of a gap stand on the axis when they fit.
            for pair in runs.windows(2) {
                let (from, to) = (x(pair[0][pair[0].len() - 1]), x(pair[1][0]));
                if width(NO_DATA, TICK, false) + 6.0 <= to - from {
                    let label = Label::tick((from + to) / 2.0, floor - 6.0, NO_DATA);
                    out.labels.push(label.anchor("middle"));
                }
            }
        }
        top = floor + 16.0;
    }

    // The scale, once. A free place in the last lane takes it.
    let hi = scale
        .ticks(&numbers)?
        .pop()
        .map(|(_, name)| name)
        .unwrap_or_default();
    let unit = if numbers.word.is_empty() {
        String::new()
    } else {
        format!(" {}", numbers.word)
    };
    let said = format!(
        "Each panel: {} to {}, {}",
        labels[0],
        labels[rows - 1],
        // The numbers of the scale stay on one line.
        format!("0 to {hi}{unit}").replace(' ', &NO_BREAK.to_string())
    );
    let free = lanes == 2 && series.len() % 2 == 1;
    let (left, room) = if free {
        (wide + GAP, wide)
    } else {
        (0.0, WIDTH)
    };
    let lines = wrap(&said, room, TICK, false);
    let height = 15.0 * lines.len() as f64;
    let first = if free && height <= PANEL {
        top - 16.0 - height + 12.0
    } else {
        top + 9.0
    };
    out.height = if free && height <= PANEL {
        top - 15.0
    } else {
        top + height
    };
    for (n, line) in lines.into_iter().enumerate() {
        out.labels
            .push(Label::tick(left, first + 15.0 * n as f64, line));
    }
    Some(out)
}

// ---------------------------------------------------------------------------
// Forms of elements

// stats draws one to four numbers. A pillar marks the lead and a dot each peer.
fn stats(value: &Value) -> Option<String> {
    let pillar = format!(
        r#"<svg width="18" height="18" viewBox="0 0 16 16"><path fill="{}" fill-rule="evenodd" d="M8 0 16 15H0zM8 4 3.3 13h9.4zm0 4.2a1.7 1.7 0 1 1 0 3.4 1.7 1.7 0 0 1 0-3.4z"/></svg>"#,
        colour("ink")
    );
    let dot = format!(
        r#"<svg width="18" height="18"><circle cx="9" cy="9" r="3.5" fill="{}"/></svg>"#,
        colour("ink")
    );
    let items = list(value, 1, 4, |item| {
        let item = fields(item, &["label", "value", "delta", "lead"])?;
        let value = item.get("value")?;
        let value = match value.as_str() {
            Some(_) => text(value, SHORT)?,
            None => Numbers::new(&Fields::new(), &[number(value)?])?.text(number(value)?),
        };
        Some((
            required(item, "label", NAME)?,
            value,
            optional(item, "delta", |delta| text(delta, NAME))?,
            optional(item, "lead", Value::as_bool)?.unwrap_or(false),
        ))
    })?;
    if items.iter().filter(|(.., lead)| *lead).count() > 1 {
        return None;
    }
    // The widest value sets the column of the values, so the names share an edge.
    let size = |lead: bool| if lead { 24.0 } else { 20.0 };
    let widths = items
        .iter()
        .map(|(_, value, _, lead)| width(value, size(*lead), true));
    let column = widths.fold(56.0, f64::max).ceil() + 4.0;
    let mut out = String::new();
    for (label, value, delta, lead) in &items {
        let mut words = div("name", &table::escape(label));
        if let Some(delta) = delta {
            words += &div("delta", &table::escape(delta));
        }
        let mark = if *lead { &pillar } else { &dot };
        let value = table::escape(value);
        // A long value stands over its name.
        let content = if column <= 170.0 {
            format!("{mark}<div class=\"value\" style=\"width:{column}px\">{value}</div><div>{words}</div>")
        } else {
            let style = "flex:1 1 0;min-width:0";
            format!("{mark}<div style=\"{style}\"><div class=\"value\">{value}</div>{words}</div>")
        };
        out += &div(if *lead { "stat lead" } else { "stat" }, &content);
    }
    Some(div("stats", &out))
}

// meter draws how much of a whole is in use: a cell for each unit, or one bar.
fn meter(spec: &Fields) -> Option<String> {
    // The most units that a reader can count, and the cells of a row.
    const MOST: f64 = 40.0;
    const ROW: usize = 15;
    let value = number(spec.get("value")?)?;
    let max = number(spec.get("max")?)?;
    let label = required(spec, "label", NAME)?;
    if value < 0.0 || max <= 0.0 || value > max {
        return None;
    }
    let (part, all) = (Numbers::new(spec, &[value])?, Numbers::new(spec, &[max])?);
    let svg = |height: f64, content: &str| {
        format!(
            r#"<svg width="{WIDTH}" height="{height:.0}" viewBox="0 0 {WIDTH} {height:.0}">{content}</svg>"#
        )
    };
    let (focal, surface) = (colour("focal"), colour("surface"));
    let (band, edge) = (colour("band"), colour("edge"));
    let drawing = if whole(&[value, max]) && max <= MOST {
        const APART: f64 = 3.0;
        let side = (WIDTH + APART - 1.0) / ROW as f64;
        let count = max as usize;
        let mut cells = String::new();
        for n in 0..count {
            let (x, y) = ((n % ROW) as f64 * side + 0.5, (n / ROW) as f64 * side + 0.5);
            let (fill, line) = if n < value as usize {
                (focal, focal)
            } else {
                (surface, edge)
            };
            let _ = write!(
                cells,
                r#"<rect x="{x:.2}" y="{y:.2}" width="{0:.2}" height="{0:.2}" fill="{fill}" stroke="{line}"/>"#,
                side - APART
            );
        }
        svg(side * count.div_ceil(ROW) as f64, &cells)
    } else {
        svg(
            18.0,
            &format!(
                r#"<rect x="0.5" y="0.5" width="{:.2}" height="17" fill="{band}" stroke="{edge}"/><rect width="{:.2}" height="18" fill="{focal}"/>"#,
                WIDTH - 1.0,
                value / max * WIDTH
            ),
        )
    };
    let said = format!("{} of {}", part.text(value), all.full(max));
    let said = format!(
        "<div>{}</div><b>{}</b>",
        table::escape(&label),
        table::escape(&said)
    );
    Some(drawing + &div("meter", &said))
}

// Cell is a cell of a column with bars.
#[derive(Clone, Copy, PartialEq, Debug)]
enum Cell<'a> {
    // A number, and the words that stand around it.
    Number(f64, (&'a str, &'a str)),
    Words,
}

// amount reads "1204", "1,204" and "1,204.50". It refuses "1,5" and "1,23": a comma
// that does not part three digits can be a decimal comma, so the bar could lie.
fn amount(digits: &str) -> Option<f64> {
    let (whole, part) = match digits.split_once('.') {
        Some((whole, part)) => (whole, Some(part)),
        None => (digits, None),
    };
    let groups: Vec<&str> = whole.split(',').collect();
    let threes = groups[1..].iter().all(|group| group.len() == 3);
    let first = groups[0].len() <= 3 && !groups[0].starts_with('0');
    let number = |text: &str| !text.is_empty() && text.bytes().all(|b| b.is_ascii_digit());
    if (groups.len() > 1 && !(threes && first)) || !groups.iter().copied().chain(part).all(number) {
        return None;
    }
    digits.replace(',', "").parse().ok()
}

// cell reads "1,204", "$1.20", "4.5k", "92%" and "12 ms". It returns None for
// words with a digit that are no such number, because their bar would lie.
fn cell(text: &str) -> Option<Cell<'_>> {
    if !text.contains(|c: char| c.is_ascii_digit()) {
        return Some(Cell::Words);
    }
    let (sign, rest) = match text.strip_prefix(['-', '\u{2212}']) {
        Some(rest) => (-1.0, rest),
        None => (1.0, text.strip_prefix('+').unwrap_or(text)),
    };
    let start = rest.find(|c: char| c.is_ascii_digit())?;
    let (before, rest) = rest.split_at(start);
    if !matches!(before, "" | "$" | "\u{a3}" | "\u{20ac}" | "\u{a5}" | "~") {
        return None;
    }
    let end = rest.find(|c: char| !c.is_ascii_digit() && c != ',' && c != '.');
    let (digits, after) = rest.split_at(end.unwrap_or(rest.len()));
    let number = amount(digits)?;
    let (times, after) = match after.chars().next() {
        Some('k' | 'K') if after.len() == 1 => (1e3, ""),
        Some('M') if after.len() == 1 => (1e6, ""),
        Some('B') if after.len() == 1 => (1e9, ""),
        _ => (1.0, after.trim()),
    };
    // "3h 20m" and "2026-12-31" are more than one number.
    if after.contains(|c: char| c.is_ascii_digit()) {
        return None;
    }
    Some(Cell::Number(sign * number * times, (before, after)))
}

// shares returns the length of the bar of each row, from 0 to 1.
fn shares(cells: &[&str]) -> Option<Vec<Option<f64>>> {
    let cells: Vec<Cell> = cells.iter().map(|text| cell(text)).collect::<Option<_>>()?;
    let mut units = cells.iter().filter_map(|cell| match cell {
        Cell::Number(_, unit) => Some(unit),
        Cell::Words => None,
    });
    let first = units.next()?;
    let values = cells.iter().map(|cell| match cell {
        Cell::Number(v, _) => Some(*v),
        Cell::Words => None,
    });
    let values: Vec<Option<f64>> = values.collect();
    if units.any(|unit| unit != first) || values.iter().flatten().any(|v| *v < 0.0) {
        return None;
    }
    let most = largest(&values.iter().flatten().copied().collect::<Vec<_>>());
    let share = |v: f64| if most > 0.0 { v / most } else { 0.0 };
    Some(values.into_iter().map(|v| v.map(share)).collect())
}

// numbers_table draws a table, with a bar from zero beside the numbers of some
// columns. A table with no room for its columns becomes a group for each row.
fn numbers_table(spec: &Fields) -> Option<String> {
    const GAP: f64 = 12.0;
    // The room between a number and its bar, and the shortest and longest bar.
    const BESIDE: f64 = 8.0;
    const BAR: (f64, f64) = (40.0, 110.0);
    let columns = list(spec.get("columns")?, 1, 8, |name| text(name, NAME))?;
    let count = columns.len();
    let any = |cell: &Value| match cell.as_str()?.trim() {
        "" => Some(String::new()),
        _ => text(cell, SENTENCE),
    };
    let rows = list(spec.get("rows")?, 1, 30, |row| list(row, count, count, any))?;
    let align = optional(spec, "align", |align| {
        list(align, count, count, |side| match side.as_str()? {
            "left" => Some("left"),
            "center" => Some("center"),
            "right" => Some("right"),
            _ => None,
        })
    })?;
    // An index and a name that is not there are both refused.
    let place = |value: &Value, names: &[&String]| match value.as_u64() {
        Some(n) => usize::try_from(n).ok().filter(|n| *n < names.len()),
        None => only(names.iter().copied(), &text(value, SENTENCE)?),
    };
    let heads: Vec<&String> = columns.iter().collect();
    let barred = optional(spec, "bars", |bars| {
        list(bars, 0, count, |bar| place(bar, &heads))
    })?;
    let barred = barred.unwrap_or_default();
    let firsts: Vec<&String> = rows.iter().map(|row| &row[0]).collect();
    let focal = optional(spec, "focal_row", |row| place(row, &firsts))?;
    let texts = |k: usize| rows.iter().map(|row| row[k].as_str()).collect::<Vec<_>>();
    let mut bars: Vec<Option<Vec<Option<f64>>>> = vec![None; count];
    for k in barred {
        bars[k] = Some(shares(&texts(k))?);
    }
    let align = align.unwrap_or_else(|| {
        let numeric = |k: usize| {
            let cells: Vec<_> = texts(k).into_iter().map(cell).collect();
            cells.iter().all(Option::is_some)
                && cells
                    .iter()
                    .any(|cell| matches!(cell, Some(Cell::Number(..))))
        };
        let side = |k: usize| if k > 0 && numeric(k) { "right" } else { "left" };
        (0..count).map(side).collect()
    });

    // The text of a column wraps at a limit that is the same for all columns,
    // so the widest wrap first. No number and no short word breaks inside.
    let bold = |n: usize| focal == Some(n);
    let extra = |k: usize| {
        if bars[k].is_some() {
            BESIDE + BAR.0
        } else {
            0.0
        }
    };
    let room = WIDTH - GAP * (count - 1) as f64 - (0..count).map(extra).sum::<f64>();
    let cells = |k: usize| {
        let body = rows
            .iter()
            .enumerate()
            .map(move |(n, row)| (&row[k], bold(n)));
        std::iter::once((&columns[k], true)).chain(body)
    };
    let least = |k: usize| {
        let words = cells(k).map(|(text, bold)| {
            let whole = |word: &&str| word.chars().count() <= 14 || table::is_number(word);
            let words = text.split(' ').filter(whole);
            words
                .map(|word| width(word, SIZE, bold))
                .fold(0.0, f64::max)
        });
        words.fold(24.0, f64::max)
    };
    let natural = |k: usize| {
        cells(k)
            .map(|(text, bold)| width(text, SIZE, bold))
            .fold(24.0, f64::max)
    };
    let (least, natural): (Vec<f64>, Vec<f64>) = (0..count).map(|k| (least(k), natural(k))).unzip();
    let widths = |limit: f64| -> Vec<f64> {
        let width = |k: usize| natural[k].min(limit.max(least[k])).ceil();
        (0..count).map(width).collect()
    };
    let limit = (0..=(WIDTH / 4.0) as usize).map(|n| WIDTH - 4.0 * n as f64);
    let widths = limit
        .map(widths)
        .find(|widths| widths.iter().sum::<f64>() <= room)
        // A column of prose that is one word wide does not read.
        .filter(|widths| (0..count).all(|k| natural[k] <= 4.0 * widths[k]));

    let role = |n: usize| {
        if focal.is_none_or(|row| row == n) {
            "bar focal"
        } else {
            "bar"
        }
    };
    let bar = |k: usize, n: usize, longest: f64| match &bars[k] {
        Some(shares) => {
            let length = shares[n].unwrap_or(0.0) * longest;
            format!(
                "<div class=\"{}\" style=\"width:{length:.2}px\"></div>",
                role(n)
            )
        }
        None => String::new(),
    };
    let joined = |text: &str, room: f64, bold: bool| {
        let lines = wrap(text, room, SIZE, bold);
        let lines: Vec<String> = lines.iter().map(|line| table::escape(line)).collect();
        lines.join("<br>")
    };
    let Some(widths) = widths else {
        // Each row is a group: its first cell, then a line for each other cell.
        let names = columns[1..].iter().map(|name| width(name, SIZE, false));
        let beside = names.fold(0.0, f64::max).min(WIDTH * 0.42).ceil();
        // The bars of the first column stand beside the titles.
        let titles = rows.iter().map(|row| width(&row[0], SIZE, true));
        let title = titles.fold(0.0, f64::max).min(WIDTH - extra(0)).ceil();
        let mut out = String::new();
        for (n, row) in rows.iter().enumerate() {
            let words = joined(&row[0], WIDTH - extra(0), true);
            let mut group = if bars[0].is_some() {
                let bar = bar(0, n, (WIDTH - BESIDE - title).min(BAR.1));
                let words = format!("<div style=\"width:{title}px\">{words}</div>{bar}");
                div("title cell", &words)
            } else {
                div("title", &words)
            };
            for k in 1..count {
                let room = WIDTH - beside - GAP - extra(k);
                let name = joined(&columns[k], beside, false);
                let value = joined(&row[k], room, bold(n));
                let weight = if bold(n) { 600 } else { 400 };
                // The bars of a column start on one line.
                let wide = if bars[k].is_some() {
                    natural[k].min(room).ceil()
                } else {
                    room
                };
                group += &div(
                    "pair",
                    &format!(
                        "<div style=\"width:{beside}px\">{name}</div><div class=\"cell\"><div style=\"width:{wide}px;font-weight:{weight}\">{value}</div>{}</div>",
                        bar(k, n, (room - wide + BAR.0).min(BAR.1))
                    ),
                );
            }
            out += &div("group", &group);
        }
        return Some(div("table", &out));
    };

    // The bars share the room that is left, and then the first column gets it.
    let left = room - widths.iter().sum::<f64>();
    let with_bars = bars.iter().flatten().count() as f64;
    let longest = BAR.1.min(BAR.0 + left / with_bars.max(1.0));
    let mut slack = left - with_bars * (longest - BAR.0);
    let mut out = String::new();
    let spread: Vec<f64> = (0..count)
        .map(|k| {
            let own = if k == 0 {
                std::mem::take(&mut slack)
            } else {
                0.0
            };
            widths[k] + own
        })
        .collect();
    let line = |class: &str, cells: &mut dyn Iterator<Item = (usize, &String, bool, String)>| {
        let cells: String = cells
            .map(|(k, text, bold, bar)| {
                let wide = spread[k];
                let words = joined(text, wide + 0.5, bold);
                let words = format!(
                    "<div style=\"width:{wide:.1}px;text-align:{}\">{words}</div>",
                    align[k]
                );
                if bars[k].is_some() {
                    let whole = wide + BESIDE + longest;
                    format!("<div class=\"cell\" style=\"width:{whole:.1}px\">{words}{bar}</div>")
                } else {
                    words
                }
            })
            .collect();
        div(class, &cells)
    };
    let head = columns.iter().enumerate();
    out += &line(
        "row head",
        &mut head.map(|(k, name)| (k, name, true, String::new())),
    );
    for (n, row) in rows.iter().enumerate() {
        let class = if bold(n) { "row focal" } else { "row" };
        let cells = row.iter().enumerate();
        out += &line(
            class,
            &mut cells.map(|(k, text)| (k, text, bold(n), bar(k, n, longest))),
        );
    }
    Some(div("table", &out))
}

// KEY stands between the drawing of a flow and its key. No text of a spec has a
// control character.
const KEY: char = '\u{1}';

// flow draws the nodes of a path from top to bottom.
fn flow(spec: &Fields) -> Option<String> {
    const MOST: usize = 12;
    let mut nodes: Vec<Option<String>> = Vec::new();
    let mut out = steps(spec.get("items")?, &mut nodes, true)?;
    if !(2..=MOST).contains(&nodes.len()) {
        return None;
    }
    let key = optional(spec, "key", |key| {
        list(key, 1, MOST, |item| {
            let item = fields(item, &["no", "text"])?;
            let no = badge(item.get("no")?)?;
            // A number of the key stands on a node.
            nodes.contains(&Some(no.clone())).then_some(())?;
            let words = table::escape(&required(item, "text", SENTENCE)?);
            Some(format!(
                "<div><span class=\"no\">{}</span><div>{words}</div></div>",
                table::escape(&no)
            ))
        })
    })?;
    if let Some(key) = key {
        out.push(KEY);
        out += &div("key", &key.concat());
    }
    Some(out)
}

// badge reads the number of a node: a number or up to three characters.
fn badge(value: &Value) -> Option<String> {
    match value.as_u64() {
        Some(n) => Some(n.to_string()).filter(|n| n.len() <= 3),
        None => text(value, 3),
    }
}

// steps draws nodes, and an edge between each two. A group is a boundary around
// nodes, and holds no other group.
fn steps(items: &Value, nodes: &mut Vec<Option<String>>, groups: bool) -> Option<String> {
    let arrow = format!(
        r#"<svg width="10" height="34" viewBox="0 0 10 34"><path d="M5 0V27" stroke="{0}" stroke-width="2"/><path d="M0 26h10l-5 8z" fill="{0}"/></svg>"#,
        colour("edge")
    );
    let items = list(items, 1, 25, Some)?;
    // The path starts and ends with a node.
    if items.len() % 2 == 0 {
        return None;
    }
    let mut out = String::new();
    for (n, item) in items.into_iter().enumerate() {
        let kind = item.get("type")?.as_str()?;
        if (kind == "edge") != (n % 2 == 1) {
            return None;
        }
        out += &match kind {
            "edge" => {
                let edge = fields(item, &["type", "verb"])?;
                let verb = table::escape(&required(edge, "verb", NAME)?);
                div("edge", &format!("{arrow}<div>{verb}</div>"))
            }
            "node" => {
                let node = fields(item, &["type", "name", "note", "role", "no"])?;
                let class = match optional(node, "role", |role| role.as_str())? {
                    None => "node",
                    Some("focal") => "node focal",
                    Some("future") => "node future",
                    Some(_) => return None,
                };
                let no = optional(node, "no", badge)?;
                let mut words = div("name", &table::escape(&required(node, "name", NAME)?));
                if let Some(note) = optional(node, "note", |note| text(note, SENTENCE))? {
                    words += &div("note", &table::escape(&note));
                }
                let mark = no.as_ref().map(|no| table::escape(no));
                let mark = mark.map(|no| format!("<span class=\"no\">{no}</span>"));
                nodes.push(no);
                div(
                    class,
                    &format!("{}<div>{words}</div>", mark.unwrap_or_default()),
                )
            }
            "group" if groups => {
                let group = fields(item, &["type", "label", "items"])?;
                let label = div("name", &table::escape(&required(group, "label", NAME)?));
                div(
                    "boundary",
                    &(label + &steps(group.get("items")?, nodes, false)?),
                )
            }
            _ => return None,
        };
    }
    Some(out)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn drawn(spec: &Value) -> Option<String> {
        page(&serde_json::to_vec(spec).unwrap())
    }

    // with returns a valid figure of a form with the given fields.
    fn with(form: &str, own: Value) -> Value {
        let mut spec = json!({"claim": "A *claim*", "source": "a test", "form": form});
        let own = own.as_object().unwrap().clone();
        spec.as_object_mut().unwrap().extend(own);
        spec
    }

    fn valid() -> Vec<Value> {
        let rows = json!([{"label": "a", "value": 1}, {"label": "b", "value": 2.5}]);
        let pairs = json!([{"label": "a", "values": [1, 2]}, {"label": "b", "values": [null, 3]}]);
        vec![
            with("line", json!({"rows": rows})),
            with("bars", json!({"rows": rows, "focal": "b"})),
            with("hbars", json!({"rows": rows, "unit": "messages"})),
            with("paired", json!({"series": ["x", "y"], "rows": pairs})),
            with("multiples", json!({"series": ["x", "y"], "rows": pairs})),
            with("meter", json!({"value": 3, "max": 7, "label": "in use"})),
            with(
                "table",
                json!({"columns": ["a", "b"], "rows": [["x", "$1.20"], ["y", "$3"]], "bars": ["b"]}),
            ),
            with(
                "flow",
                json!({"items": [
                    {"type": "node", "name": "a", "no": 1},
                    {"type": "edge", "verb": "calls"},
                    {"type": "group", "label": "g", "items": [{"type": "node", "name": "b", "role": "focal"}]},
                ], "key": [{"no": 1, "text": "first"}]}),
            ),
        ]
    }

    #[test]
    fn every_form_draws() {
        for spec in valid() {
            assert!(drawn(&spec).is_some(), "{spec}");
        }
        let stats = json!({"claim": "a", "source": "b", "stats": [{"label": "x", "value": 1}]});
        assert!(drawn(&stats).is_some());
    }

    #[test]
    fn refuses_what_no_form_knows() {
        for mut spec in valid() {
            let flow = spec["form"] == "flow";
            for (name, value) in [
                ("title", json!("x")),
                ("claim", Value::Null),
                ("claim", json!("")),
                ("claim", json!(" \u{7}\n ")),
                ("claim", json!("x".repeat(241))),
                ("claim", json!(4)),
                ("comment", json!(["x"])),
                ("stats", json!([])),
                ("form", json!("pie")),
                ("color", json!("red")),
            ] {
                let before = spec.clone();
                spec[name] = value;
                assert_eq!(drawn(&spec), None, "{spec}");
                spec = before;
            }
            spec.as_object_mut().unwrap().remove("source");
            assert_eq!(drawn(&spec).is_some(), flow, "{spec}");
        }
        for body in ["", "[]", "{}", "null", r#"{"claim":"a","source":"b"}"#] {
            assert_eq!(page(body.as_bytes()), None, "{body}");
        }
        for number in ["NaN", "Infinity", "1e999", "1e16", "\"4\"", "true"] {
            let body = format!(
                r#"{{"claim":"a","source":"b","form":"bars","rows":[{{"label":"x","value":{number}}}]}}"#
            );
            assert_eq!(page(body.as_bytes()), None, "{number}");
        }
    }

    #[test]
    fn refuses_data_that_a_form_cannot_show() {
        let row = |label: &str, value: Value| json!({"label": label, "value": value});
        let many = |count: usize| -> Vec<Value> {
            (0..count).map(|n| row(&n.to_string(), json!(n))).collect()
        };
        let node = |n: usize| json!({"type": "node", "name": n.to_string()});
        let edge = json!({"type": "edge", "verb": "then"});
        let path = |count: usize| -> Vec<Value> {
            (0..2 * count - 1)
                .map(|n| if n % 2 == 0 { node(n) } else { edge.clone() })
                .collect()
        };
        let series = |count: usize| -> Vec<String> { (0..count).map(|n| n.to_string()).collect() };
        let wide = |count: usize| json!([{"label": "a", "values": vec![1; count]}, {"label": "b", "values": vec![2; count]}]);
        assert!(drawn(&with("line", json!({"rows": many(100)}))).is_some());
        assert!(drawn(&with("flow", json!({"items": path(12)}))).is_some());
        assert!(drawn(&with(
            "multiples",
            json!({"series": series(12), "rows": wide(12)})
        ))
        .is_some());
        for (form, own) in [
            ("line", json!({"rows": many(101)})),
            ("line", json!({"rows": many(1)})),
            (
                "line",
                json!({"rows": [row("a", json!(1)), {"label": "b", "value": 1, "low": 2}]}),
            ),
            ("line", json!({"rows": many(3), "target": {}})),
            (
                "line",
                json!({"rows": many(3), "note": {"at": "9", "text": "x"}}),
            ),
            (
                "line",
                json!({"rows": [{"label": "a", "at": "2026-13-01", "value": 1}, {"label": "b", "at": "2026-12-02", "value": 1}]}),
            ),
            (
                "line",
                json!({"rows": [{"label": "a", "at": "2026-12-01", "value": 1}, row("b", json!(1))]}),
            ),
            (
                "line",
                json!({"rows": [row("a", Value::Null), row("b", Value::Null)]}),
            ),
            ("bars", json!({"rows": []})),
            ("bars", json!({"rows": many(32)})),
            ("bars", json!({"rows": [row("a", json!(-1))]})),
            ("bars", json!({"rows": many(2), "focal": "none"})),
            ("hbars", json!({"rows": many(21)})),
            ("hbars", json!({"rows": [row("a", json!(-0.5))]})),
            ("paired", json!({"series": ["x"], "rows": wide(1)})),
            ("paired", json!({"series": ["x", "x"], "rows": wide(2)})),
            ("paired", json!({"series": ["x", "y"], "rows": wide(3)})),
            ("multiples", json!({"series": series(13), "rows": wide(13)})),
            ("meter", json!({"value": 8, "max": 7, "label": "x"})),
            ("meter", json!({"value": 0, "max": 0, "label": "x"})),
            ("meter", json!({"value": -1, "max": 7, "label": "x"})),
            ("table", json!({"columns": ["a"], "rows": [["x", "y"]]})),
            (
                "table",
                json!({"columns": ["a", "b"], "rows": [["x", "3h 20m"]], "bars": ["b"]}),
            ),
            (
                "table",
                json!({"columns": ["a", "b"], "rows": [["x", "-3"]], "bars": [1]}),
            ),
            (
                "table",
                json!({"columns": ["a", "b"], "rows": [["x", "$3"], ["y", "4 h"]], "bars": [1]}),
            ),
            ("flow", json!({"items": path(13)})),
            ("flow", json!({"items": path(1)})),
            ("flow", json!({"items": [node(1), node(2)]})),
            (
                "flow",
                json!({"items": path(2), "key": [{"no": 4, "text": "x"}]}),
            ),
        ] {
            let spec = with(form, own);
            assert_eq!(drawn(&spec), None, "{spec}");
        }
        let stats = json!({"claim": "a", "source": "b", "stats": vec![json!({"label": "x", "value": 1}); 5]});
        assert_eq!(drawn(&stats), None);
    }

    #[test]
    fn text_is_escaped() {
        let bad = "<img src=x>\u{1}\u{1b}&\"'";
        let safe = table::escape("<img src=x>&\"'");
        let mut specs = valid();
        for spec in &mut specs {
            spec["claim"] = json!(format!("{bad} *{bad}*"));
            spec["comment"] = json!(bad);
            spec["source"] = json!(bad);
            spec["stats"] = json!([{"label": bad, "value": bad, "delta": bad}]);
            let page = drawn(spec).unwrap();
            assert!(!page.contains("<img") && page.contains(&safe), "{page}");
            assert!(!page.contains(['\u{1}', '\u{1b}']));
        }
        let own = [
            (
                "hbars",
                json!({"unit": bad, "rows": [{"label": bad, "value": 1}]}),
            ),
            ("table", json!({"columns": [bad], "rows": [[bad]]})),
            (
                "meter",
                json!({"value": 1, "max": 2, "label": bad, "unit": bad}),
            ),
            (
                "flow",
                json!({"items": [
                {"type": "node", "name": bad, "note": bad, "no": "<\u{1}"},
                {"type": "edge", "verb": bad},
                {"type": "group", "label": bad, "items": [{"type": "node", "name": bad}]},
            ], "key": [{"no": "<", "text": bad}]}),
            ),
        ];
        for (form, own) in own {
            let page = drawn(&with(form, own)).unwrap();
            assert!(
                !page.contains("<img") && !page.contains(['\u{1}', '\u{1b}']),
                "{page}"
            );
        }
    }

    #[test]
    fn a_claim_has_marks() {
        assert_eq!(marked("a *b c* d"), "a <em>b c</em> d");
        assert_eq!(marked("**b**"), "<em>b</em>");
        assert_eq!(marked("3 * 4 * 5"), "3 * 4 * 5");
        assert_eq!(marked("a *b"), "a *b");
        assert_eq!(marked("*<*"), "<em>&lt;</em>");
    }

    #[test]
    fn numbers_print_for_a_reader() {
        let print = |unit: &str, values: &[f64], v: f64| {
            let fields = json!({ "unit": unit });
            Numbers::new(fields.as_object().unwrap(), values)
                .unwrap()
                .full(v)
        };
        assert_eq!(print("messages", &[1204.0], 1204.0), "1,204 messages");
        assert_eq!(print("$", &[0.072], 0.072), "$0.072");
        assert_eq!(print("$", &[1.5, 2.0], 2.0), "$2.00");
        assert_eq!(print("%", &[12.5], -12.5), "\u{2212}12.5%");
        assert_eq!(print("k", &[216.0], 216.0), "216k");
        assert_eq!(print("tokens", &[4.52e6], 4.52e6), "4.52M tokens");
        assert_eq!(print("$", &[41.2, 0.0003], 0.0003), "$0.0003");
        // No value above zero prints as zero, or with a wrong digit.
        let plain = |values: &[f64], v: f64| {
            let numbers = Numbers::new(&Fields::new(), values).unwrap();
            numbers.text(v)
        };
        for (v, text) in [
            (1e-11, "1e-11"),
            (2.5e-10, "2.5e-10"),
            (1.234e-8, "1.23e-8"),
            (-1.2e-12, "\u{2212}1.2e-12"),
            (1e-320, "1e-320"),
            (0.000000025, "0.000000025"),
            (0.0, "0"),
        ] {
            assert_eq!(plain(&[v], v), text);
            assert_eq!(plain(&[v, 500.0], v), text);
        }
        assert_eq!(plain(&[0.0, 1e-11], 0.0), "0");
        assert_eq!(power(9.999e-12, 2), "1e-11");
    }

    fn ticks(min: f64, max: f64, zero: bool) -> Option<Vec<String>> {
        let numbers = Numbers::new(&Fields::new(), &[max]).unwrap();
        let ticks = Scale::new(min, max, zero, false)?.ticks(&numbers)?;
        Some(ticks.into_iter().map(|(_, name)| name).collect())
    }

    #[test]
    fn each_line_of_a_scale_has_its_own_name() {
        assert_eq!(
            ticks(0.0, 2e-11, true).unwrap(),
            ["0", "5e-12", "1e-11", "1.5e-11", "2e-11"]
        );
        for (min, max) in [
            (1e-11, 3e-11),
            (2.5e-10, 9e-10),
            (0.000001, 0.0000010003),
            (1.0, 1.00001),
            (-2e-12, 3e-12),
            (12345.0, 12345.5),
        ] {
            let names = ticks(min, max, false).unwrap();
            for (n, name) in names.iter().enumerate() {
                assert!(!names[..n].contains(name), "{names:?}");
            }
        }
        // A float, or a name of ten digits, cannot tell these lines apart.
        assert_eq!(ticks(1.0, 1.0 + 1e-15, false), None);
        assert_eq!(ticks(1e15, 1e15 + 1.0, false), None);
        assert_eq!(ticks(0.0, 1e-320, true), None);
    }

    // The renderer runs in the process of the server, so no number stops it.
    #[test]
    fn tiny_numbers_and_ranges_never_panic() {
        let least = f64::MIN_POSITIVE;
        for (low, high, scale) in [
            (0.0, 1e-320, false),
            (1e-320, 2e-320, false),
            (0.0, least / 1e10, false),
            (least / 1e10, least, true),
            (0.0, f64::from_bits(1), false),
            (1e-320, 1.0, true),
            (1e-300, 3e-300, true),
            (0.0, 1e-11, true),
            (0.0, 1e15, true),
        ] {
            assert_eq!(drawn_forms(low, high), [scale; 4], "{low:e} {high:e}");
        }
        // From zero, two values that are nearly equal are two equal bars.
        for (low, high) in [(1e15 - 1.0, 1e15), (1.0, 1.0 + 1e-15), (7.0, 7.0)] {
            let line = low == high;
            let want = [line, true, true, true];
            assert_eq!(drawn_forms(low, high), want, "{low:e} {high:e}");
        }
    }

    // drawn_forms tells which of the forms with a scale draw two values. A bar of
    // hbars has no scale, so it always draws.
    fn drawn_forms(low: f64, high: f64) -> [bool; 4] {
        let one = json!([{"label": "a", "value": low}, {"label": "b", "value": high}]);
        let two =
            json!([{"label": "a", "values": [low, high]}, {"label": "b", "values": [high, null]}]);
        assert!(drawn(&with("hbars", json!({"rows": one}))).is_some());
        let two = json!({"series": ["x", "y"], "rows": two});
        let one = json!({"rows": one});
        [
            ("line", &one),
            ("bars", &one),
            ("paired", &two),
            ("multiples", &two),
        ]
        .map(|(form, own)| drawn(&with(form, own.clone())).is_some())
    }

    #[test]
    fn a_name_that_stands_twice_is_no_reference() {
        let rows = json!([{"label": "a", "value": 1}, {"label": "a", "value": 2}, {"label": "b", "value": 3}]);
        let pairs = json!([{"label": "a", "values": [1, 2]}, {"label": "a", "values": [2, 3]}, {"label": "b", "values": [2, 3]}]);
        let table = json!({"columns": ["x", "n", "n"], "rows": [["a", "1", "2"], ["a", "3", "4"], ["b", "5", "6"]]});
        let note = |at: &str| json!({"at": at, "text": "here"});
        for (form, own, field, twice, once) in [
            (
                "bars",
                json!({"rows": rows}),
                "focal",
                json!("a"),
                json!("b"),
            ),
            (
                "hbars",
                json!({"rows": rows}),
                "focal",
                json!("a"),
                json!("b"),
            ),
            ("line", json!({"rows": rows}), "note", note("a"), note("b")),
            (
                "paired",
                json!({"series": ["x", "y"], "rows": pairs}),
                "focal_at",
                json!("a"),
                json!("b"),
            ),
            ("table", table.clone(), "bars", json!(["n"]), json!([1, 2])),
            ("table", table.clone(), "focal_row", json!("a"), json!("b")),
            ("table", table, "focal_row", json!(3), json!(0)),
        ] {
            let mut spec = with(form, own);
            assert!(drawn(&spec).is_some(), "{spec}");
            spec[field] = twice;
            assert_eq!(drawn(&spec), None, "{spec}");
            spec[field] = once;
            assert!(drawn(&spec).is_some(), "{spec}");
        }
    }

    #[test]
    fn a_table_of_groups_keeps_each_bar() {
        let words = "Many words that need the whole width of a phone to read well";
        let columns = json!(["Cost", words, words, words, "Runs"]);
        let rows = json!([
            ["$1,234.50", words, words, words, "7"],
            ["$41.20", words, words, words, "9"]
        ]);
        let bars = |bars: Value| {
            let own = json!({"columns": columns, "rows": rows, "bars": bars});
            let page = drawn(&with("table", own)).unwrap();
            assert!(page.contains("<div class=\"group\">"), "{page}");
            page.matches("<div class=\"bar").count()
        };
        assert_eq!(bars(json!([])), 0);
        assert_eq!(bars(json!([0])), 2);
        assert_eq!(bars(json!(["Cost", "Runs"])), 4);
    }

    #[test]
    fn long_names_of_a_line_stand_in_a_key() {
        let wide = |letter: &str| letter.repeat(SHORT);
        let rows = json!([{"label": "a", "values": [1, 2]}, {"label": "b", "values": [2, 1]}]);
        let mut spec = with(
            "line",
            json!({"series": [wide("W"), wide("M")], "rows": rows}),
        );
        for label in [json!(null), json!("goal"), json!(wide("W"))] {
            spec["target"] = json!({"value": 1.5, "label": label});
            let drawing = line(spec.as_object().unwrap()).unwrap();
            has_room(&drawing, &spec);
            let text: String = drawing
                .labels
                .iter()
                .map(|each| each.text.as_str())
                .collect();
            assert!(text.contains(&wide("M")), "{text}");
        }
        // Short names stay beside their lines.
        spec["series"] = json!(["x", "y"]);
        spec["target"] = json!({"value": 1.5, "label": "goal"});
        let page = drawn(&spec).unwrap();
        assert!(!page.contains("stroke-dasharray=\"5 2\""), "{page}");
        spec["target"]["label"] = json!(wide("W"));
        let page = drawn(&spec).unwrap();
        assert!(page.contains("stroke-dasharray=\"5 2\""), "{page}");
    }

    #[test]
    fn a_scale_covers_its_values() {
        for (min, max, zero, whole) in [
            (0.0, 412.0, true, true),
            (0.0, 0.0, true, true),
            (0.0, 1.0, true, true),
            (0.0, 0.0031, true, false),
            (-4.5, 3.0, false, false),
            (216.0, 521.0, false, true),
            (7.0, 7.0, false, true),
            (0.0, 1e15, true, true),
        ] {
            let scale = Scale::new(min, max, zero, whole).unwrap();
            let count = (scale.hi - scale.lo) / scale.step;
            assert!(
                scale.lo <= min && scale.hi >= max * (1.0 - 1e-9),
                "{min} {max}"
            );
            assert!((0.9..=7.1).contains(&count), "{min} {max}: {count}");
            assert!(!zero || scale.lo == 0.0);
            assert!(!whole || scale.step.fract() == 0.0);
        }
    }

    #[test]
    fn dates_are_times() {
        const DAY: i128 = 86_400_000_000_000;
        let at = |text: &str| nanos(text).unwrap();
        assert_eq!(at("2027-01-01") - at("2026-12-31"), DAY);
        assert_eq!(at("2028-03-01") - at("2028-02-28"), 2 * DAY);
        assert_eq!(at("2026-03-01") - at("2026-02-28"), DAY);
        assert_eq!(at("2000-02-29") - at("2000-02-28"), DAY);
        assert!(nanos("2024-02-29").is_some());
        assert_eq!(at("2026-12-31T12:00Z") - at("2026-12-31"), DAY / 2);
        assert_eq!(at("2026-12-31T13:00:00+01:00"), at("2026-12-31 12:00"));
        // The fraction of a second stays, down to a nanosecond.
        let second = at("2026-12-31T13:00:00");
        assert_eq!(at("2026-12-31T13:00:00.5") - second, 500_000_000);
        assert_eq!(at("2026-12-31T13:00:00.000001Z") - second, 1_000);
        assert_eq!(
            at("2026-12-31T12:00:00.123456789-01:00") - second,
            123_456_789
        );
        for text in [
            "",
            "31 Dec",
            "2026-12-32",
            "2026-02-30",
            "2026-04-31",
            "2025-02-29",
            "2100-02-29",
            "2026-12-31T25:00",
            "2026-12-31Tx",
            "2026-1\u{e9}-31",
            "2026-12-31T12:00+1",
            "2026-12-31T12:00\u{e9}",
            "2026-12-31T12:00:00.",
            "2026-12-31T12:00:00.Z",
            "2026-12-31T12:00:00.1234567891Z",
        ] {
            assert_eq!(nanos(text), None, "{text}");
        }
        // Two times in one second are two points, in the order of time.
        let row = |at: &str, value: i32| json!({"label": at, "at": at, "value": value});
        let rows = [
            row("2026-12-31T12:00:00.000002Z", 2),
            row("2026-12-31T12:00:00.000001Z", 1),
        ];
        assert!(drawn(&with("line", json!({"rows": rows}))).is_some());
        let rows = [
            row("2026-12-31T12:00:00.5Z", 2),
            row("2026-12-31T12:00:00.50Z", 1),
        ];
        assert_eq!(drawn(&with("line", json!({"rows": rows}))), None);
    }

    #[test]
    fn cells_with_numbers() {
        assert_eq!(cell("1,204"), Some(Cell::Number(1204.0, ("", ""))));
        assert_eq!(cell("$1.20"), Some(Cell::Number(1.2, ("$", ""))));
        assert_eq!(cell("4.5k"), Some(Cell::Number(4500.0, ("", ""))));
        assert_eq!(cell("12 ms"), Some(Cell::Number(12.0, ("", "ms"))));
        assert_eq!(cell("none"), Some(Cell::Words));
        assert_eq!(cell("3h 20m"), None);
        assert_eq!(cell("2026-12-31"), None);
        assert_eq!(cell("gpt-4"), None);
        assert_eq!(cell("1,234.50"), Some(Cell::Number(1234.5, ("", ""))));
        assert_eq!(cell("$41.20"), Some(Cell::Number(41.2, ("$", ""))));
        assert_eq!(cell("92%"), Some(Cell::Number(92.0, ("", "%"))));
        assert_eq!(
            cell("-$1,234,567"),
            Some(Cell::Number(-1234567.0, ("$", "")))
        );
        assert_eq!(cell("1234.5"), Some(Cell::Number(1234.5, ("", ""))));
        for text in [
            "1,5", "1,23", "1,2,3", "1,234,56", "1234,567", "0,123", "1,,234", "1,234,", "1.",
            "1.234,50", "1.2.3", "1,5 %", "12 345",
        ] {
            assert_eq!(cell(text), None, "{text}");
            let own =
                json!({"columns": ["a", "b"], "rows": [["x", "1"], ["y", text]], "bars": [1]});
            assert_eq!(drawn(&with("table", own)), None, "{text}");
        }
    }

    #[test]
    fn a_wrap_cuts_nothing_off() {
        let text = "#weekend-walks-and-hill-conditions and \u{1f600}\u{1f600}\u{1f600} averyveryverylongword";
        let lines = wrap(text, 60.0, SIZE, false);
        assert!(
            lines.iter().all(|line| width(line, SIZE, false) <= 60.0),
            "{lines:?}"
        );
        assert_eq!(lines.concat().replace(' ', ""), text.replace(' ', ""));
        // A character that is wider than the line still gets a line.
        assert_eq!(wrap("ab", 1.0, SIZE, false), ["a", "b"]);
    }

    // Random is a small generator with a fixed start, so a fault repeats.
    struct Random(u64);

    impl Random {
        fn below(&mut self, end: usize) -> usize {
            self.0 = self
                .0
                .wrapping_mul(6364136223846793005)
                .wrapping_add(1442695040888963407);
            (self.0 >> 33) as usize % end
        }

        fn pick<'a>(&mut self, from: &[&'a str]) -> &'a str {
            from[self.below(from.len())]
        }

        fn value(&mut self, size: f64, gaps: bool) -> Value {
            match self.below(10) {
                0 if gaps => Value::Null,
                1 => json!(0),
                2 => json!(size),
                _ => json!((size * self.below(1000) as f64).round() / 1000.0),
            }
        }

        fn spec(&mut self, form: &str) -> Value {
            const NAMES: [&str; 6] = [
                "MANY WIDE CAPITAL LETTERS IN IT",
                "Mon",
                "a longer name",
                "#home-lab-and-self-hosting",
                "W",
                "The time before the change",
            ];
            // Names that have no room beside a line, also one with no space.
            const LONG: [&str; 4] = [
                "WWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWW",
                "MANY WIDE LETTERS MMMMMMMMMMMMMMMMMMM",
                "a-long-name/with.marks_and:no-spaces",
                "Mon",
            ];
            let size = [0.004, 1.0, 40.0, 5000.0, 9e6][self.below(5)];
            let unit = self.pick(&["$", "%", "messages", "h", "\u{b0}C"]);
            let count = if form == "multiples" {
                2 + self.below(11)
            } else {
                1 + self.below(2)
            };
            let count = if form == "paired" { 2 } else { count };
            let most = match form {
                "line" => 99,
                "bars" => 30,
                "hbars" => 19,
                "paired" => 13,
                _ => 59,
            };
            let name = self.pick(&NAMES);
            let label = |n: usize| format!("{name} {n}");
            let one = matches!(form, "bars" | "hbars");
            let rows = 2 + self.below(most);
            let rows: Vec<Value> = (0..rows)
                .map(|n| {
                    // The first row has all values, so no series is empty.
                    let gaps = n > 0;
                    if one {
                        json!({"label": label(n), "value": self.value(size, gaps)})
                    } else {
                        let values: Vec<Value> =
                            (0..count).map(|_| self.value(size, gaps)).collect();
                        json!({"label": label(n), "values": values})
                    }
                })
                .collect();
            let mut spec = with(form, json!({"unit": unit, "rows": rows}));
            if one {
                spec["focal"] = json!(label(0));
            } else {
                let long = form == "line" && self.below(2) == 0;
                let name = self.pick(if long { &LONG[..] } else { &NAMES[..] });
                let series: Vec<String> = (0..count).map(|n| format!("{name} {n}")).collect();
                spec["focal"] = json!(series[self.below(count)]);
                spec["series"] = json!(series);
            }
            if form == "paired" && self.below(2) == 0 {
                spec["focal_at"] = json!(label(1));
            }
            if form == "line" && self.below(2) == 0 {
                let focal = (0..count)
                    .find(|k| spec["series"][*k] == spec["focal"])
                    .unwrap();
                let rows = spec["rows"].as_array().unwrap();
                let mut at = self.below(rows.len());
                while rows[at]["values"][focal].is_null() {
                    at -= 1;
                }
                spec["note"] = json!({"at": label(at), "text": self.pick(&NAMES)});
                spec["target"] = json!({"value": size * self.below(5) as f64 / 4.0});
                match self.below(3) {
                    0 => spec["target"]["label"] = json!(self.pick(&LONG)),
                    1 => spec["target"]["label"] = json!(self.pick(&NAMES)),
                    _ => {}
                }
            }
            spec
        }
    }

    // has_room fails when a text meets another text or leaves the drawing.
    fn has_room(drawing: &Drawing, spec: &Value) {
        for (n, one) in drawing.labels.iter().enumerate() {
            // A tick has no descender, so its box can meet the next one.
            let rect = Rect {
                y1: one.rect().y1 - 1.0,
                ..one.rect()
            };
            let inside = rect.x0 >= -1.0
                && rect.x1 <= WIDTH + 1.0
                && rect.y0 >= -1.0
                && rect.y1 <= drawing.height + 1.0;
            assert!(inside, "{one:?} leaves {} in {spec}", drawing.height);
            for two in &drawing.labels[..n] {
                let other = Rect {
                    y1: two.rect().y1 - 1.0,
                    ..two.rect()
                };
                assert!(!rect.touches(&other, 0.0), "{one:?} on {two:?} in {spec}");
            }
        }
    }

    // A fault in the code would stop the server, so many figures are drawn.
    #[test]
    fn labels_have_room() {
        type Form = fn(&Fields) -> Option<Drawing>;
        let forms: [(&str, Form); 5] = [
            ("line", line),
            ("bars", bars),
            ("hbars", hbars),
            ("paired", paired),
            ("multiples", multiples),
        ];
        let mut random = Random(7);
        for (form, draw) in forms {
            for _ in 0..400 {
                let spec = random.spec(form);
                let drawing = draw(spec.as_object().unwrap());
                let drawing = drawing.unwrap_or_else(|| panic!("refused: {spec}"));
                has_room(&drawing, &spec);
                // The label of a target is there, in the plot or in the key.
                if let Some(label) = spec["target"]["label"].as_str() {
                    let text: Vec<&str> = drawing
                        .labels
                        .iter()
                        .map(|each| each.text.as_str())
                        .collect();
                    let text = text.concat().replace(' ', "");
                    assert!(text.contains(&label.replace(' ', "")), "{label} in {spec}");
                }
            }
        }
    }

    #[test]
    fn default_target_label_keeps_fractional_precision() {
        let spec = json!({
            "claim": "Availability stayed near *99%*",
            "form": "line",
            "unit": "%",
            "target": {"value": 99.9},
            "rows": [
                {"label": "Mon", "value": 100},
                {"label": "Tue", "value": 98},
                {"label": "Wed", "value": 97}
            ],
            "source": "uptime"
        });
        let out = page(spec.to_string().as_bytes()).unwrap();
        assert!(out.contains("target 99.9%"), "{out}");
        assert!(!out.contains("target 100%"), "{out}");

        let plain = json!({
            "claim": "Rounds stayed near *2*",
            "form": "line",
            "target": {"value": 2.5},
            "rows": [
                {"label": "W1", "value": 1},
                {"label": "W2", "value": 2},
                {"label": "W3", "value": 3}
            ],
            "source": "review"
        });
        let out = page(plain.to_string().as_bytes()).unwrap();
        assert!(out.contains("target 2.5"), "{out}");
    }

    #[test]
    fn unit_k_folds_large_scales_without_double_suffix() {
        let spec = json!({
            "claim": "Tokens reached *12,000k*",
            "form": "line",
            "unit": "k",
            "rows": [
                {"label": "Mon", "value": 5000},
                {"label": "Tue", "value": 12000},
                {"label": "Wed", "value": 15000}
            ],
            "source": "usage"
        });
        let out = page(spec.to_string().as_bytes()).unwrap();
        assert!(!out.contains("kk"), "{out}");
        assert!(out.contains(">16M<"), "{out}");
        assert!(out.contains(">10M<"), "{out}");

        let huge = json!({
            "claim": "Tokens reached *1.20B*",
            "form": "line",
            "unit": "k",
            "rows": [
                {"label": "Mon", "value": 800_000},
                {"label": "Tue", "value": 1_200_000}
            ],
            "source": "usage"
        });
        let out = page(huge.to_string().as_bytes()).unwrap();
        assert!(!out.contains("Mk"), "{out}");
        assert!(!out.contains("Bk"), "{out}");
        assert!(out.contains("1.20B"), "{out}");
    }
}
