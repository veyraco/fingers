use proptest::collection::vec;
use proptest::prelude::*;
use serde_json::{Value, json};

use super::*;
use crate::protocol::MAX_DIFF_BYTES;
use crate::text::corpus;

/// A file that is missing, is a folder, or may not be written.
const WITH_A_DISK: [&str; 3] = ["missing-file", "a-folder", "no-permission"];

#[test]
fn every_vector_of_an_edit_gives_the_recorded_answer() {
    for vector in corpus::vectors_except("edit", &WITH_A_DISK) {
        let (id, expected) = (vector["id"].as_str().unwrap(), &vector["expect"]);
        // The engine repairs the arguments before it sends them.
        let args = expected.get("prepared").unwrap_or(&vector["args"]);
        let texts: Vec<_> = args["edits"]
            .as_array()
            .into_iter()
            .flatten()
            .map(replacement)
            .collect();
        let edits: Vec<_> = texts
            .iter()
            .map(|(old_text, new_text)| Replacement { old_text, new_text })
            .collect();
        let original = corpus::text(&vector["tree"]["a.txt"]);

        let answer = apply_edits(&original, &edits, args["path"].as_str().unwrap());
        assert_eq!(answer.is_err(), expected["is_error"], "{id}");
        match answer {
            Err(error) => assert_eq!(error.to_string(), corpus::text(&expected["text"]), "{id}"),
            Ok(edited) => {
                assert_eq!(edited.text, corpus::text(&expected["text"]), "{id}");
                assert_eq!(
                    edited.content,
                    corpus::text(&expected["changes"]["a.txt"]),
                    "{id}"
                );
                assert_eq!(edited.diff, corpus::text(&expected["details"]["diff"]), "{id}");
                assert_eq!(
                    json!(edited.first_changed_line),
                    expected["details"]["firstChangedLine"],
                    "{id}"
                );
                assert!(!edited.diff_truncated, "{id}");
            }
        }
    }
}

fn replacement(edit: &Value) -> (String, String) {
    (corpus::text(&edit["oldText"]), corpus::text(&edit["newText"]))
}

fn edit(original: &str, old_text: &str, new_text: &str) -> Result<Edited, EditError> {
    apply_edits(original, &[Replacement { old_text, new_text }], "a.txt")
}

#[test]
fn a_long_diff_is_cut_at_a_line_end() {
    let new_text = "a new line of forty characters, or more\n".repeat(10_000);
    let edited = edit("one\ntwo\n", "two\n", &new_text).unwrap();
    assert!(edited.diff_truncated);
    assert!(edited.diff.len() <= MAX_DIFF_BYTES);
    assert!(
        edited
            .diff
            .starts_with("     1 one\n-    2 two\n+    2 a new line")
    );
    assert!(edited.diff.ends_with("or more"));
    assert_eq!(edited.first_changed_line, Some(2));
}

#[test]
fn odd_old_texts_get_the_old_errors() {
    let error = |original, old| edit(original, old, "x").unwrap_err().to_string();
    // Only spaces: nothing is left of the old text after folding, and the gaps between characters are counted.
    assert!(error("abc\n", "  ").starts_with("Found 3 occurrences of the text"));
    assert!(error("", "  ").starts_with("Could not find the exact text"));
}

#[test]
fn a_last_line_of_spaces_does_not_stop_a_loose_match() {
    let edited = edit("say \u{201c}hi\u{201d}\n  ", "say \"hi\"", "x").unwrap();
    assert_eq!(edited.content, "x\n  ");
}

/// Lines with different words, and for each of them how it ends.
fn file() -> impl Strategy<Value = Vec<(String, &'static str)>> {
    vec(prop_oneof![Just("\n"), Just("\r\n")], 1..80).prop_map(|ends| {
        ends.into_iter()
            .enumerate()
            .map(|(number, end)| (format!("line <{number}>"), end))
            .collect()
    })
}

/// Does `edits` on `original`, each an old and a new text.
fn edit_all(original: &str, edits: &[(&str, &str)]) -> Result<Edited, EditError> {
    let edits: Vec<_> = edits
        .iter()
        .map(|&(old_text, new_text)| Replacement { old_text, new_text })
        .collect();
    apply_edits(original, &edits, "a.txt")
}

#[test]
fn a_loose_match_replaces_only_the_place_it_found() {
    let original =
        "\u{201c}a\u{201d}\u{a0}\u{2014} \u{fb01}le: name = \u{2018}old\u{2019} \u{fb02}ag\u{a0}\u{2013}  \n";
    let edited = edit(original, "name = 'old'", "name = 'new'").unwrap();
    assert_eq!(
        edited.content,
        "\u{201c}a\u{201d}\u{a0}\u{2014} \u{fb01}le: name = 'new' \u{fb02}ag\u{a0}\u{2013}  \n"
    );
}

#[test]
fn a_loose_match_of_two_places_is_refused() {
    let error = edit(
        "say \u{2018}x\u{2019} \u{fb01}\nsay \u{2018}x\u{2019}\n",
        "say 'x'",
        "y",
    )
    .unwrap_err();
    assert!(error.to_string().starts_with("Found 2 occurrences of the text"));
}

#[test]
fn a_loose_match_that_cuts_a_character_is_refused_with_the_text_there() {
    // It begins inside the ligature, ends inside it, and begins inside a character of two letters and an accent.
    for (original, old_text, there) in [
        ("a \u{fb01}le\n", "ile", "\u{fb01}"),
        ("a \u{fb01}le\n", "a f", "\u{fb01}"),
        ("\u{01c4} \u{2019}x\u{2019}\n", "\u{17d} 'x'", "\u{01c4}"),
    ] {
        let error = edit(original, old_text, "y").unwrap_err().to_string();
        assert!(error.contains("only a part of"), "{old_text}: {error}");
        assert!(error.contains(there), "{old_text}: {error}");
    }
    let error = edit_all("\u{fb01}le\nb\n", &[("b", "c"), ("ile", "y")]).unwrap_err();
    assert!(error.to_string().contains("edits[1]"), "{error}");
    // The text there is comes from the line of the cut, also when that is not the first one.
    let error = edit("\u{e9}\u{e9}\u{e9}\n\u{fb01}le\n", "ile", "y")
        .unwrap_err()
        .to_string();
    assert!(error.contains("\"\u{fb01}\""), "{error}");
}

#[test]
fn a_loose_match_keeps_the_line_ends_and_the_spaces_around_it() {
    let edited = edit(
        "x \u{2019}a\u{2019} y\r\nsecond \u{201d}\r\n",
        "'a' y\nsecond",
        "b\nthird",
    )
    .unwrap();
    assert_eq!(edited.content, "x b\r\nthird \u{201d}\r\n");
    // Spaces at a line end are part of a match only when it goes on to the next line.
    let edited = edit("a  \n\u{2019}b\u{2019}   \nc\n", "\n'b'", "\nB").unwrap();
    assert_eq!(edited.content, "a  \nB   \nc\n");
    // A letter and its accent are one character, and the match may begin in front of it.
    let edited = edit("cafe\u{301} \u{2019}x\u{2019}\u{2014}\n", "\u{e9} 'x'", "X").unwrap();
    assert_eq!(edited.content, "cafX\u{2014}\n");
    // An old text that ends in a space takes the space of the file with it.
    let edited = edit("say \u{2019}a\u{2019} now\n", "say 'a' ", "say 'b' ").unwrap();
    assert_eq!(edited.content, "say 'b' now\n");
}

#[test]
fn an_exact_match_changes_only_its_own_bytes() {
    let original = "\u{feff}\u{201c}q\u{201d} \u{fb01}  \r\ncat = 1\u{a0}\r\n";
    let edited = edit(original, "cat = 1", "cat = 2").unwrap();
    assert_eq!(edited.content, original.replace("cat = 1", "cat = 2"));
}

#[test]
fn several_edits_of_one_call_find_their_places_in_the_same_original() {
    let edited = edit_all(
        "\u{201c}one\u{201d} \u{fb01} two\u{a0}three \u{2014} four\u{a0}\u{2019}\n",
        &[("\"one\"", "1"), ("two three", "2 3"), ("four", "4")],
    )
    .unwrap();
    assert_eq!(edited.content, "1 \u{fb01} 2 3 \u{2014} 4\u{a0}\u{2019}\n");
}

/// Text around a match with characters that the simple form writes in another way.
fn odd_surroundings() -> impl Strategy<Value = String> {
    let parts = [
        "\u{201c}", "\u{201d}", "\u{2014}", "\u{a0}", "\u{3000}", "\u{fb01}", "\u{ff21}", "e\u{301}",
        "\u{2026}", "a", " ", "\t", "\n", "\r\n",
    ];
    vec(proptest::sample::select(parts.to_vec()), 0..16).prop_map(|parts| parts.concat())
}

proptest! {
    #[test]
    fn a_loose_match_keeps_every_byte_outside_it(before in odd_surroundings(), after in odd_surroundings()) {
        let original = format!("{before}\u{2019}mid\u{2019}{after}");
        let edited = edit(&original, "'mid'", "new").unwrap();
        prop_assert_eq!(edited.content, format!("{before}new{after}"));
    }

    #[test]
    fn an_edit_and_its_reverse_give_the_file_back(
        lines in file(),
        chosen in vec(any::<prop::sample::Index>(), 1..4),
        new_text in "[a-z€]{0,6}",
        mark in prop_oneof![Just(""), Just(BYTE_ORDER_MARK)],
    ) {
        let original = lines.iter().fold(mark.to_owned(), |file, (line, end)| file + line + end);
        let mut chosen: Vec<_> = chosen.iter().map(|index| index.index(lines.len())).collect();
        chosen.sort_unstable();
        chosen.dedup();
        let pairs: Vec<_> = chosen.iter().map(|n| (format!("<{n}>"), format!("<{new_text}{n}!>"))).collect();
        let there: Vec<_> = pairs.iter().map(|(old_text, new_text)| Replacement { old_text, new_text }).collect();
        let back: Vec<_> = pairs.iter().map(|(old_text, new_text)| Replacement {
            old_text: new_text,
            new_text: old_text,
        }).collect();

        let edited = apply_edits(&original, &there, "a.txt").unwrap();
        prop_assert_ne!(&edited.content, &original);
        prop_assert_eq!(edited.first_changed_line, Some(chosen[0] + 1));
        prop_assert_eq!(edited.diff.matches("\n+").count(), chosen.len());
        let restored = apply_edits(&edited.content, &back, "a.txt").unwrap();
        prop_assert_eq!(restored.content, original);
    }

    /// The line ends of a file change nothing about what an edit does.
    #[test]
    fn the_result_is_the_edited_text_whatever_the_line_ends(
        lines in vec(("[ab ]{0,3}", prop_oneof![Just("\n"), Just("\r\n"), Just("\r"), Just("")]), 0..12),
        old_text in "[ab \n]{1,4}",
        new_text in "[ab\n]{0,4}",
    ) {
        let original: String = lines.iter().map(|(line, end)| format!("{line}{end}")).collect();
        let plain = with_line_feeds(&original).into_owned();
        match (edit(&original, &old_text, &new_text), edit(&plain, &old_text, &new_text)) {
            (Ok(edited), Ok(expected)) => {
                prop_assert_eq!(with_line_feeds(&edited.content), expected.content);
                prop_assert_eq!(edited.diff, expected.diff);
            }
            (edited, expected) => {
                prop_assert_eq!(edited, expected);
            }
        }
    }
}
