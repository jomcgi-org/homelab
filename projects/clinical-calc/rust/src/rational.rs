//! Exact fractions. No clinical value is ever a binary floating-point number.
//!
//! A [`Rational`] is a pair of `i128` integers in lowest terms with a positive
//! denominator. Each operation is exact or returns [`RationalError::Overflow`].

use std::cmp::Ordering;
use std::fmt;

/// The most digits that [`Rational::parse_decimal`] accepts before the decimal point.
pub const MAX_INTEGER_DIGITS: usize = 9;

/// The most digits that [`Rational::parse_decimal`] accepts after the decimal point.
pub const MAX_DECIMAL_PLACES: usize = 6;

/// The reason that a fraction could not be read or calculated.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum RationalError {
    /// The text is empty.
    Empty,
    /// The number has a minus sign.
    Negative,
    /// The text is not a plain decimal number such as `70` or `70.5`.
    Malformed,
    /// The number has more digits than the engine accepts.
    TooManyDigits,
    /// The denominator is zero.
    DivisionByZero,
    /// The exact result does not fit in 128 bits.
    Overflow,
}

/// An exact fraction in lowest terms, with a denominator greater than zero.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct Rational {
    num: i128,
    den: i128,
}

const fn gcd(mut a: u128, mut b: u128) -> u128 {
    while b != 0 {
        (a, b) = (b, a % b);
    }
    a
}

fn mul(a: i128, b: i128) -> Result<i128, RationalError> {
    a.checked_mul(b).ok_or(RationalError::Overflow)
}

impl Rational {
    /// The fraction 0.
    pub const ZERO: Rational = Rational { num: 0, den: 1 };

    /// The fraction 1.
    pub const ONE: Rational = Rational { num: 1, den: 1 };

    /// Creates `num / den` in lowest terms.
    pub fn new(num: i128, den: i128) -> Result<Self, RationalError> {
        if den == 0 {
            return Err(RationalError::DivisionByZero);
        }
        let divisor = gcd(num.unsigned_abs(), den.unsigned_abs());
        // Only i128::MIN has a divisor that i128 cannot hold.
        let divisor = i128::try_from(divisor).map_err(|_| RationalError::Overflow)?;
        let (num, den) = (num / divisor, den / divisor);
        if den > 0 {
            return Ok(Rational { num, den });
        }
        Ok(Rational {
            num: num.checked_neg().ok_or(RationalError::Overflow)?,
            den: den.checked_neg().ok_or(RationalError::Overflow)?,
        })
    }

    /// Creates a whole number.
    pub const fn from_int(value: i128) -> Self {
        Rational { num: value, den: 1 }
    }

    /// Creates `value / 1000` in lowest terms, for the constants of a formulary.
    pub const fn from_thousandths(value: u32) -> Self {
        let divisor = gcd(value as u128, 1000) as i128;
        Rational {
            num: value as i128 / divisor,
            den: 1000 / divisor,
        }
    }

    /// Returns the numerator in lowest terms.
    pub fn numerator(&self) -> i128 {
        self.num
    }

    /// Returns the denominator in lowest terms. It is always greater than zero.
    pub fn denominator(&self) -> i128 {
        self.den
    }

    /// Reads a plain decimal number, such as `"70"`, `"70.5"` or `"0.125"`, exactly.
    ///
    /// Spaces around the number are ignored. The function refuses a sign, an
    /// exponent, a comma, `NaN`, and a point without a digit on both sides:
    /// `.5` is easy to misread as `5`.
    pub fn parse_decimal(text: &str) -> Result<Self, RationalError> {
        let text = text.trim();
        if text.is_empty() {
            return Err(RationalError::Empty);
        }
        let (negative, digits) = match text.strip_prefix('-') {
            Some(rest) => (true, rest),
            None => (false, text),
        };
        let (whole, decimals) = match digits.split_once('.') {
            Some((_, "")) => return Err(RationalError::Malformed),
            Some(parts) => parts,
            None => (digits, ""),
        };
        let all_digits = |part: &str| part.bytes().all(|b| b.is_ascii_digit());
        if whole.is_empty() || !all_digits(whole) || !all_digits(decimals) {
            return Err(RationalError::Malformed);
        }
        if negative {
            return Err(RationalError::Negative);
        }
        let whole = whole.trim_start_matches('0');
        let decimals = decimals.trim_end_matches('0');
        if whole.len() > MAX_INTEGER_DIGITS || decimals.len() > MAX_DECIMAL_PLACES {
            return Err(RationalError::TooManyDigits);
        }
        let mut num: i128 = 0;
        let mut den: i128 = 1;
        for digit in whole.bytes() {
            num = num * 10 + i128::from(digit - b'0');
        }
        for digit in decimals.bytes() {
            num = num * 10 + i128::from(digit - b'0');
            den *= 10;
        }
        Rational::new(num, den)
    }

    /// Returns `self + other`.
    pub fn add(self, other: Self) -> Result<Self, RationalError> {
        // Dividing by the common factor first keeps the products small.
        let common = Rational::common_factor(self.den, other.den);
        let (left, right) = (other.den / common, self.den / common);
        let num = mul(self.num, left)?
            .checked_add(mul(other.num, right)?)
            .ok_or(RationalError::Overflow)?;
        Rational::new(num, mul(self.den, left)?)
    }

    /// Returns `self - other`.
    pub fn sub(self, other: Self) -> Result<Self, RationalError> {
        let num = other.num.checked_neg().ok_or(RationalError::Overflow)?;
        self.add(Rational {
            num,
            den: other.den,
        })
    }

    /// Returns `self * other`.
    pub fn mul(self, other: Self) -> Result<Self, RationalError> {
        let left = Rational::new(self.num, other.den)?;
        let right = Rational::new(other.num, self.den)?;
        Rational::new(mul(left.num, right.num)?, mul(left.den, right.den)?)
    }

    /// Returns `self / other`.
    pub fn div(self, other: Self) -> Result<Self, RationalError> {
        self.mul(Rational::new(other.den, other.num)?)
    }

    /// Returns the exact sum of `values`.
    pub fn sum(values: impl IntoIterator<Item = Self>) -> Result<Self, RationalError> {
        values
            .into_iter()
            .try_fold(Rational::ZERO, |total, value| total.add(value))
    }

    /// Reports whether the fraction is greater than zero.
    pub fn is_positive(&self) -> bool {
        self.num > 0
    }

    /// Returns the value with two decimal places, cut towards zero and never rounded up.
    ///
    /// Use it for a volume or a mass that a clinician can give.
    pub fn floor_hundredths(&self) -> Result<String, RationalError> {
        self.hundredths(false)
    }

    /// Returns the value with two decimal places, rounded away from zero.
    ///
    /// Use it for the share of the maximum dose that is already used, so that the
    /// display never understates it.
    pub fn ceil_hundredths(&self) -> Result<String, RationalError> {
        self.hundredths(true)
    }

    fn hundredths(&self, away_from_zero: bool) -> Result<String, RationalError> {
        let scaled = mul(self.num, 100)?;
        let mut cents = (scaled / self.den).unsigned_abs();
        if away_from_zero && scaled % self.den != 0 {
            cents += 1;
        }
        let sign = if self.num < 0 && cents != 0 { "-" } else { "" };
        Ok(format!("{sign}{}.{:02}", cents / 100, cents % 100))
    }

    /// Returns the exact fraction as `numerator/denominator`, for example `1/3` or `21/1`.
    pub fn to_fraction_string(&self) -> String {
        format!("{}/{}", self.num, self.den)
    }

    /// Returns the exact decimal text, or `None` if there is no exact text to give.
    ///
    /// There is none if the decimals never end (such as 1/3), or if the value
    /// needs more than 38 decimal places. 38 is the largest scale of an `i128`:
    /// 10^38 fits in 127 bits and 10^39 does not. A longer decimal that does end,
    /// such as 1/2^39, also gives `None`. The function never cuts or rounds, so
    /// use [`Rational::to_fraction_string`] when it returns `None`.
    pub fn to_exact_decimal(&self) -> Option<String> {
        let whole = (self.num / self.den).unsigned_abs();
        let rest = (self.num % self.den).unsigned_abs();
        let den = self.den.unsigned_abs();
        // The smallest power of ten that the denominator divides.
        let mut scale: u128 = 1;
        let mut places = 0;
        while scale % den != 0 {
            // The limit of 38 decimal places: see the comment of the function.
            if places == 38 {
                return None;
            }
            scale *= 10;
            places += 1;
        }
        let sign = if self.num < 0 { "-" } else { "" };
        if places == 0 {
            return Some(format!("{sign}{whole}"));
        }
        // The rest is less than the denominator, so this product is less than the scale.
        let decimals = rest * (scale / den);
        Some(format!("{sign}{whole}.{decimals:0places$}"))
    }

    fn common_factor(a: i128, b: i128) -> i128 {
        // Both denominators are positive, so their common factor fits.
        gcd(a.unsigned_abs(), b.unsigned_abs()) as i128
    }
}

impl Ord for Rational {
    /// Compares two fractions exactly. It cannot overflow, because it compares
    /// whole parts and then the reciprocals of the remainders.
    fn cmp(&self, other: &Self) -> Ordering {
        let (mut a, mut b, mut c, mut d) = (self.num, self.den, other.num, other.den);
        let mut reversed = false;
        loop {
            let order = a.div_euclid(b).cmp(&c.div_euclid(d));
            let (rest_a, rest_c) = (a.rem_euclid(b), c.rem_euclid(d));
            let order = match (order, rest_a, rest_c) {
                (Ordering::Equal, 0, 0) => return Ordering::Equal,
                (Ordering::Equal, 0, _) => Ordering::Less,
                (Ordering::Equal, _, 0) => Ordering::Greater,
                (Ordering::Equal, _, _) => {
                    (a, b, c, d) = (b, rest_a, d, rest_c);
                    reversed = !reversed;
                    continue;
                }
                (order, _, _) => order,
            };
            return if reversed { order.reverse() } else { order };
        }
    }
}

impl PartialOrd for Rational {
    fn partial_cmp(&self, other: &Self) -> Option<Ordering> {
        Some(self.cmp(other))
    }
}

impl fmt::Display for Rational {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.to_fraction_string())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn r(num: i128, den: i128) -> Rational {
        Rational::new(num, den).unwrap()
    }

    #[test]
    fn reads_decimals_exactly() {
        for (text, num, den) in [
            ("70", 70, 1),
            ("70.5", 141, 2),
            ("0.125", 1, 8),
            (" 5.0 ", 5, 1),
            ("007", 7, 1),
            ("0", 0, 1),
            ("0.000001", 1, 1_000_000),
            ("70.50000000", 141, 2),
        ] {
            assert_eq!(Rational::parse_decimal(text), Ok(r(num, den)), "{text}");
        }
    }

    #[test]
    fn refuses_text_that_is_not_a_plain_decimal() {
        for (text, error) in [
            ("", RationalError::Empty),
            ("   ", RationalError::Empty),
            ("-1", RationalError::Negative),
            ("-0", RationalError::Negative),
            ("NaN", RationalError::Malformed),
            ("inf", RationalError::Malformed),
            ("-inf", RationalError::Malformed),
            ("+5", RationalError::Malformed),
            ("--5", RationalError::Malformed),
            ("1e3", RationalError::Malformed),
            ("70,5", RationalError::Malformed),
            ("1.2.3", RationalError::Malformed),
            (".5", RationalError::Malformed),
            ("5.", RationalError::Malformed),
            (".", RationalError::Malformed),
            ("7 0", RationalError::Malformed),
            ("\u{0667}", RationalError::Malformed),
            ("1234567890", RationalError::TooManyDigits),
            ("0.1234567", RationalError::TooManyDigits),
        ] {
            assert_eq!(Rational::parse_decimal(text), Err(error), "{text:?}");
        }
    }

    #[test]
    fn arithmetic_is_exact() {
        assert_eq!(Rational::sum([r(1, 3); 3]), Ok(Rational::ONE));
        assert_eq!(r(1, 10).add(r(2, 10)), Ok(r(3, 10)));
        assert_eq!(r(1, 2).sub(r(3, 4)), Ok(r(-1, 4)));
        assert_eq!(r(-2, 3).mul(r(9, 4)), Ok(r(-3, 2)));
        assert_eq!(r(1, 2).div(r(-1, 4)), Ok(r(-2, 1)));
        assert_eq!(
            r(1, 2).div(Rational::ZERO),
            Err(RationalError::DivisionByZero)
        );
        assert_eq!(Rational::new(1, 0), Err(RationalError::DivisionByZero));
        assert_eq!(Rational::from_thousandths(125), r(1, 8));
        assert_eq!(Rational::from_thousandths(0), Rational::ZERO);
        assert_eq!((r(6, -4).numerator(), r(6, -4).denominator()), (-3, 2));
    }

    #[test]
    fn overflow_is_an_error_and_not_a_wrong_number() {
        let huge = Rational::from_int(i128::MAX);
        assert_eq!(huge.add(Rational::ONE), Err(RationalError::Overflow));
        assert_eq!(huge.mul(r(2, 1)), Err(RationalError::Overflow));
        assert_eq!(huge.floor_hundredths(), Err(RationalError::Overflow));
        assert_eq!(Rational::new(1, i128::MIN), Err(RationalError::Overflow));
        assert_eq!(
            Rational::new(i128::MIN, i128::MIN),
            Err(RationalError::Overflow)
        );
        // Reduction before multiplication keeps this one in range.
        assert_eq!(huge.mul(r(2, i128::MAX)), Ok(r(2, 1)));
    }

    #[test]
    fn two_decimal_places_never_round_the_wrong_way() {
        for (value, floor, ceil) in [
            (r(1, 3), "0.33", "0.34"),
            (r(2, 3), "0.66", "0.67"),
            (r(98, 3), "32.66", "32.67"),
            (r(21, 1), "21.00", "21.00"),
            (r(1, 1000), "0.00", "0.01"),
            (r(999, 1000), "0.99", "1.00"),
            (r(-1, 3), "-0.33", "-0.34"),
            (r(-1, 1000), "0.00", "-0.01"),
            (Rational::ZERO, "0.00", "0.00"),
        ] {
            assert_eq!(value.floor_hundredths().unwrap(), floor, "{value}");
            assert_eq!(value.ceil_hundredths().unwrap(), ceil, "{value}");
        }
    }

    #[test]
    fn exact_text() {
        assert_eq!(r(5, 4).to_exact_decimal().unwrap(), "1.25");
        assert_eq!(r(-1, 8).to_exact_decimal().unwrap(), "-0.125");
        assert_eq!(r(70, 1).to_exact_decimal().unwrap(), "70");
        assert_eq!(r(1, 3).to_exact_decimal(), None);
        assert_eq!(r(2, 6).to_fraction_string(), "1/3");
    }

    /// The fuzz test found that some values with a large denominator gave `None`.
    #[test]
    fn exact_text_has_up_to_38_decimal_places() {
        let scale = 10_i128.pow(38);
        for (value, text) in [
            (r(1, scale), format!("0.{:0>38}", 1)),
            (r(scale - 1, scale), format!("0.{}", "9".repeat(38))),
            (r(1 - scale, scale), format!("-0.{}", "9".repeat(38))),
            (r(i128::MIN, 1), i128::MIN.to_string()),
        ] {
            assert_eq!(value.to_exact_decimal(), Some(text), "{value}");
        }
        // 1/2^38 has 38 decimal places, and 1/2^39 has 39.
        assert!(r(1, 1 << 38).to_exact_decimal().is_some());
        assert_eq!(r(1, 1 << 39).to_exact_decimal(), None);
    }

    #[test]
    fn order_is_exact_and_total() {
        let mut values = Vec::new();
        for num in -12..=12 {
            for den in 1..=9 {
                values.push((num, den));
            }
        }
        for &(a, b) in &values {
            for &(c, d) in &values {
                assert_eq!(r(a, b).cmp(&r(c, d)), (a * d).cmp(&(c * b)));
            }
        }
        // Cross multiplication of these two overflows 128 bits.
        let below = r(i128::MAX - 1, i128::MAX);
        assert!(below < Rational::ONE);
        assert!(r(i128::MAX - 2, i128::MAX - 1) < below);
    }
}
