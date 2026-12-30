//! Header rules without the Envoy ABI.

use crate::state::Identity;
use std::borrow::Cow;

/// Cookie names that only the mesh may set, as in `Mesh.Ingress.Headers`.
const RESERVED: [&str; 3] = ["__host-mesh-", "__secure-mesh-", "mesh-"];

/// True if a byte of the text hits. It has no early exit, so the compiler can test
/// 16 bytes at a time. For that, `hit` must also have no branch: `|` and not `||`.
pub(crate) fn any_byte(text: &str, hit: impl Fn(u8) -> bool) -> bool {
    text.bytes().fold(0u8, |found, b| found | u8::from(hit(b))) != 0
}

/// True for a header of the caller or of a proxy that stops at the mesh, which a
/// sandbox must not read or trust, as in `strip?` of `Mesh.Ingress.Headers`.
/// `x-mesh-authorization` has the token of the caller. Envoy gives each name in
/// lower case.
pub fn private_request_header(name: &[u8]) -> bool {
    match name {
        [b'x', b'-', rest @ ..] => match rest {
            // `ext_authz` overwrites these on each request that it allows. It also
            // overwrites `traceparent`, which no rule here names.
            b"mesh-user" | b"mesh-groups" => false,
            b"envoy-external-address" | b"real-ip" => true,
            _ => {
                rest.starts_with(b"mesh-")
                    || rest.starts_with(b"runtime-")
                    || rest.starts_with(b"actor-")
                    || rest.starts_with(b"forwarded-")
            }
        },
        b"forwarded" | b"via" | b"tracestate" | b"baggage" => true,
        _ => false,
    }
}

/// The host of an authority: lower case, without the port. The control plane
/// signs `conn.host`, which has no port either.
pub fn normalize_host(authority: &str) -> String {
    let host = match authority.rsplit_once(':') {
        // The colons of an IPv6 address are inside its brackets.
        Some((host, port)) if port.bytes().all(|b| b.is_ascii_digit()) => host,
        _ => authority,
    };
    host.to_ascii_lowercase()
}

/// The path of a request target, without the query, as `conn.request_path`.
pub fn request_path(target: &str) -> &str {
    match target.split_once('?').map_or(target, |(path, _)| path) {
        "" => "/",
        path => path,
    }
}

/// Envoy copies a value to the wire without a check, so a control character
/// here could add a header.
pub fn valid_value(value: &str) -> bool {
    !any_byte(value, |b| ((b < b' ') & (b != b'\t')) | (b == 0x7f))
}

/// A lower-case header name. No `:` also means no pseudo-header.
pub fn valid_name(name: &str) -> bool {
    !name.is_empty() && name.bytes().all(|b| b.is_ascii_digit() || b.is_ascii_lowercase() || b"!#$%&'*+-.^_`|~".contains(&b))
}

/// `~r/\A[\x21-\x7e]+\z/`, as `target_header` in `Mesh.StreamProxy`.
pub fn visible_ascii(value: &str) -> bool {
    !value.is_empty() && !any_byte(value, |b| !(0x21..=0x7e).contains(&b))
}

/// True for a cookie with a reserved mesh name or a `Domain` attribute. A
/// sandbox can then set host-only cookies and no others.
pub fn forbidden_set_cookie(value: &[u8]) -> bool {
    let value: Cow<str> = String::from_utf8_lossy(value);
    let mut parts = value.split(';');
    // A browser stores "=name=value" as a cookie without a name and sends back
    // "name=value", so the text after the first "=" can also be a reserved name.
    let name = parts.next().unwrap_or_default().trim_start().trim_start_matches('=').trim_start();
    RESERVED.iter().any(|prefix| after_prefix(name, prefix).is_some())
        || parts.any(|part| {
            let rest = after_prefix(part.trim_start(), "domain").map(str::trim_start);
            rest.is_some_and(|rest| rest.is_empty() || rest.starts_with('='))
        })
}

/// The text after an ASCII prefix in any case.
fn after_prefix<'a>(text: &'a str, prefix: &str) -> Option<&'a str> {
    let (start, rest) = text.split_at_checked(prefix.len())?;
    start.eq_ignore_ascii_case(prefix).then_some(rest)
}

/// The gRPC status of a local answer that refuses a request. Without it, Envoy
/// 1.40.2 answers with the gRPC status 0, which means success.
pub fn grpc_status(http: u16) -> &'static [u8] {
    match http {
        401 => b"16",
        404 => b"12",
        429 | 502..=504 => b"14",
        _ => b"7",
    }
}

/// What a sandbox may know about an admitted request, besides its user.
pub fn identity_headers(identity: &Identity) -> Vec<(&'static str, String)> {
    // `FastDecision::headers` adds up to four more.
    let mut headers = Vec::with_capacity(8);
    headers.extend([
        ("x-mesh-route-id", identity.route_id.clone()),
        ("x-mesh-target-actor-uid", identity.owner_actor_uid.clone()),
        ("x-mesh-target-activation-id", identity.activation_id.clone().unwrap_or_default()),
        ("x-mesh-charge-handle", identity.charge_handle.clone()),
    ]);
    headers
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn hosts_and_paths() {
        for (authority, host) in [
            ("App.Example", "app.example"),
            ("app.example:8443", "app.example"),
            ("app.example:", "app.example"),
            ("[::1]:80", "[::1]"),
            ("[::1]", "[::1]"),
            ("app.example:x", "app.example:x"),
            ("app.example.", "app.example."),
        ] {
            assert_eq!(normalize_host(authority), host, "{authority}");
        }
        for (target, path) in [("/a?b=/c?d", "/a"), ("/a%2Fb", "/a%2Fb"), ("?x", "/"), ("", "/"), ("*", "*"), ("/A/", "/A/")] {
            assert_eq!(request_path(target), path, "{target}");
        }
    }

    #[test]
    fn values_cannot_add_a_header() {
        assert!(valid_value("frame-ancestors 'none'\t") && valid_value("") && valid_value("é"));
        assert!(!valid_value("a\r\nb: c") && !valid_value("a\nb") && !valid_value("a\0") && !valid_value("\x7f"));
        assert!(valid_name("x-a_b1") && !valid_name("") && !valid_name(":path") && !valid_name("X-A") && !valid_name("a b"));
        assert!(visible_ascii("space/actor~1") && !visible_ascii("") && !visible_ascii("a b") && !visible_ascii("a\n") && !visible_ascii("é"));
    }

    #[test]
    fn set_cookie_rules() {
        for value in [
            "__Host-mesh-session=x; Path=/; Secure",
            "__HOST-MESH-SESSION=x",
            "  __host-mesh-a=x",
            "\t__Secure-mesh-a=x",
            "\u{a0}mesh-a=x",
            "Mesh-=x",
            "mesh-a",
            "=__Host-mesh-session=x; Path=/",
            " = mesh-a=x",
            "==\t__SECURE-mesh-a",
            "app=1; Domain=example.com",
            "app=1; DOMAIN = .example.com",
            "app=1;domain",
            "app=1; Path=/;\tdOmAiN\t=x; Secure",
            "app=1; domain=; Path=/",
        ] {
            assert!(forbidden_set_cookie(value.as_bytes()), "{value}");
        }
        for value in [
            "app=1; Path=/; HttpOnly; SameSite=Lax",
            "app=domain; Path=/domain",
            "domain=1; Path=/",
            "=app=mesh-a",
            "=",
            "meshed=1",
            "x-mesh-a=1",
            "__Host-app=1; Secure; Path=/",
            "app=mesh-a; Comment=domain",
            "app=1; xdomain=a; domainx=b",
            "",
        ] {
            assert!(!forbidden_set_cookie(value.as_bytes()), "{value}");
        }
        assert!(forbidden_set_cookie(b"app=\xff; Domain=a") && !forbidden_set_cookie(b"app=\xff"));
    }

    #[test]
    fn private_request_headers() {
        for name in [
            "x-mesh-authorization",
            "x-mesh-envoy-grant",
            "x-mesh-user-x",
            "x-runtime-owner",
            "x-actor-uid",
            "x-forwarded-for",
            "x-forwarded-",
            "forwarded",
            "x-envoy-external-address",
            "via",
            "x-real-ip",
            "tracestate",
            "baggage",
        ] {
            assert!(private_request_header(name.as_bytes()), "{name}");
        }
        for name in
            ["x-mesh-user", "x-mesh-groups", "traceparent", "authorization", "cookie", "host", ":path", "x-meshed", "viable", ""]
        {
            assert!(!private_request_header(name.as_bytes()), "{name}");
        }
    }

    // Compares with a list of the rule, over each name of the list, its prefixes
    // and its neighbours.
    #[test]
    fn private_request_headers_match_a_plain_reference() {
        const PRIVATE: [&str; 6] = ["forwarded", "x-envoy-external-address", "via", "x-real-ip", "tracestate", "baggage"];
        const PREFIXES: [&str; 4] = ["x-mesh-", "x-runtime-", "x-actor-", "x-forwarded-"];
        const VERIFIED: [&str; 2] = ["x-mesh-user", "x-mesh-groups"];
        let reference = |name: &[u8]| {
            let is = |other: &&str| name == other.as_bytes();
            let starts = |prefix: &&str| name.starts_with(prefix.as_bytes());
            !VERIFIED.iter().any(is) && (PRIVATE.iter().any(is) || PREFIXES.iter().any(starts))
        };
        let mut private = 0;
        for name in PRIVATE.iter().chain(&PREFIXES).chain(&VERIFIED).chain(&["traceparent", "x-request-id", "cookie"]) {
            for end in 0..=name.len() {
                let start = &name.as_bytes()[..end];
                assert_eq!(private_request_header(start), reference(start), "{name} {end}");
                for byte in 0..=255u8 {
                    let longer = [start, &[byte]].concat();
                    assert_eq!(private_request_header(&longer), reference(&longer), "{name} {end} {byte}");
                    private += usize::from(reference(&longer));
                }
            }
        }
        assert!(private > 1000);
    }

    // Each character of one and two bytes, at each place of a short and a long text.
    #[test]
    fn byte_scans_match_a_plain_reference() {
        let value = |text: &str| text.bytes().all(|b| b == b'\t' || (b >= b' ' && b != 0x7f));
        let visible = |text: &str| !text.is_empty() && text.bytes().all(|b| (0x21..=0x7e).contains(&b));
        for size in [0, 1, 15, 16, 17, 40] {
            for place in 0..=size {
                for c in '\0'..='\u{7ff}' {
                    let text = format!("{}{c}{}", "a".repeat(place), "a".repeat(size - place));
                    assert_eq!(valid_value(&text), value(&text), "{text:?}");
                    assert_eq!(visible_ascii(&text), visible(&text), "{text:?}");
                }
            }
        }
    }

    // Compares with a second reading of the rule, over every short attribute
    // list from a set of difficult parts.
    #[test]
    fn set_cookie_rules_match_a_plain_reference() {
        fn reference(value: &str) -> bool {
            let parts: Vec<&str> = value.split(';').collect();
            let name = parts[0].trim_start_matches(|c: char| c == '=' || c.is_whitespace()).to_lowercase();
            let reserved = name.starts_with("__host-mesh-") || name.starts_with("__secure-mesh-") || name.starts_with("mesh-");
            let attribute = |part: &&str| part.split('=').collect::<Vec<_>>()[0].trim().to_lowercase() == "domain";
            reserved || parts[1..].iter().any(|part| attribute(part))
        }
        let names = ["a=1", " mesh-a=1", "MESH-=", "__Host-mesh-", "__Secure-Mesh-x=;", "mesh", "=mesh-a", "Domain=x"];
        let parts = ["", " ", "Path=/", " DoMaIn=x", "domain", "domain =", "x=domain", "Secure", "=domain", "do main=x"];
        let mut forbidden = 0;
        for name in names {
            for a in parts {
                for b in parts {
                    for c in parts {
                        let value = format!("{name};{a};{b};{c}");
                        assert_eq!(forbidden_set_cookie(value.as_bytes()), reference(&value), "{value}");
                        forbidden += usize::from(reference(&value));
                    }
                }
            }
        }
        assert!(forbidden > 1000 && forbidden < 8000);
    }

    #[test]
    fn a_refusal_is_never_a_grpc_success() {
        assert_eq!((grpc_status(403), grpc_status(503), grpc_status(502)), (&b"7"[..], &b"14"[..], &b"14"[..]));
        assert!((200..600).all(|status| grpc_status(status) != b"0"));
    }
}
