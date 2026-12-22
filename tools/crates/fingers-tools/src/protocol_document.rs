//! Holds `tools/PROTOCOL.md` to the code: every example line of the document must be a message this crate reads
//! and writes the same way.

use std::collections::BTreeSet;

use serde_json::Value;

use crate::args::TOOL_NAMES;
use crate::protocol::{Request, Response};

const DOCUMENT: &str = include_str!("../../../PROTOCOL.md");

/// The example blocks: lists of lines, each marked with its direction.
fn examples() -> Vec<Vec<&'static str>> {
    let blocks = DOCUMENT.split("```jsonl\n").skip(1);
    blocks
        .map(|rest| rest.split("```").next().unwrap().lines().collect())
        .collect()
}

#[test]
fn every_example_is_a_message_of_the_protocol() {
    let lines: Vec<_> = examples().concat();
    assert!(!lines.is_empty());
    for line in lines {
        let same = |written: Value, text: &str| {
            assert_eq!(written, serde_json::from_str::<Value>(text).unwrap(), "{line}");
        };
        if let Some(text) = line.strip_prefix("→ ") {
            let request =
                Request::from_line(text.as_bytes()).unwrap_or_else(|error| panic!("{line}: {error}"));
            same(serde_json::to_value(&request).unwrap(), text);
        } else if let Some(text) = line.strip_prefix("← ") {
            let response: Response =
                serde_json::from_str(text).unwrap_or_else(|error| panic!("{line}: {error}"));
            same(serde_json::to_value(&response).unwrap(), text);
        } else {
            panic!("a line without a direction: {line}");
        }
    }
}

#[test]
fn every_tool_has_an_example_with_its_answer() {
    let mut shown = BTreeSet::new();
    for block in examples() {
        let mut open = BTreeSet::new();
        for line in block {
            if let Some(text) = line.strip_prefix("→ ") {
                if let Request::Exec(request) = Request::from_line(text.as_bytes()).unwrap() {
                    request.call().unwrap_or_else(|error| panic!("{line}: {error}"));
                    open.insert(request.id.to_string());
                    shown.insert(request.tool);
                }
            } else if let Some(text) = line.strip_prefix("← ") {
                match serde_json::from_str(text).unwrap() {
                    Response::Update { id, .. } => assert!(open.contains(id.as_str()), "{line}"),
                    Response::Result { id: Some(id), .. } => assert!(open.remove(id.as_str()), "{line}"),
                    Response::Result { id: None, .. } => {}
                }
            }
        }
        assert!(open.is_empty(), "no answer for {open:?}");
    }
    assert_eq!(shown, TOOL_NAMES.map(str::to_owned).into());
}
