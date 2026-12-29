//! The WebAssembly interface: JSON text in linear memory.
//!
//! A function that returns text returns `(pointer << 32) | length` as an unsigned
//! 64-bit integer. The caller copies the bytes and then calls `wasm_dealloc` with
//! that pointer and length. The text is UTF-8 without a final zero byte.
//!
//! The host-testable functions [`catalog_response`] and [`evaluate_response`]
//! build every answer. The exported functions only move bytes.

use crate::engine::CalculatorRegistry;
use crate::error::{CalcError, ErrorCode};

/// The version of this interface. It changes when an exported function changes.
pub const API_VERSION: u32 = 1;

/// The longest request, in bytes.
pub const MAX_INPUT_BYTES: usize = 64 * 1024;

/// Packs a 32-bit pointer and a length into one integer.
pub fn pack(pointer: u32, length: u32) -> u64 {
    (u64::from(pointer) << 32) | u64::from(length)
}

/// Returns the text of `wasm_catalog_json`.
pub fn catalog_response(registry: &CalculatorRegistry) -> String {
    registry.catalog().to_string()
}

/// Returns the text of `wasm_evaluate_json`.
///
/// It is `{"ok":true,"result":...}` or `{"ok":false,"error":{...}}`. Bytes that
/// are not UTF-8 give an error in the same shape.
pub fn evaluate_response(registry: &CalculatorRegistry, calc_id: &[u8], input: &[u8]) -> String {
    let answer = utf8(calc_id).and_then(|id| registry.evaluate_json(id, utf8(input)?));
    match answer {
        Ok(result) => format!("{{\"ok\":true,\"result\":{result}}}"),
        Err(error) => format!("{{\"ok\":false,\"error\":{}}}", error.to_json()),
    }
}

fn utf8(bytes: &[u8]) -> Result<&str, CalcError> {
    if bytes.len() > MAX_INPUT_BYTES {
        return Err(CalcError::general(
            ErrorCode::InvalidInput,
            "The request is too long.",
        ));
    }
    std::str::from_utf8(bytes)
        .map_err(|_| CalcError::general(ErrorCode::InvalidInput, "The request is not UTF-8 text."))
}

/// Moves `text` into linear memory that the caller frees with `wasm_dealloc`.
#[cfg(target_arch = "wasm32")]
fn into_memory(text: String) -> u64 {
    let bytes: &'static mut [u8] = Box::leak(text.into_bytes().into_boxed_slice());
    pack(bytes.as_mut_ptr() as u32, bytes.len() as u32)
}

/// Returns the version of the interface, [`API_VERSION`].
#[cfg(target_arch = "wasm32")]
#[allow(unsafe_code)]
#[no_mangle]
pub extern "C" fn wasm_api_version() -> u32 {
    API_VERSION
}

/// Reserves `len` bytes for a request. It returns a null pointer when no memory is left.
///
/// The caller writes the bytes and then frees them with `wasm_dealloc`.
#[cfg(target_arch = "wasm32")]
#[allow(unsafe_code)]
#[no_mangle]
pub extern "C" fn wasm_alloc(len: usize) -> *mut u8 {
    match std::alloc::Layout::array::<u8>(len) {
        // A zero-size allocation is undefined, so it gets a pointer that nothing reads.
        Ok(_) if len == 0 => std::ptr::NonNull::dangling().as_ptr(),
        // SAFETY: the layout has a size greater than zero. The zeros keep a
        // caller that writes too few bytes from a read of uninitialised memory.
        Ok(layout) => unsafe { std::alloc::alloc_zeroed(layout) },
        Err(_) => std::ptr::null_mut(),
    }
}

/// Frees memory from `wasm_alloc` or from an answer.
///
/// # Safety
///
/// `ptr` and `len` must come from one `wasm_alloc` call or from one answer, and
/// the caller must free them only once.
#[cfg(target_arch = "wasm32")]
#[allow(unsafe_code)]
#[no_mangle]
pub unsafe extern "C" fn wasm_dealloc(ptr: *mut u8, len: usize) {
    if ptr.is_null() || len == 0 {
        return;
    }
    if let Ok(layout) = std::alloc::Layout::array::<u8>(len) {
        // SAFETY: the caller passes the pointer and the length of one allocation.
        // Both wasm_alloc and a boxed slice use the layout of [u8; len].
        unsafe { std::alloc::dealloc(ptr, layout) }
    }
}

/// Returns the catalogue as packed JSON: every calculator with its metadata, tables and schemas.
#[cfg(target_arch = "wasm32")]
#[allow(unsafe_code)]
#[no_mangle]
pub extern "C" fn wasm_catalog_json() -> u64 {
    into_memory(catalog_response(&CalculatorRegistry::default()))
}

/// Runs one calculator and returns packed JSON: `{"ok":true,"result":...}` or `{"ok":false,"error":...}`.
///
/// # Safety
///
/// Each pointer must point to the stated number of readable bytes.
#[cfg(target_arch = "wasm32")]
#[allow(unsafe_code)]
#[no_mangle]
pub unsafe extern "C" fn wasm_evaluate_json(
    calc_id_ptr: *const u8,
    calc_id_len: usize,
    input_ptr: *const u8,
    input_len: usize,
) -> u64 {
    // SAFETY: the caller guarantees both ranges.
    let (calc_id, input) =
        unsafe { (bytes(calc_id_ptr, calc_id_len), bytes(input_ptr, input_len)) };
    into_memory(evaluate_response(
        &CalculatorRegistry::default(),
        calc_id,
        input,
    ))
}

#[cfg(target_arch = "wasm32")]
#[allow(unsafe_code)]
unsafe fn bytes<'a>(ptr: *const u8, len: usize) -> &'a [u8] {
    if ptr.is_null() || len == 0 {
        return &[];
    }
    // SAFETY: the caller guarantees `len` readable bytes at `ptr`.
    unsafe { std::slice::from_raw_parts(ptr, len) }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::json;

    fn evaluate(id: &[u8], input: &[u8]) -> json::Value {
        json::parse(&evaluate_response(
            &CalculatorRegistry::default(),
            id,
            input,
        ))
        .unwrap()
    }

    fn error_code(answer: &json::Value) -> &str {
        assert_eq!(answer.get("ok").unwrap().as_bool(), Some(false));
        let error = answer.get("error").unwrap();
        error.get("code").unwrap().as_str().unwrap()
    }

    #[test]
    fn packs_pointer_and_length() {
        assert_eq!(pack(0x8000_0001, 7), 0x8000_0001_0000_0007);
    }

    #[test]
    fn a_result_and_an_error_have_one_shape_each() {
        let answer = evaluate(b"local_anaesthetic", br#"{"weight_kg":"70"}"#);
        assert_eq!(answer.get("ok").unwrap().as_bool(), Some(true));
        assert_eq!(
            answer.get("result").unwrap().get("weight_kg").unwrap(),
            &json::Value::string("70")
        );

        let answer = evaluate(b"local_anaesthetic", br#"{"weight_kg":"4"}"#);
        assert_eq!(error_code(&answer), "invalid_weight");
        let error = answer.get("error").unwrap();
        assert_eq!(error.get("field").unwrap().as_str(), Some("weight_kg"));
        assert_eq!(
            error.get("message").unwrap().as_str(),
            Some("Please enter a weight between 5 and 120 kg")
        );
    }

    #[test]
    fn bad_bytes_give_an_error_answer() {
        assert_eq!(
            error_code(&evaluate(b"no\"pe", b"{}")),
            "unknown_calculator"
        );
        assert_eq!(error_code(&evaluate(b"\xff", b"{}")), "invalid_input");
        let id = b"local_anaesthetic";
        assert_eq!(error_code(&evaluate(id, b"\xff")), "invalid_input");
        assert_eq!(error_code(&evaluate(id, b"")), "invalid_input");
        let long = vec![b' '; MAX_INPUT_BYTES + 1];
        assert_eq!(error_code(&evaluate(id, &long)), "invalid_input");
    }

    #[test]
    fn the_catalogue_is_json() {
        let catalog = json::parse(&catalog_response(&CalculatorRegistry::default())).unwrap();
        assert!(catalog.get("calculators").is_some());
    }
}
