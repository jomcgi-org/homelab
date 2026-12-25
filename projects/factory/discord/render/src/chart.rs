// The layout of a Vega-Lite chart. A chart of one view or of layers fits
// LAYOUT_WIDTH, with its axes, legend and padding. A chart of more than one
// view (facet, concat, repeat) keeps the sizes that it asks for.

use crate::{table, theme, LAYOUT_WIDTH};
use serde_json::{json, Map, Value};
use std::borrow::Cow;
use std::cell::Cell;
use std::collections::HashSet;

// The height of a plot that asks for none: about 3 by 2 beside a y axis.
const HEIGHT: f64 = 190.0;
// The height that Vega-Lite gives each name on a y axis by itself.
const STEP: f64 = 20.0;

// The encodings that can have a legend.
const LEGENDS: [&str; 10] = [
    "color",
    "fill",
    "stroke",
    "shape",
    "size",
    "opacity",
    "fillOpacity",
    "strokeOpacity",
    "strokeDash",
    "strokeWidth",
];
// The settings that would make the sizes below untrue.
const LEGEND_SIZES: [&str; 11] = [
    "columns",
    "direction",
    "gradientLength",
    "labelFontSize",
    "labelLimit",
    "legendX",
    "legendY",
    "offset",
    "symbolSize",
    "titleFontSize",
    "titleLimit",
];
const AXIS_SIZES: [&str; 3] = ["labelFontSize", "titleFontSize", "titleLimit"];

// The symbol before a name with its space, and the space between two columns.
const SYMBOL: f64 = 20.0;
const COLUMN_GAP: f64 = 10.0;
// The narrowest plot, by estimate, that a legend may leave beside it.
const PLOT: f64 = 120.0;
// The labels of a y axis. Vega cuts a name at LONGEST_NAME.
const LONGEST_NAME: f64 = 180.0;
const NUMBER: f64 = 30.0;
const UNKNOWN_NUMBER: f64 = 64.0;
// Beside the labels: the ticks with their space, the space before a title,
// and each line of a title.
const TICKS: f64 = 16.0;
const TITLE_GAP: f64 = 8.0;
const TITLE_LINE: f64 = 16.0;
// The most lines of a y title, and the most px that it takes in the height.
const Y_TITLE_LINES: usize = 3;
const Y_TITLE: f64 = 1000.0;
// The space that Vega-Lite needs between two names on an x axis.
const NAME_GAP: f64 = 8.0;
// The bounds of the work before the drawing: the steps of a fit, and the
// characters of a title. A step is a visit of a view or a row, a lookup in one
// view, or 64 bytes of a name or a title.
const STEPS: usize = 100_000;
const TEXT_STEP: usize = 64;
const LONGEST_TITLE: usize = 500;
// A chart with more views than this gets no layout: each view repeats the work
// for titles, names and config.
const MOST_VIEWS: usize = 50;

// The settings that give a channel something to show.
const SHOWN: [&str; 3] = ["field", "datum", "aggregate"];

fn one_view(chart: &Value) -> bool {
    let many = ["facet", "concat", "hconcat", "vconcat", "repeat", "spec"];
    let split = ["facet", "row", "column"];
    !many.iter().any(|key| chart.get(key).is_some())
        && !split
            .iter()
            .any(|key| chart["encoding"].get(key).is_some())
}

// count_views counts a view and those in it, and stops after MOST_VIEWS.
fn count_views(view: &Value, count: &mut usize) {
    *count += 1;
    let lists = ["layer", "concat", "hconcat", "vconcat"].into_iter();
    let lists = lists.filter_map(|key| view.get(key)?.as_array()).flatten();
    for inner in lists.chain(view.get("spec")) {
        if *count > MOST_VIEWS {
            return;
        }
        count_views(inner, count);
    }
}

// The one budget of a fit. After its end the fit reads nothing more, and what
// it did not read is not known.
struct Work {
    left: Cell<usize>,
    // The number of views, which is the price of one more change to them all.
    views: Cell<usize>,
}

impl Work {
    fn new() -> Self {
        Work {
            left: Cell::new(STEPS),
            views: Cell::new(0),
        }
    }

    // take pays for steps before they are done. It returns None at the end of
    // the budget.
    fn take(&self, steps: usize) -> Option<()> {
        let left = self.left.get().checked_sub(steps);
        self.left.set(left.unwrap_or(0));
        left.map(|_| ())
    }

    fn spent(&self) -> bool {
        self.left.get() == 0
    }
}

// done counts the steps that a fit really makes, for the test of the budget.
fn done(_steps: usize) {
    #[cfg(test)]
    tests::DONE.with(|done| done.set(done.get() + _steps));
}

// copied counts the bytes of a title that is made or copied, for the same test.
fn copied(title: String) -> String {
    #[cfg(test)]
    tests::TEXT.with(|text| text.set(text.get() + title.len()));
    title
}

// A view that draws a mark: the chart, or a layer with no layers in it.
struct Leaf<'a> {
    work: &'a Work,
    data: &'a Value,
    // Its own encoding, then those of the views around it.
    encodings: Vec<&'a Value>,
    // The same for the lists of transforms.
    transforms: Vec<&'a Value>,
}

impl<'a> Leaf<'a> {
    // get reads a setting of a channel. The nearest view that has it wins. As in
    // Vega-Lite, a channel that names no field takes nothing from the views
    // around it.
    fn get(&self, channel: &str, key: &str) -> Option<&'a Value> {
        for view in &self.encodings {
            self.work.take(1)?;
            done(1);
            let Some(shown) = view.get(channel) else {
                continue;
            };
            if shown.get(key).is_some() {
                return shown.get(key);
            }
            if !SHOWN.iter().any(|key| shown.get(key).is_some()) {
                return None;
            }
        }
        None
    }

    // has tells whether a setting has a value other than null and false.
    fn has(&self, channel: &str, key: &str) -> bool {
        !matches!(
            self.get(channel, key),
            None | Some(Value::Null | Value::Bool(false))
        )
    }

    fn text(&self, channel: &str, key: &str) -> Option<&'a str> {
        self.get(channel, key)?.as_str()
    }

    fn shows(&self, channel: &str) -> bool {
        SHOWN.iter().any(|key| self.has(channel, key))
    }

    // derived tells whether the values of a channel are not those of the data.
    fn derived(&self, channel: &str) -> bool {
        ["aggregate", "bin", "timeUnit"]
            .iter()
            .any(|key| self.has(channel, key))
    }

    // kind returns the type of a channel. As in Vega-Lite, its first letter is
    // enough, in either case.
    fn kind(&self, channel: &str) -> Option<&'static str> {
        let own = self.text(channel, "type")?;
        ["nominal", "ordinal", "quantitative", "temporal"]
            .into_iter()
            .find(|kind| own.eq_ignore_ascii_case(kind) || own.eq_ignore_ascii_case(&kind[..1]))
    }

    fn dated(&self, channel: &str) -> bool {
        self.has(channel, "timeUnit") || self.kind(channel) == Some("temporal")
    }

    // discrete tells whether a channel shows names, not a scale of numbers.
    fn discrete(&self, channel: &str) -> bool {
        match self.kind(channel) {
            Some(kind) => matches!(kind, "nominal" | "ordinal") && self.shows(channel),
            None if self.derived(channel) => false,
            None => {
                self.has(channel, "field")
                    || self.get(channel, "datum").is_some_and(Value::is_string)
            }
        }
    }

    // value reads a field of a row. A long field name costs more steps.
    fn value(&self, row: &'a Value, field: &str) -> Option<&'a Value> {
        self.work.take(1 + field.len() / TEXT_STEP)?;
        done(1 + field.len() / TEXT_STEP);
        row.get(field)
    }

    // made tells whether a transform can write a field, so that its values are
    // not those of the rows.
    fn made(&self, field: &str) -> bool {
        let lists = self.transforms.iter();
        lists.filter_map(|list| list.as_array()).any(|list| {
            self.work.take(list.len()).is_none()
                || list.iter().any(|one| writes(one, field, self.work).unwrap_or(true))
        })
    }

    // title returns the title of an axis or a legend, and whether the chart
    // gives it. Without one, Vega-Lite makes it from the field.
    fn title(&self, channel: &str, guide: &str) -> Option<(bool, String)> {
        if !self.shows(channel) || self.get(channel, guide).is_some_and(Value::is_null) {
            return None;
        }
        // A title has a field, a unit, and two copies of both.
        self.work.take(4 * LONGEST_TITLE / TEXT_STEP)?;
        let Some(title) = self.get(channel, "title") else {
            let title = self.field_title(channel)?;
            let end = self.field_title(&format!("{channel}2"));
            return Some((
                false,
                match end {
                    Some(end) if end != title => copied(format!("{title}, {end}")),
                    _ => title,
                },
            ));
        };
        match title {
            Value::String(line) => Some((true, start(line))),
            Value::Array(lines) => {
                let lines = lines.iter().take(LONGEST_TITLE).filter_map(Value::as_str);
                let text = lines.flat_map(|line| std::iter::once('\n').chain(line.chars()));
                Some((true, copied(text.skip(1).take(LONGEST_TITLE + 1).collect())))
            }
            _ => None,
        }
    }

    fn field_title(&self, channel: &str) -> Option<String> {
        let aggregate = self.text(channel, "aggregate").map(start);
        let aggregate = aggregate.as_deref();
        if aggregate == Some("count") {
            return Some("Count of Records".into());
        }
        let field = start(self.text(channel, "field")?);
        Some(copied(if self.has(channel, "bin") {
            format!("{field} (binned)")
        } else if let Some(unit) = self.get(channel, "timeUnit").and_then(unit_title) {
            format!("{field} ({unit})")
        } else if let Some((first, rest)) = aggregate.and_then(|name| name.split_at_checked(1)) {
            format!("{}{rest} of {field}", first.to_uppercase())
        } else {
            field
        }))
    }
}

// start cuts a text for a title that is longer than lines keeps, so that a long
// one is not copied for each layer. Each line break in it becomes a newline.
fn start(title: &str) -> String {
    let title: String = title.chars().take(LONGEST_TITLE + 1).collect();
    copied(newlines(&title))
}

fn newlines(text: &str) -> String {
    let text = text.replace("\r\n", "\n");
    text.replace(['\r', '\u{2028}', '\u{2029}'], "\n")
}

// unit_title writes a time unit as Vega-Lite does: year-month for yearmonth.
fn unit_title(unit: &Value) -> Option<String> {
    let unit = start(unit.get("unit").unwrap_or(unit).as_str()?);
    let mut left = unit.strip_prefix("utc").unwrap_or(&unit);
    let mut parts = Vec::new();
    while let Some(part) = [
        "year", "quarter", "month", "week", "dayofyear", "day", "date", "hours", "minutes",
        "seconds", "milliseconds",
    ]
    .into_iter()
    .find(|part| left.starts_with(part))
    {
        parts.push(part);
        left = &left[part.len()..];
    }
    (!parts.is_empty()).then(|| copied(parts.join("-")))
}

// writes tells whether a transform can write a field. It returns None at the
// end of the budget.
fn writes(transform: &Value, field: &str, work: &Work) -> Option<bool> {
    let has = |key: &str| transform.get(key).is_some();
    let known = [
        "calculate", "aggregate", "joinaggregate", "window", "bin", "timeUnit", "stack", "impute",
        "lookup", "flatten", "regression", "loess", "fold", "density", "quantile",
    ];
    // Some of these have an extent too, so the transforms that write nothing come
    // after them.
    if !known.into_iter().any(has) {
        return Some(!["filter", "sample", "extent"].into_iter().any(has));
    }
    // The names that these write when the chart gives none.
    let own = match field {
        "key" => has("fold"),
        "value" => has("fold") || has("density") || has("quantile"),
        "density" | "prob" => has("density") || has("quantile"),
        _ => false,
    };
    if own && !has("as") {
        return Some(true);
    }
    // One name, or a list of names or of objects that give a name with as.
    let named = |names: &Value| {
        let names = match names {
            Value::Array(names) => &names[..],
            name => std::slice::from_ref(name),
        };
        work.take(names.len() * (1 + field.len() / TEXT_STEP))?;
        done(names.len());
        let same = |name: &Value| name == field || name.get("as").is_some_and(|name| name == field);
        Some(names.iter().any(same))
    };
    // These settings name a field that the transform writes.
    for key in [
        "as", "aggregate", "joinaggregate", "window", "flatten", "impute", "key", "regression",
        "loess", "on",
    ] {
        if named(&transform[key])? {
            return Some(true);
        }
    }
    named(&transform["from"]["fields"])
}

// break_titles makes a line of each line of a title. Vega-Lite writes a title
// into an expression, and an expression cannot hold a line break. This reads
// the chart once, without its data.
fn break_titles(value: &mut Value) {
    let split = |title: &mut Value| {
        let lines = match &*title {
            Value::Array(lines) => &lines[..],
            line => std::slice::from_ref(line),
        };
        let lines: Vec<&str> = lines.iter().filter_map(Value::as_str).collect();
        let lines = newlines(&lines.join("\n"));
        if lines.contains('\n') {
            *title = json!(lines.split('\n').collect::<Vec<_>>());
        }
    };
    if let Value::Array(items) = value {
        items.iter_mut().for_each(break_titles);
    }
    for (key, item) in value.as_object_mut().into_iter().flatten() {
        match (key.as_str(), &*item) {
            ("data" | "datasets" | "values", _) => {}
            ("title", Value::String(_) | Value::Array(_)) => split(item),
            ("title", Value::Object(_)) => {
                for key in ["text", "subtitle"] {
                    item.get_mut(key).map(split);
                }
            }
            _ => break_titles(item),
        }
    }
}

// part returns a setting to write. It makes an object of anything else first.
fn part<'a>(value: &'a mut Value, key: &str) -> &'a mut Value {
    if !value.is_object() {
        *value = json!({});
    }
    &mut value[key]
}

// leaves returns the views that draw a mark: only some of them at the end of the
// budget.
fn leaves<'a>(chart: &'a Value, work: &'a Work) -> Vec<Leaf<'a>> {
    fn walk<'a>(view: &'a Value, around: &Leaf<'a>, found: &mut Vec<Leaf<'a>>) -> Option<()> {
        let price = 1 + around.encodings.len();
        around.work.take(price)?;
        done(price);
        let with = |key: &str, around: &[&'a Value]| [&[&view[key]][..], around].concat();
        let leaf = Leaf {
            work: around.work,
            data: view.get("data").unwrap_or(around.data),
            encodings: with("encoding", &around.encodings),
            transforms: with("transform", &around.transforms),
        };
        match view["layer"].as_array() {
            Some(layers) => layers.iter().try_for_each(|layer| walk(layer, &leaf, found))?,
            None => found.push(leaf),
        }
        Some(())
    }
    let nothing = Leaf {
        work,
        data: &Value::Null,
        encodings: Vec::new(),
        transforms: Vec::new(),
    };
    let mut found = Vec::new();
    walk(chart, &nothing, &mut found);
    found
}

// each_view changes the chart and each of its layers.
fn each_view(view: &mut Value, change: &mut impl FnMut(&mut Value)) {
    done(1);
    change(view);
    let layers = view.get_mut("layer").and_then(Value::as_array_mut);
    for layer in layers.into_iter().flatten() {
        each_view(layer, change);
    }
}

// configures tells whether a block of config changes the axes of a channel.
fn configures(key: &str, channel: &str) -> bool {
    done(1);
    let others = match channel {
        "x" => ["axisY", "axisLeft", "axisRight"],
        _ => ["axisX", "axisTop", "axisBottom"],
    };
    key.starts_with("axis") && !others.iter().any(|other| key.starts_with(other))
}

fn config(chart: &Value) -> impl Iterator<Item = (&String, &Value)> {
    chart["config"].as_object().into_iter().flatten()
}

// x_axes changes the settings that the chart gives to its x axes, in each view
// and in config.
fn x_axes(chart: &mut Value, work: &Work, change: impl Fn(&mut Map<String, Value>)) {
    if work.take(work.views.get() + config(chart).count()).is_none() {
        return;
    }
    let config = chart.get_mut("config").and_then(Value::as_object_mut);
    for (key, axis) in config.into_iter().flatten() {
        if configures(key, "x") {
            axis.as_object_mut().map(&change);
        }
    }
    each_view(chart, &mut |view| {
        let axis = view.pointer_mut("/encoding/x/axis");
        axis.and_then(Value::as_object_mut).map(&change);
    });
}

// names returns the names that a channel shows in some views: none for numbers
// and dates. It returns None when it cannot read them all: a transform or a time
// unit makes them, a row has none, or the budget ends.
fn names<'a>(
    leaves: &[&Leaf<'a>],
    channel: &str,
    work: &Work,
) -> Option<HashSet<Cow<'a, str>>> {
    // A list or an object is no name.
    let name = |value: &'a Value| match value {
        Value::String(name) => {
            work.take(name.len() / TEXT_STEP)?;
            done(name.len() / TEXT_STEP);
            Some(Cow::from(name))
        }
        Value::Number(_) | Value::Bool(_) => {
            work.take(1)?;
            let name = value.to_string();
            done(1 + name.len() / TEXT_STEP);
            Some(Cow::from(name))
        }
        _ => None,
    };
    let mut found = HashSet::new();
    for leaf in leaves.iter().filter(|leaf| leaf.discrete(channel)) {
        if leaf.derived(channel) {
            return None;
        }
        if let Some(datum) = leaf.get(channel, "datum") {
            found.insert(name(datum)?);
        }
        if let Some(field) = leaf.text(channel, "field") {
            if leaf.made(field) {
                return None;
            }
            for row in leaf.data["values"].as_array()? {
                found.insert(name(leaf.value(row, field)?)?);
            }
        }
    }
    (!work.spent()).then_some(found)
}

fn widest<'a>(names: impl IntoIterator<Item = Cow<'a, str>>) -> f64 {
    let widths = names.into_iter().map(|name| table::text_width(&name));
    widths.fold(0.0, f64::max)
}

// fit sets the layout of a chart, which is a JSON object.
pub fn fit(chart: &mut Value) {
    fit_within(chart, &Work::new());
}

fn fit_within(chart: &mut Value, work: &Work) {
    break_titles(chart);
    let mut views = 0;
    count_views(chart, &mut views);
    if views > MOST_VIEWS {
        house_config(part(chart, "config"));
        return;
    }
    if !one_view(chart) {
        return;
    }
    // The fit always goes over the views two times: for their sizes, and for the
    // places of the legends. It goes once over config.
    work.views.set(views);
    work.take(2 * views + config(chart).count());
    let width = chart["width"].as_f64().unwrap_or(LAYOUT_WIDTH);
    let width = width.min(LAYOUT_WIDTH);
    // The width counts the axes, the legend and the padding. The height is
    // that of the plot alone.
    chart["autosize"] = json!({"type": "fit-x", "contains": "padding"});
    if let Some(chart) = chart.as_object_mut() {
        chart.remove("padding");
    }
    let house = &theme::VEGA_LITE["title"];
    let room = width - 2.0 * theme::VEGA_LITE["padding"].as_f64().unwrap_or(0.0);
    for (path, key) in [
        ("/title", "fontSize"),
        ("/title/text", "fontSize"),
        ("/title/subtitle", "subtitleFontSize"),
    ] {
        let own = chart["title"].get(key).and_then(Value::as_f64);
        wrap(chart, path, room, own.or(house[key].as_f64()));
    }
    // A word that is wider than the image ends with an ellipsis.
    *part(part(part(chart, "config"), "title"), "limit") = json!(room);
    each_view(chart, &mut |view| {
        house_sizes(view);
        // A layer takes the width of the chart.
        view.as_object_mut().map(|view| view.remove("width"));
    });
    chart["width"] = json!(width);
    house_config(part(chart, "config"));

    let y = leaves(chart, work);
    let rows = names(&y.iter().collect::<Vec<_>>(), "y", work).map(|names| names.len() as f64);
    // A height is a number, or an object with a step for each name.
    if !chart["height"].is_number() && !chart["height"].is_object() {
        // Names that HEIGHT has no room for, or that are not known, keep the
        // step of Vega-Lite, so that none hides.
        chart["height"] = match rows {
            Some(rows) if rows * STEP <= HEIGHT => json!(HEIGHT),
            _ => json!({ "step": STEP }),
        };
    }
    let height = match (&chart["height"], rows) {
        (Value::Object(height), Some(rows)) if rows > 0.0 => {
            rows * height.get("step").and_then(Value::as_f64).unwrap_or(STEP)
        }
        (height, _) => height.as_f64().unwrap_or(HEIGHT),
    };
    // On a low plot the image grows with the title.
    let height = height.max(HEIGHT);
    wrap_titles(chart, "y", "axis", height, Y_TITLE_LINES, work);
    *part(part(part(chart, "config"), "axisY"), "titleLimit") = json!(Y_TITLE);
    let own = config_labels(chart, work);
    let (left, right) = y_axes(chart, own.contains(&"y"), work);
    let plot = (room - left - right).max(table::MIN_TEXT);
    let title = wrap_titles(chart, "x", "axis", plot, usize::MAX, work);
    let mut limit = plot;
    if title > plot {
        // A long word can also use the space under a y axis.
        let anchor = if right > left { "start" } else { "end" };
        limit += left.max(right);
        x_axes(chart, work, |axis| {
            for key in ["titleAlign", "titleAnchor", "titleX"] {
                axis.remove(key);
            }
        });
        *part(part(part(chart, "config"), "axisX"), "titleAnchor") = json!(anchor);
    }
    *part(part(part(chart, "config"), "axisX"), "titleLimit") = json!(limit);
    if !own.contains(&"x") {
        stand_names(chart, plot, work);
    }
    fit_legends(chart, [left, plot, right], work);
}

fn name_limit(asked: &Value) -> f64 {
    // Vega reads 0 as no limit.
    let asked = asked.as_f64().filter(|limit| *limit > 0.0);
    asked.unwrap_or(LONGEST_NAME).min(LONGEST_NAME)
}

// house_config does what house_sizes does for the axes in config, and keeps the
// sizes of the house. A style can have the settings of an axis too.
fn house_config(config: &mut Value) {
    let hold = |axis: &mut Value, house: &Value| {
        let Some(axis) = axis.as_object_mut() else {
            return;
        };
        for size in AXIS_SIZES {
            match house.get(size) {
                Some(house) => axis.insert(size.into(), house.clone()),
                None => axis.remove(size),
            };
        }
        if let Some(limit) = axis.get_mut("labelLimit") {
            *limit = json!(name_limit(limit));
        }
    };
    for (key, block) in config.as_object_mut().into_iter().flatten() {
        done(1);
        if key.starts_with("axis") {
            hold(block, &theme::VEGA_LITE[key]);
        } else if key == "style" {
            let styles = block.as_object_mut().into_iter().flatten();
            styles.for_each(|(_, style)| hold(style, &Value::Null));
        }
    }
}

// house_sizes removes the sizes that a view gives its axes and legends, and
// moves their titles to the encoding, so that one place has them.
fn house_sizes(view: &mut Value) {
    let guides = [("x", "axis"), ("y", "axis")]
        .into_iter()
        .chain(LEGENDS.map(|channel| (channel, "legend")));
    for (channel, guide) in guides {
        let Some(shown) = view.pointer_mut(&format!("/encoding/{channel}")) else {
            continue;
        };
        let Some(settings) = shown.get_mut(guide).and_then(Value::as_object_mut) else {
            continue;
        };
        let sizes = match guide {
            "axis" => &AXIS_SIZES[..],
            _ => &LEGEND_SIZES[..],
        };
        for size in sizes {
            settings.remove(*size);
        }
        if channel == "y" {
            if let Some(limit) = settings.get_mut("labelLimit") {
                *limit = json!(name_limit(limit));
            }
        }
        if let Some(title) = settings.remove("title") {
            shown["title"] = title;
        }
    }
}

// shared tells whether the layers have one axis or legend for a channel.
fn shared(chart: &Value, channel: &str) -> bool {
    !["scale", "axis", "legend"]
        .iter()
        .any(|part| chart["resolve"][part][channel] == "independent")
}

// lines breaks a title between its words into lines of at most room px. If that
// makes more than most lines, the room grows, but each line of the title stays
// one.
fn lines(title: &str, room: f64, size: Option<f64>, most: usize) -> Vec<String> {
    let mut limit = room * table::SIZE / size.unwrap_or(table::SIZE);
    let title = match title.char_indices().nth(LONGEST_TITLE) {
        Some((end, _)) => Cow::from(format!("{}\u{2026}", &title[..end])),
        None => Cow::from(title),
    };
    let most = most.max(title.split('\n').count());
    loop {
        let lines = table::wrap_words(&title, limit);
        if lines.len() <= most {
            return lines;
        }
        limit *= 1.1;
    }
}

// wrap_titles breaks the title of an axis or a legend into lines of at most
// room px. Views that share one show each title that they have, with a comma
// between them, and Vega-Lite takes the titles that the chart gives first. So
// each view gets the lines of the whole. It returns the width of the widest. At
// the end of the budget it changes nothing, and the limit of a title holds.
fn wrap_titles(
    chart: &mut Value,
    channel: &str,
    guide: &str,
    room: f64,
    most: usize,
    work: &Work,
) -> f64 {
    let size = theme::VEGA_LITE[guide]["titleFontSize"].as_f64();
    let mut titles: Vec<Option<(bool, String)>> = leaves(chart, work)
        .iter()
        .map(|leaf| leaf.title(channel, guide))
        .collect();
    if work.take(work.views.get()).is_none() || work.spent() {
        return room;
    }
    if shared(chart, channel) {
        let given = titles.iter().flatten().any(|(given, _)| *given);
        let mut seen = HashSet::new();
        let whole: Vec<&str> = titles
            .iter()
            .flatten()
            .filter(|(own, title)| *own == given && seen.insert(title))
            .map(|(_, title)| title.as_str())
            .take(LONGEST_TITLE)
            .collect();
        let whole = start(&copied(whole.join(", ")));
        for title in titles.iter_mut().flatten() {
            title.1 = copied(whole.clone());
        }
    }
    // Views that share a title need its lines once.
    let mut last = (String::new(), Vec::new());
    let wrapped: Vec<Option<Vec<String>>> = titles
        .iter()
        .map(|title| {
            let (_, title) = title.as_ref()?;
            if last.0 != *title {
                last = (copied(title.clone()), lines(title, room, size, most));
            }
            work.take(last.1.len())?;
            done(last.1.len());
            Some(last.1.clone())
        })
        .collect();
    if work.spent() {
        return room;
    }
    let widths = wrapped.iter().flatten().flatten();
    let widest = widths.map(|line| table::text_width(line)).fold(0.0, f64::max);
    if wrapped.iter().flatten().any(|lines| lines.len() > 1) {
        set_titles(chart, channel, &mut wrapped.into_iter());
    }
    widest
}

// set_titles gives each view its title. A view that takes the whole channel from
// a view around it returns the title for that one.
fn set_titles(
    view: &mut Value,
    channel: &str,
    titles: &mut impl Iterator<Item = Option<Vec<String>>>,
) -> Option<Vec<String>> {
    let title = match view.get_mut("layer").and_then(Value::as_array_mut) {
        Some(layers) => layers
            .iter_mut()
            .filter_map(|layer| set_titles(layer, channel, titles))
            .last(),
        None => titles.next().flatten(),
    }?;
    match view.pointer_mut(&format!("/encoding/{channel}")) {
        Some(Value::Object(shown)) => {
            shown.insert("title".into(), title.into());
            None
        }
        _ => Some(title),
    }
}

// y_axes estimates the width of the y axes at the left and at the right of the
// plot. Layers with their own scales have an axis each: the first stands at the
// left, and the others at the right.
fn y_axes(chart: &Value, own_labels: bool, work: &Work) -> (f64, f64) {
    let leaves = leaves(chart, work);
    let shown: Vec<&Leaf> = leaves
        .iter()
        .filter(|leaf| leaf.shows("y") && !leaf.get("y", "axis").is_some_and(Value::is_null))
        .collect();
    let axes: Vec<&[&Leaf]> = if shared(chart, "y") {
        vec![&shown[..]]
    } else {
        shown.chunks(1).collect()
    };
    let (mut left, mut right) = (0.0, 0.0);
    for (n, axis) in axes.into_iter().filter(|axis| !axis.is_empty()).enumerate() {
        if work.spent() {
            break;
        }
        let title = axis.iter().filter_map(|leaf| leaf.title("y", "axis")).next();
        let title = title.map_or(0.0, |(_, title)| {
            TITLE_GAP + TITLE_LINE * title.split('\n').count() as f64
        });
        let setting = |key: &str| {
            let mut axes = axis.iter().filter_map(|leaf| leaf.get("y", "axis")?.get(key));
            axes.next()
        };
        let labels = if own_labels || setting("labelExpr").is_some() {
            LONGEST_NAME
        } else {
            let labels = axis.iter().map(|leaf| labels(leaf, work));
            let least = setting("format").map_or(0.0, |_| UNKNOWN_NUMBER);
            labels.fold(least, f64::max)
        };
        let side = match setting("orient").and_then(Value::as_str) {
            Some("right") => &mut right,
            Some("left") => &mut left,
            _ if n == 0 => &mut left,
            _ => &mut right,
        };
        *side += labels + TICKS + title;
    }
    if work.spent() {
        left = f64::max(left, LONGEST_NAME + TICKS + TITLE_GAP + TITLE_LINE);
    }
    (left, right)
}

// config_labels returns the channels whose axes get their labels from config:
// both at the end of the budget.
fn config_labels(chart: &Value, work: &Work) -> Vec<&'static str> {
    let paid = work.take(2 * config(chart).count()).is_some();
    let makes = |channel: &&str| {
        let mut axes = config(chart).filter(|(key, _)| configures(key, channel));
        !paid || axes.any(|(_, axis)| axis.get("labelExpr").is_some())
    };
    ["x", "y"].into_iter().filter(makes).collect()
}

// labels estimates the width of the labels that a view needs on the y axis.
fn labels(leaf: &Leaf, work: &Work) -> f64 {
    if leaf.discrete("y") {
        let names = names(&[leaf], "y", work);
        return names.map_or(LONGEST_NAME, |names| widest(names).min(LONGEST_NAME));
    }
    let Some(values) = numbers(leaf) else {
        return UNKNOWN_NUMBER;
    };
    let most = values.iter().fold(0.0, |most: f64, value| most.max(value.abs()));
    if most < 1.0 {
        return UNKNOWN_NUMBER;
    }
    // Bars that stand on each other and a sum go up to the sum of all.
    let sum: f64 = values.iter().map(|value| value.abs()).sum();
    let digits = sum.log10().min(20.0) as usize + 1;
    let number = format!("-{}{}", "0".repeat(digits), ",".repeat((digits - 1) / 3));
    table::text_width(&number).clamp(NUMBER, LONGEST_NAME)
}

// numbers returns the values of a view on the y axis, or None as names does.
fn numbers(leaf: &Leaf) -> Option<Vec<f64>> {
    let field = leaf.text("y", "field")?;
    if leaf.made(field) {
        return None;
    }
    let rows = leaf.data["values"].as_array()?;
    rows.iter().map(|row| leaf.value(row, field)?.as_f64()).collect()
}

// stand_names lets the names of an x axis stand upright when the chart asks
// for level names and they do not fit beside each other, or are not known. Dates
// that are not known stay level, because a reader knows what stands between two.
// So do the labels that the chart makes itself.
fn stand_names(chart: &mut Value, plot: f64, work: &Work) {
    let leaves = leaves(chart, work);
    let made = |leaf: &Leaf| {
        let axis = leaf.get("x", "axis");
        axis.is_some_and(|axis| axis.get("labelExpr").is_some())
    };
    if leaves.iter().any(made) {
        return;
    }
    let level = match names(&leaves.iter().collect::<Vec<_>>(), "x", work) {
        Some(names) => names.len() as f64 * (widest(names) + NAME_GAP) <= plot,
        None => leaves.iter().any(|leaf| leaf.dated("x")),
    };
    if !level {
        x_axes(chart, work, |axis| {
            if axis.get("labelAngle").and_then(Value::as_f64) == Some(0.0) {
                axis.remove("labelAngle");
            }
        });
    }
}

// legend_names returns the width of the longest name in the legends, or None
// when the names are not known.
fn legend_names(chart: &Value, work: &Work) -> Option<f64> {
    let leaves = leaves(chart, work);
    let mut most = 0.0;
    for channel in LEGENDS {
        let mut shown = Vec::new();
        for leaf in &leaves {
            let legend = leaf.get(channel, "legend");
            if legend.is_some_and(Value::is_null) {
                continue;
            }
            let conditions = match leaf.get(channel, "condition") {
                Some(Value::Array(conditions)) => &conditions[..],
                Some(condition) => std::slice::from_ref(condition),
                None => &[],
            };
            work.take(conditions.len())?;
            done(conditions.len());
            if legend.is_some_and(|legend| legend.get("labelExpr").is_some())
                || conditions.iter().any(|one| one.get("field").is_some())
            {
                return None;
            }
            shown.push(leaf);
        }
        most = f64::max(most, widest(names(&shown, channel, work)?));
    }
    Some(most)
}

// fit_legends gives the legends a place and a layout inside the image. A legend
// starts under the plot. Names that are too long for that, or that are not
// known, can also use the space under the y axis: the legend then ends at the
// other side of the plot. So does one whose title has a word that is too long.
fn fit_legends(chart: &mut Value, [left, plot, right]: [f64; 3], work: &Work) {
    let wrap = |channel| wrap_titles(chart, channel, "legend", plot, usize::MAX, work);
    let title = LEGENDS.map(wrap).into_iter().fold(0.0, f64::max);
    let entry = legend_names(chart, work).map(|width| SYMBOL + width);
    let from_start = plot + right;
    let (columns, anchor, room) = match entry {
        _ if title > from_start && left > right => (1, "end", left + plot),
        Some(entry) if 2.0 * entry + COLUMN_GAP <= from_start => (2, "start", from_start),
        Some(entry) if entry <= from_start => (1, "start", from_start),
        _ if right > left => (1, "start", from_start),
        _ => (1, "end", left + plot),
    };
    let legend = part(part(chart, "config"), "legend");
    *part(legend, "columns") = json!(columns);
    *part(legend, "labelLimit") = json!(room - SYMBOL);
    *part(legend, "titleLimit") = json!(room);
    for side in ["bottom", "top"] {
        *part(part(part(legend, "layout"), side), "anchor") = json!(anchor);
    }
    // A legend beside the plot, or in it, goes under it when it does not fit.
    let wide = entry.map_or(f64::INFINITY, |entry| entry.max(title));
    each_view(chart, &mut |view| {
        for channel in LEGENDS {
            let legend = view.pointer_mut(&format!("/encoding/{channel}/legend"));
            let Some(legend) = legend.and_then(Value::as_object_mut) else {
                continue;
            };
            let fits = match legend.get("orient").and_then(Value::as_str) {
                Some("top" | "bottom") | None => continue,
                Some("left" | "right") => wide + PLOT <= plot,
                Some("none") => false,
                // A corner of the plot.
                Some(_) => wide <= plot,
            };
            if fits {
                legend.insert("columns".into(), json!(1));
            } else {
                legend.remove("orient");
            }
        }
    });
}

// wrap breaks the title at a path into lines of at most room px.
fn wrap(chart: &mut Value, path: &str, room: f64, size: Option<f64>) {
    let Some(title) = chart.pointer_mut(path) else {
        return;
    };
    let given: Vec<&str> = match &*title {
        Value::String(line) => vec![line.as_str()],
        Value::Array(lines) => lines.iter().filter_map(Value::as_str).collect(),
        _ => return,
    };
    let wrapped = lines(&given.join("\n"), room, size, usize::MAX);
    if wrapped.len() > 1 {
        *title = json!(wrapped);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    thread_local! {
        pub static DONE: Cell<usize> = const { Cell::new(0) };
        pub static TEXT: Cell<usize> = const { Cell::new(0) };
    }

    fn fitted(mut chart: Value) -> Value {
        fit(&mut chart);
        chart
    }

    #[test]
    fn a_chart_of_one_view_fits_the_layout_width() {
        let fit = json!({"type": "fit-x", "contains": "padding"});
        for (asked, width) in [
            (Value::Null, LAYOUT_WIDTH),
            (json!("container"), LAYOUT_WIDTH),
            (json!({"step": 40}), LAYOUT_WIDTH),
            (json!(600), LAYOUT_WIDTH),
            (json!(300), 300.0),
        ] {
            let chart = fitted(json!({"mark": "bar", "width": asked, "autosize": "pad"}));
            assert_eq!(chart["width"], width);
            assert_eq!(chart["autosize"], fit);
            assert_eq!(chart["height"], HEIGHT);
        }
        let layers = json!({"height": 260, "layer": [{"mark": "line", "width": 900}]});
        let layers = fitted(layers);
        assert_eq!(layers["width"], LAYOUT_WIDTH);
        assert_eq!(layers["height"], 260);
        assert_eq!(layers["layer"][0].get("width"), None);
    }

    #[test]
    fn a_chart_of_more_views_keeps_its_sizes() {
        let view = json!({"width": 600, "mark": "bar"});
        for chart in [
            json!({"vconcat": [view, view]}),
            json!({"facet": {"field": "a"}, "spec": view}),
            json!({"width": 600, "mark": "bar", "encoding": {"column": {"field": "a"}}}),
        ] {
            assert_eq!(fitted(chart.clone()), chart);
        }
    }

    #[test]
    fn many_names_keep_a_row_each() {
        let chart = |count: usize| {
            let rows: Vec<Value> = (0..count).map(|n| json!({"name": n})).collect();
            fitted(json!({
                "data": {"values": rows},
                "layer": [{"mark": "bar", "encoding": {"y": {"field": "name", "type": "nominal"}}}]
            }))
        };
        assert_eq!(chart(9)["height"], HEIGHT);
        assert_eq!(chart(10)["height"], json!({"step": STEP}));
    }

    #[test]
    fn long_titles_wrap() {
        let long = "The night build takes twice as long as the day build";
        let chart = fitted(json!({
            "title": {"text": long, "subtitle": "short"},
            "mark": "bar",
            "encoding": {"x": {"field": "n", "axis": {"title": format!("{long} {long}")}}}
        }));
        assert_eq!(chart["title"]["text"].as_array().unwrap().len(), 2);
        assert_eq!(chart["title"]["subtitle"], "short");
        let axis = &chart["encoding"]["x"]["title"];
        assert_eq!(axis.as_array().unwrap().len(), 2);
        let chart = fitted(json!({"title": long, "mark": "bar"}));
        assert_eq!(chart["title"].as_array().unwrap().len(), 2);
    }

    // A line chart of two series, with a legend.
    fn series(names: [&str; 2], legend: Value) -> Value {
        fitted(json!({
            "data": {"values": [{"s": names[0]}, {"s": names[1]}]},
            "mark": "line",
            "encoding": {
                "y": {"field": "n", "type": "quantitative"},
                "color": {"field": "s", "legend": legend}
            }
        }))
    }

    #[test]
    fn a_legend_has_the_columns_that_fit() {
        let long = "The chart step of the renderer for Discord";
        for (name, columns, anchor) in [
            ("Oban", 2, "start"),
            ("Mermaid drawing step", 1, "start"),
            (long, 1, "end"),
        ] {
            let chart = series([name, "Skye"], json!({"columns": 4, "labelLimit": 900}));
            let legend = &chart["config"]["legend"];
            assert_eq!(legend["columns"], columns, "{name}");
            assert_eq!(legend["layout"]["bottom"]["anchor"], anchor, "{name}");
            assert!(legend["labelLimit"].as_f64().unwrap() >= table::text_width(name));
            // The house sizes hold.
            assert_eq!(chart["encoding"]["color"]["legend"], json!({}));
        }
        // A transform makes the names, so the renderer does not know them.
        let chart = fitted(json!({
            "data": {"values": [{"a": 1, "b": 2}]},
            "transform": [{"fold": ["a", "b"]}],
            "layer": [{"mark": "line", "encoding": {"color": {"field": "key"}}}]
        }));
        assert_eq!(chart["config"]["legend"]["columns"], 1);
        assert_eq!(chart["config"]["legend"]["layout"]["bottom"]["anchor"], "end");
    }

    #[test]
    fn a_legend_keeps_its_place_when_it_fits() {
        let long = "Mermaid drawing step";
        for (name, asked, kept) in [
            ("Oban", "right", true),
            ("Oban", "top-left", true),
            ("Oban", "none", false),
            (long, "right", false),
            (long, "top", true),
        ] {
            let chart = series([name, "Skye"], json!({"orient": asked}));
            let orient = chart["encoding"]["color"]["legend"].get("orient");
            assert_eq!(orient.is_some(), kept, "{name} {asked}");
        }
        assert!(series([long, long], Value::Null)["encoding"]["color"]["legend"].is_null());
    }

    // Horizontal bars, one for each name.
    fn bars(names: &[&str], x_title: &str) -> Value {
        let rows: Vec<Value> = names.iter().map(|name| json!({"name": name, "n": 7})).collect();
        json!({
            "data": {"values": rows},
            "mark": "bar",
            "encoding": {
                "y": {"field": "name", "type": "nominal", "title": null},
                "x": {"field": "n", "type": "quantitative", "title": x_title}
            }
        })
    }

    #[test]
    fn a_title_fits_beside_long_names() {
        let title = "Average duration of a run in minutes";
        let long = "The weekly restore of the archive";
        let titles = |chart: Value| fitted(chart)["encoding"]["x"]["title"].clone();
        assert_eq!(titles(bars(&["a"], title)), title);
        assert_eq!(titles(bars(&[long], title)).as_array().unwrap().len(), 2);
        // The same lines for a title in the axis and for one from the field.
        let mut chart = bars(&[long], "");
        chart["encoding"]["x"] = json!({"field": "n", "axis": {"title": title}});
        assert_eq!(titles(chart), titles(bars(&[long], title)));
        let mut chart = bars(&[long], "");
        chart["encoding"]["x"] = json!({"field": title, "type": "quantitative"});
        assert_eq!(titles(chart), titles(bars(&[long], title)));
        // Two layers show both titles, and each gets the lines of the whole.
        let mut chart = bars(&[long], "");
        chart["encoding"].as_object_mut().unwrap().remove("x");
        chart["layer"] = json!([
            {"mark": "bar", "encoding": {"x": {"field": "n", "title": "Duration of this run"}}},
            {"mark": "tick", "encoding": {"x": {"field": "n", "title": "Duration last week"}}}
        ]);
        let chart = fitted(chart);
        let lines = &chart["layer"][0]["encoding"]["x"]["title"];
        assert_eq!(lines.as_array().unwrap().len(), 2);
        assert_eq!(lines, &chart["layer"][1]["encoding"]["x"]["title"]);
        // A layer with no x of its own takes that of the chart, with its lines.
        let mut chart = bars(&[long], title);
        chart["layer"] = json!([{"mark": "bar"}, {"mark": "text"}]);
        let chart = fitted(chart);
        assert_eq!(chart["encoding"]["x"]["title"].as_array().unwrap().len(), 2);
        assert_eq!(chart["layer"][0], json!({"mark": "bar"}));
        // A title has a bound, because its length has none.
        let endless = titles(bars(&["a"], &"word ".repeat(9000)));
        let endless = endless.as_array().unwrap();
        assert!(endless.len() < 30);
        assert!(endless.last().unwrap().as_str().unwrap().ends_with('\u{2026}'));
    }

    #[test]
    fn names_that_are_not_known_keep_a_row_each() {
        let step = json!({ "step": STEP });
        let height = |change: Value| {
            let mut chart = bars(&["a", "b"], "n");
            for (key, value) in change.as_object().unwrap() {
                chart["encoding"]["y"][key] = value.clone();
            }
            fitted(chart)["height"].clone()
        };
        assert_eq!(height(json!({})), HEIGHT);
        // A field that no row has, as one from a transform.
        assert_eq!(height(json!({"field": "label"})), step);
        assert_eq!(height(json!({"timeUnit": "hours", "type": "ordinal"})), step);
        // Numbers and dates have no names.
        assert_eq!(height(json!({"timeUnit": "hours", "type": "temporal"})), HEIGHT);
        assert_eq!(height(json!({"type": "quantitative"})), HEIGHT);
        let mut chart = bars(&["a", "b"], "n");
        chart["data"]["values"][1].as_object_mut().unwrap().remove("name");
        assert_eq!(fitted(chart)["height"], step);
    }

    #[test]
    fn a_line_break_in_a_title_is_a_line() {
        let title = "Duration\n(minutes)";
        let two = json!(["Duration", "(minutes)"]);
        for given in [json!(title), json!([title]), json!("Duration\r\n(minutes)"), two.clone()] {
            for channel in ["x", "y", "color", "tooltip"] {
                let mut chart = bars(&["a", "b"], "n");
                chart["encoding"][channel] = json!({"field": "n", "title": given});
                assert_eq!(fitted(chart)["encoding"][channel]["title"], two, "{channel}");
            }
            for (channel, guide) in [("x", "axis"), ("y", "axis"), ("color", "legend")] {
                let mut chart = bars(&["a", "b"], "n");
                chart["encoding"][channel] = json!({"field": "n", guide: {"title": given}});
                assert_eq!(fitted(chart)["encoding"][channel]["title"], two, "{channel}");
            }
            // The layers share a title of the chart, and one of a layer.
            let mut chart = bars(&["a", "b"], "n");
            chart["encoding"]["x"]["title"] = given.clone();
            chart["layer"] = json!([{"mark": "bar"}, {"mark": "text"}]);
            let mut own = chart.clone();
            assert_eq!(fitted(chart)["encoding"]["x"]["title"], two);
            own["layer"][0]["encoding"] = json!({"x": own["encoding"]["x"].take()});
            assert_eq!(fitted(own)["layer"][0]["encoding"]["x"]["title"], two);
        }
        // Vega-Lite makes this title from the field.
        for field in [title, "Duration\r\n(minutes)", "Duration\r(minutes)"] {
            let mut chart = bars(&["a"], "n");
            chart["encoding"]["x"] = json!({"field": field, "type": "quantitative"});
            chart["title"] = json!({"text": field, "subtitle": [field]});
            let chart = fitted(chart);
            assert_eq!(chart["encoding"]["x"]["title"], two);
            assert_eq!(chart["title"], json!({"text": two, "subtitle": two}));
        }
        // The long line wraps, and the short one stays.
        let long = "Average duration of a run of the weekly restore of the archive";
        let chart = fitted(bars(&["a"], &format!("{long}\n(minutes)")));
        let lines = chart["encoding"]["x"]["title"].as_array().unwrap();
        assert_eq!((lines.len(), &lines[2]), (3, &json!("(minutes)")));
        // Rows can have a title too.
        let data = json!({"values": [{"title": title}]});
        assert_eq!(fitted(json!({"data": data, "mark": "bar"}))["data"], data);
        let view = json!({"mark": "bar", "encoding": {"x": {"field": "n", "title": title}}});
        let chart = fitted(json!({"vconcat": [view]}));
        assert_eq!(chart["vconcat"][0]["encoding"]["x"]["title"], two);
    }

    #[test]
    fn a_title_breaks_only_between_words() {
        let y = |title: &str, height: Value| {
            let mut chart = bars(&["a", "b"], "n");
            chart["encoding"]["y"]["title"] = json!(title);
            chart["height"] = height;
            fitted(chart)["encoding"]["y"]["title"].clone()
        };
        for height in [json!(60), json!(30), json!({"step": 24})] {
            assert_eq!(y("Department", height), "Department");
        }
        let word = "average_time_to_restore_the_archive_minutes";
        assert_eq!(y(word, json!(30)), word);
        let title = "The time that a job of the cluster takes to restore the whole archive of the \
                     house from the remote store, for each week of the last year, in minutes";
        assert_eq!(y(title, json!(60)).as_array().unwrap().len(), Y_TITLE_LINES);
        assert_eq!(y("a\nb\nc\nd", json!(60)), json!(["a", "b", "c", "d"]));
        // A long word on another axis uses the space under the names.
        let long = "The weekly restore of the archive";
        let mut chart = bars(&[long], &format!("Mean of {word}"));
        chart["encoding"]["x"]["axis"] = json!({"titleAnchor": "start"});
        chart["encoding"]["color"] = json!({"field": "name", "title": word});
        let chart = fitted(chart);
        assert_eq!(chart["encoding"]["x"]["title"], json!(["Mean of", word]));
        assert_eq!(chart["encoding"]["x"]["axis"], json!({}));
        assert_eq!(chart["config"]["axisX"]["titleAnchor"], "end");
        assert_eq!(chart["config"]["legend"]["layout"]["bottom"]["anchor"], "end");
        for limit in [&chart["config"]["axisX"], &chart["config"]["legend"]] {
            assert!(limit["titleLimit"].as_f64().unwrap() >= table::text_width(word));
        }
    }

    #[test]
    fn a_title_from_a_time_unit_keeps_its_hyphens() {
        for (unit, title) in [
            (json!("yearmonthdate"), Some("year-month-date")),
            (json!("utcyeardayofyear"), Some("year-dayofyear")),
            (json!("hoursminutesseconds"), Some("hours-minutes-seconds")),
            (json!("secondsmilliseconds"), Some("seconds-milliseconds")),
            (json!({"unit": "yearweekday", "step": 2}), Some("year-week-day")),
            (json!("binnedyearmonth"), None),
        ] {
            assert_eq!(unit_title(&unit).as_deref(), title);
        }
    }

    #[test]
    fn a_name_that_a_transform_writes_is_not_known() {
        let height = |transform: Value, field: &str| {
            let names: Vec<String> = (0..3).map(|n| format!("name {n}")).collect();
            let rows: Vec<Value> = names
                .iter()
                .map(|name| json!({"job": name, "key": name, "value": name, "n": 1}))
                .collect();
            let chart = json!({
                "data": {"values": rows},
                "transform": [{"filter": "datum.n > 0"}, transform],
                "layer": [{"mark": "bar", "encoding": {"y": {"field": field, "type": "nominal"}}}]
            });
            fitted(chart)["height"].clone()
        };
        let step = json!({ "step": STEP });
        for (transform, field) in [
            (json!({"calculate": "1", "as": "job"}), "job"),
            (json!({"flatten": ["job", "n"]}), "job"),
            (json!({"flatten": ["n"], "as": ["job"]}), "job"),
            (json!({"fold": ["n"]}), "key"),
            (json!({"fold": ["n"]}), "value"),
            (json!({"fold": ["n"], "as": ["job", "m"]}), "job"),
            (json!({"density": "n"}), "value"),
            (json!({"quantile": "n"}), "value"),
            (json!({"window": [{"op": "rank", "as": "job"}]}), "job"),
            (json!({"aggregate": [{"op": "count", "as": "job"}], "groupby": ["n"]}), "job"),
            (json!({"joinaggregate": [{"op": "count", "as": "job"}]}), "job"),
            (json!({"lookup": "n", "from": {"key": "n", "fields": ["job"]}}), "job"),
            (json!({"impute": "n", "key": "job", "keyvals": ["a"]}), "job"),
            (json!({"regression": "job", "on": "n"}), "job"),
            (json!({"timeUnit": "year", "field": "n", "as": "job"}), "job"),
            (json!({"regression": "job", "on": "n", "extent": [0, 9]}), "job"),
            (json!({"density": "n", "extent": [0, 9]}), "value"),
            (json!({"pivot": "key", "value": "n"}), "job"),
            (json!({"new": 1}), "job"),
        ] {
            assert_eq!(height(transform.clone(), field), step, "{transform}");
        }
        for (transform, field) in [
            (json!({"filter": "datum.n > 0"}), "job"),
            (json!({"sample": 9}), "job"),
            (json!({"extent": "n", "param": "job"}), "job"),
            (json!({"calculate": "1", "as": "other"}), "job"),
            (json!({"calculate": "1", "as": "other"}), "value"),
            (json!({"fold": ["n"]}), "job"),
            (json!({"fold": ["n"], "as": ["a", "b"]}), "key"),
        ] {
            assert_eq!(height(transform.clone(), field), HEIGHT, "{transform}");
        }
    }

    #[test]
    fn a_short_type_is_its_long_name() {
        let names: Vec<String> = (0..20).map(|n| format!("name {n}")).collect();
        let names: Vec<&str> = names.iter().map(String::as_str).collect();
        let height = |kind: &str| {
            let mut chart = bars(&names, "n");
            chart["encoding"]["y"]["type"] = json!(kind);
            fitted(chart)["height"].clone()
        };
        for kind in ["nominal", "N", "n", "O", "o", "Ordinal"] {
            assert_eq!(height(kind), json!({ "step": STEP }), "{kind}");
        }
        for kind in ["quantitative", "Q", "q", "T", "t", "TEMPORAL"] {
            assert_eq!(height(kind), HEIGHT, "{kind}");
        }
    }

    #[test]
    fn each_axis_in_config_keeps_the_house_sizes() {
        let own = json!({"labelLimit": 400, "labelFontSize": 28, "titleFontSize": 28,
            "titleLimit": 9, "tickCount": 3});
        let names = ["axis", "axisX", "axisY", "axisLeft", "axisYBand", "axisDiscrete"];
        let mut chart = bars(&["a"], "n");
        chart["config"] = json!({"style": {"mine": own}});
        for name in names {
            chart["config"][name] = own.clone();
        }
        let config = &fitted(chart)["config"];
        let held = json!({"labelLimit": LONGEST_NAME, "tickCount": 3});
        assert_eq!(config["style"]["mine"], held);
        for name in ["axisLeft", "axisYBand", "axisDiscrete"] {
            assert_eq!(config[name], held, "{name}");
        }
        for name in names {
            assert_eq!(config[name]["labelLimit"], LONGEST_NAME);
            for size in ["labelFontSize", "titleFontSize"] {
                let house = theme::VEGA_LITE[name].get(size);
                assert_eq!(config[name].get(size), house, "{name}");
            }
        }
    }

    #[test]
    fn a_chart_of_many_views_gets_no_layout() {
        let config = json!({"axisLeft": {"labelLimit": 400, "titleFontSize": 28}});
        let own = |count: usize| {
            let long = "word ".repeat(40);
            let axis = json!({"labelFontSize": 28, "title": "a\nb"});
            let mark = json!({"encoding": {"x": {"title": long, "axis": axis}}});
            json!({"width": 600, "config": config, "layer": vec![mark; count - 1]})
        };
        let fits = fitted(own(MOST_VIEWS));
        assert_eq!(fits["width"], LAYOUT_WIDTH);
        assert_eq!(fits["layer"][0]["encoding"]["x"]["axis"], json!({}));
        // The passes that go over the chart one time still run.
        let mut kept = own(MOST_VIEWS + 1);
        kept["config"]["axisLeft"] = json!({"labelLimit": LONGEST_NAME});
        for layer in kept["layer"].as_array_mut().unwrap() {
            layer["encoding"]["x"]["axis"]["title"] = json!(["a", "b"]);
        }
        assert_eq!(fitted(own(MOST_VIEWS + 1)), kept);
        let views = |view: Value| {
            let mut count = 0;
            count_views(&view, &mut count);
            count
        };
        let group = json!({"layer": [{}, {}]});
        assert_eq!(views(json!({"layer": [group, {}], "encoding": {}})), 5);
        assert_eq!(views(json!({"spec": {"concat": [group, {"hconcat": [{}]}]}})), 7);
        assert_eq!(views(json!({"vconcat": vec![group; 9_000]})), MOST_VIEWS + 1);
    }

    // The requests of 64 KB that repeat much work for each view, or for each
    // key of config, each with its count of layers.
    fn hostile() -> Vec<(&'static str, Value, usize)> {
        let layers = |count: usize| vec![json!({}); count];
        let names = |values: Value, y: Value, count: usize| {
            json!({"encoding": {"y": y}, "data": {"values": values}, "layer": layers(count)})
        };
        let nominal = |field: &str| json!({"field": field, "type": "nominal"});
        let every = |shown: &Value| -> Value {
            let channels = ["x", "y"].into_iter().chain(LEGENDS);
            channels.map(|name| (name.to_string(), shown.clone())).collect::<Map<_, _>>().into()
        };
        let titled = |shown: Value, count: usize| {
            json!({"encoding": every(&shown), "layer": layers(count)})
        };
        let mut found = Vec::new();
        for count in [49, 2_900] {
            let unit = "day".repeat(18_600);
            let y = json!({"y": {"field": "a", "timeUnit": unit}});
            found.push(("unit", json!({"encoding": y, "layer": layers(count)}), count));
            let y = json!({"y": {"field": "a", "aggregate": unit}});
            found.push(("aggregate", json!({"encoding": y, "layer": layers(count)}), count));
        }
        for count in [49, 4_300] {
            let lines = json!({"field": "a", "title": vec![""; 250]});
            found.push(("lines", titled(lines, count), count));
        }
        for count in [49, 3_000] {
            let keys = 40_000 / 12;
            let config = (0..keys).map(|key| (format!("axis{key:04}"), json!({})));
            let config = Value::from(config.collect::<Map<_, _>>());
            let layer = json!({"encoding": {"y": {"field": "a"}}});
            let layers = if count == 49 { vec![layer; count] } else { layers(count) };
            let resolve = json!({"scale": {"y": "independent"}});
            let chart = json!({"config": config, "resolve": resolve, "layer": layers,
                "encoding": {"y": {"field": "a"}}});
            found.push(("config", chart, count));
        }
        // A list that no name can come from.
        for count in [49, 11_000] {
            let list = json!([{"a": vec![0; 15_000]}]);
            found.push(("list", names(list, nominal("a"), count), count));
        }
        // Layers with no rows, in views that each have every channel.
        let encoding = every(&json!({"field": "a"}));
        for (depth, count) in [(1, 49), (40, 9), (1, 21_000), (20, 17_000), (40, 13_000)] {
            let mut view = json!({"encoding": encoding, "layer": layers(count)});
            for _ in 1..depth {
                view = json!({"encoding": encoding, "layer": [view]});
            }
            view["data"] = json!({"values": []});
            found.push(("nested", view, count));
        }
        // Names, fields and lists that are long.
        let long = "x".repeat(25_000);
        for count in [49, 500] {
            let rows = json!(vec![json!({}); 4_000]);
            found.push(("field", names(rows, nominal(&long), count), count));
            let rows = json!([{"a": long}, {"a": format!("{long}y")}]);
            found.push(("name", names(rows, nominal("a"), count), count));
            found.push(("title", titled(json!({"field": "a"}), count), count));
            let mut chart = names(json!([]), nominal("a"), count);
            chart["transform"] = json!([{"flatten": vec!["b"; 6_000]}]);
            found.push(("flatten", chart, count));
            let color = json!({"color": {"field": "a", "condition": vec![json!({}); 9_000]}});
            found.push(("condition", json!({"encoding": color, "layer": layers(count)}), count));
        }
        found
    }

    // A fit counts what it does at the place of the work, apart from the budget:
    // in DONE each view, key of config, row, lookup and line, and in TEXT the
    // bytes of each title that it makes or copies.
    #[test]
    fn the_work_of_a_fit_has_a_bound() {
        let steps = |name: &str, mut chart: Value| {
            let size = chart.to_string().len();
            assert!(size <= crate::LIMIT, "{name}: {size} bytes");
            let work = Work::new();
            (DONE.set(0), TEXT.set(0));
            let start = std::time::Instant::now();
            fit_within(&mut chart, &work);
            assert!(start.elapsed().as_secs_f64() < 1.0, "{name}");
            let steps = DONE.get() + TEXT.get() / TEXT_STEP;
            assert!(steps <= STEPS, "{name}: {steps} steps");
            let size = chart.to_string().len();
            assert!(size <= 1 << 20, "{name}: {size} bytes after the fit");
            (chart, work.spent())
        };
        for (name, chart, count) in hostile() {
            let (chart, _) = steps(name, chart);
            let fits = count < MOST_VIEWS;
            assert_eq!(chart.get("width").is_some(), fits, "{name} {count}");
            if fits && name == "list" {
                assert_eq!(chart["height"], json!({ "step": STEP }));
            }
        }
        // A common chart keeps its names.
        let row = |n: usize| json!({"j": n % 5, "n": n, "s": n % 2});
        let rows: Vec<Value> = (0..2_000).map(row).collect();
        let (chart, spent) = steps("common", json!({
            "data": {"values": rows},
            "encoding": {"y": {"field": "j", "type": "nominal"}, "color": {"field": "s"}},
            "layer": [
                {"mark": "bar", "encoding": {"x": {"field": "n", "type": "quantitative"}}},
                {"mark": "tick", "encoding": {"x": {"field": "n", "type": "quantitative"}}},
                {"mark": "text", "encoding": {"text": {"field": "n"}}}
            ]
        }));
        assert!(!spent);
        assert_eq!(chart["height"], HEIGHT);
        assert_eq!(chart["config"]["legend"]["columns"], 2);
    }

    #[test]
    fn the_rows_that_a_chart_reads_have_a_bound() {
        let rows = vec![json!({"": 1}); 4640];
        let view = json!({"encoding": {"y": {"field": "", "type": "nominal"}}});
        let layers = |count: usize| {
            fitted(json!({"data": {"values": rows}, "layer": vec![view.clone(); count]}))
        };
        assert_eq!(layers(2)["height"], HEIGHT);
        assert_eq!(layers(49)["height"], json!({ "step": STEP }));
        let row = json!({"": "x".repeat(150_000)});
        let long = json!({"data": {"values": [row]}, "layer": vec![view; 49]});
        assert_eq!(fitted(long)["height"], json!({ "step": STEP }));
    }

    #[test]
    fn a_name_on_the_y_axis_keeps_the_limit() {
        for (asked, limit) in [(400.0, LONGEST_NAME), (0.0, LONGEST_NAME), (90.0, 90.0)] {
            let mut chart = bars(&["a"], "n");
            chart["encoding"]["y"]["axis"] = json!({"labelLimit": asked});
            chart["config"] = json!({"axisY": {"labelLimit": asked}});
            let chart = fitted(chart);
            assert_eq!(chart["encoding"]["y"]["axis"]["labelLimit"], limit);
            assert_eq!(chart["config"]["axisY"]["labelLimit"], limit);
        }
    }

    #[test]
    fn names_on_the_x_axis_stand_when_they_do_not_fit() {
        let axis = |names: &[&str]| {
            let rows: Vec<Value> = names.iter().map(|name| json!({ "n": name })).collect();
            let x = json!({"field": "n", "type": "nominal", "axis": {"labelAngle": 0}});
            let chart = json!({"data": {"values": rows}, "mark": "bar", "encoding": {"x": x}});
            fitted(chart)["encoding"]["x"]["axis"].clone()
        };
        assert_eq!(axis(&["Mar", "Apr", "May"]), json!({"labelAngle": 0}));
        let castles = ["Edinburgh Castle", "Stirling Castle", "Urquhart Castle"];
        assert_eq!(axis(&castles), json!({}));
    }

    #[test]
    fn names_on_the_x_axis_that_are_not_known_stand() {
        let axis = |x: Value, asked: Value| {
            let mut chart = json!({
                "data": {"values": [{"m": "January"}, {"m": "May"}]},
                "transform": [{"calculate": "datum.m + ' 2026'", "as": "made"}],
                "mark": "bar",
                "encoding": {"x": x}
            });
            chart["encoding"]["x"]["axis"] = asked;
            fitted(chart)["encoding"]["x"]["axis"].clone()
        };
        let level = json!({"labelAngle": 0});
        let made = json!({"field": "made", "type": "nominal"});
        assert_eq!(axis(made.clone(), level.clone()), json!({}));
        let binned = json!({"field": "m", "bin": true, "type": "O"});
        assert_eq!(axis(binned, level.clone()), json!({}));
        assert_eq!(axis(made.clone(), json!({"labelAngle": -45})), json!({"labelAngle": -45}));
        // Dates stay level, and so do the labels that the chart makes.
        for date in [
            json!({"field": "m", "timeUnit": "yearmonth", "type": "ordinal"}),
            json!({"field": "made", "type": "temporal"}),
            json!({"field": "made", "type": "T"}),
        ] {
            assert_eq!(axis(date, level.clone()), level);
        }
        let own = json!({"labelAngle": 0, "labelExpr": "slice(datum.label, 0, 3)"});
        assert_eq!(axis(made, own.clone()), own);
        let many = ["January", "February", "March", "April", "May", "June", "July", "August"];
        let mut chart = bars(&many, "n");
        chart["encoding"]["x"] = json!({"field": "name", "type": "ordinal", "axis": level});
        for (block, axis) in [
            ("axis", &level),
            ("axisX", &level),
            ("axisBand", &level),
            // These are for the other axis.
            ("axisY", &json!({})),
            ("axisYQuantitative", &json!({})),
            ("axisLeft", &json!({})),
            ("axisRight", &json!({})),
        ] {
            let mut chart = chart.clone();
            chart["config"] = json!({block: {"labelExpr": "slice(datum.label, 0, 3)"}});
            assert_eq!(&fitted(chart)["encoding"]["x"]["axis"], axis, "{block}");
        }
        for (block, columns) in [("axisY", 1), ("axisX", 2), ("axisTop", 2), ("axisBottom", 2)] {
            let names = ["Mermaid", "Vega-Lite"];
            let mut chart = bars(&names, "n");
            chart["encoding"]["color"] = chart["encoding"]["y"].clone();
            chart["encoding"]["y"] = json!({"field": "n", "type": "quantitative"});
            chart["config"] = json!({block: {"labelExpr": "datum.label"}});
            assert_eq!(fitted(chart)["config"]["legend"]["columns"], columns, "{block}");
        }
    }

    #[test]
    fn a_legend_that_is_not_measured_stays_in_the_image() {
        let names = ["Oban", "Skye"];
        let chart = series(names, json!({"labelExpr": "datum.label + ' ferry'", "orient": "right"}));
        let legend = &chart["config"]["legend"];
        assert_eq!(legend["columns"], 1);
        assert_eq!(legend["layout"]["bottom"]["anchor"], "end");
        assert!(chart["encoding"]["color"]["legend"].get("orient").is_none());
        // The names, the symbol and what is right of the plot fill the width.
        assert_eq!(legend["labelLimit"], LAYOUT_WIDTH - 32.0 - SYMBOL);
        let title = "Kind of the maintenance job in the cluster of the house";
        let chart = series(names, json!({"title": title, "orient": "right"}));
        assert!(chart["encoding"]["color"]["title"].is_array());
        // A legend beside the plot needs room for its title too.
        assert!(chart["encoding"]["color"]["legend"].get("orient").is_none());
        // Sizes that nothing measures are not kept.
        let chart = series(names, json!({"labelFontSize": 30}));
        assert_eq!(chart["encoding"]["color"]["legend"], json!({}));
        assert_eq!(fitted(json!({"mark": "bar", "padding": 60})).get("padding"), None);
    }

    #[test]
    fn a_spec_of_the_wrong_shape_does_not_stop_the_renderer() {
        for spec in [
            json!({"config": 1, "encoding": {"x": 1, "y": [], "color": "a"}}),
            json!({"config": {"axisY": 1, "legend": 1}, "layer": [1, {"encoding": 2}]}),
            json!({
                "encoding": {"x": {"field": "word ".repeat(90)}, "color": {"field": "a"}},
                "layer": [1, null, {"encoding": 2}, {"encoding": {"x": 3, "color": null}}]
            }),
            json!({"data": {"values": [{"a": 1e308}, {"a": 1e308}]}, "encoding": {
                "y": {"field": "a", "type": "quantitative"}
            }}),
        ] {
            fitted(spec);
        }
    }
}
