//! The simple form of a text, in which two texts that look the same are the same, and the way back from a place
//! in it to the place in the text.

use std::cmp::Ordering;
use std::ops::Range;

use unicode_normalization::UnicodeNormalization;
use unicode_normalization::char::canonical_combining_class;

/// Writes compatible characters in their plain form (NFKC), drops space at the end of every line, and makes quotes,
/// dashes and spaces plain. Folding a second time changes nothing.
pub(super) fn fold(text: &str) -> String {
    if text.is_ascii() {
        return fold_lines(text);
    }
    fold_lines(&text.nfkc().collect::<String>())
}

fn fold_lines(text: &str) -> String {
    let mut folded = String::with_capacity(text.len());
    for (number, line) in text.split('\n').enumerate() {
        if number > 0 {
            folded.push('\n');
        }
        folded.extend(line.trim_end_matches(is_space).chars().map(plain));
    }
    folded
}

/// The place in `line` of the byte `column` of `folded`, which is `fold(line)`. `line` has no line feed.
///
/// The text before the place folds to the text before `column` (but for the spaces that folding drops at the end of
/// a line), and the text behind it to the text behind. So a range found in the folded form can be replaced in the
/// line itself, and every other byte stays. Spaces that folding dropped at the end of the line are behind the last
/// column.
///
/// # Errors
///
/// `column` falls inside what one character of the line folds to: a part of a ligature, say. The error is the range
/// of that character, with the marks and letters that fold together with it.
pub(super) fn place_of(line: &str, folded: &str, column: usize) -> Result<usize, Range<usize>> {
    if column == 0 || line.is_ascii() {
        return Ok(column);
    }
    // What of the folded line the characters read so far have given.
    let mut given = 0;
    for character in (Characters { line, from: 0 }) {
        for plain in line[character.clone()].nfkc().map(plain) {
            let end = given + plain.len_utf8();
            // The proof of the way back: what is given here is what stands in the folded line.
            if end <= folded.len()
                && folded
                    .get(given..end)
                    .is_none_or(|there| !there.starts_with(plain))
            {
                return Err(character);
            }
            given = end;
        }
        match given.cmp(&column) {
            Ordering::Less => {}
            Ordering::Equal => return Ok(character.end),
            Ordering::Greater => return Err(character),
        }
    }
    Err(0..line.len())
}

/// The ranges of a line that fold each on its own: a letter with its accents, and letters that fold to one.
struct Characters<'a> {
    line: &'a str,
    from: usize,
}

impl Iterator for Characters<'_> {
    type Item = Range<usize>;

    fn next(&mut self) -> Option<Range<usize>> {
        let start = self.from;
        let mut rest = self.line[start..].char_indices();
        rest.next()?;
        let end = rest
            .find(|&(at, character)| !joins(&self.line[start..start + at], character))
            .map_or(self.line.len(), |(at, _)| start + at);
        self.from = end;
        Some(start..end)
    }
}

/// `next` cannot be folded apart from `before`.
fn joins(before: &str, next: char) -> bool {
    // A mark belongs to the letter in front of it.
    let first = std::iter::once(next).nfkd().next().unwrap_or(next);
    if canonical_combining_class(first) != 0 {
        return true;
    }
    // Two letters can fold to one, as the parts of a Korean syllable do.
    let Some(last) = before.nfkc().last() else {
        return false;
    };
    let together = [last, next].into_iter().nfkc();
    let apart = std::iter::once(last).chain(std::iter::once(next).nfkc());
    !together.eq(apart)
}

/// What the old code trimmed: the spaces and line ends of JavaScript. The byte order mark is one of them, and the
/// next-line character U+0085 is not.
fn is_space(character: char) -> bool {
    character == '\u{feff}' || (character.is_whitespace() && character != '\u{85}')
}

fn plain(character: char) -> char {
    match character {
        '\u{2018}'..='\u{201b}' => '\'',
        '\u{201c}'..='\u{201f}' => '"',
        '\u{2010}'..='\u{2015}' | '\u{2212}' => '-',
        '\u{a0}' | '\u{2002}'..='\u{200a}' | '\u{202f}' | '\u{205f}' | '\u{3000}' => ' ',
        other => other,
    }
}

#[cfg(test)]
mod tests {
    use proptest::collection::vec;
    use proptest::prelude::*;

    use super::*;

    fn odd_text() -> impl Strategy<Value = String> {
        let odd = " \n\t\u{a0}\u{feff}\u{85}\u{2019}\u{201d}\u{2014}\u{2212}\u{3000}\u{301}\u{338}";
        let odd = proptest::sample::select(odd.chars().collect::<Vec<_>>());
        vec(prop_oneof![any::<char>(), odd], 0..40).prop_map(String::from_iter)
    }

    proptest! {
        /// The search relies on this: it folds the content once and the old texts once.
        #[test]
        fn folding_twice_is_folding_once(text in odd_text()) {
            let once = fold(&text);
            prop_assert_eq!(fold(&once), once);
        }
    }

    fn odd_line() -> impl Strategy<Value = String> {
        let odd = " a\t\u{a0}\u{2019}\u{2014}\u{2026}\u{fb01}\u{1c4}\u{a8}\u{e9}\u{301}\u{338}\u{323}\u{1100}\u{1161}\
                   \u{11a8}\u{ac00}\u{ff76}\u{ff9e}\u{9c7}\u{9be}";
        let odd = proptest::sample::select(odd.chars().collect::<Vec<_>>());
        vec(prop_oneof![any::<char>(), odd], 0..24)
            .prop_map(|line| line.into_iter().filter(|&c| c != '\n').collect())
    }

    proptest! {
        /// A place that is given back cuts the line where the folded line is cut.
        #[test]
        fn a_place_in_the_simple_form_cuts_the_line_at_the_same_text(line in odd_line()) {
            let folded = fold(&line);
            for column in (0..=folded.len()).filter(|&column| folded.is_char_boundary(column)) {
                let Ok(place) = place_of(&line, &folded, column) else {
                    continue;
                };
                let before: String = line[..place].nfkc().map(plain).collect();
                prop_assert_eq!(&folded[..column], before.as_str(), "column {}", column);
                prop_assert_eq!(&folded[column..], fold(&line[place..]), "column {}", column);
            }
        }
    }

    #[test]
    fn a_column_inside_a_character_has_no_place() {
        let line = "e\u{301}\u{fb01}\u{1100}\u{1161}x";
        let folded = fold(line);
        assert_eq!(folded, "\u{e9}fi\u{ac00}x");
        let places: Vec<_> = (0..=folded.len())
            .filter(|&column| folded.is_char_boundary(column))
            .map(|column| place_of(line, &folded, column))
            .collect();
        assert_eq!(places, [Ok(0), Ok(3), Err(3..6), Ok(6), Ok(12), Ok(13)]);
    }

    #[test]
    fn only_space_at_the_end_of_a_line_is_dropped() {
        assert_eq!(fold(" a \t\n\u{3000}b\u{feff}\nc\u{85}"), " a\n b\nc\u{85}");
    }
}
