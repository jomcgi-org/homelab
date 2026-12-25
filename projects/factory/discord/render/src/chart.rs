// The layout of a Vega-Lite chart. A chart of one view or of layers fits
// LAYOUT_WIDTH, with its axes, legend and padding. A chart of more than one
// view (facet, concat, repeat) keeps the sizes that it asks for.

use crate::{table, theme, LAYOUT_WIDTH};
use serde_json::{json, Value};
use std::collections::HashSet;

// The width of a chart that asks for none.
const WIDTH: f64 = 360.0;
// The height of a plot that asks for none: about 3 by 2 beside a y axis.
const HEIGHT: f64 = 190.0;
// The height that Vega-Lite gives each name on a y axis by itself.
const STEP: f64 = 20.0;
// The part of the width that a title of the x axis cannot use.
const BESIDE_AXIS_TITLE: f64 = 120.0;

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
    let width = chart["width"].as_f64().unwrap_or(WIDTH).min(LAYOUT_WIDTH);
    chart["width"] = json!(width);
    // The width counts the axes, the legend and the padding. The height is
    // that of the plot alone.
    chart["autosize"] = json!({"type": "fit-x", "contains": "padding"});
    // A height is a number, or an object with a step for each name.
    if !chart["height"].is_number() && !chart["height"].is_object() {
        // More names than HEIGHT has room for keep the step of Vega-Lite.
        let fits = names(chart, &Value::Null) as f64 * STEP <= HEIGHT;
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

// names counts the names on the y axis. It returns 0 when the axis has
// none, or when the data does not show them.
fn names(view: &Value, inherited: &Value) -> usize {
    let data = view.get("data").unwrap_or(inherited);
    let y = &view["encoding"]["y"];
    let own = match (&data["values"], y["type"].as_str(), y["field"].as_str()) {
        (Value::Array(rows), Some("nominal" | "ordinal"), Some(field)) => rows
            .iter()
            .map(|row| row[field].to_string())
            .collect::<HashSet<_>>()
            .len(),
        _ => 0,
    };
    let layers = view["layer"].as_array();
    layers
        .into_iter()
        .flatten()
        .map(|layer| names(layer, data))
        .fold(own, usize::max)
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
            (Value::Null, WIDTH),
            (json!("container"), WIDTH),
            (json!({"step": 40}), WIDTH),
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
        assert_eq!(layers["width"], WIDTH);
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
}
