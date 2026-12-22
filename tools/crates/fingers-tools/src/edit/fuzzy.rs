//! The simple form of a text, in which two texts that look the same are the same.

use unicode_normalization::UnicodeNormalization;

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

    #[test]
    fn only_space_at_the_end_of_a_line_is_dropped() {
        assert_eq!(fold(" a \t\n\u{3000}b\u{feff}\nc\u{85}"), " a\n b\nc\u{85}");
    }
}
