//! Removes the codes with which a program moves the cursor of a terminal and sets its colours.
//!
//! What counts as a code comes from the regular expression of ansi-regex (<https://github.com/chalk/ansi-regex>)
//! and strip-ansi (<https://github.com/chalk/strip-ansi>), with the changes the recorded answers need. Their
//! notice:
//!
//! > MIT License
//! >
//! > Copyright (c) Sindre Sorhus (<https://sindresorhus.com>)
//! >
//! > Permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated
//! > documentation files (the "Software"), to deal in the Software without restriction, including without
//! > limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the
//! > Software, and to permit persons to whom the Software is furnished to do so, subject to the following
//! > conditions:
//! >
//! > The above copyright notice and this permission notice shall be included in all copies or substantial portions
//! > of the Software.
//! >
//! > THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED
//! > TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL
//! > THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF
//! > CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER
//! > DEALINGS IN THE SOFTWARE.
//!
//! There are two kinds of codes:
//!
//! - An operating system command, for example a link: `ESC ]`, any text, then a terminator.
//! - A control sequence, for example a colour: an introducer, parameters, then one final character.
//!
//! A scan by hand reads each byte a fixed number of times. The expression looks for the terminator again at every
//! unfinished link, which takes quadratic time on a hostile output.

use std::borrow::Cow;

use super::truncate::slice_tail;

const ESC: char = '\u{1b}';
/// The control sequence introducer as one character.
const CSI: char = '\u{9b}';
const BEL: char = '\u{7}';
/// The string terminator as one character.
const ST: char = '\u{9c}';

/// The longest unfinished code that is held back, in UTF-16 code units.
const MAX_UNFINISHED_UNITS: usize = 256;

/// The text without terminal codes. A code that is not finished at the end is removed only in part.
pub fn strip_ansi(text: &str) -> Cow<'_, str> {
    let mut stripped = String::new();
    // Everything before this place is in `stripped` or removed.
    let mut done = 0;
    let mut from = 0;
    let mut terminators_left = true;
    while let Some(start) = find_introducer(text, from) {
        let rest = &text[start..];
        let mut end = None;
        if terminators_left && let Some(command) = rest.strip_prefix("\u{1b}]") {
            end = terminator_end(command).map(|end| end + 2);
            terminators_left = end.is_some();
        }
        match end.or_else(|| control_sequence_end(rest)) {
            Some(end) => {
                stripped.push_str(&text[done..start]);
                done = start + end;
                from = done;
            }
            None => from = start + introducer_bytes(rest),
        }
    }
    if done == 0 {
        return Cow::Borrowed(text);
    }
    stripped.push_str(&text[done..]);
    Cow::Owned(stripped)
}

/// Splits a text that goes on later into the part that [`strip_ansi`] can take now and an unfinished code at its
/// end. That code belongs in front of the next piece. One over 256 UTF-16 code units is not held back.
pub fn split_unfinished_ansi(text: &str) -> (&str, &str) {
    let mut from = text.len() - slice_tail(text, MAX_UNFINISHED_UNITS).len();
    while let Some(start) = find_introducer(text, from) {
        let rest = &text[start..];
        let is_open_command = rest
            .strip_prefix("\u{1b}]")
            .is_some_and(|command| terminator_end(command).is_none());
        if is_open_command || is_unfinished_sequence(rest) {
            return text.split_at(start);
        }
        from = start + introducer_bytes(rest);
    }
    (text, "")
}

fn find_introducer(text: &str, from: usize) -> Option<usize> {
    text[from..].find([ESC, CSI]).map(|at| from + at)
}

/// The length of the introducer at the start of `text`.
fn introducer_bytes(text: &str) -> usize {
    text.chars().next().map_or(0, char::len_utf8)
}

/// Where the first terminator ends: BEL, ST, or ESC with a backslash.
fn terminator_end(text: &str) -> Option<usize> {
    let mut from = 0;
    while let Some(at) = text[from..].find([BEL, ST, ESC]).map(|at| from + at) {
        let rest = &text[at..];
        if rest.starts_with("\u{1b}\\") {
            return Some(at + 2);
        }
        let end = at + introducer_bytes(rest);
        if !rest.starts_with(ESC) {
            return Some(end);
        }
        from = end;
    }
    None
}

/// Where the control sequence at the start of `text` ends, if it is a whole one.
///
/// The parameters take as much as they can. When no final character follows them, the last digit among them is the
/// final character, because a digit can be one.
fn control_sequence_end(text: &str) -> Option<usize> {
    let bytes = text.as_bytes();
    for start in parameter_starts(text) {
        let (end, after_last_digit) = parameters(bytes, start);
        if bytes.get(end).is_some_and(|&byte| is_final(byte)) {
            return Some(end + 1);
        }
        if after_last_digit > start {
            return Some(after_last_digit);
        }
    }
    None
}

/// `text` is a control sequence that ends before its final character.
fn is_unfinished_sequence(text: &str) -> bool {
    parameter_starts(text).any(|start| parameters(text.as_bytes(), start).0 == text.len())
}

/// The places where the parameters of the sequence at the start of `text` can begin, the preferred one first.
fn parameter_starts(text: &str) -> impl Iterator<Item = usize> {
    let bytes = text.as_bytes();
    // `<`, `=` and `>` are a private prefix only behind a full introducer. Behind a bare ESC they are final
    // characters, and the digits after them are text.
    let introducer = if text.starts_with(CSI) || text.starts_with("\u{1b}[") {
        Some(2)
    } else {
        None
    };
    let private = introducer
        .filter(|&at| matches!(bytes.get(at), Some(b'<' | b'=' | b'>')))
        .map(|at| at + 1);
    let first = introducer_bytes(text);
    let marks = bytes[first..]
        .iter()
        .take_while(|byte| b"[]()#;?".contains(byte))
        .count();
    private.into_iter().chain([first + marks])
}

/// Reads parameters: up to 4 digits, then any number of groups of `;` or `:` with up to 4 digits. Returns where
/// they end and where their last digit ends; both are `start` when there are none.
fn parameters(bytes: &[u8], start: usize) -> (usize, usize) {
    let digits = |from: usize| {
        bytes[from..]
            .iter()
            .take(4)
            .take_while(|byte| byte.is_ascii_digit())
            .count()
    };
    let mut end = start + digits(start);
    let mut after_last_digit = end;
    if end == start {
        return (start, start);
    }
    while let Some(b';' | b':') = bytes.get(end) {
        let count = digits(end + 1);
        end += 1 + count;
        if count > 0 {
            after_last_digit = end;
        }
    }
    (end, after_last_digit)
}

/// The characters that end a control sequence.
fn is_final(byte: u8) -> bool {
    matches!(byte, b'0'..=b'9' | b'A'..=b'P' | b'R'..=b'T' | b'Z' | b'c' | b'f'..=b'n' | b'q'..=b'u' | b'y')
        || matches!(byte, b'=' | b'>' | b'<' | b'~')
}

#[cfg(test)]
mod tests {
    use proptest::prelude::*;

    use super::*;
    use crate::text::corpus;

    #[test]
    fn every_vector_of_terminal_codes_gives_the_recorded_answer() {
        for vector in corpus::vectors("ansi") {
            let id = vector["id"].as_str().unwrap();
            let text = corpus::text(&vector["text"]);
            let expected = &vector["expect"];
            assert_eq!(strip_ansi(&text), corpus::text(&expected["stripped"]), "{id}");
            let split = &expected["split"];
            let split = (corpus::text(&split["complete"]), corpus::text(&split["pending"]));
            assert_eq!(
                split_unfinished_ansi(&text),
                (split.0.as_str(), split.1.as_str()),
                "{id}"
            );
        }
    }

    #[test]
    fn a_sequence_without_a_final_character_ends_at_its_last_digit() {
        assert_eq!(strip_ansi("\u{1b}[12;;é"), ";;é");
        assert_eq!(strip_ansi("\u{1b}[;é"), "\u{1b}[;é");
        assert_eq!(strip_ansi("\u{1b}[<é"), "é");
    }

    #[test]
    fn many_unfinished_links_take_no_quadratic_time() {
        let text = "\u{1b}]!".repeat(1_000_000);
        assert_eq!(strip_ansi(&text), text);
    }

    proptest! {
        #[test]
        fn pieces_of_whole_codes_are_stripped_like_the_whole(
            parts in proptest::collection::vec(
                prop_oneof![
                    Just("\u{1b}[31m"), Just("\u{1b}[0m"), Just("\u{1b}]8;;https://example.com\u{1b}\\"),
                    Just("\u{9b}2K"), Just("\u{1b}[<35;59;1M"), Just("text"), Just("\n"), Just("é 1"),
                ],
                0..10,
            ),
            cut in any::<proptest::sample::Index>(),
        ) {
            let whole = parts.concat();
            let cut = whole.floor_char_boundary(cut.index(whole.len() + 1));
            let (ready, unfinished) = split_unfinished_ansi(&whole[..cut]);
            let rest = [unfinished, &whole[cut..]].concat();
            let pieces = [strip_ansi(ready), strip_ansi(&rest)].concat();
            prop_assert_eq!(pieces, strip_ansi(&whole));
        }
    }
}
