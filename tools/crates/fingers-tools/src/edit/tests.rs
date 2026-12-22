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
    assert_eq!(error("", "  "), OUTSIDE_THE_CONTENT);
    // The last line consists of spaces and has no line feed.
    assert_eq!(
        error("say \u{201c}hi\u{201d}\n  ", "say \"hi\""),
        OTHER_LINE_COUNT
    );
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

proptest! {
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
