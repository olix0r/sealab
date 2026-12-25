//! The one form of a domain name: for DNS, for the allowances and for the server name.

#![forbid(unsafe_code)]

use std::fmt;

/// A domain name in canonical form: lower case, no final dot, ASCII labels.
#[derive(Clone, Debug, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub struct Name(String);

impl Name {
    /// The longest name in text form, without the final dot.
    pub const MAX: usize = 253;

    pub fn parse(text: &str) -> Option<Name> {
        Name::from_bytes(text.as_bytes())
    }

    /// Reads a name from bytes that a task or a peer controls.
    pub fn from_bytes(bytes: &[u8]) -> Option<Name> {
        let bytes = bytes.strip_suffix(b".").unwrap_or(bytes);
        if bytes.is_empty() || bytes.len() > Name::MAX {
            return None;
        }
        let mut text = String::with_capacity(bytes.len());
        let mut last_is_number = false;
        for label in bytes.split(|b| *b == b'.') {
            if label.is_empty() || label.len() > 63 {
                return None;
            }
            if !label
                .iter()
                .all(|b| b.is_ascii_alphanumeric() || *b == b'-' || *b == b'_')
            {
                return None;
            }
            last_is_number = label.iter().all(u8::is_ascii_digit);
            if !text.is_empty() {
                text.push('.');
            }
            text.extend(label.iter().map(|b| b.to_ascii_lowercase() as char));
        }
        // A last label of digits reads as an address, and no name of the DNS has one.
        if last_is_number {
            return None;
        }
        Some(Name(text))
    }

    /// Reads a name as an allowance states it: the canonical form itself, with
    /// one dot or more, and labels of `a` to `z`, `0` to `9` and `-`.
    pub fn stated(text: &str) -> Option<Name> {
        let name = Name::parse(text)?;
        (name.as_str() == text && text.contains('.') && !text.contains('_')).then_some(name)
    }

    pub fn as_str(&self) -> &str {
        &self.0
    }

    pub fn labels(&self) -> impl Iterator<Item = &str> {
        self.0.split('.')
    }

    /// True when this name has one or more labels before `above`.
    pub fn is_under(&self, above: &Name) -> bool {
        self.0
            .strip_suffix(above.as_str())
            .is_some_and(|head| head.ends_with('.'))
    }
}

impl fmt::Display for Name {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.0)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn canonical_form() {
        assert_eq!(
            Name::parse("API.Example.COM.").unwrap().as_str(),
            "api.example.com"
        );
        assert_eq!(Name::parse("localhost").unwrap().as_str(), "localhost");
        assert_eq!(
            Name::parse("_dmarc.a-b.example").unwrap().as_str(),
            "_dmarc.a-b.example"
        );
    }

    #[test]
    fn refuses() {
        let long_label = "a".repeat(64);
        let long_name = ["a".repeat(63).as_str(); 4].join(".");
        assert_eq!(long_name.len(), 255);
        for text in [
            "",
            ".",
            "..",
            "a..b",
            ".a",
            "a.b..",
            "exa mple.com",
            "bücher.example",
            "a.b/c",
            "1.2.3.4",
            "example.123",
            "*.example.com",
            "a\0b.example",
            long_label.as_str(),
            long_name.as_str(),
        ] {
            assert!(Name::parse(text).is_none(), "{text:?}");
        }
        assert!(Name::from_bytes(&[0xff, b'.', b'a']).is_none());
        assert!(Name::parse(&["a".repeat(63).as_str(); 4].join(".")[..253]).is_some());
    }

    #[test]
    fn a_stated_name_is_its_own_canonical_form() {
        for text in ["api.example.com", "xn--bcher-kva.example", "a-b.c1.example"] {
            assert_eq!(Name::stated(text).unwrap().as_str(), text);
        }
        for text in [
            "localhost",
            "Example.com",
            "example.com.",
            "_dmarc.example.com",
            "*.example.com",
            "192.0.2.7",
            "example.123",
            "",
        ] {
            assert!(Name::stated(text).is_none(), "{text:?}");
        }
    }

    #[test]
    fn under() {
        let n = |t| Name::parse(t).unwrap();
        assert!(n("a.example.com").is_under(&n("example.com")));
        assert!(n("b.a.example.com").is_under(&n("example.com")));
        assert!(!n("example.com").is_under(&n("example.com")));
        assert!(!n("badexample.com").is_under(&n("example.com")));
        assert!(!n("com").is_under(&n("example.com")));
    }
}
