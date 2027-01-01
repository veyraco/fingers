//! Runs every recorded call of `conformance/tools/` on a real disk, with the real shell.

use std::fs;
use std::thread;
use std::time::Duration;

use serde_json::{Value, json};

use super::disk::hash_of;
use super::scratch::Scratch;
use crate::protocol::{SearchForm, Status, ToolOutput, ToolRequest};
use crate::text::corpus;
use crate::{CancelToken, PathPolicy};

/// Runs all calls of one tool.
fn check(tool: &str) {
    let vectors = corpus::vectors(tool);
    assert!(!vectors.is_empty());
    for vector in vectors {
        let id = vector["id"].as_str().unwrap();
        let scratch = Scratch::new();
        let is_closed = scratch.fill(&vector["tree"]);
        if is_closed && rustix::process::geteuid().is_root() {
            continue;
        }
        // The processes that stay are counted from `/proc`, which only Linux has.
        if id == "background-process" && !cfg!(target_os = "linux") {
            continue;
        }
        let output = call(&scratch, tool, id, &vector);
        let expected = &vector["expect"];
        let is_error = output.status == Status::Error;
        assert_eq!(is_error, expected["is_error"], "{tool} {id}: {}", output.text);
        check_text(&scratch, &output, &vector);
        check_facts(&scratch, &output, tool, &vector);
        check_changes(&scratch, expected, id);
        if !output.full.is_empty() {
            fs::remove_file(&output.full).unwrap();
        }
    }
}

fn call(scratch: &Scratch, tool: &str, id: &str, vector: &Value) -> ToolOutput {
    // The engine repairs the arguments of `edit` before it sends them.
    let mut args = vector["expect"]
        .get("prepared")
        .unwrap_or(&vector["args"])
        .clone();
    for (name, value) in args.as_object_mut().unwrap() {
        if value.get("$text").is_some() {
            *value = corpus::text(value).into();
        } else if let Some(text) = value.as_str().filter(|_| name != "content") {
            *value = scratch.real(text).into();
        }
    }
    let request = ToolRequest {
        search_form: if vector["deviation"] == "DV-06" {
            SearchForm::Grouped
        } else {
            SearchForm::Lines
        },
        ..scratch.request(tool, args)
    };
    let policy = if id == "home-path" {
        // The old tool read everywhere. Here the workspace has to hold the home folder.
        PathPolicy::from_disk(scratch.root(), &[]).unwrap()
    } else {
        scratch.policy()
    };
    let cancel = CancelToken::new();
    if let Some(wait) = vector["abort_after_ms"].as_u64() {
        let cancel = cancel.clone();
        thread::spawn(move || {
            thread::sleep(Duration::from_millis(wait));
            cancel.cancel();
        });
    }
    scratch.run_with(&request, &policy, &cancel)
}

fn check_text(scratch: &Scratch, output: &ToolOutput, vector: &Value) {
    let (id, expected) = (&vector["id"], &vector["expect"]);
    let mut text = scratch.recorded(&output.text);
    if !output.full.is_empty() {
        text = text.replace(&output.full, "<full-output>");
    }
    if vector["order"] == "any" {
        let (shown, notice) = text.rsplit_once("\n\n").unwrap();
        assert_eq!(json!(shown.lines().count()), expected["lines"], "{id}");
        assert_eq!(notice, expected["notice"], "{id}");
        return;
    }
    let expected = corpus::text(&expected["text"]);
    if vector["order"] == "lines" {
        assert_eq!(sorted(&text), sorted(&expected), "{id}");
    } else {
        // The files of a search come sorted here, so the order `files` needs no care.
        assert_eq!(text, expected, "{id}");
    }
}

fn sorted(text: &str) -> Vec<&str> {
    let mut lines: Vec<_> = text.split('\n').collect();
    lines.sort_unstable();
    lines
}

fn check_facts(scratch: &Scratch, output: &ToolOutput, tool: &str, vector: &Value) {
    let (id, expected) = (&vector["id"], &vector["expect"]);
    let details = &expected["details"];
    let is_cut = details["truncation"]["truncated"] == true
        || [
            "matchLimitReached",
            "resultLimitReached",
            "entryLimitReached",
            "linesTruncated",
        ]
        .iter()
        .any(|name| details.get(name).is_some());
    assert_eq!(output.truncated, is_cut, "{id}");

    match expected.get("full_output") {
        Some(full) => assert_eq!(fs::read(&output.full).unwrap(), corpus::bytes(full), "{id}"),
        None => assert_eq!(output.full, "", "{id}"),
    }

    let file = || {
        let name = vector["args"]["path"].as_str().unwrap().trim_start_matches('@');
        let name = name.strip_prefix("/workspace/").unwrap_or(name);
        fs::read(scratch.place(name))
    };
    match expected.get("image") {
        Some(image) => {
            let [shown] = output.images.as_slice() else {
                panic!("{id}: {} images", output.images.len())
            };
            assert_eq!(shown.media_type, image["mime_type"], "{id}");
            assert_eq!(image["same_bytes"], true, "{id}");
            assert_eq!(shown.data, file().unwrap(), "{id}");
        }
        None => assert!(output.images.is_empty(), "{id}"),
    }

    let is_file_tool = ["read", "edit", "write"].contains(&tool) && output.status == Status::Ok;
    assert_eq!(output.details.content_hash.is_some(), is_file_tool, "{id}");
    if is_file_tool && let Ok(content) = file() {
        assert_eq!(output.details.content_hash, Some(hash_of(&content)), "{id}");
        assert_eq!(output.details.bytes, Some(content.len() as u64), "{id}");
    }
    assert_eq!(
        json!(output.details.first_changed_line),
        details["firstChangedLine"],
        "{id}"
    );
}

fn check_changes(scratch: &Scratch, expected: &Value, id: &str) {
    for (name, content) in expected["changes"].as_object().into_iter().flatten() {
        let path = scratch.place(name);
        if content.is_null() {
            assert!(!path.exists(), "{id}: {name}");
        } else {
            assert_eq!(fs::read(path).unwrap(), corpus::bytes(content), "{id}: {name}");
        }
    }
}

#[test]
fn every_vector_of_read_passes_on_a_disk() {
    check("read");
}

#[test]
fn every_vector_of_write_passes_on_a_disk() {
    check("write");
}

#[test]
fn every_vector_of_edit_passes_on_a_disk() {
    check("edit");
}

#[test]
fn every_vector_of_ls_passes_on_a_disk() {
    check("ls");
}

#[test]
fn every_vector_of_grep_passes_on_a_disk() {
    check("grep");
}

#[test]
fn every_vector_of_find_passes_on_a_disk() {
    check("find");
}

#[test]
fn every_vector_of_bash_passes_with_a_shell() {
    check("bash");
}
