// Use the same renderer crate and build configuration as the benchmark.
include!("renderer.rs");

pub use {
    chart::fit,
    table::{escape, is_number, svg, text_width, width, wrap_words, MIN_TEXT, SIZE},
    theme::{colour, mermaid_classes, text_font, MERMAID, VEGA_LITE},
};
