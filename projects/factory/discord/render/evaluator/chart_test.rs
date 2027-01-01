// Compile the editable module and its original tests at crate::chart.
include!("../src/chart.rs");

mod audit {
    use super::*;

    #[test]
    fn view_and_title_limits() {
        for (layers, width) in [(49, LAYOUT_WIDTH), (50, 600.0)] {
            let mut chart = json!({"width": 600.0, "layer": vec![json!({}); layers]});
            fit(&mut chart);
            assert_eq!(chart["width"], width);
        }
        // Four lines at 40 px. Widen just enough for three.
        let title = "A A A A A A A A A A A";
        assert_eq!(lines(title, 40.0, None, Y_TITLE_LINES).len(), 3);
        let full = "é".repeat(500);
        let long = "é".repeat(502);
        assert_eq!(lines(&full, 10000.0, None, 1), [full.clone()]);
        assert_eq!(lines(&long, 10000.0, None, 1), [format!("{full}…")]);
        // Keep exactly one extra character so the wrapper detects truncation.
        assert_eq!(start(&long).chars().count(), 501);
        let chart = json!({"encoding":{"x":{"field":"n","title":[long]}}});
        let work = Work::new();
        let leaf = leaves(&chart, &work).pop().unwrap();
        assert_eq!(leaf.title("x", "axis"), Some((true, "é".repeat(501))));
    }

    #[test]
    fn inherited_channels_and_generated_titles() {
        let chart = json!({
            "encoding": {"x":{"field":"outer"}, "y":{"field":"inherited"}},
            "layer": [{"encoding":{
                "x":{"value":7}, "y":{"type":"N"},
                "color":{"field":"start"}, "color2":{"field":"end"},
                "size":{"aggregate":"count"}, "opacity":{"field":"rate","bin":true},
                "stroke":{"field":"rate","aggregate":"sum"},
                "fill":{"field":"date","timeUnit":"yearmonth"},
                "shape":{"field":"hidden","legend":null},
                "detail":{"datum":"item"}, "order":{"field":"n","aggregate":"max"}
            }}]
        });
        let work = Work::new();
        let leaf = leaves(&chart, &work).pop().unwrap();
        // Visiting the child includes the encoding it inherits.
        assert_eq!(work.left.get(), 100_000 - 1 - 2);
        assert_eq!(leaf.text("x", "field"), None);
        assert!(!leaf.discrete("y"));
        assert!(leaf.discrete("detail"));
        assert!(!leaf.discrete("order"));
        assert_eq!(leaf.title("shape", "legend"), None);
        for (channel, title) in [
            ("color", "start, end"),
            ("size", "Count of Records"),
            ("opacity", "rate (binned)"),
            ("stroke", "Sum of rate"),
            ("fill", "date (year-month)"),
        ] {
            assert_eq!(leaf.title(channel, "legend"), Some((false, title.into())));
        }
    }

    #[test]
    fn shared_titles_prefer_explicit_text_and_remove_duplicates() {
        let mut chart = json!({"layer":[
            {"encoding":{"x":{"field":"derived"}}},
            {"encoding":{"x":{"field":"a","title":"one"}}},
            {"encoding":{"x":{"field":"b","title":["two","three"]}}},
            {"encoding":{"x":{"field":"c","title":"one"}}}
        ]});
        fit(&mut chart);
        for layer in chart["layer"].as_array().unwrap() {
            assert_eq!(layer["encoding"]["x"]["title"], json!(["one, two", "three"]));
        }
    }

    #[test]
    fn work_charges_reads_and_stops_at_zero() {
        let work = Work::new();
        assert_eq!(work.left.get(), 100_000);
        assert!(!work.spent());
        let field = "f".repeat(64);
        let chart = json!({
            "encoding": {"x":{"field":field}, "y":{"field":"label","title":"Label"}},
            "data":{"values":[{"label":"a".repeat(63)}, {"label":"b".repeat(64)},
                              {"label":12}, {"label":true}]}
        });
        let leaf = leaves(&chart, &work).pop().unwrap();
        let before = work.left.get();
        tests::DONE.set(0);
        assert_eq!(leaf.text("x", "field"), Some(field.as_str()));
        assert_eq!(leaf.value(&Value::Null, &field), None);
        assert_eq!(before - work.left.get(), 3);
        assert_eq!(tests::DONE.get(), 3);

        // Four row lookups, one 64-byte name and two conversions. The
        // channel lookups cost the same with or without rows.
        let empty = json!({"encoding":chart["encoding"], "data":{"values":[]}});
        let measure = |chart: &Value| {
            let work = Work::new();
            let leaf = leaves(chart, &work).pop().unwrap();
            tests::DONE.set(0);
            let count = names(&[&leaf], "y", &work).unwrap().len();
            (work.left.get(), tests::DONE.get(), count)
        };
        let (left, done, _) = measure(&empty);
        assert_eq!(measure(&chart), (left - 7, done + 7, 4));

        // Three lookups and 4 * 500 / 64 steps for the title.
        work.left.set(34);
        assert_eq!(leaf.title("y", "axis"), Some((true, "Label".into())));
        assert!(work.spent());
        work.left.set(1);
        assert!(work.take(2).is_none());
        assert!(work.spent());
        assert!(work.take(1).is_none());
    }

    #[test]
    fn transforms_charge_each_name_and_default_to_unknown() {
        let work = Work::new();
        for (transform, name) in [
            (json!({"density":"n"}), "density"),
            (json!({"quantile":"n"}), "prob"),
        ] {
            assert_eq!(writes(&transform, name, &work), Some(true));
        }
        let field = "x".repeat(64);
        let transform = json!({"fold":["a"],"as":["other",field]});
        work.left.set(4);
        assert_eq!(writes(&transform, &field, &work), Some(true));
        assert!(work.spent());
        let chart = json!({"transform":[transform]});
        work.left.set(5); // One view, one transform, three steps left for four.
        let leaf = leaves(&chart, &work).pop().unwrap();
        assert!(leaf.made(&field));
        assert!(work.spent());
    }

    #[test]
    fn visits_charge_layers_and_config() {
        let work = Work::new();
        let mut chart = json!({"config":{"axis":{},"other":{}}, "layer":[{},{}]});
        // Two passes over three views and one over two config keys leave
        // one step for the root. Neither child fits in the remaining budget.
        work.left.set(9);
        tests::DONE.set(0);
        fit_within(&mut chart, &work);
        // Three views at house_sizes, three config keys (including title),
        // the root at leaves and three views when placing legends.
        assert_eq!(tests::DONE.get(), 10);
        assert_eq!(chart["height"], json!({"step":20.0}));
        assert_eq!(chart["config"]["axisX"]["titleLimit"], 128.0);

        let mut chart = json!({"config":{"axis":{"labelAngle":0},"axisY":{}}});
        work.views.set(1);
        work.left.set(4);
        tests::DONE.set(0);
        assert!(config_labels(&chart, &work).is_empty());
        assert!(work.spent());
        assert_eq!(tests::DONE.get(), 4);
        assert_eq!(config_labels(&chart, &work), ["x", "y"]);
        let rotate = |axis: &mut Map<String, Value>| {
            axis.remove("labelAngle");
        };
        work.left.set(2);
        x_axes(&mut chart, &work, rotate);
        assert_eq!(chart["config"]["axis"]["labelAngle"], 0);
        work.left.set(3);
        x_axes(&mut chart, &work, rotate);
        assert!(work.spent());
        assert_eq!(chart["config"]["axis"], json!({}));
    }

    #[test]
    fn incomplete_titles_do_not_change_the_chart() {
        let mut chart = json!({"encoding":{"x":{"field":"a", "title":"one two"}}});
        let work = Work::new();
        work.views.set(1);
        // A visit, three lookups, 31 steps for the title, one view and two lines.
        work.left.set(38);
        let before = chart.clone();
        assert_eq!(wrap_titles(&mut chart, "x", "axis", 20.0, 3, &work), 20.0);
        assert!(work.spent());
        assert_eq!(chart, before);
    }

    #[test]
    fn y_axes_allow_for_both_sides_and_numeric_precision() {
        let width = |n: f64| {
            let chart = json!({"encoding":{"y":{"field":"n","type":"Q","title":null}},
                "data":{"values":[{"n":n}]}});
            y_axes(&chart, false, &Work::new()).0
        };
        assert_eq!(width(0.5), 80.0);
        assert_eq!(width(1.0), 46.0);
        assert_eq!(width(1_234_567.0), table::text_width("-0000000,,") + 16.0);
        let mut chart = json!({"encoding":{"y":{"field":"n","type":"Q","title":null}},
            "data":{"values":[{"n":1}]}, "transform":[{"calculate":"1","as":"n"}]});
        assert_eq!(y_axes(&chart, false, &Work::new()), (80.0, 0.0));
        chart["encoding"]["y"]["axis"] = json!({"labelExpr":"datum.label"});
        assert_eq!(y_axes(&chart, false, &Work::new()), (196.0, 0.0));
        let chart = json!({
            "resolve":{"scale":{"y":"independent"}},
            "layer":[
                {"encoding":{"y":{"field":"a","title":null}}},
                {"encoding":{"y":{"field":"b","title":"B"}}},
                {"encoding":{"y":{"field":"c","axis":null}}}
            ]
        });
        assert_eq!(y_axes(&chart, false, &Work::new()), (196.0, 220.0));
    }

    #[test]
    fn step_height_controls_y_title_wrapping() {
        let title = "WWW WWW WWW WWW WWW WWW";
        let mut chart = json!({"height":{"step":150}, "data":{"values":[{"y":"a"},{"y":"b"}]},
            "encoding":{"y":{"field":"y","title":title}}});
        fit(&mut chart);
        assert_eq!(chart["encoding"]["y"]["title"], title);
    }

    #[test]
    fn exact_plot_width_keeps_level_names_and_centered_titles() {
        // Five ellipses take 70 px. The title uses the whole plot, and a
        // single label fits at 78 px with its 8 px gap.
        let mut chart = json!({"width":102, "encoding":{"x":{"field":"a","title":"……………"}}});
        fit(&mut chart);
        assert!(chart["config"]["axisX"].get("titleAnchor").is_none());
        for (plot, keep) in [(78.0, true), (77.0, false)] {
            let mut chart = json!({"encoding":{"x":{"datum":"……………","axis":{"labelAngle":0}}}});
            let work = Work::new();
            work.views.set(1);
            stand_names(&mut chart, plot, &work);
            assert_eq!(chart.pointer("/encoding/x/axis/labelAngle").is_some(), keep);
        }
        for (orient, anchor) in [(None, "end"), (Some("right"), "start")] {
            let mut chart = json!({"width":102, "encoding":{"x":{"field":"n","title":"………………"}}});
            if let Some(side) = orient {
                chart["encoding"]["y"] = json!({"field":"y","axis":{"orient":side}});
            }
            fit(&mut chart);
            assert_eq!(chart["config"]["axisX"]["titleAnchor"], anchor);
        }
    }

    #[test]
    fn legend_uses_the_space_on_each_side() {
        // A 70 px name needs 90 px with the symbol. Two entries need 190 px.
        let legend = |space: [f64; 3], title: &str| {
            let mut chart = json!({"encoding":{"color":{"datum":"……………","title":title}}});
            fit_legends(&mut chart, space, &Work::new());
            chart["config"]["legend"].clone()
        };
        for (space, title, columns, anchor, room) in [
            ([20.0, 190.0, 0.0], "", 2, "start", 190.0),
            ([20.0, 189.0, 0.0], "", 1, "start", 189.0),
            ([20.0, 90.0, 0.0], "", 1, "start", 90.0),
            ([20.0, 89.0, 0.0], "", 1, "end", 109.0),
            ([10.0, 64.0, 10.0], "", 1, "end", 74.0),
            ([0.0, 64.0, 10.0], "", 1, "start", 74.0),
            ([20.0, 98.0, 0.0], "…………………", 1, "start", 98.0),
            ([20.0, 97.0, 0.0], "…………………", 1, "end", 117.0),
            ([5.0, 90.0, 5.0], "…………………", 1, "start", 95.0),
        ] {
            let config = legend(space, title);
            assert_eq!(config["columns"], columns);
            assert_eq!(config["layout"]["bottom"]["anchor"], anchor);
            assert_eq!(config["titleLimit"], room);
        }
        for (orient, plot) in [("right", 210.0), ("top-left", 90.0)] {
            let mut chart = json!({"encoding":{"color":{"datum":"……………","legend":{"orient":orient}}}});
            fit_legends(&mut chart, [0.0, plot, 0.0], &Work::new());
            assert_eq!(chart["encoding"]["color"]["legend"]["orient"], orient);
        }
    }
}
