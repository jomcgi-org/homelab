//! Seeded fuzz tests for the text, number and byte interfaces of the engine.
//!
//! Each test uses a fixed seed, so every build runs the same cases and a failure
//! repeats. Where possible, a second and simpler calculation in this file gives
//! the expected answer. Each test also counts accepted and refused cases, so that
//! a generator which reaches only one side fails.

use clinical_calc::engine::CalculatorRegistry;
use clinical_calc::json::{self, Value, MAX_DEPTH};
use clinical_calc::rational::{Rational, RationalError, MAX_DECIMAL_PLACES, MAX_INTEGER_DIGITS};
use clinical_calc::wasm_abi::{evaluate_response, MAX_INPUT_BYTES};
use std::cmp::Ordering;
use std::fmt::Debug;

// ---------------------------------------------------------------- the tools

/// SplitMix64, a small generator with a fixed sequence for each seed.
struct SplitMix64(u64);

impl SplitMix64 {
    fn next(&mut self) -> u64 {
        self.0 = self.0.wrapping_add(0x9E37_79B9_7F4A_7C15);
        let mut z = self.0;
        z = (z ^ (z >> 30)).wrapping_mul(0xBF58_476D_1CE4_E5B9);
        z = (z ^ (z >> 27)).wrapping_mul(0x94D0_49BB_1331_11EB);
        z ^ (z >> 31)
    }

    /// Returns a whole number from 0 to `count - 1`.
    fn below(&mut self, count: usize) -> usize {
        (self.next() % count as u64) as usize
    }

    /// Returns a whole number from `low` to `high`, both included.
    fn between(&mut self, low: i128, high: i128) -> i128 {
        low + i128::from(self.next()) % (high - low + 1)
    }

    /// Returns true in one of `count` cases.
    fn one_in(&mut self, count: usize) -> bool {
        self.below(count) == 0
    }

    fn pick<T: Copy>(&mut self, items: &[T]) -> T {
        items[self.below(items.len())]
    }

    fn bits(&mut self) -> u128 {
        u128::from(self.next()) << 64 | u128::from(self.next())
    }
}

/// Prints the case if the test panics while it runs.
struct Case<'a>(&'a dyn Debug);

impl Drop for Case<'_> {
    fn drop(&mut self) {
        if std::thread::panicking() {
            let text: String = format!("{:?}", self.0).chars().take(4_000).collect();
            eprintln!("the failed case: {text}");
        }
    }
}

/// Returns random text of up to `longest` tokens.
fn text_of(random: &mut SplitMix64, tokens: &[&str], longest: usize) -> String {
    let count = random.below(longest + 1);
    (0..count).map(|_| random.pick(tokens)).collect()
}

fn any_char(random: &mut SplitMix64) -> char {
    let (low, high) = random.pick(&[
        (0x20, 0x7E),
        (0x20, 0x7E),
        (0, 0x1F),
        (0x7F, 0x7FF),
        (0x800, 0xFFFF),
        (0x1_0000, 0x10_FFFF),
    ]);
    // A surrogate is not a character.
    char::from_u32(random.between(low, high) as u32).unwrap_or('\u{FFFD}')
}

fn any_text(random: &mut SplitMix64, longest: usize) -> String {
    let count = random.below(longest + 1);
    (0..count).map(|_| any_char(random)).collect()
}

/// Makes one to four small changes to `text`.
fn mutate(random: &mut SplitMix64, text: &str, tokens: &[&str]) -> String {
    let mut chars: Vec<char> = text.chars().collect();
    for _ in 0..=random.below(4) {
        let at = random.below(chars.len() + 1);
        let end = (at + random.below(8)).min(chars.len());
        match random.below(6) {
            0 => drop(chars.drain(at..end)),
            1 => chars.truncate(at),
            2 => {
                let copy = chars[at..end].to_vec();
                chars.splice(at..at, copy);
            }
            3 => {
                let c = any_char(random);
                chars.splice(at..end, [c]);
            }
            4 => {
                let token = random.pick(tokens);
                chars.splice(at..end, token.chars());
            }
            _ => {
                let token = random.pick(tokens);
                chars.splice(at..at, token.chars());
            }
        }
    }
    chars.into_iter().collect()
}

// --------------------------------------------------------------------- JSON

const JSON_TOKENS: [&str; 57] = [
    "{", "}", "[", "]", ":", ",", "\"", "\\", " ", "\n", "\t", "\r", "null", "true", "false",
    "nul", "True", "0", "00", "01", "-", "-0", "+1", "1", "9", ".", ".5", "1.", "1.0", "e", "E",
    "1e5", "1E-5", "1e+", "NaN", "Infinity", "\"a\"", "\"a\":", "{\"a\":1,\"a\":2}", "\\u",
    "\\u0000", "\\u0061", "\\ud83d", "\\ude00", "\\ud83d\\ude00", "\\ude00\\ud83d", "\\uD800",
    "\\udfff", "\\ue000", "\\u12", "\\x", "\\/", "\u{0}", "\u{1f}", "\u{feff}", "\u{2028}", "£😀",
];

/// Parses `text`, and checks that an accepted value survives both writers.
fn accepts_json(text: &str) -> bool {
    let _case = Case(&text);
    match json::parse(text) {
        Ok(value) => {
            assert_eq!(json::parse(&value.to_string()).as_ref(), Ok(&value));
            assert_eq!(json::parse(&value.to_pretty_string()).as_ref(), Ok(&value));
            true
        }
        Err(message) => {
            assert!(!message.is_empty());
            false
        }
    }
}

fn digits(random: &mut SplitMix64, longest: usize) -> String {
    let count = 1 + random.below(longest);
    (0..count)
        .map(|_| char::from(b'0' + random.below(10) as u8))
        .collect()
}

fn any_number(random: &mut SplitMix64) -> String {
    let mut text = random.pick(&["", "-"]).to_owned();
    let whole = digits(random, 40);
    text += match whole.trim_start_matches('0') {
        "" => "0",
        whole => whole,
    };
    if random.one_in(2) {
        text = text + "." + &digits(random, 40);
    }
    if random.one_in(3) {
        text = text + random.pick(&["e", "E", "e+", "E-"]) + &digits(random, 4);
    }
    text
}

fn any_value(random: &mut SplitMix64, depth: usize) -> Value {
    let kinds = if depth == 0 { 4 } else { 6 };
    match random.below(kinds) {
        0 => Value::Null,
        1 => Value::Bool(random.one_in(2)),
        2 => Value::Number(any_number(random)),
        3 => Value::String(any_text(random, 12)),
        4 => {
            let count = random.below(5);
            Value::array((0..count).map(|_| any_value(random, depth - 1)))
        }
        _ => {
            let mut pairs: Vec<(String, Value)> = Vec::new();
            for _ in 0..random.below(5) {
                let key = any_text(random, 4);
                if pairs.iter().all(|(existing, _)| *existing != key) {
                    pairs.push((key, any_value(random, depth - 1)));
                }
            }
            Value::Object(pairs)
        }
    }
}

#[test]
fn json_text_never_panics_and_round_trips() {
    let mut random = SplitMix64(0x6A73_6F6E_0001);
    let mut accepted = 0;
    let mut refused = 0;
    for _ in 0..20_000 {
        accepts_json(&any_text(&mut random, 40));
        accepts_json(&text_of(&mut random, &JSON_TOKENS, 12));

        let value = any_value(&mut random, 4);
        let text = match random.one_in(2) {
            true => value.to_string(),
            false => value.to_pretty_string(),
        };
        match accepts_json(&mutate(&mut random, &text, &JSON_TOKENS)) {
            true => accepted += 1,
            false => refused += 1,
        }
    }
    assert!(accepted > 1_000 && refused > 1_000, "{accepted} {refused}");
}

#[test]
fn every_json_value_survives_both_writers() {
    let mut random = SplitMix64(0x6A73_6F6E_0002);
    for _ in 0..20_000 {
        let value = any_value(&mut random, 5);
        let _case = Case(&value);
        let compact = value.to_string();
        assert_eq!(json::parse(&compact).as_ref(), Ok(&value));
        assert_eq!(json::parse(&value.to_pretty_string()).as_ref(), Ok(&value));
        // A second document after the first one is never ignored.
        assert!(json::parse(&format!("{compact} {compact}")).is_err());
    }
}

#[test]
fn json_nesting_stops_at_the_limit() {
    let mut random = SplitMix64(0x6A73_6F6E_0003);
    for _ in 0..2_000 {
        let depth = random.between(0, 2 * MAX_DEPTH as i128) as usize;
        let mut value = Value::count(1);
        for _ in 0..depth {
            value = match random.one_in(2) {
                true => Value::array([value]),
                false => Value::object([("k", value)]),
            };
        }
        assert_eq!(accepts_json(&value.to_string()), depth <= MAX_DEPTH);
        assert_eq!(accepts_json(&value.to_pretty_string()), depth <= MAX_DEPTH);
    }
}

#[test]
fn json_unicode_escapes_agree_with_utf_16() {
    let mut random = SplitMix64(0x6A73_6F6E_0004);
    let mut accepted = 0;
    let mut refused = 0;
    for _ in 0..20_000 {
        let count = 1 + random.below(4);
        let units: Vec<u16> = (0..count)
            .map(|_| {
                let (low, high) = random.pick(&[
                    (0xD800, 0xDBFF),
                    (0xDC00, 0xDFFF),
                    (0xD7FE, 0xD801),
                    (0xDBFE, 0xDC01),
                    (0xDFFE, 0xE001),
                    (0, 0xFFFF),
                ]);
                random.between(low, high) as u16
            })
            .collect();
        let escapes: String = units
            .iter()
            .map(|unit| match random.one_in(2) {
                true => format!("\\u{unit:04x}"),
                false => format!("\\u{unit:04X}"),
            })
            .collect();
        let text = format!("\"{escapes}\"");
        let _case = Case(&text);
        let expected = String::from_utf16(&units).ok().map(Value::String);
        assert_eq!(json::parse(&text).ok(), expected);
        match accepts_json(&text) {
            true => accepted += 1,
            false => refused += 1,
        }
    }
    assert!(accepted > 1_000 && refused > 1_000, "{accepted} {refused}");
}

/// The number grammar of RFC 8259, written a second time.
fn is_json_number(text: &str) -> bool {
    let all_digits = |part: &str| !part.is_empty() && part.bytes().all(|b| b.is_ascii_digit());
    let text = text.strip_prefix('-').unwrap_or(text);
    let (mantissa, exponent) = match text.split_once(['e', 'E']) {
        Some((mantissa, exponent)) => (mantissa, Some(exponent)),
        None => (text, None),
    };
    let (whole, decimals) = match mantissa.split_once('.') {
        Some((whole, decimals)) => (whole, Some(decimals)),
        None => (mantissa, None),
    };
    all_digits(whole)
        && (whole == "0" || !whole.starts_with('0'))
        && decimals.map_or(true, all_digits)
        && exponent.map_or(true, |e| all_digits(e.strip_prefix(['+', '-']).unwrap_or(e)))
}

#[test]
fn json_numbers_follow_the_grammar_and_keep_their_text() {
    let mut random = SplitMix64(0x6A73_6F6E_0005);
    let tokens = ["0", "0", "1", "7", "-", "+", ".", "e", "E"];
    let mut accepted = 0;
    for _ in 0..50_000 {
        let text = match random.one_in(4) {
            true => any_number(&mut random),
            false => text_of(&mut random, &tokens, 7),
        };
        let _case = Case(&text);
        let expected = is_json_number(&text).then(|| Value::Number(text.clone()));
        accepted += usize::from(expected.is_some());
        assert_eq!(json::parse(&text).ok(), expected);
    }
    assert!((1_000..49_000).contains(&accepted), "{accepted}");
}

#[test]
fn json_refuses_every_duplicate_key() {
    let mut random = SplitMix64(0x6A73_6F6E_0006);
    for _ in 0..5_000 {
        let key = any_text(&mut random, 6);
        let mut other = any_text(&mut random, 6);
        if other == key {
            other.push('x');
        }
        // The second spelling has only escapes, but it is the same key.
        let escaped: String = key.encode_utf16().map(|u| format!("\\u{u:04x}")).collect();
        let quoted = Value::string(&key);
        let other = Value::string(other);
        assert!(accepts_json(&format!("{{{quoted}:1,{other}:2}}")));
        assert!(!accepts_json(&format!(
            "{{{quoted}:1,{other}:2,\"{escaped}\":1}}"
        )));
    }
}

// ----------------------------------------------------------------- Rational

fn gcd(mut a: u128, mut b: u128) -> u128 {
    while b != 0 {
        (a, b) = (b, a % b);
    }
    a
}

/// Returns the 256-bit product of `a` and `b` as its high and low halves.
fn wide(a: u128, b: u128) -> (u128, u128) {
    let half = |x: u128| (x >> 64, x & u128::from(u64::MAX));
    let ((a1, a0), (b1, b0)) = (half(a), half(b));
    let (carry, low) = half(a0 * b0);
    let (carry1, middle) = half(a1 * b0 + carry);
    let (carry2, middle) = half(a0 * b1 + middle);
    (a1 * b1 + carry1 + carry2, middle << 64 | low)
}

/// Compares two fractions with 256-bit cross multiplication.
fn wide_cmp(a: Rational, b: Rational) -> Ordering {
    let left = wide(a.numerator().unsigned_abs(), b.denominator() as u128);
    let right = wide(b.numerator().unsigned_abs(), a.denominator() as u128);
    match (a.numerator() < 0, b.numerator() < 0) {
        (false, false) => left.cmp(&right),
        (true, true) => right.cmp(&left),
        (true, false) => Ordering::Less,
        (false, true) => Ordering::Greater,
    }
}

fn assert_normal(value: Rational) {
    assert!(value.denominator() > 0);
    let divisor = gcd(
        value.numerator().unsigned_abs(),
        value.denominator().unsigned_abs(),
    );
    assert_eq!(divisor, 1, "{value} is not in lowest terms");
}

/// Returns a number from the full range of `i128`, often at an edge.
fn any_i128(random: &mut SplitMix64) -> i128 {
    match random.below(4) {
        0 => random.pick(&[
            i128::MIN,
            i128::MIN + 1,
            i128::MAX,
            i128::MAX - 1,
            i128::MAX / 100,
            i128::MAX / 100 + 1,
            0,
            1,
            -1,
            100,
            // 2^64, the largest prime below it, and the prime 2^89 - 1.
            1 << 64,
            (1 << 64) - 59,
            (1 << 89) - 1,
            10_i128.pow(38),
            10_i128.pow(38) - 1,
        ]),
        1 => random.between(-20, 20),
        // Every bit length is equally probable.
        2 => (random.bits() >> random.below(128)) as i128,
        _ => -((random.bits() >> (1 + random.below(127))) as i128),
    }
}

fn any_rational(random: &mut SplitMix64) -> Rational {
    loop {
        if let Ok(value) = Rational::new(any_i128(random), any_i128(random)) {
            return value;
        }
    }
}

#[test]
fn a_new_fraction_is_equal_and_in_lowest_terms() {
    let mut random = SplitMix64(0x7261_7469_0001);
    for _ in 0..50_000 {
        let pair = (any_i128(&mut random), any_i128(&mut random));
        let _case = Case(&pair);
        let (num, den) = pair;
        match Rational::new(num, den) {
            Ok(value) => {
                assert_normal(value);
                assert_eq!(
                    wide(num.unsigned_abs(), value.denominator() as u128),
                    wide(value.numerator().unsigned_abs(), den.unsigned_abs())
                );
                let negative = num != 0 && (num < 0) != (den < 0);
                assert_eq!(value.numerator() < 0, negative);
            }
            Err(RationalError::DivisionByZero) => assert_eq!(den, 0),
            Err(error) => {
                assert_eq!(error, RationalError::Overflow);
                assert!(den != 0 && (num == i128::MIN || den == i128::MIN));
            }
        }
    }
}

#[test]
fn the_order_of_fractions_is_exact_and_total() {
    let mut random = SplitMix64(0x7261_7469_0002);
    let mut overflows = 0;
    for _ in 0..20_000 {
        let a = any_rational(&mut random);
        // Often a very close neighbour, so that the first whole parts are equal.
        let b = match random.one_in(2) {
            true => Rational::new(a.numerator().saturating_sub(1), a.denominator()).unwrap_or(a),
            false => any_rational(&mut random),
        };
        let c = any_rational(&mut random);
        let mut values = [a, b, c];
        let _case = Case(&(a, b, c));
        for x in values {
            assert_eq!(x.cmp(&x), Ordering::Equal);
            for y in values {
                assert_eq!(x.cmp(&y), wide_cmp(x, y));
                assert_eq!(x.cmp(&y), y.cmp(&x).reverse());
                assert_eq!(x.cmp(&y) == Ordering::Equal, x == y);
                let product = x.numerator().checked_mul(y.denominator());
                overflows += usize::from(product.is_none());
            }
        }
        values.sort();
        assert!(values[0] <= values[1] && values[1] <= values[2] && values[0] <= values[2]);
    }
    assert!(overflows > 1_000, "{overflows}");
}

#[test]
fn arithmetic_at_the_edges_is_exact_or_an_error() {
    let mut random = SplitMix64(0x7261_7469_0003);
    let (mut exact, mut overflowed) = (0, 0);
    for _ in 0..50_000 {
        let a = any_rational(&mut random);
        let b = any_rational(&mut random);
        let _case = Case(&(a, b));
        let results = [a.add(b), a.sub(b), a.mul(b), a.div(b)];
        for result in results {
            match result {
                Ok(value) => {
                    assert_normal(value);
                    exact += 1;
                }
                Err(RationalError::DivisionByZero) => {
                    assert!(b == Rational::ZERO && result == results[3]);
                }
                Err(error) => {
                    assert_eq!(error, RationalError::Overflow);
                    overflowed += 1;
                }
            }
        }
        let [sum, difference, product, quotient] = results;
        assert_eq!(sum, b.add(a));
        assert_eq!(product, b.mul(a));
        assert_eq!(
            quotient == Err(RationalError::DivisionByZero),
            b == Rational::ZERO
        );
        if let Ok(sum) = sum {
            assert_eq!(sum.cmp(&a), b.cmp(&Rational::ZERO));
            if let Ok(back) = sum.sub(b) {
                assert_eq!(back, a);
            }
        }
        if let Ok(difference) = difference {
            assert_eq!(difference.cmp(&Rational::ZERO), a.cmp(&b));
            if let Ok(back) = difference.add(b) {
                assert_eq!(back, a);
            }
        }
        if let (Ok(product), true) = (product, b != Rational::ZERO) {
            if let Ok(back) = product.div(b) {
                assert_eq!(back, a);
            }
        }
        if let Ok(quotient) = quotient {
            if let Ok(back) = quotient.mul(b) {
                assert_eq!(back, a);
            }
        }
    }
    assert!(exact > 1_000 && overflowed > 1_000, "{exact} {overflowed}");
}

#[test]
fn arithmetic_on_small_fractions_agrees_with_school_arithmetic() {
    let mut random = SplitMix64(0x7261_7469_0004);
    let limit = 1 << 40;
    for _ in 0..20_000 {
        let (a, c) = (random.between(-limit, limit), random.between(-limit, limit));
        let (b, d) = (random.between(1, limit), random.between(1, limit));
        let _case = Case(&(a, b, c, d));
        let (x, y) = (Rational::new(a, b).unwrap(), Rational::new(c, d).unwrap());
        assert_eq!(x.add(y), Rational::new(a * d + c * b, b * d));
        assert_eq!(x.sub(y), Rational::new(a * d - c * b, b * d));
        assert_eq!(x.mul(y), Rational::new(a * c, b * d));
        assert_eq!(x.div(y), Rational::new(a * d, b * c));
    }
}

/// Reads the text of a volume, such as `-0.33`, as a sign and hundredths.
fn hundredths(text: &str) -> (bool, u128) {
    let (negative, text) = match text.strip_prefix('-') {
        Some(rest) => (true, rest),
        None => (false, text),
    };
    let (whole, decimals) = text.split_once('.').expect("two decimal places");
    assert_eq!(decimals.len(), 2);
    let whole: u128 = whole.parse().unwrap();
    (negative, whole * 100 + decimals.parse::<u128>().unwrap())
}

#[test]
fn two_decimal_places_bracket_the_exact_value() {
    let mut random = SplitMix64(0x7261_7469_0005);
    let mut exact = 0;
    for _ in 0..50_000 {
        let value = any_rational(&mut random);
        let _case = Case(&value);
        let Some(scaled) = value.numerator().checked_mul(100) else {
            assert_eq!(value.floor_hundredths(), Err(RationalError::Overflow));
            assert_eq!(value.ceil_hundredths(), Err(RationalError::Overflow));
            continue;
        };
        let (scaled, den) = (scaled.unsigned_abs(), value.denominator() as u128);
        let (floor_negative, floor) = hundredths(&value.floor_hundredths().unwrap());
        let (ceil_negative, ceil) = hundredths(&value.ceil_hundredths().unwrap());
        // The floor is cut towards zero, and the ceiling is away from zero.
        let hidden = scaled
            .checked_sub(floor * den)
            .expect("the floor is too large");
        assert!(hidden < den, "the floor is 0.01 or more from the value");
        assert_eq!(ceil, floor + u128::from(hidden > 0));
        assert_eq!(floor_negative, value.numerator() < 0 && floor > 0);
        assert_eq!(ceil_negative, value.numerator() < 0 && ceil > 0);
        exact += 1;
    }
    assert!((1_000..49_000).contains(&exact), "{exact}");
}

#[test]
fn exact_decimal_text_is_complete_and_round_trips() {
    let mut random = SplitMix64(0x7261_7469_0006);
    let (mut printed, mut endless, mut read_back) = (0, 0, 0);
    for _ in 0..50_000 {
        let value = match random.below(3) {
            0 => any_rational(&mut random),
            1 => {
                let den = 10_i128.pow(random.below(39) as u32);
                Rational::new(any_i128(&mut random), den).unwrap()
            }
            _ => Rational::new(random.between(0, 2_000_000_000_000_000), 1_000_000).unwrap(),
        };
        let _case = Case(&value);
        let den = value.denominator() as u128;
        let text = value.to_exact_decimal();
        // There is a text if, and only if, 38 decimal places are sufficient.
        assert_eq!(text.is_some(), 10_u128.pow(38) % den == 0);
        let Some(text) = text else {
            endless += 1;
            continue;
        };
        printed += 1;
        let size = value.numerator().unsigned_abs();
        let digits = text.strip_prefix('-').unwrap_or(&text);
        assert_eq!(text.starts_with('-'), value.numerator() < 0);
        let (whole, decimals) = digits.split_once('.').unwrap_or((digits, ""));
        assert_eq!(whole.parse(), Ok(size / den));
        assert!(!decimals.ends_with('0') && !digits.ends_with('.'));
        let part: u128 = format!("0{decimals}").parse().unwrap();
        let scale = 10_u128.pow(decimals.len() as u32);
        assert_eq!(wide(part, den), wide(size % den, scale));

        let short = (whole == "0" || whole.len() <= MAX_INTEGER_DIGITS)
            && decimals.len() <= MAX_DECIMAL_PLACES;
        let expected = match (value.numerator() < 0, short) {
            (true, _) => Err(RationalError::Negative),
            (false, true) => Ok(value),
            (false, false) => Err(RationalError::TooManyDigits),
        };
        assert_eq!(Rational::parse_decimal(&text), expected);
        read_back += usize::from(expected.is_ok());
    }
    assert!(printed > 1_000 && endless > 1_000 && read_back > 1_000);
}

#[test]
fn decimal_text_is_read_exactly_or_refused() {
    let mut random = SplitMix64(0x7261_7469_0007);
    let (mut accepted, mut refused) = (0, 0);
    for _ in 0..50_000 {
        let zeros = |random: &mut SplitMix64| match random.below(20) {
            0 => "0".repeat(random.below(3_000)),
            _ => "0".repeat(random.below(3)),
        };
        // Up to three digits more than each limit.
        let whole = digits(&mut random, MAX_INTEGER_DIGITS + 3);
        let decimals = digits(&mut random, MAX_DECIMAL_PLACES + 3);
        let padded_whole = zeros(&mut random) + &whole;
        let padded_decimals = decimals.clone() + &zeros(&mut random);
        let with_point = random.one_in(2);
        let negative = random.one_in(10);
        let spaces = ["", "", " ", "\t\n", "\u{a0}", "\u{3000}"];
        let text = format!(
            "{}{}{padded_whole}{}{}",
            random.pick(&spaces),
            if negative { "-" } else { "" },
            if with_point {
                format!(".{padded_decimals}")
            } else {
                String::new()
            },
            random.pick(&spaces),
        );
        let _case = Case(&text);

        let whole = whole.trim_start_matches('0');
        let decimals = match with_point {
            true => decimals.trim_end_matches('0'),
            false => "",
        };
        let expected = if negative {
            Err(RationalError::Negative)
        } else if whole.len() > MAX_INTEGER_DIGITS || decimals.len() > MAX_DECIMAL_PLACES {
            Err(RationalError::TooManyDigits)
        } else {
            let micro: i128 = format!("0{whole}{decimals:0<6}").parse().unwrap();
            Rational::new(micro, 1_000_000)
        };
        assert_eq!(Rational::parse_decimal(&text), expected);
        match expected {
            Ok(_) => accepted += 1,
            Err(_) => refused += 1,
        }
    }
    assert!(accepted > 1_000 && refused > 1_000, "{accepted} {refused}");
}

#[test]
fn text_that_is_not_a_plain_decimal_is_refused() {
    let mut random = SplitMix64(0x7261_7469_0008);
    let tokens = [
        "0", "7", "42", "999999999", "000000", ".", "..", "-", "+", " ", "\u{a0}", "\u{0667}",
        "\u{ff11}", "\u{1d7cf}", ",", "_", "e", "E3", "0x", "NaN", "inf", "/", "%", "\0", "٫",
    ];
    let mut accepted = 0;
    for round in 0..50_000 {
        let text = match round % 3 {
            0 => any_text(&mut random, 12),
            1 => text_of(&mut random, &tokens, 5),
            _ => {
                let number = digits(&mut random, 9) + "." + &digits(&mut random, 6);
                mutate(&mut random, &number, &tokens)
            }
        };
        let _case = Case(&text);
        let result = Rational::parse_decimal(&text);
        let plain = text.trim();
        let (whole, decimals) = plain.split_once('.').unwrap_or((plain, "0"));
        let all_digits = |s: &str| !s.is_empty() && s.bytes().all(|b| b.is_ascii_digit());
        let is_plain = all_digits(whole) && all_digits(decimals);
        match result {
            Ok(value) => {
                assert!(is_plain);
                assert_normal(value);
                assert!(value.numerator() >= 0);
                assert!(value < Rational::from_int(10_i128.pow(MAX_INTEGER_DIGITS as u32)));
                accepted += 1;
            }
            Err(error) => assert_eq!(is_plain, error == RationalError::TooManyDigits),
        }
    }
    assert!((1_000..49_000).contains(&accepted), "{accepted}");
}

// ----------------------------------------------- bytes in, JSON answer out

const ID: &str = "local_anaesthetic";
const MICRO: i128 = 1_000_000;

/// Each drug at each strength: the id, the maximum mg/kg, the strength as text
/// and in thousandths of 1%. The formulary, written a second time.
const AGENTS: [(&str, i128, &str, i128); 9] = [
    ("lidocaine", 3, "1", 1000),
    ("lidocaine", 3, "2", 2000),
    ("lidocaine_with_adrenaline", 7, "1", 1000),
    ("lidocaine_with_adrenaline", 7, "2", 2000),
    ("levobupivacaine", 2, "0.1", 100),
    ("levobupivacaine", 2, "0.125", 125),
    ("levobupivacaine", 2, "0.25", 250),
    ("levobupivacaine", 2, "0.5", 500),
    ("ropivacaine", 3, "0.2", 200),
];

const ERROR_CODES: [&str; 7] = [
    "invalid_input",
    "invalid_weight",
    "unknown_drug",
    "invalid_concentration",
    "invalid_volume",
    "inconsistent_history",
    "unknown_calculator",
];

fn member<'a>(value: &'a Value, key: &str) -> &'a Value {
    value
        .get(key)
        .unwrap_or_else(|| panic!("the answer has no {key}"))
}

fn member_text<'a>(value: &'a Value, key: &str) -> &'a str {
    member(value, key)
        .as_str()
        .unwrap_or_else(|| panic!("{key} is not a string"))
}

fn member_bool(value: &Value, key: &str) -> bool {
    member(value, key)
        .as_bool()
        .unwrap_or_else(|| panic!("{key} is not a boolean"))
}

/// Sends bytes to the engine, and checks everything that is true for each answer.
///
/// No request of this length can overflow 128 bits, so `arithmetic_overflow` fails.
fn evaluate(registry: &CalculatorRegistry, id: &[u8], input: &[u8]) -> Result<Value, String> {
    let request = String::from_utf8_lossy(input);
    let _case = Case(&(String::from_utf8_lossy(id), &request));
    let text = evaluate_response(registry, id, input);
    let answer = json::parse(&text).expect("the answer is JSON");
    assert!(matches!(answer, Value::Object(_)));
    if !member_bool(&answer, "ok") {
        assert!(answer.get("result").is_none());
        let error = member(&answer, "error");
        assert!(!member_text(error, "message").is_empty());
        let field = member(error, "field");
        assert!(*field == Value::Null || field.as_str().is_some());
        let code = member_text(error, "code");
        assert!(ERROR_CODES.contains(&code), "unexpected code {code}");
        return Err(code.to_owned());
    }

    assert!(answer.get("error").is_none());
    let result = member(&answer, "result");
    assert_eq!(member_text(result, "calculator_id"), ID);
    for key in [
        "calculator_version",
        "weight_kg",
        "used_fraction_exact",
        "remaining_fraction_exact",
        "percent_used",
        "percent_used_exact",
        "percent_remaining",
    ] {
        assert!(!member_text(result, key).is_empty(), "{key}");
    }
    assert!(member(result, "prior_doses").as_array().is_some());
    let reached = member_bool(result, "max_dose_reached");
    let status = match (reached, member_bool(result, "max_dose_exceeded")) {
        (false, false) => "below_limit",
        (true, false) => "at_limit",
        (true, true) => "exceeded",
        (false, true) => panic!("the maximum is exceeded but not reached"),
    };
    assert_eq!(member_text(result, "limit_status"), status);

    let mut strengths = 0;
    for drug in member(result, "drugs").as_array().unwrap() {
        for volume in member(drug, "concentrations").as_array().unwrap() {
            let read = |key| Rational::parse_decimal(member_text(volume, key)).unwrap();
            assert!(read("remaining_ml") <= read("max_ml"));
            assert!(!reached || member_text(volume, "remaining_ml") == "0.00");
            strengths += 1;
        }
    }
    assert_eq!(strengths, AGENTS.len());
    Ok(result.clone())
}

/// Returns `micro` millionths as a decimal, sometimes with zeros at the end.
fn decimal_text(random: &mut SplitMix64, micro: i128) -> String {
    let decimals = format!("{:06}", micro % MICRO);
    let shortest = decimals.trim_end_matches('0').len();
    let places = random.between(shortest as i128, 6) as usize;
    let point = if places == 0 { "" } else { "." };
    format!("{}{point}{}", micro / MICRO, &decimals[..places])
}

/// A request in the accepted range, in millionths of a kg and of an ml.
#[derive(Debug)]
struct Request {
    weight: i128,
    doses: Vec<(usize, i128)>,
}

impl Request {
    fn random(random: &mut SplitMix64, doses: usize) -> Self {
        let weight = match random.one_in(8) {
            true => random.pick(&[5 * MICRO, 5 * MICRO + 1, 120 * MICRO - 1, 120 * MICRO]),
            false => random.between(5 * MICRO, 120 * MICRO),
        };
        let largest = random.pick(&[10, MICRO, 20 * MICRO, 1_000_000_000 * MICRO - 1]);
        let doses = (0..doses)
            .map(|_| {
                let volume = match random.one_in(10) {
                    true => random.pick(&[1, largest]),
                    false => random.between(1, largest),
                };
                (random.below(AGENTS.len()), volume)
            })
            .collect();
        Request { weight, doses }
    }

    /// Writes the request with each number as `wrap` makes it.
    fn to_value(&self, random: &mut SplitMix64, wrap: fn(String) -> Value) -> Value {
        let mut number = |micro| wrap(decimal_text(random, micro));
        let weight = number(self.weight);
        let doses = self.doses.iter().map(|&(agent, volume)| {
            let (id, _, percent, _) = AGENTS[agent];
            Value::object([
                ("drug", Value::string(id)),
                ("concentration_percent", wrap(percent.to_owned())),
                ("volume_ml", number(volume)),
            ])
        });
        let doses = Value::array(doses);
        let mut pairs = vec![("weight_kg".to_owned(), weight)];
        if random.one_in(2) {
            let given = Value::Bool(!self.doses.is_empty());
            pairs.push(("local_anaesthetic_in_last_4_hours".to_owned(), given));
        }
        if !self.doses.is_empty() || random.one_in(2) {
            pairs.push(("prior_doses".to_owned(), doses));
        }
        Value::Object(pairs)
    }

    /// Returns the used share of one dose: `ml * mg/ml / (kg * mg/kg)`.
    ///
    /// A thousandth of 1% is 1/100 mg in each ml.
    fn dose_fraction(&self, agent: usize, volume: i128) -> Rational {
        let (_, limit, _, strength) = AGENTS[agent];
        Rational::new(volume * strength, 100 * limit * self.weight).unwrap()
    }

    /// Returns the used share: the sum of ml * mg/ml / (kg * mg/kg).
    ///
    /// A thousandth of 1% is 1/100 mg in each ml, and 42 is a multiple of each mg/kg.
    fn used_fraction(&self) -> Rational {
        let total = self.doses.iter().map(|&(agent, volume)| {
            let (_, limit, _, strength) = AGENTS[agent];
            volume * strength * (42 / limit)
        });
        Rational::new(total.sum(), 100 * 42 * self.weight).unwrap()
    }
}

fn dose_count(random: &mut SplitMix64) -> usize {
    match random.below(10) {
        0 => random.pick(&[99, 100]),
        1 => random.below(101),
        _ => random.below(7),
    }
}

#[test]
fn a_valid_request_gets_the_exact_answer_in_both_encodings() {
    let registry = CalculatorRegistry::default();
    let mut random = SplitMix64(0x7761_736D_0001);
    let mut below = 0;
    for _ in 0..4_000 {
        let doses = dose_count(&mut random);
        let request = Request::random(&mut random, doses);
        let _case = Case(&request);
        // Both texts use the same random choices.
        let mut same = SplitMix64(random.0);
        let strings = request.to_value(&mut random, Value::String).to_string();
        let numbers = request.to_value(&mut same, Value::Number).to_string();
        assert_eq!(strings.replace('"', ""), numbers.replace('"', ""));

        let result = evaluate(&registry, ID.as_bytes(), strings.as_bytes()).unwrap();
        assert_eq!(
            evaluate_response(&registry, ID.as_bytes(), strings.as_bytes()),
            evaluate_response(&registry, ID.as_bytes(), numbers.as_bytes())
        );
        let used = request.used_fraction();
        assert_eq!(
            member_text(&result, "used_fraction_exact"),
            used.to_fraction_string()
        );
        let (reached, exceeded) = (used >= Rational::ONE, used > Rational::ONE);
        assert_eq!(member_bool(&result, "max_dose_reached"), reached);
        assert_eq!(member_bool(&result, "max_dose_exceeded"), exceeded);
        let returned_doses = member(&result, "prior_doses").as_array().unwrap();
        assert_eq!(returned_doses.len(), doses);
        for (returned, &(agent, volume)) in returned_doses.iter().zip(&request.doses) {
            assert_eq!(
                member_text(returned, "fraction_of_max_exact"),
                request.dose_fraction(agent, volume).to_fraction_string()
            );
        }
        below += usize::from(used < Rational::ONE);
    }
    assert!((1_000..3_500).contains(&below), "{below}");
}

/// Makes one change to a random part of a request.
fn break_value(random: &mut SplitMix64, value: &mut Value) {
    let descend = !random.one_in(3);
    match value {
        Value::Array(items) if descend && !items.is_empty() => {
            let at = random.below(items.len());
            break_value(random, &mut items[at]);
        }
        Value::Object(pairs) if descend && !pairs.is_empty() => {
            let at = random.below(pairs.len());
            match random.below(6) {
                0 => drop(pairs.remove(at)),
                1 => {
                    let copy = pairs[at].clone();
                    pairs.push(copy);
                }
                2 => pairs.push((any_text(random, 8), any_value(random, 1))),
                3 => pairs[at].0 = any_text(random, 8),
                _ => break_value(random, &mut pairs[at].1),
            }
        }
        _ => {
            *value = match random.below(4) {
                0 => any_value(random, 2),
                1 => Value::string(random.pick(&[
                    "", " ", "0", "-1", "4.999999", "5", "120", "120.000001", "1e2", "NaN", "٧٠",
                    "0.0000001", "1000000000", "0.75", "bupivacaine", "Lidocaine", "ropivacaine",
                ])),
                2 => Value::Number(any_number(random)),
                _ => Value::Bool(random.one_in(2)),
            }
        }
    }
}

#[test]
fn a_broken_request_gets_an_answer_and_never_a_panic() {
    let registry = CalculatorRegistry::default();
    let mut random = SplitMix64(0x7761_736D_0002);
    let mut seen: Vec<String> = Vec::new();
    let mut accepted = 0;
    for _ in 0..20_000 {
        let doses = random.below(5);
        let request = Request::random(&mut random, doses);
        let wrap = random.pick(&[Value::String as fn(String) -> Value, Value::Number]);
        let mut value = request.to_value(&mut random, wrap);
        let text = match random.one_in(3) {
            true => mutate(&mut random, &value.to_string(), &JSON_TOKENS),
            false => {
                for _ in 0..=random.below(2) {
                    break_value(&mut random, &mut value);
                }
                value.to_string()
            }
        };
        match evaluate(&registry, ID.as_bytes(), text.as_bytes()) {
            Ok(_) => accepted += 1,
            Err(code) if !seen.contains(&code) => seen.push(code),
            Err(_) => {}
        }
    }
    assert!((300..19_000).contains(&accepted), "{accepted}");
    // The id is always correct here, so each other code must occur.
    assert_eq!(seen.len(), ERROR_CODES.len() - 1, "{seen:?}");
}

#[test]
fn the_limits_of_a_request_are_exact() {
    let registry = CalculatorRegistry::default();
    let mut random = SplitMix64(0x7761_736D_0003);
    let mut send = |request: &Request| {
        let text = request.to_value(&mut random, Value::String).to_string();
        evaluate(&registry, ID.as_bytes(), text.as_bytes()).err()
    };
    let refused = |code: &str| Some(code.to_owned());
    let mut cases = SplitMix64(0x7761_736D_0004);
    for doses in 0..=105 {
        let request = Request::random(&mut cases, doses);
        let expected = match doses {
            0..=100 => None,
            _ => refused("invalid_input"),
        };
        assert_eq!(send(&request), expected, "{doses} doses");
    }
    for _ in 0..2_000 {
        let limit = cases.pick(&[5 * MICRO, 120 * MICRO]);
        let distance = cases.pick(&[1, 100, 5 * MICRO]);
        let weight = limit + cases.between(-distance, distance);
        let request = Request {
            weight,
            doses: Vec::new(),
        };
        let valid = (5 * MICRO..=120 * MICRO).contains(&weight);
        let expected = match valid {
            true => None,
            false => refused("invalid_weight"),
        };
        assert_eq!(send(&request), expected, "{weight}");
    }
}

#[test]
fn raw_bytes_get_an_answer_and_never_a_panic() {
    let registry = CalculatorRegistry::default();
    let mut random = SplitMix64(0x7761_736D_0005);
    let bytes = |random: &mut SplitMix64, length: usize| -> Vec<u8> {
        (0..length).map(|_| random.next() as u8).collect()
    };
    let valid = br#"{"weight_kg":"70"}"#;
    for _ in 0..20_000 {
        let length = random.below(100);
        let mut input = bytes(&mut random, length);
        assert!(evaluate(&registry, ID.as_bytes(), &input).is_err());
        // One wrong byte in a valid request.
        input = valid.to_vec();
        let at = random.below(input.len());
        input[at] = random.next() as u8;
        let _ = evaluate(&registry, ID.as_bytes(), &input);

        let id = match random.below(3) {
            0 => bytes(&mut random, length % 20),
            1 => any_text(&mut random, 20).into_bytes(),
            _ => mutate(&mut random, ID, &JSON_TOKENS).into_bytes(),
        };
        let answer = evaluate(&registry, &id, valid);
        let expected = match std::str::from_utf8(&id) {
            Ok(ID) => None,
            Ok(_) => Some("unknown_calculator"),
            Err(_) => Some("invalid_input"),
        };
        assert_eq!(answer.err().as_deref(), expected);
    }
}

#[test]
fn the_length_limit_is_exact() {
    let registry = CalculatorRegistry::default();
    let mut random = SplitMix64(0x7761_736D_0006);
    let send = |id: &[u8], input: &[u8]| evaluate(&registry, id, input).err();
    let id = ID.as_bytes();
    let valid = br#"{"weight_kg":"70"}"#;
    assert_eq!(send(b"", valid).as_deref(), Some("unknown_calculator"));
    assert_eq!(send(id, b"").as_deref(), Some("invalid_input"));
    for length in [MAX_INPUT_BYTES - 1, MAX_INPUT_BYTES, MAX_INPUT_BYTES + 1] {
        let long = length > MAX_INPUT_BYTES;
        // A valid request with spaces up to the length.
        let mut padded = valid.to_vec();
        padded.resize(length, b' ');
        assert_eq!(send(id, &padded).is_some(), long);

        let expected = match long {
            true => "invalid_input",
            false => "unknown_calculator",
        };
        assert_eq!(send(&vec![b'x'; length], valid).as_deref(), Some(expected));

        let noise: Vec<u8> = (0..length).map(|_| random.next() as u8).collect();
        let key = format!("{{\"{}\":1}}", "\u{1}".repeat(length));
        for input in [
            &noise,
            &vec![b'['; length],
            &vec![b'"'; length],
            &vec![0; length],
            &key.as_bytes()[..length].to_vec(),
        ] {
            assert_eq!(send(id, input).as_deref(), Some("invalid_input"));
        }
    }
    // Many different keys, the slowest input for the check of duplicate keys.
    let keys: Vec<String> = (0..7_000).map(|key| format!("\"{key:x}\":0")).collect();
    let many = format!("{{{}}}", keys.join(","));
    assert!(many.len() <= MAX_INPUT_BYTES);
    assert_eq!(send(id, many.as_bytes()).as_deref(), Some("invalid_input"));
}
