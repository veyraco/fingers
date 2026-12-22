//! The frozen texts and how their placeholders are filled.

use std::fmt::{Display, Write};

/// The text `conformance/texts/tools/<name>`.
///
/// `include_str!` counts the path from the file that uses the macro, so only files one folder below `src/` can.
macro_rules! frozen {
    ($name:literal) => {
        include_str!(concat!("../../../../../conformance/texts/tools/", $name))
    };
}
pub(crate) use frozen;

/// Replaces every `{{name}}` of a frozen text with its value.
///
/// The text is read once: a value that itself holds `{{` stays as it is. The caller gives every name the text has.
pub(crate) fn fill(template: &str, values: &[(&str, &dyn Display)]) -> String {
    let mut out = String::with_capacity(template.len());
    let mut rest = template;
    while let Some((before, name, after)) = next_placeholder(rest) {
        out.push_str(before);
        match values.iter().find(|(known, _)| *known == name) {
            Some((_, value)) => {
                // Writing to a String cannot fail.
                let _ = write!(out, "{value}");
            }
            None => debug_assert!(false, "no value for the placeholder {name}"),
        }
        rest = after;
    }
    out.push_str(rest);
    out
}

/// The text before the first placeholder, its name, and the text after it.
fn next_placeholder(text: &str) -> Option<(&str, &str, &str)> {
    let (before, rest) = text.split_once("{{")?;
    let (name, after) = rest.split_once("}}")?;
    Some((before, name, after))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_value_is_never_read_as_a_template() {
        let text = fill("{{a}} and {{b}}, {{a}}", &[("a", &"{{b}}"), ("b", &2)]);
        assert_eq!(text, "{{b}} and 2, {{b}}");
    }
}
