// page-gif draws an HTML page with CSS animations as a looping GIF:
//
//	page-gif OUTPUT WIDTH FONT... < page.html
//
// The takumi command draws one moment of a page, so this uses its library:
//
//	page -> small samples of 7.5 s -> the loop -> images -> frames -> GIF89a
//
// The server checks the source and starts this under its limits of time and
// memory (../src/html.rs). An error ends it with no file.

use color_quant::NeuQuant;
use gif::{DisposalMethod, Encoder, Frame, Repeat};
use std::collections::BTreeMap;
use std::error::Error;
use std::process::ExitCode;
use std::sync::Arc;
use takumi::prelude::{
    Bitmap, FontResource, Fonts, FromHtmlOptions, Node, RenderOptions, StyleSheet, Viewport,
};

type Failure = Box<dyn Error + Send + Sync>;

// The server reads these exit codes, never the text of a library error.
#[derive(Clone, Copy, Debug, PartialEq)]
enum Refusal {
    TooHigh = 20,
    NoMotion = 21,
}

impl std::fmt::Display for Refusal {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(match self {
            Self::TooHigh => "the page is too high",
            Self::NoMotion => "the page does not move",
        })
    }
}

impl Error for Refusal {}

// The time between two samples, and between two frames of a loop of 3 seconds
// or less, in milliseconds.
const STEP: usize = 50;
// The number of samples, the longest loop and the shortest time that shows that
// a loop repeats, in steps.
const SAMPLES: usize = 150;
const LONGEST: usize = 120;
const PROOF: usize = 30;
// How long the end of an animation that runs once stays, and the length of the
// GIF of a page that does not repeat, in steps.
const HOLD: usize = 20;
const CUT: usize = 60;
// The scale of a sample. SAME is the difference of a colour that a sample can
// have from an equal one, because of rounding.
const SMALL: f32 = 0.4;
const SAME: u8 = 3;

// Bounds of the GIF: the scale, each side, the images, the pixels of all images
// together (120 MB in memory) and the bytes. Discord takes 8 MiB from the bridge.
const SCALE: f32 = 2.0;
const MAX_SIDE: f32 = 1024.0;
const MAX_IMAGES: usize = 60;
const MAX_PIXELS: f32 = 30e6;
const MAX_BYTES: usize = 8 << 20;

// The part of the page's time that the GIF shows, in steps.
#[derive(Clone, Copy, Debug, PartialEq)]
struct Loop {
    start: usize,
    length: usize,
}

// find_loop returns the shortest loop after which the samples repeat, or None
// when they are all alike. Delays can come before a loop. Animations that run
// once play from the start, and the last picture stays for HOLD.
fn find_loop(alike: impl Fn(usize, usize) -> bool) -> Option<Loop> {
    // starts is the first sample from which each one is like the last one that
    // is a number of whole loops later. Like the next one is not enough: a slow
    // movement changes little in one step.
    let starts = |length: usize| {
        let differs = |at: &usize| !alike(*at, at + (SAMPLES - 1 - at) / length * length);
        (0..SAMPLES - length)
            .rev()
            .find(differs)
            .map_or(0, |at| at + 1)
    };
    let end = starts(1);
    if end == 0 {
        return None;
    }
    // Look for a repeating loop first so an infinite loop whose tail holds still
    // is not mistaken for a one-shot animation. The repeat must begin before end,
    // otherwise the proof window only compares the final still hold against itself.
    if let Some(found) = (2..=LONGEST)
        .map(|length| Loop {
            start: starts(length),
            length,
        })
        .find(|found| {
            found.start + found.length < end && found.start + found.length + PROOF <= SAMPLES
        })
    {
        return Some(found);
    }
    if end + PROOF <= SAMPLES {
        let length = (end + HOLD).min(LONGEST);
        return Some(Loop { start: 0, length });
    }
    Some(Loop {
        start: 0,
        length: CUT,
    })
}

// The colour of a pixel on a white ground.
fn opaque(pixel: &[u8; 4]) -> [u8; 3] {
    let alpha = u16::from(pixel[3]);
    let on_white = |colour: u8| (u16::from(colour) * alpha + 255 * (255 - alpha) + 127) / 255;
    [pixel[0], pixel[1], pixel[2]].map(|colour| on_white(colour) as u8)
}

fn pixels(image: &Bitmap) -> &[[u8; 4]] {
    image.as_raw().as_chunks().0
}

// changes is the frame that turns last into next: the smallest rectangle around
// the pixels that differ. The others in it are transparent, so what stands still
// does not flicker. The encoder of this takumi writes each frame whole, with
// other colours each time.
fn changes(last: Option<&Bitmap>, next: &Bitmap) -> Option<Frame<'static>> {
    let width = next.width() as usize;
    let next = pixels(next);
    let last = last.map(pixels);
    let changed = |at: usize| last.is_none_or(|last| last[at] != next[at]);
    let (mut left, mut top, mut right, mut bottom) = (width, usize::MAX, 0, 0);
    for at in (0..next.len()).filter(|at| changed(*at)) {
        let (x, y) = (at % width, at / width);
        (left, right) = (left.min(x), right.max(x + 1));
        (top, bottom) = (top.min(y), y + 1);
    }
    if right == 0 {
        return None;
    }
    let inside = || (top..bottom).flat_map(|y| (left..right).map(move |x| y * width + x));
    // At most 255 colours, and one more that is transparent.
    const CLEAR: u8 = 255;
    let mut colours: BTreeMap<[u8; 3], u8> = inside()
        .filter(|at| changed(*at))
        .map(|at| (opaque(&next[at]), 0))
        .collect();
    let mut palette = if colours.len() <= CLEAR.into() {
        for (index, (_, place)) in colours.iter_mut().enumerate() {
            *place = index as u8;
        }
        colours.keys().flatten().copied().collect()
    } else {
        let seen: Vec<u8> = inside()
            .filter(|at| changed(*at))
            .flat_map(|at| {
                let [red, green, blue] = opaque(&next[at]);
                [red, green, blue, 255]
            })
            .collect();
        // It reads each pixel of a small part, and up to one of ten of a large one.
        let sample = (seen.len() / 80_000).clamp(1, 10) as i32;
        let quantized = NeuQuant::new(sample, CLEAR.into(), &seen);
        for ([red, green, blue], place) in &mut colours {
            *place = quantized.index_of(&[*red, *green, *blue, 255]) as u8;
        }
        quantized.color_map_rgb()
    };
    palette.resize(3 * (usize::from(CLEAR) + 1), 0);
    let buffer: Vec<u8> = inside()
        .map(|at| {
            if changed(at) {
                colours[&opaque(&next[at])]
            } else {
                CLEAR
            }
        })
        .collect();
    Some(Frame {
        left: left as u16,
        top: top as u16,
        width: (right - left) as u16,
        height: (bottom - top) as u16,
        buffer: buffer.into(),
        palette: Some(palette),
        transparent: Some(CLEAR),
        dispose: DisposalMethod::Keep,
        ..Frame::default()
    })
}

// encode writes the images as a GIF without an end. ends is the time at which
// each one ends, in 10 ms.
fn encode(images: &[Bitmap], ends: impl Fn(usize) -> usize) -> Result<Vec<u8>, Failure> {
    let first = images.first().ok_or("no image")?;
    let (width, height) = (first.width() as u16, first.height() as u16);
    let mut encoder = Encoder::new(Vec::new(), width, height, &[])?;
    encoder.set_repeat(Repeat::Infinite)?;
    let mut waiting: Option<Frame> = None;
    for (n, image) in images.iter().enumerate() {
        let delay = (ends(n + 1) - ends(n)) as u16;
        let last = n.checked_sub(1).map(|last| &images[last]);
        match (changes(last, image), &mut waiting) {
            // The same picture stays longer.
            (None, Some(frame)) => frame.delay += delay,
            (None, None) => {}
            (Some(mut frame), waiting) => {
                frame.delay = delay;
                if let Some(frame) = waiting.replace(frame) {
                    encoder.write_frame(&frame)?;
                }
            }
        }
    }
    if let Some(frame) = waiting {
        encoder.write_frame(&frame)?;
    }
    Ok(encoder.into_inner()?)
}

struct Page {
    node: Node,
    stylesheet: Arc<StyleSheet>,
    fonts: Fonts,
    width: f32,
}

impl Page {
    fn new(source: &str, width: f32, fonts: Fonts) -> Result<Self, Failure> {
        let options = FromHtmlOptions::builder().document(true).build();
        let parsed = takumi::parse_html(source, options)?;
        Ok(Self {
            node: parsed.node,
            stylesheet: Arc::new(StyleSheet::parse_owned_list_loosy(parsed.css)),
            fonts,
            width,
        })
    }

    // draw returns the page at a time. Without a height in pixels, it is as high
    // as its content.
    fn draw(&self, ms: usize, scale: f32, height: Option<u32>) -> Result<Bitmap, Failure> {
        let width = (self.width * scale).round() as u32;
        let options = RenderOptions::builder()
            .viewport(Viewport::new((width, height)).with_device_pixel_ratio(scale))
            .fonts(&self.fonts)
            .node(self.node.clone())
            .stylesheet(Arc::clone(&self.stylesheet))
            .time_ms(ms as u64)
            .build();
        Ok(takumi::render(options)?)
    }

    fn draw_loop(&self, found: Loop, count: usize, scale: f32) -> Result<Vec<u8>, Failure> {
        let (start, length) = (found.start * STEP, found.length * STEP);
        let times = || (0..count).map(|n| start + n * length / count);
        let draw = |height| {
            times()
                .map(|ms| self.draw(ms, scale, height))
                .collect::<Result<Vec<_>, _>>()
        };
        let mut images = draw(None)?;
        let height = images.iter().map(Bitmap::height).max().unwrap_or(0);
        if height as f32 > MAX_SIDE {
            return Err(Refusal::TooHigh.into());
        }
        // Each frame of a GIF has the same size.
        if images.iter().any(|image| image.height() != height) {
            drop(images);
            images = draw(Some(height))?;
        }
        // Each frame ends at the nearest 10 ms.
        encode(&images, |n| (n * length + 5 * count) / (10 * count))
    }

    fn gif(&self) -> Result<Vec<u8>, Failure> {
        let samples = (0..SAMPLES)
            .map(|n| self.draw(n * STEP, SMALL, None))
            .collect::<Result<Vec<_>, _>>()?;
        let alike = |a: usize, b: usize| {
            let (a, b) = (&samples[a], &samples[b]);
            a.height() == b.height()
                && a.as_raw()
                    .iter()
                    .zip(b.as_raw())
                    .all(|(a, b)| a.abs_diff(*b) <= SAME)
        };
        let found = find_loop(alike).ok_or(Refusal::NoMotion)?;
        let count = found.length.min(MAX_IMAGES);
        let height = samples.iter().map(Bitmap::height).max().unwrap_or(0);
        drop(samples);
        // One sample pixel more, because the height of a sample is rounded.
        let height = (height + 1) as f32 / SMALL;
        let pixels = MAX_PIXELS / (count as f32 * self.width * height);
        let mut scale = SCALE.min(MAX_SIDE / height).min(pixels.sqrt());
        if scale < 1.0 {
            return Err(Refusal::TooHigh.into());
        }
        loop {
            let gif = self.draw_loop(found, count, scale)?;
            if gif.len() <= MAX_BYTES {
                return Ok(gif);
            }
            if scale <= 1.0 {
                return Err("the GIF has too many bytes".into());
            }
            scale = (scale * 0.7).max(1.0);
        }
    }
}

fn run() -> Result<(), Failure> {
    let mut args = std::env::args().skip(1);
    let output = args.next().ok_or("no output")?;
    let width = args.next().ok_or("no width")?.parse()?;
    let mut fonts = Fonts::default();
    for font in args {
        fonts.register(FontResource::new(std::fs::read(font)?))?;
    }
    let source = std::io::read_to_string(std::io::stdin())?;
    let gif = Page::new(&source, width, fonts)?.gif()?;
    Ok(std::fs::write(output, gif)?)
}

fn draw_page() -> Result<(), Failure> {
    // takumi calls itself once for each level of elements, at most 512.
    std::thread::Builder::new()
        .stack_size(16 << 20)
        .spawn(run)?
        .join()
        .map_err(|_| "the page cannot be drawn")?
}

fn main() -> ExitCode {
    match draw_page() {
        Ok(()) => ExitCode::SUCCESS,
        Err(err) => match err.downcast_ref::<Refusal>() {
            Some(reason) => ExitCode::from(*reason as u8),
            None => ExitCode::FAILURE,
        },
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    // of finds the loop of a page whose picture at each step is a number.
    fn of(picture: impl Fn(usize) -> usize) -> Option<Loop> {
        find_loop(|a, b| picture(a) == picture(b))
    }

    fn some(start: usize, length: usize) -> Option<Loop> {
        Some(Loop { start, length })
    }

    #[test]
    fn a_loop_ends_where_the_page_repeats() {
        assert_eq!(of(|_| 7), None);
        assert_eq!(of(|n| n % 16), some(0, 16));
        // Two animations of 0.4 s and 0.6 s repeat together after 1.2 s.
        assert_eq!(of(|n| n % 8 * 100 + n % 12), some(0, 24));
        assert_eq!(of(|n| n % LONGEST), some(0, LONGEST));
        // There and back.
        assert_eq!(of(|n| (n % 20).min(20 - n % 20)), some(0, 20));
        // A delay before the loop does not come back.
        assert_eq!(of(|n| if n < 9 { 99 } else { n % 10 }), some(9, 10));
        // A long still hold inside a loop does not look like a page that runs once.
        assert_eq!(
            of(|n| {
                let m = n % 100;
                if m <= 20 {
                    m
                } else if m >= 80 {
                    100 - m
                } else {
                    20
                }
            }),
            some(0, 100)
        );
    }

    #[test]
    fn a_page_without_a_loop_plays_from_its_start() {
        assert_eq!(of(|n| n.min(12)), some(0, 12 + HOLD));
        assert_eq!(of(|n| n.min(115)), some(0, LONGEST));
        assert_eq!(of(|n| n), some(0, CUT));
        assert_eq!(of(|n| n % (LONGEST + 1)), some(0, CUT));
        // A movement that is too slow for two samples is no still page.
        assert_eq!(find_loop(|a, b| a.abs_diff(b) < 9), some(0, CUT));
    }

    fn gif(source: &str) -> Result<Vec<u8>, Failure> {
        Page::new(source, 100.0, Fonts::default())?.gif()
    }

    // The size, the delays in 10 ms, and whether it repeats without an end.
    fn read(gif: &[u8]) -> ([u16; 2], Vec<u16>, bool) {
        assert!(gif.starts_with(b"GIF89a") && gif.ends_with(b";"));
        let number = |at: usize| u16::from_le_bytes([gif[at], gif[at + 1]]);
        let delays = (0..gif.len() - 8)
            .filter(|at| gif[*at..].starts_with(b"\x21\xf9\x04") && gif[at + 7] == 0)
            .map(|at| number(at + 4))
            .collect();
        let forever = b"\x21\xff\x0bNETSCAPE2.0\x03\x01\x00\x00\x00";
        let repeats = gif.windows(forever.len()).any(|part| part == forever);
        ([number(6), number(8)], delays, repeats)
    }

    const MOVE: &str = "<style>@keyframes m{to{margin-left:60px}}\
        i{display:block;width:20px;height:20px;background:red}</style>";

    #[test]
    fn a_page_becomes_a_gif_of_one_loop() {
        let page = format!("{MOVE}<i style='animation:m .8s infinite alternate'></i>");
        let (size, delays, repeats) = read(&gif(&page).unwrap());
        assert_eq!(size[0], 200);
        assert!(repeats && delays.len() > 20, "{delays:?}");
        assert_eq!(delays.iter().sum::<u16>(), 160);
    }

    fn image(raw: &[[u8; 4]]) -> Bitmap {
        Bitmap::from_raw(raw.len() as u32 / 2, 2, raw.concat()).unwrap()
    }

    const RED: [u8; 4] = [255, 0, 0, 255];
    const NONE: [u8; 4] = [0, 0, 0, 0];

    #[test]
    fn a_frame_holds_only_what_changes() {
        let one = image(&[RED, RED, RED, RED, RED, RED]);
        // The right column but one pixel, and a pixel that is half black.
        let two = image(&[RED, RED, NONE, RED, [0, 0, 0, 128], RED]);
        assert!(changes(Some(&one), &one).is_none());
        let whole = changes(None, &one).unwrap();
        assert_eq!((whole.width, whole.height, whole.left), (3, 2, 0));
        let frame = changes(Some(&one), &two).unwrap();
        let place = (frame.left, frame.top, frame.width, frame.height);
        assert_eq!(place, (1, 0, 2, 2));
        let palette = frame.palette.unwrap();
        let shown = |at: usize| {
            let index = usize::from(frame.buffer[at]);
            (index != 255).then(|| palette[3 * index..3 * index + 3].to_vec())
        };
        // White takes the place of a pixel that becomes transparent.
        let want = [None, Some(vec![255; 3]), Some(vec![127; 3]), None];
        assert_eq!([0, 1, 2, 3].map(shown), want);
    }

    #[test]
    fn a_frame_of_many_colours_stays_close_to_them() {
        let side = 64;
        let raw: Vec<_> = (0..side * side)
            .map(|at| [(at % side * 4) as u8, (at / side * 4) as u8, 90, 255])
            .collect();
        let next = Bitmap::from_raw(side, side, raw.concat()).unwrap();
        let frame = changes(None, &next).unwrap();
        let palette = frame.palette.unwrap();
        for (index, want) in frame.buffer.iter().zip(&raw) {
            assert_ne!(*index, 255);
            let at = 3 * usize::from(*index);
            for (got, want) in palette[at..at + 3].iter().zip(want) {
                assert!(got.abs_diff(*want) < 32, "{got} {want}");
            }
        }
    }

    #[test]
    fn a_picture_that_stays_is_one_frame() {
        let (one, two) = (image(&[RED; 4]), image(&[NONE; 4]));
        let images = [one.clone(), one.clone(), two.clone(), two, one];
        let (_, delays, repeats) = read(&encode(&images, |n| 5 * n).unwrap());
        assert_eq!((delays, repeats), (vec![10, 10, 5], true));
    }

    #[test]
    fn frames_have_one_height() {
        let grow = "<style>@keyframes g{to{height:90px}}</style>\
            <p style='margin:0;height:10px;background:red;animation:g 1s infinite alternate'></p>";
        let (size, delays, _) = read(&gif(grow).unwrap());
        assert!(delays.len() > 10 && size[1] > 180, "{size:?}");
    }

    #[test]
    fn a_long_loop_has_a_bounded_number_of_frames() {
        let page = format!("{MOVE}<i style='animation:m 6s linear infinite'></i>");
        let (_, delays, _) = read(&gif(&page).unwrap());
        assert!(delays.len() <= MAX_IMAGES);
        assert_eq!(delays.iter().sum::<u16>(), 600);
    }

    #[test]
    fn a_page_that_is_still_or_too_high_is_refused() {
        for (page, reason) in [
            ("<i></i>".to_string(), Refusal::NoMotion),
            ("<p>x</p>".to_string(), Refusal::NoMotion),
            (
                "<i style='animation:m 1s infinite;height:1100px'></i>".to_string(),
                Refusal::TooHigh,
            ),
        ] {
            let error = gif(&format!("{MOVE}{page}")).unwrap_err();
            assert_eq!(error.downcast_ref::<Refusal>(), Some(&reason));
        }
    }
}
