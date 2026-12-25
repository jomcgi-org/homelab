// The layout of a Vega-Lite chart. A chart of one view or of layers fits
// LAYOUT_WIDTH, with its axes, legend and padding. A chart of more than one
// view (facet, concat, repeat) keeps the sizes that it asks for.

use crate::{table, theme, LAYOUT_WIDTH};
use serde_json::{json, Value};
use std::borrow::Cow;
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
// The space that Vega-Lite needs between two names on an x axis.
const NAME_GAP: f64 = 8.0;
// The bounds of the work before the drawing: the rows that names reads, and
// the characters of a title.
const ROW_VISITS: usize = 50_000;
const LONGEST_TITLE: usize = 500;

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

// A view that draws a mark: the chart, or a layer with no layers in it.
struct Leaf<'a> {
    data: &'a Value,
    // Its own encoding, then those of the views around it.
    encodings: Vec<&'a Value>,
}

impl<'a> Leaf<'a> {
    // get reads a setting of a channel. The nearest view that has it wins. As in
    // Vega-Lite, a channel that names no field takes nothing from the views
    // around it.
    fn get(&self, channel: &str, key: &str) -> Option<&'a Value> {
        let shown = self.encodings.iter().filter_map(|one| one.get(channel));
        for shown in shown {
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

    // discrete tells whether a channel shows names, not a scale of numbers.
    fn discrete(&self, channel: &str) -> bool {
        match self.text(channel, "type") {
            Some(kind) => matches!(kind, "nominal" | "ordinal") && self.shows(channel),
            None if self.derived(channel) => false,
            None => {
                self.has(channel, "field")
                    || self.get(channel, "datum").is_some_and(Value::is_string)
            }
        }
    }

    // title returns the title of an axis or a legend, and whether the chart
    // gives it. Without one, Vega-Lite makes it from the field.
    fn title(&self, channel: &str, guide: &str) -> Option<(bool, String)> {
        if !self.shows(channel) || self.get(channel, guide).is_some_and(Value::is_null) {
            return None;
        }
        let Some(title) = self.get(channel, "title") else {
            let title = self.field_title(channel)?;
            let end = self.field_title(&format!("{channel}2"));
            return Some((
                false,
                match end {
                    Some(end) if end != title => format!("{title}, {end}"),
                    _ => title,
                },
            ));
        };
        match title {
            Value::String(line) => Some((true, start(line))),
            Value::Array(lines) => {
                let lines = lines.iter().filter_map(Value::as_str);
                let lines: Vec<&str> = lines.take(LONGEST_TITLE).collect();
                Some((true, start(&lines.join("\n"))))
            }
            _ => None,
        }
    }

    fn field_title(&self, channel: &str) -> Option<String> {
        let aggregate = self.text(channel, "aggregate");
        if aggregate == Some("count") {
            return Some("Count of Records".into());
        }
        let field = start(self.text(channel, "field")?);
        Some(if self.has(channel, "bin") {
            format!("{field} (binned)")
        } else if let Some(unit) = self.text(channel, "timeUnit") {
            format!("{field} ({unit})")
        } else if let Some((first, rest)) = aggregate.and_then(|name| name.split_at_checked(1)) {
            format!("{}{rest} of {field}", first.to_uppercase())
        } else {
            field
        })
    }
}

// start cuts a title that is longer than lines keeps, so that a long one is not
// copied for each layer.
fn start(title: &str) -> String {
    title.chars().take(LONGEST_TITLE + 1).collect()
}

// part returns a setting to write. It makes an object of anything else first.
fn part<'a>(value: &'a mut Value, key: &str) -> &'a mut Value {
    if !value.is_object() {
        *value = json!({});
    }
    &mut value[key]
}

fn leaves(chart: &Value) -> Vec<Leaf<'_>> {
    fn walk<'a>(
        view: &'a Value,
        data: &'a Value,
        around: &[&'a Value],
        found: &mut Vec<Leaf<'a>>,
    ) {
        let data = view.get("data").unwrap_or(data);
        let mut encodings = vec![&view["encoding"]];
        encodings.extend(around);
        match view["layer"].as_array() {
            Some(layers) => {
                for layer in layers {
                    walk(layer, data, &encodings, found);
                }
            }
            None => found.push(Leaf { data, encodings }),
        }
    }
    let mut found = Vec::new();
    walk(chart, &Value::Null, &[], &mut found);
    found
}

// each_view changes the chart and each of its layers.
fn each_view(view: &mut Value, change: &mut impl FnMut(&mut Value)) {
    change(view);
    let layers = view.get_mut("layer").and_then(Value::as_array_mut);
    for layer in layers.into_iter().flatten() {
        each_view(layer, change);
    }
}

// names returns the names that a channel shows in some views: none for numbers
// and dates. It returns None when it cannot read them all: a transform or a time
// unit makes them, a row has none, or visits, the number of rows that the chart
// may still read, is used up. A long name counts for more than one row.
fn names<'a>(
    leaves: &[Leaf<'a>],
    channel: &str,
    visits: &mut usize,
) -> Option<HashSet<Cow<'a, str>>> {
    let name = |value: &'a Value| match value {
        Value::String(name) => Cow::from(name),
        value => Cow::from(value.to_string()),
    };
    let mut found = HashSet::new();
    for leaf in leaves.iter().filter(|leaf| leaf.discrete(channel)) {
        if leaf.derived(channel) {
            return None;
        }
        if let Some(datum) = leaf.get(channel, "datum") {
            found.insert(name(datum));
        }
        if let Some(field) = leaf.text(channel, "field") {
            for row in leaf.data["values"].as_array()? {
                let name = name(row.get(field)?);
                *visits = visits.checked_sub(1 + name.len() / 64)?;
                found.insert(name);
            }
        }
    }
    Some(found)
}

fn widest<'a>(names: impl IntoIterator<Item = Cow<'a, str>>) -> f64 {
    let widths = names.into_iter().map(|name| table::text_width(&name));
    widths.fold(0.0, f64::max)
}

// fit sets the layout of a chart, which is a JSON object.
pub fn fit(chart: &mut Value) {
    if !one_view(chart) {
        return;
    }
    let width = chart["width"].as_f64().unwrap_or(LAYOUT_WIDTH);
    let width = width.min(LAYOUT_WIDTH);
    chart["width"] = json!(width);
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
    each_view(chart, &mut house_sizes);
    if let Some(layers) = chart.get_mut("layer").and_then(Value::as_array_mut) {
        // A layer takes the width of the chart.
        for layer in layers {
            each_view(layer, &mut |layer| {
                if let Some(layer) = layer.as_object_mut() {
                    layer.remove("width");
                }
            });
        }
    }
    let limit = part(part(part(chart, "config"), "axisY"), "labelLimit");
    *limit = json!(name_limit(limit));

    let mut visits = ROW_VISITS;
    let rows = names(&leaves(chart), "y", &mut visits).map(|names| names.len() as f64);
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
    wrap_titles(chart, "y", "axis", height);
    let (left, right) = y_axes(chart, &mut visits);
    let plot = (room - left - right).max(table::MIN_TEXT);
    wrap_titles(chart, "x", "axis", plot);
    *part(part(part(chart, "config"), "axisX"), "titleLimit") = json!(plot);
    stand_names(chart, plot, &mut visits);
    fit_legends(chart, [left, plot, right], &mut visits);
}

fn name_limit(asked: &Value) -> f64 {
    // Vega reads 0 as no limit.
    let asked = asked.as_f64().filter(|limit| *limit > 0.0);
    asked.unwrap_or(LONGEST_NAME).min(LONGEST_NAME)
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

// lines breaks a title into lines of at most room px.
fn lines(title: &str, room: f64, size: Option<f64>) -> Vec<String> {
    let limit = room * table::SIZE / size.unwrap_or(table::SIZE);
    match title.char_indices().nth(LONGEST_TITLE) {
        Some((end, _)) => table::wrap(&format!("{}\u{2026}", &title[..end]), limit),
        None => table::wrap(title, limit),
    }
}

// wrap_titles breaks the title of an axis or a legend into lines of at most
// room px. Views that share one show each title that they have, with a comma
// between them, and Vega-Lite takes the titles that the chart gives first. So
// each view gets the lines of the whole. It returns the width of the widest.
fn wrap_titles(chart: &mut Value, channel: &str, guide: &str, room: f64) -> f64 {
    let size = theme::VEGA_LITE[guide]["titleFontSize"].as_f64();
    let mut titles: Vec<Option<(bool, String)>> = leaves(chart)
        .iter()
        .map(|leaf| leaf.title(channel, guide))
        .collect();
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
        let whole = start(&whole.join(", "));
        for title in titles.iter_mut().flatten() {
            title.1.clone_from(&whole);
        }
    }
    // Views that share a title need its lines once.
    let mut last = (String::new(), Vec::new());
    let wrapped: Vec<Option<Vec<String>>> = titles
        .iter()
        .map(|title| {
            let (_, title) = title.as_ref()?;
            if last.0 != *title {
                last = (title.clone(), lines(title, room, size));
            }
            Some(last.1.clone())
        })
        .collect();
    let widths = wrapped.iter().flatten().flatten();
    let widest = widths.map(|line| table::text_width(line)).fold(0.0, f64::max);
    let breaks = |(title, lines): (&Option<(bool, String)>, &Option<Vec<String>>)| {
        let given = title.as_ref().map_or(0, |(_, title)| title.split('\n').count());
        lines.as_ref().is_some_and(|lines| lines.len() > given)
    };
    if titles.iter().zip(&wrapped).any(breaks) {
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
            shown.insert("title".into(), json!(title));
            None
        }
        _ => Some(title),
    }
}

// y_axes estimates the width of the y axes at the left and at the right of the
// plot. Layers with their own scales have an axis each: the first stands at the
// left, and the others at the right.
fn y_axes(chart: &Value, visits: &mut usize) -> (f64, f64) {
    let leaves = leaves(chart);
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
        let title = axis.iter().filter_map(|leaf| leaf.title("y", "axis")).next();
        let title = title.map_or(0.0, |(_, title)| {
            TITLE_GAP + TITLE_LINE * title.split('\n').count() as f64
        });
        let setting = |key: &str| {
            let mut axes = axis.iter().filter_map(|leaf| leaf.get("y", "axis")?.get(key));
            axes.next()
        };
        let labels = if setting("labelExpr").is_some() {
            LONGEST_NAME
        } else {
            let labels = axis.iter().map(|leaf| labels(leaf, visits));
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
    (left, right)
}

// labels estimates the width of the labels that a view needs on the y axis.
fn labels(leaf: &Leaf, visits: &mut usize) -> f64 {
    if leaf.discrete("y") {
        let names = names(std::slice::from_ref(leaf), "y", visits);
        return names.map_or(LONGEST_NAME, |names| widest(names).min(LONGEST_NAME));
    }
    let Some(values) = numbers(leaf, visits) else {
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
fn numbers(leaf: &Leaf, visits: &mut usize) -> Option<Vec<f64>> {
    let field = leaf.text("y", "field")?;
    let rows = leaf.data["values"].as_array()?;
    *visits = visits.checked_sub(rows.len())?;
    rows.iter().map(|row| row.get(field)?.as_f64()).collect()
}

// stand_names lets the names of an x axis stand upright when the chart asks
// for level names and they do not fit beside each other.
fn stand_names(chart: &mut Value, plot: f64, visits: &mut usize) {
    let Some(names) = names(&leaves(chart), "x", visits) else {
        return;
    };
    let count = names.len() as f64;
    if count * (widest(names) + NAME_GAP) <= plot {
        return;
    }
    let level = |axis: Option<&mut Value>| {
        if let Some(axis) = axis.and_then(Value::as_object_mut) {
            if axis.get("labelAngle").and_then(Value::as_f64) == Some(0.0) {
                axis.remove("labelAngle");
            }
        }
    };
    level(chart.pointer_mut("/config/axis"));
    level(chart.pointer_mut("/config/axisX"));
    each_view(chart, &mut |view| level(view.pointer_mut("/encoding/x/axis")));
}

// legend_names returns the width of the longest name in the legends, or None
// when the names are not known.
fn legend_names(chart: &Value, visits: &mut usize) -> Option<f64> {
    let leaves = leaves(chart);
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
            if legend.is_some_and(|legend| legend.get("labelExpr").is_some())
                || conditions.iter().any(|one| one.get("field").is_some())
            {
                return None;
            }
            shown.push(Leaf {
                data: leaf.data,
                encodings: leaf.encodings.clone(),
            });
        }
        most = f64::max(most, widest(names(&shown, channel, visits)?));
    }
    Some(most)
}

// fit_legends gives the legends a place and a layout inside the image. A legend
// starts under the plot. Names that are too long for that, or that are not
// known, can also use the space under the y axis: the legend then ends at the
// other side of the plot.
fn fit_legends(chart: &mut Value, [left, plot, right]: [f64; 3], visits: &mut usize) {
    let titles = LEGENDS.map(|channel| wrap_titles(chart, channel, "legend", plot));
    let title = titles.into_iter().fold(0.0, f64::max);
    let entry = legend_names(chart, visits).map(|width| SYMBOL + width);
    let from_start = plot + right;
    let (columns, anchor, room) = match entry {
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
    let wrapped = lines(&given.join("\n"), room, size);
    if wrapped.len() > given.len() {
        *title = json!(wrapped);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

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
    fn the_rows_that_a_chart_reads_have_a_bound() {
        let rows = vec![json!({"": 1}); 4640];
        let view = json!({"encoding": {"y": {"field": "", "type": "nominal"}}});
        let layers = |count: usize| {
            fitted(json!({"data": {"values": rows}, "layer": vec![view.clone(); count]}))
        };
        assert_eq!(layers(2)["height"], HEIGHT);
        assert_eq!(layers(1015)["height"], json!({ "step": STEP }));
        let row = json!({"": "x".repeat(30_000)});
        let long = json!({"data": {"values": [row]}, "layer": vec![view; 1000]});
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
