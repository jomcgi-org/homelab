"""Lock production declarations and their order, including code after tests."""

import unittest

from spec_drift import check, items, FILES


def lock(text):
    return {name: items(text) for name in FILES}


class DriftTest(unittest.TestCase):
    def assert_drift(self, original, changed, symbol):
        before, after = lock(original), lock(changed)
        self.assertNotEqual(before[FILES[0]]["<file>"], after[FILES[0]]["<file>"])
        with self.assertRaisesRegex(ValueError, symbol):
            check(before, after)

    def test_comments_and_arithmetic(self):
        original = "impl Rational { pub fn add(a: i128, b: i128) -> i128 { a + b } }"
        check(
            lock(original),
            lock(original.replace("a +", "a /* nested /* } */ */ + // comment\n")),
        )
        self.assert_drift(original, original.replace("a +", "a -"), "Rational::add")

    def test_use(self):
        self.assert_drift("use a::{X, Y};", "use b::{X, Y};", "use a")

    def test_duplicate_before_original(self):
        for item in ["fn rate() {}", "pub static RATE: u8 = 3;"]:
            with (
                self.subTest(item=item),
                self.assertRaisesRegex(ValueError, "duplicate"),
            ):
                items('#[cfg(target_arch = "wasm32")] ' + item + item)

    def test_attribute(self):
        original = "#[derive(Clone)] struct Dose;"
        self.assert_drift(original, original.replace("Clone", "Debug"), "Dose")

    def test_impl_header(self):
        original = "impl Ord for Rat { fn cmp() {} }"
        self.assert_drift(original, original.replace("Ord", "PartialEq"), "impl Ord")

    def test_after_test_module(self):
        tests = '#[cfg(test)] mod tests { fn nested() { if true { log!(r#"}"#); } } }'
        check(lock("fn a() {}"), lock("fn a() {}" + tests))
        self.assert_drift(tests, tests + "fn appended() {}", "appended")

    def test_only_test_item_is_excluded(self):
        check(
            lock("impl Rat { fn b() {} }"),
            lock("impl Rat { #[cfg(test)] fn a() {} fn b() {} }"),
        )
        self.assert_drift("fn a() {} fn b() {}", "fn b() {} fn a() {}", "<file>")


if __name__ == "__main__":
    unittest.main()
