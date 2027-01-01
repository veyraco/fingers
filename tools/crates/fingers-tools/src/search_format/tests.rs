use std::path::Path;

use serde_json::Value;

use super::*;
use crate::text::corpus::{self, Tree};

/// Needs the search engine, its ignore rules or its globs, a link, or a file system that refuses.
const GREP_WITH_THE_ENGINE: [&str; 18] = [
    "missing-path",
    "regular-expression",
    "bad-expression",
    "words-and-classes",
    "glob-name",
    "glob-anchored",
    "glob-any-depth",
    "glob-dot-slash",
    "glob-negated",
    "glob-braces",
    "gitignore-in-a-repository",
    "glob-beats-gitignore",
    "ignore-file",
    "binary-file",
    "utf-16",
    "empty-line",
    "searched-through-a-link",
    "links-are-not-followed",
];

/// The same for `find`. What stays has a pattern of a star and the end of a file name.
const FIND_WITH_THE_ENGINE: [&str; 21] = [
    "path-pattern",
    "path-pattern-any-depth",
    "path-pattern-deep",
    "everything-below",
    "dot-slash",
    "absolute-pattern",
    "folders-too",
    "star",
    "question-mark-and-class",
    "braces",
    "small-letters-ignore-case",
    "capital-letters-match-case",
    "case-of-a-path-pattern",
    "missing-path",
    "bad-pattern",
    "gitignore-without-a-repository",
    "gitignore-in-a-repository",
    "nested-repository",
    "flag-like-pattern",
    "brackets-in-the-search-path",
    "brackets-path-pattern",
];

/// Needs a disk, or the order of a dictionary, which the tool applies before it writes the names.
const LS_WITH_A_DISK: [&str; 6] = [
    "sorted-like-a-dictionary",
    "sorted-accents",
    "missing",
    "a-file",
    "no-permission",
    "links",
];

/// Stands in for the search engine: finds a plain text and answers like the real one, with each line once.
fn found_lines(tree: &Tree, args: &Value) -> Vec<(String, u64, String, bool)> {
    let folded = |text: &str| {
        if args["ignoreCase"] == true {
            text.to_lowercase()
        } else {
            text.to_owned()
        }
    };
    let pattern = folded(args["pattern"].as_str().unwrap());
    let context = context_lines(args["context"].as_f64()) as usize;
    let mut found = Vec::new();
    for (name, content) in tree.files_below(&searched(args)) {
        let content = String::from_utf8_lossy(content);
        let lines: Vec<_> = content.split_inclusive('\n').collect();
        let is_match: Vec<_> = lines.iter().map(|line| folded(line).contains(&pattern)).collect();
        for (at, line) in lines.iter().enumerate() {
            let near = at.saturating_sub(context)..=at.saturating_add(context).min(lines.len() - 1);
            if is_match[near].contains(&true) {
                found.push((name.clone(), at as u64 + 1, line.to_string(), is_match[at]));
            }
        }
    }
    found
}

/// The folder or file a call searches.
fn searched(args: &Value) -> std::path::PathBuf {
    Path::new("/workspace").join(args["path"].as_str().unwrap_or_default())
}

#[test]
fn every_vector_of_a_plain_search_gives_the_recorded_answer() {
    let mut grouped = 0;
    for vector in corpus::vectors_except("grep", &GREP_WITH_THE_ENGINE) {
        let (id, args) = (vector["id"].as_str().unwrap(), &vector["args"]);
        // The corpus records the old form. A vector with DV-06 holds the grouped one; one with DV-74 only has
        // other notices.
        let form = match vector.get("deviation").filter(|deviation| **deviation != "DV-74") {
            None => SearchForm::Lines,
            Some(deviation) => {
                assert_eq!(deviation, "DV-06", "{id}");
                grouped += 1;
                SearchForm::Grouped
            }
        };
        let format = MatchFormat {
            form,
            context: context_lines(args["context"].as_f64()),
            limit: ResultLimit::new(args["limit"].as_f64(), DEFAULT_MATCHES),
            max_bytes: 51_200,
        };
        let found = found_lines(&Tree::of(&vector), args);
        let lines = found.iter().map(|(path, number, text, is_match)| FoundLine {
            path,
            number: *number,
            text,
            is_match: *is_match,
        });
        let answer = format_matches(format, lines);
        let expected = &vector["expect"];
        assert_eq!(answer.text, corpus::text(&expected["text"]), "{id}");
        assert_eq!(answer.truncated, expected.get("details").is_some(), "{id}");
        if let Some(bytes) = expected["details"]["truncation"]["totalBytes"].as_u64() {
            assert_eq!(answer.bytes as u64, bytes, "{id}");
        }
    }
    assert!(grouped > 0);
}

#[test]
fn every_vector_of_found_or_listed_names_gives_the_recorded_answer() {
    let find = corpus::vectors_except("find", &FIND_WITH_THE_ENGINE);
    for vector in find {
        let args = &vector["args"];
        let ending = args["pattern"].as_str().unwrap().strip_prefix('*').unwrap();
        let tree = Tree::of(&vector);
        let mut paths = tree.files_below(&searched(args));
        paths.retain(|(path, _)| path.ends_with(ending));
        let limit = ResultLimit::new(args["limit"].as_f64(), DEFAULT_PATHS);
        assert_names(
            &vector,
            format_paths(limit, 51_200, paths.iter().map(|(path, _)| path)),
        );
    }
    for vector in corpus::vectors_except("ls", &LS_WITH_A_DISK) {
        let args = &vector["args"];
        let mut entries = Tree::of(&vector).names_in(&searched(args));
        entries.sort_by_key(|name| name.trim_end_matches('/').to_lowercase());
        let limit = ResultLimit::new(args["limit"].as_f64(), DEFAULT_ENTRIES);
        assert_names(&vector, format_entries(limit, 51_200, entries));
    }
}

/// Compares an answer of `find` or `ls`. Where a limit cut a list of `find` at random, the vector holds only the
/// number of its lines and the notice.
fn assert_names(vector: &Value, answer: Listing) {
    let (id, expected) = (vector["id"].as_str().unwrap(), &vector["expect"]);
    if let Some(notice) = expected.get("notice") {
        let (lines, shown_notice) = answer.text.split_once("\n\n").unwrap();
        assert_eq!(shown_notice, notice, "{id}");
        assert_eq!(
            lines.lines().count() as u64,
            expected["lines"].as_u64().unwrap(),
            "{id}"
        );
    } else {
        assert_eq!(answer.text, corpus::text(&expected["text"]), "{id}");
    }
    assert_eq!(answer.truncated, expected.get("details").is_some(), "{id}");
    if let Some(bytes) = expected["details"]["truncation"]["totalBytes"].as_u64() {
        assert_eq!(answer.bytes as u64, bytes, "{id}");
    }
}

#[test]
fn a_search_stops_only_when_nothing_can_change_the_answer() {
    let format = MatchFormat {
        form: SearchForm::Grouped,
        context: 2,
        limit: ResultLimit::new(Some(1.0), DEFAULT_MATCHES),
        max_bytes: 1_000,
    };
    let line = |path, number, is_match| FoundLine {
        path,
        number,
        text: "x\n",
        is_match,
    };
    let mut list = MatchList::new(format);
    assert!(list.push(line("a", 1, true)).is_continue());
    // A second match is proven here, but line 3 still belongs to the first one.
    assert!(list.push(line("a", 2, true)).is_continue());
    assert!(list.push(line("a", 3, false)).is_break());
    let answer = list.finish();
    assert_eq!(
        answer.text,
        "a\n  1: x\n  2- x\n  3- x\n\n[At least 2 matches; for the next page set after to path:line of the last \
         match shown, or refine pattern]"
    );

    // Without a second match the search has to go on to the end, and there is no notice.
    let mut list = MatchList::new(format);
    assert!(list.push(line("a", 1, true)).is_continue());
    assert!(list.push(line("a", 3, false)).is_continue());
    assert!(!list.finish().truncated);
}

#[test]
fn rows_behind_the_byte_limit_are_counted_and_not_kept() {
    let names = (0..1_000_000).map(|n| format!("{n:07}"));
    let mut rows = Rows::new(100);
    names.for_each(|name| rows.push(&name));
    assert_eq!(rows.bytes, 8_000_000);
    assert!(rows.text.len() <= 100 + 8);
}

#[test]
fn a_full_page_ends_the_search_and_says_at_least_how_many_there_are() {
    let mut taken = 0;
    let names = (0..1_000).map(|n| format!("{n:07}")).inspect(|_| taken += 1);
    let answer = format_paths(ResultLimit::new(None, DEFAULT_PATHS), 100, names);
    // 100 bytes hold twelve rows of seven bytes. The thirteenth proves that there is more, and no name behind it
    // is read.
    assert_eq!(taken, 13);
    assert!(answer.text.ends_with(
        "0000011\n\n[At least 13 results; for the next page set after to the last one shown, or refine pattern. \
         100B limit reached]"
    ));

    let format = MatchFormat {
        form: SearchForm::Lines,
        context: 0,
        limit: ResultLimit::new(None, DEFAULT_MATCHES),
        max_bytes: 100,
    };
    let mut list = MatchList::new(format);
    let mut number = 0;
    while number < 1_000 {
        number += 1;
        let line = FoundLine {
            path: "a",
            number,
            text: "x\n",
            is_match: true,
        };
        if list.push(line).is_break() {
            break;
        }
    }
    assert!(number < 20, "{number}");
    assert!(
        list.finish()
            .text
            .contains(&format!("At least {number} matches; "))
    );
}
