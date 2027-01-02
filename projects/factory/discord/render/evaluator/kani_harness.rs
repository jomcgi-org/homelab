// Only the pure table functions are reachable from a proof. Type-check the
// drawing code without linking serde_json or loading the theme.
#![allow(dead_code, unexpected_cfgs)]

const LAYOUT_WIDTH: f64 = 380.0;
mod theme {
    pub fn colour(_: &str) -> &'static str {
        unreachable!()
    }
    pub fn text_font() -> &'static str {
        unreachable!()
    }
}

mod serde_json {
    pub type Map<K, V> = std::collections::BTreeMap<K, V>;
    #[derive(Clone, Debug, PartialEq)]
    pub struct Number;
    #[derive(Clone, Debug, PartialEq)]
    pub enum Value {
        Null,
        Bool(bool),
        Number(Number),
        String(String),
        Array(Vec<Value>),
        Object(Map<String, Value>),
    }
    pub fn from_str<T>(_: &str) -> Result<T, ()> {
        unreachable!()
    }
    pub fn from_slice<T>(_: &[u8]) -> Result<T, ()> {
        unreachable!()
    }
    impl Value {
        pub fn get<I>(&self, _: I) -> Option<&Value> {
            unreachable!()
        }
        pub fn as_array(&self) -> Option<&Vec<Value>> {
            unreachable!()
        }
        pub fn as_str(&self) -> Option<&str> {
            unreachable!()
        }
        pub fn as_object(&self) -> Option<&Map<String, Value>> {
            unreachable!()
        }
    }
}

mod reference {
    use crate::serde_json;
    include!(concat!(env!("ORACLE_DIR"), "/reference/table.rs"));
}
mod candidate {
    use crate::serde_json;
    include!(concat!(env!("RENDER_ROOT"), "/src/table.rs"));
}

#[kani::proof]
fn equiv_width_all_unicode() {
    let c = kani::any::<char>();
    assert!(candidate::width(c).to_bits() == reference::width(c).to_bits());
}

fn ascii() -> u8 {
    kani::any::<u8>() & 0x7f
}

#[kani::proof]
#[kani::unwind(3)]
fn equiv_text_width_2_ascii() {
    let bytes = [ascii(), ascii()];
    let text = std::str::from_utf8(&bytes).unwrap();
    assert!(candidate::text_width(text).to_bits() == reference::text_width(text).to_bits());
}

fn check_escape(text: &str) {
    let expected = reference::escape(text);
    let actual = candidate::escape(text);
    assert!(expected.len() == actual.len());
    // A symbolic index checks every byte without unwinding a comparison loop.
    let i: usize = kani::any();
    if i < expected.len() {
        assert!(expected.as_bytes()[i] == actual.as_bytes()[i]);
    }
}

#[kani::proof]
#[kani::unwind(2)]
fn equiv_escape_single_c1_and_latin1() {
    let c = char::from(ascii() | 0x80);
    check_escape(c.encode_utf8(&mut [0; 4]));
}

#[kani::proof]
#[kani::unwind(2)]
fn equiv_escape_single_ascii() {
    check_escape(std::str::from_utf8(&[ascii()]).unwrap());
}

#[kani::proof]
#[kani::unwind(6)]
fn equiv_text_width_single_unicode() {
    let c = kani::any::<char>();
    let mut bytes = [0; 4];
    let text = c.encode_utf8(&mut bytes);
    assert!(candidate::text_width(text).to_bits() == reference::text_width(text).to_bits());
}
