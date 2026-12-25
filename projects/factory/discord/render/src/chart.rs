// The layout of a Vega-Lite chart. A chart of one view or of layers fits
// LAYOUT_WIDTH, with its axes, legend and padding. A chart of more than one
// view (facet, concat, repeat) keeps the sizes that it asks for.

use crate::{table, theme, LAYOUT_WIDTH};
use serde_json::{json, Value};
use std::collections::HashSet;

// The height of a plot that asks for none: about 3 by 2 beside a y axis.
const HEIGHT: f64 = 190.0;
// The height that Vega-Lite gives each name on a y axis by itself.
const STEP: f64 = 20.0;
// The part of the width that a title of the x axis cannot use.
const BESIDE_AXIS_TITLE: f64 = 120.0;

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
// The settings of a legend that can make it wider than the image.
const LEGEND_SIZES: [&str; 8] = [
    "columns",
    "direction",
    "gradientLength",
    "labelLimit",
    "legendX",
    "legendY",
    "offset",
    "titleLimit",
];
// The symbol before a name with its space, and the space between two columns.
const SYMBOL: f64 = 20.0;
const COLUMN_GAP: f64 = 10.0;
// The narrowest plot, by estimate, that a legend may leave beside it.
const PLOT: f64 = 120.0;
// The labels of a y axis: numbers, and the limit of Vega for a name. Then its
// title and ticks, with their space.
const NUMBERS: f64 = 64.0;
const LONGEST_NAME: f64 = 180.0;
const BESIDE_LABELS: f64 = 40.0;

fn one_view(chart: &Value) -> bool {
    let many = ["facet", "concat", "hconcat", "vconcat", "repeat", "spec"];
    let split = ["facet", "row", "column"];
    !many.iter().any(|key| chart.get(key).is_some())
        && !split
            .iter()
            .any(|key| chart["encoding"].get(key).is_some())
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
    // A height is a number, or an object with a step for each name.
    if !chart["height"].is_number() && !chart["height"].is_object() {
        // More names than HEIGHT has room for keep the step of Vega-Lite.
        let rows = names(chart, &Value::Null, "y").map_or(0, |names| names.len());
        let fits = rows as f64 * STEP <= HEIGHT;
        chart["height"] = if fits {
            json!(HEIGHT)
        } else {
            json!({ "step": STEP })
        };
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
    fit_view(chart, width - BESIDE_AXIS_TITLE);
    fit_legends(chart, room);
}

// fit_legends gives the legends a layout of at most room px. A legend starts
// under the plot. Names that are too long for that, or that the data does not
// show, can also use the space under the y axis: the legend then ends at the
// right edge of the plot.
fn fit_legends(chart: &mut Value, room: f64) {
    let widest = |names: HashSet<String>| {
        let widths = names.iter().map(|name| table::text_width(name));
        widths.fold(0.0, f64::max)
    };
    let labels = match names(chart, &Value::Null, "y") {
        Some(names) if names.is_empty() => NUMBERS,
        Some(names) => widest(names).min(LONGEST_NAME),
        None => LONGEST_NAME,
    };
    let plot = room - labels - BESIDE_LABELS;
    let entry = LEGENDS
        .iter()
        .map(|channel| names(chart, &Value::Null, channel).map(widest))
        .try_fold(0.0, |most, width| Some(f64::max(most, width?)))
        .map(|width| SYMBOL + width);
    let (columns, anchor) = match entry {
        Some(entry) if 2.0 * entry + COLUMN_GAP <= plot => (2, "start"),
        Some(entry) if entry <= plot => (1, "start"),
        _ => (1, "end"),
    };
    let legend = &mut chart["config"]["legend"];
    legend["columns"] = json!(columns);
    legend["labelLimit"] = json!(room - SYMBOL);
    for side in ["bottom", "top"] {
        legend["layout"][side]["anchor"] = json!(anchor);
    }
    place_legends(chart, plot, entry.unwrap_or(f64::INFINITY));
}

// place_legends moves a legend under the plot when it does not fit where the
// chart puts it. plot is the width of the plot with no legend beside it, and
// entry is that of the symbol and the longest name.
fn place_legends(view: &mut Value, plot: f64, entry: f64) {
    for channel in LEGENDS {
        for path in ["title", "legend/title"] {
            let path = format!("/encoding/{channel}/{path}");
            wrap(view, &path, plot, theme::VEGA_LITE["legend"]["titleFontSize"].as_f64());
        }
        let legend = view.pointer_mut(&format!("/encoding/{channel}/legend"));
        let Some(legend) = legend.and_then(Value::as_object_mut) else {
            continue;
        };
        for size in LEGEND_SIZES {
            legend.remove(size);
        }
        let fits = match legend.get("orient").and_then(Value::as_str) {
            Some("top" | "bottom") | None => continue,
            Some("left" | "right") => entry + PLOT <= plot,
            Some("none") => false,
            // A corner of the plot.
            Some(_) => entry <= plot,
        };
        if fits {
            legend.insert("columns".into(), json!(1));
        } else {
            legend.remove("orient");
        }
    }
    let layers = view.get_mut("layer").and_then(Value::as_array_mut);
    for layer in layers.into_iter().flatten() {
        place_legends(layer, plot, entry);
    }
}

// fit_view wraps the titles of the x axis in a view and in its layers. A
// layer takes the width of the chart.
fn fit_view(view: &mut Value, room: f64) {
    let size = theme::VEGA_LITE["axis"]["titleFontSize"].as_f64();
    wrap(view, "/encoding/x/title", room, size);
    wrap(view, "/encoding/x/axis/title", room, size);
    let layers = view.get_mut("layer").and_then(Value::as_array_mut);
    for layer in layers.into_iter().flatten() {
        if let Some(layer) = layer.as_object_mut() {
            layer.remove("width");
        }
        fit_view(layer, room);
    }
}

// wrap breaks the title at a path into lines of at most room px.
fn wrap(chart: &mut Value, path: &str, room: f64, size: Option<f64>) {
    let Some(title) = chart.pointer_mut(path) else {
        return;
    };
    let lines: Vec<&str> = match &*title {
        Value::String(line) => vec![line.as_str()],
        Value::Array(lines) => lines.iter().filter_map(Value::as_str).collect(),
        _ => return,
    };
    let limit = room * table::SIZE / size.unwrap_or(table::SIZE);
    let wrapped: Vec<String> = lines
        .iter()
        .flat_map(|line| table::wrap(line, limit))
        .collect();
    if wrapped.len() > lines.len() {
        *title = json!(wrapped);
    }
}

// names returns the names that an encoding shows in a view and its layers. It
// has none for numbers and dates. It returns None when the data does not show
// the names, as for a field that a transform makes.
fn names(view: &Value, inherited: &Value, channel: &str) -> Option<HashSet<String>> {
    let data = view.get("data").unwrap_or(inherited);
    let mut found = HashSet::new();
    let shown = &view["encoding"][channel];
    let number = matches!(shown["type"].as_str(), Some("quantitative" | "temporal"))
        || ["aggregate", "bin", "timeUnit"]
            .iter()
            .any(|key| !matches!(shown.get(key), None | Some(Value::Null | Value::Bool(false))));
    let hidden = shown.get("legend").is_some_and(Value::is_null);
    let name = |value: &Value| match value {
        Value::String(name) => name.clone(),
        value => value.to_string(),
    };
    if shown.get("condition").is_some() && !hidden {
        return None;
    }
    if !number && !hidden {
        if let Some(datum) = shown.get("datum") {
            found.insert(name(datum));
        }
        if let Some(field) = shown["field"].as_str() {
            for row in data["values"].as_array()? {
                found.insert(name(row.get(field)?));
            }
        }
    }
    for layer in view["layer"].as_array().into_iter().flatten() {
        found.extend(names(layer, data, channel)?);
    }
    Some(found)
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
            "encoding": {"x": {"axis": {"title": long}}}
        }));
        assert_eq!(chart["title"]["text"].as_array().unwrap().len(), 2);
        assert_eq!(chart["title"]["subtitle"], "short");
        let axis = &chart["encoding"]["x"]["axis"]["title"];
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
}
