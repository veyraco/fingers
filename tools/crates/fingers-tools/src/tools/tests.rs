//! What the recorded calls do not show: the limits of a call, and what it may not touch.

use std::cell::Cell;
use std::fs;
use std::num::NonZeroU32;
use std::path::Path;
use std::process::Command;
use std::thread;
use std::time::{Duration, Instant};

use rustix::fs::OFlags;
use serde_json::{Value, json};

use super::scratch::Scratch;
use super::stop::Stop;
use super::{cursor, disk};
use crate::protocol::{SearchForm, SizeLimit, Status, ToolOutput, ToolRequest};
use crate::search_format::{DEFAULT_MATCHES, FoundLine, MatchFormat, ResultLimit, format_matches};
use crate::text::MAX_LINE_UNITS;
use crate::{CancelToken, Guard, HostVariables, PathPolicy, Sink};

const OUTSIDE: &str =
    include_str!("../../../../../conformance/texts/tools/common/path_outside_workspace.txt");
const PROTECTED: &str = include_str!("../../../../../conformance/texts/tools/common/path_protected.txt");

thread_local! {
    /// What the test of this thread wants to happen when `write` or `edit` begins to replace its file.
    static AT_REPLACEMENT: Cell<Option<Box<dyn FnOnce()>>> = const { Cell::new(None) };
}

/// Runs what a test has put into [`AT_REPLACEMENT`]. `write` and `edit` call it directly before the replacement: no test
/// could hit that moment by waiting.
pub(super) fn before_replacement() {
    if let Some(step) = AT_REPLACEMENT.take() {
        step();
    }
}

fn error_of(output: ToolOutput) -> String {
    assert_eq!(output.status, Status::Error, "{}", output.text);
    output.text
}

/// Some calls of every tool that names a path.
fn calls_at(path: &str) -> [(&'static str, Value); 6] {
    [
        ("read", json!({"path": path})),
        ("write", json!({"path": path, "content": "new"})),
        (
            "edit",
            json!({"path": path, "edits": [{"oldText": "a", "newText": "b"}]}),
        ),
        ("ls", json!({"path": path})),
        ("grep", json!({"path": path, "pattern": "a"})),
        ("find", json!({"path": path, "pattern": "*"})),
    ]
}

fn pipe(path: &Path) {
    let made = Command::new("mkfifo").arg(path).status().unwrap();
    assert!(made.success());
}

#[test]
fn no_tool_leaves_the_workspace() {
    let scratch = Scratch::new();
    let secret = scratch.file("/outside/secret/a.txt", "a secret");
    scratch.link("to-file", &secret);
    scratch.link("to-folder", scratch.outside().join("secret"));
    let paths = [
        "to-file",
        "to-folder",
        "to-folder/a.txt",
        "to-folder/new.txt",
        "../outside/secret/a.txt",
        "~/x.txt",
        secret.to_str().unwrap(),
    ];
    for path in paths {
        for (tool, args) in calls_at(path) {
            assert_eq!(error_of(scratch.run(tool, args)), OUTSIDE, "{tool} {path}");
        }
    }
    assert_eq!(fs::read_to_string(&secret).unwrap(), "a secret");
    assert!(!scratch.outside().join("secret/new.txt").exists());

    // The working folder of a call is no way out either.
    let request = ToolRequest {
        cwd: scratch.outside(),
        ..scratch.request("bash", json!({"command": "touch made"}))
    };
    let answer = scratch.run_with(&request, &scratch.policy(), &CancelToken::new());
    assert_eq!(error_of(answer), OUTSIDE);
    assert!(!scratch.outside().join("made").exists());
}

#[test]
fn a_relative_working_folder_is_an_error() {
    let scratch = Scratch::new();
    let request = ToolRequest {
        cwd: "src".into(),
        ..scratch.request("ls", json!({}))
    };
    let answer = scratch.run_with(&request, &scratch.policy(), &CancelToken::new());
    assert_eq!(error_of(answer), "cwd is not an absolute path");
}

/// The moment between the decision about a path and its opening: the path now leads through a link.
#[test]
fn a_link_that_appears_after_the_decision_is_not_followed() {
    let scratch = Scratch::new();
    scratch.file("/outside/secret/a.txt", "a secret");
    let folder = scratch.link("folder", scratch.outside().join("secret"));
    let file = scratch.link("file", scratch.outside().join("secret/a.txt"));
    let new = OFlags::WRONLY | OFlags::CREATE;
    assert!(disk::open(&folder.join("a.txt"), OFlags::RDONLY).is_err());
    assert!(disk::open(&folder.join("new.txt"), new).is_err());
    assert!(disk::open(&file, OFlags::RDONLY).is_err());
    assert!(disk::Folder::open(&folder).is_err());
    assert!(disk::Folder::open_or_make(&folder.join("new")).is_err());
    let root = disk::Folder::open(&scratch.workspace()).unwrap();
    assert!(root.file(Path::new("folder/a.txt"), OFlags::RDONLY).is_err());
    assert_eq!(fs::read_dir(scratch.outside().join("secret")).unwrap().count(), 1);
}

#[test]
fn a_link_to_nothing_makes_no_file_at_its_target() {
    let scratch = Scratch::new();
    scratch.link("inside", "absent.txt");
    scratch.link("outside", scratch.outside().join("absent.txt"));
    scratch.link("folder", scratch.outside().join("absent"));
    for path in ["inside", "outside", "folder", "folder/new.txt"] {
        for (tool, args) in calls_at(path) {
            if ["write", "edit"].contains(&tool) {
                error_of(scratch.run(tool, args));
            }
        }
    }
    assert!(!scratch.workspace().join("absent.txt").exists());
    assert!(!scratch.outside().join("absent.txt").exists());
    assert!(!scratch.outside().join("absent").exists());
}

#[test]
fn a_closed_folder_is_closed_for_every_tool() {
    let scratch = Scratch::new();
    scratch.file("a.txt", "a");
    scratch.file("closed/a.txt", "a");
    scratch.file("real/a.txt", "a");
    scratch.file("open/a.txt", "a");
    scratch.link("named", "real");
    let closed = [
        "closed".into(),
        scratch.workspace().join("named"),
        "later".into(),
        // One file can be closed too.
        "open/a.txt".into(),
    ];
    let policy = PathPolicy::from_disk(&scratch.workspace(), &closed).unwrap();
    let run = |tool, args| scratch.run_with(&scratch.request(tool, args), &policy, &CancelToken::new());
    for path in [
        "closed",
        "closed/a.txt",
        "named/a.txt",
        "real/a.txt",
        "later/a.txt",
        "open/a.txt",
    ] {
        for (tool, args) in calls_at(path) {
            assert_eq!(error_of(run(tool, args)), PROTECTED, "{tool} {path}");
        }
    }
    // A search from above goes around it.
    assert_eq!(run("grep", json!({"pattern": "a"})).text, "a.txt\n  1: a");
    assert_eq!(run("find", json!({"pattern": "a.txt"})).text, "a.txt");
}

#[test]
fn a_workspace_inside_a_closed_folder_is_no_workspace() {
    let scratch = Scratch::new();
    assert!(PathPolicy::from_disk(&scratch.workspace(), &["..".into()]).is_err());
}

#[test]
fn a_pipe_holds_no_call() {
    let scratch = Scratch::new();
    pipe(&scratch.workspace().join("pipe"));
    let started = Instant::now();
    for (tool, args) in calls_at("pipe") {
        error_of(scratch.run(tool, args));
    }
    // A search leaves it out.
    scratch.file("a.txt", "a");
    assert_eq!(scratch.run("grep", json!({"pattern": "a"})).text, "a.txt\n  1: a");

    // The same for a pipe that is named like an ignore file.
    scratch.file("inner/a.txt", "a");
    pipe(&scratch.workspace().join("inner/.gitignore"));
    assert_eq!(scratch.run("grep", json!({"pattern": "a"})).text, "a.txt\n  1: a");
    let answer = error_of(scratch.run("find", json!({"pattern": "*", "path": "inner"})));
    assert!(answer.starts_with("not a regular file: "), "{answer}");
    assert!(started.elapsed() < Duration::from_secs(5));
}

#[test]
fn a_cancelled_call_changes_nothing() {
    let scratch = Scratch::new();
    scratch.file("old.txt", "a");
    let cancel = CancelToken::new();
    cancel.cancel();
    for (tool, args) in calls_at("old.txt").into_iter().chain(calls_at("new/file.txt")) {
        let answer = scratch.run_with(&scratch.request(tool, args), &scratch.policy(), &cancel);
        assert_eq!(error_of(answer), "Operation aborted", "{tool}");
    }
    let request = scratch.request("bash", json!({"command": "touch made"}));
    let answer = scratch.run_with(&request, &scratch.policy(), &cancel);
    assert_eq!(answer.details.exit_code, None);
    assert_eq!(answer.details.bytes, Some(0));
    assert_eq!(error_of(answer), "Command aborted");
    let names: Vec<_> = fs::read_dir(scratch.workspace()).unwrap().collect();
    assert_eq!(names.len(), 1);
    assert_eq!(
        fs::read_to_string(scratch.workspace().join("old.txt")).unwrap(),
        "a"
    );
}

#[test]
fn a_cancel_after_the_replacement_began_does_not_stop_it() {
    let scratch = Scratch::new();
    let edit = json!({"oldText": "old", "newText": "new"});
    let ends = [
        ("write", json!({"path": "a.txt", "content": "new"})),
        ("edit", json!({"path": "a.txt", "edits": [edit]})),
    ]
    .map(|(tool, args)| {
        let file = scratch.file("a.txt", "old");
        let cancel = CancelToken::new();
        let late = cancel.clone();
        AT_REPLACEMENT.set(Some(Box::new(move || late.cancel())));
        let answer = scratch.run_with(&scratch.request(tool, args), &scratch.policy(), &cancel);
        assert!(cancel.is_cancelled(), "{tool}");
        (tool, answer.status, fs::read_to_string(file).unwrap())
    });
    // Compared together, so that a fault in one tool does not hide the same fault in the other.
    let whole = |tool| (tool, Status::Ok, "new".to_owned());
    assert_eq!(ends, [whole("write"), whole("edit")]);
}

#[test]
fn a_tool_stops_when_its_time_is_over() {
    let cancel = CancelToken::new();
    let stop = Stop::new(&cancel, NonZeroU32::new(1_500).unwrap());
    assert!(stop.check().is_ok());
    let stop = Stop::new(&cancel, NonZeroU32::MIN);
    thread::sleep(Duration::from_millis(5));
    let reason = stop.check().unwrap_err().to_string();
    assert_eq!(reason, "Operation timed out after 0.001 seconds");
    // Whoever cancelled wants to read that, whatever the clock says.
    cancel.cancel();
    assert_eq!(stop.check().unwrap_err().to_string(), "Operation aborted");
}

#[test]
fn edits_of_one_file_at_the_same_time_all_stay() {
    let scratch = Scratch::new();
    let lines: Vec<_> = (0..16).map(|n| format!("line <{n}>\n")).collect();
    let file = scratch.file("a.txt", lines.concat());
    thread::scope(|scope| {
        for n in 0..16 {
            let scratch = &scratch;
            scope.spawn(move || {
                let edit = json!({"oldText": format!("<{n}>"), "newText": format!("[{n}]")});
                let answer = scratch.run("edit", json!({"path": "a.txt", "edits": [edit]}));
                assert_eq!(answer.status, Status::Ok, "{}", answer.text);
            });
        }
    });
    let expected = lines.concat().replace('<', "[").replace('>', "]");
    assert_eq!(fs::read_to_string(file).unwrap(), expected);
}

#[test]
fn an_edit_of_a_file_that_is_not_utf8_changes_nothing() {
    let scratch = Scratch::new();
    let content = b"a\xff\nb\n";
    let file = scratch.file("a.txt", content);
    let edit = json!({"oldText": "b", "newText": "c"});
    let answer = scratch.run("edit", json!({"path": "a.txt", "edits": [edit]}));
    assert_eq!(
        error_of(answer),
        "Could not edit file: a.txt. The file is not valid UTF-8 text. The file was not changed."
    );
    assert_eq!(fs::read(file).unwrap(), content);
}

#[test]
fn a_picture_over_the_limit_is_not_sent() {
    let scratch = Scratch::new();
    let picture = [b"GIF89a\x01\0\x01\0".as_slice(), &[0; 200_000]].concat();
    scratch.file("a.gif", &picture);
    let mut request = scratch.request("read", json!({"path": "a.gif"}));
    let mut read = |max_bytes: u32| {
        request.limits.max_image_bytes = SizeLimit::try_from(max_bytes).unwrap();
        scratch.run_with(&request, &scratch.policy(), &CancelToken::new())
    };
    let size = picture.len() as u32;
    let sent = read(size);
    assert_eq!((sent.images.len(), sent.truncated), (1, false));
    let left_out = read(size - 1);
    assert_eq!(left_out.status, Status::Ok);
    assert!(left_out.images.is_empty() && left_out.truncated);
    assert_eq!(
        left_out.text,
        "Read image file [image/gif]\n[Image omitted: could not be resized below the inline image size limit.]"
    );
    // The facts are about the file, whatever the model gets.
    assert_eq!(left_out.details, sent.details);
}

#[test]
fn a_picture_with_too_many_pixels_or_without_a_size_is_not_sent() {
    let scratch = Scratch::new();
    let read = |width: u16| {
        let file = [b"GIF89a".as_slice(), &width.to_le_bytes(), &[1, 0]].concat();
        scratch.file("a.gif", file);
        scratch.run("read", json!({"path": "a.gif"}))
    };
    let sent = read(8_000);
    assert_eq!((sent.images.len(), sent.truncated), (1, false));
    for width in [8_001, 0] {
        let left_out = read(width);
        assert_eq!(left_out.status, Status::Ok);
        assert!(left_out.images.is_empty() && left_out.truncated);
        assert!(left_out.text.ends_with(" size limit.]"), "{}", left_out.text);
        assert_eq!(left_out.details.bytes, Some(10));
    }
}

#[test]
fn a_search_fails_when_a_file_cannot_be_read_unless_the_limit_ended_it_before() {
    if rustix::process::geteuid().is_root() {
        return;
    }
    let scratch = Scratch::new();
    scratch.file("a.txt", "found 1\nfound 2\n");
    scratch.fill(&json!({"b.txt": {"content": "found", "mode": "000"}}));
    let answer = scratch.run("grep", json!({"pattern": "found"}));
    assert_eq!(error_of(answer), "rg: ./b.txt: Permission denied (os error 13)");
    // The search never comes to the second file.
    let answer = scratch.run("grep", json!({"pattern": "found", "limit": 1}));
    assert_eq!(answer.status, Status::Ok);
    assert!(
        answer
            .text
            .starts_with("a.txt\n  1: found 1\n\n[At least 2 matches;"),
        "{}",
        answer.text
    );
}

#[test]
fn a_command_does_not_see_the_environment_of_the_host() {
    // The test program has this one from Cargo.
    assert!(std::env::var_os("CARGO_MANIFEST_DIR").is_some());
    let scratch = Scratch::new();
    let command = "echo \"${CARGO_MANIFEST_DIR-unset} ${PATH:+path}\"";
    let answer = scratch.run("bash", json!({"command": command}));
    assert_eq!(answer.text, "unset path\n");
}

/// The lines of `env` in a command, sorted.
fn environment(scratch: &Scratch, variables: &[(&str, &str)]) -> Vec<String> {
    let answer = scratch.run_set(json!({"command": "env"}), variables);
    assert_eq!(answer.status, Status::Ok, "{}", answer.text);
    let mut lines: Vec<_> = answer.text.lines().map(str::to_owned).collect();
    lines.sort();
    lines
}

#[test]
fn a_command_gets_the_variables_of_its_host_for_this_call_only() {
    let scratch = Scratch::new();
    let command = json!({"command": "echo \"${CALL_ID-unset} ${call_id-unset} ${EMPTY-unset}\""});
    let set = [("CALL_ID", "a  $b"), ("call_id", "c"), ("EMPTY", "")];
    assert_eq!(scratch.run_set(command.clone(), &set).text, "a  $b c \n");
    assert_eq!(scratch.run("bash", command).text, "unset unset unset\n");
}

#[test]
fn a_list_changes_no_variable_that_it_does_not_name() {
    let scratch = Scratch::new();
    // `VEYRA_CALL` holds the id of each call, so it differs between two of them.
    let unmarked = |lines: Vec<String>| -> Vec<String> {
        lines
            .into_iter()
            .filter(|line| !line.starts_with("VEYRA_CALL="))
            .collect()
    };
    let before = unmarked(environment(&scratch, &[]));
    let one: &[(&str, &str)] = &[("CALL_ID", "1")];
    let passed = [
        "HOME", "LANG", "LANGUAGE", "LOGNAME", "PATH", "SHELL", "TERM", "TMPDIR", "TZ", "USER",
    ];
    for list in [one, &[]] {
        let seen = unmarked(environment(&scratch, list));
        for name in passed {
            let line = seen.iter().find(|line| line.starts_with(&format!("{name}=")));
            let expected = std::env::var(name).ok().map(|value| format!("{name}={value}"));
            assert_eq!(line, expected.as_ref(), "{list:?}");
        }
        let others: Vec<_> = seen.into_iter().filter(|line| line != "CALL_ID=1").collect();
        assert_eq!(others, before, "{list:?}");
    }
}

#[test]
fn a_variable_of_the_host_wins_over_a_passed_one() {
    assert!(std::env::var_os("HOME").is_some());
    let scratch = Scratch::new();
    let seen = environment(&scratch, &[("HOME", "/set/by/host"), ("LC_ALL", "C")]);
    let of = |name: &str| {
        seen.iter()
            .filter(|line| line.starts_with(name))
            .collect::<Vec<_>>()
    };
    assert_eq!(of("HOME="), ["HOME=/set/by/host"]);
    assert_eq!(of("LC_ALL="), ["LC_ALL=C"]);
}

#[test]
fn a_model_cannot_set_a_variable() {
    let scratch = Scratch::new();
    let args = json!({
        "command": "echo \"${CALL_ID-unset} ${MINE-unset}\"",
        "env": {"CALL_ID": "model", "MINE": "model"},
        "variables": {"CALL_ID": "model", "MINE": "model"},
    });
    assert_eq!(scratch.run_set(args, &[("CALL_ID", "host")]).text, "host unset\n");
}

#[test]
fn no_answer_tells_a_variable_of_the_host_by_itself() {
    let scratch = Scratch::new();
    let is_silent = |answer: &ToolOutput| {
        let all = format!("{answer:?}");
        assert!(
            !all.contains("NAME_OF_IT") && !all.contains("value-of-it"),
            "{all}"
        );
    };
    let answer = scratch.run_set(json!({"command": "exit 3"}), &[("NAME_OF_IT", "value-of-it")]);
    is_silent(&answer);
    assert_eq!(error_of(answer), "(no output)\n\nCommand exited with code 3");
    // More than any system gives to a program, so the shell does not start.
    let large = "value-of-it".repeat(400_000);
    let answer = scratch.run_set(
        json!({"command": "touch made"}),
        &[("NAME_OF_IT", large.as_str())],
    );
    is_silent(&answer);
    let text = error_of(answer);
    assert!(
        text.starts_with("E2BIG: argument list too long, spawn "),
        "{text}"
    );
    assert!(!scratch.workspace().join("made").exists());
}

#[test]
fn a_stopped_command_leaves_no_process_behind() {
    let scratch = Scratch::new();
    let command = "(sleep 1; touch late) & echo started; sleep 30";
    let started = Instant::now();
    let answer = scratch.run("bash", json!({"command": command, "timeout": 0.4}));
    assert!(started.elapsed() < Duration::from_secs(2));
    assert_eq!(answer.details.exit_code, Some(137));
    assert_eq!(
        error_of(answer),
        "started\n\n\nCommand timed out after 0.4 seconds"
    );
    thread::sleep(Duration::from_millis(1_200));
    assert!(!scratch.workspace().join("late").exists());
}

#[test]
fn the_shorter_limit_of_a_command_counts() {
    let scratch = Scratch::new();
    let mut request = scratch.request("bash", json!({"command": "sleep 30", "timeout": 20}));
    request.limits.timeout_ms = NonZeroU32::new(300).unwrap();
    let answer = scratch.run_with(&request, &scratch.policy(), &CancelToken::new());
    assert_eq!(error_of(answer), "Command timed out after 0.3 seconds");
}

#[test]
fn an_answer_says_when_only_the_background_was_still_running() {
    let scratch = Scratch::new();
    let command = "while :; do echo x; sleep 0.02; done & exit 4";
    let answer = scratch.run("bash", json!({"command": command, "timeout": 0.7}));
    assert_eq!(answer.details.exit_code, Some(4));
    let text = error_of(answer);
    let status = text.rsplit_once("\n\n").unwrap().1;
    assert!(
        status.starts_with("Command timed out after 0.7 seconds. The shell exited with code 4 after 0"),
        "{status}"
    );
}

#[test]
fn a_command_needs_its_working_folder() {
    let scratch = Scratch::new();
    let request = ToolRequest {
        cwd: scratch.workspace().join("gone"),
        ..scratch.request("bash", json!({"command": "pwd"}))
    };
    let answer = scratch.run_with(&request, &scratch.policy(), &CancelToken::new());
    assert_eq!(
        scratch.recorded(&error_of(answer)),
        "Working directory does not exist: /workspace/gone\nCannot execute bash commands."
    );
}

#[test]
fn a_watcher_gets_the_output_while_it_comes() {
    struct Pieces(Vec<u8>);
    impl Sink for Pieces {
        fn update(&mut self, chunk: &[u8]) {
            self.0.extend_from_slice(chunk);
        }
    }
    let scratch = Scratch::new();
    let request = scratch.request("bash", json!({"command": "printf 'a\\377'; seq 3000"}));
    let mut pieces = Pieces(Vec::new());
    let cancel = CancelToken::new();
    let answer = super::run(
        &request,
        &scratch.policy(),
        &scratch.home(),
        HostVariables::default(),
        &Guard::default(),
        &cancel,
        &mut pieces,
    );
    assert!(pieces.0.starts_with(b"a\xff1\n2\n"));
    assert_eq!(answer.details.bytes, Some(pieces.0.len() as u64));
    assert_eq!(fs::read(&answer.full).unwrap(), pieces.0);
    fs::remove_file(&answer.full).unwrap();
}

/// A sink that panics stands for any way a call can end that nobody planned.
#[test]
fn a_command_ends_with_its_call_whatever_happens() {
    struct Broken;
    impl Sink for Broken {
        fn update(&mut self, _: &[u8]) {
            panic!("the watcher broke");
        }
    }
    let scratch = Scratch::new();
    let request = scratch.request("bash", json!({"command": "echo x; sleep 1; touch late"}));
    let (policy, cancel) = (scratch.policy(), CancelToken::new());
    let call = std::panic::AssertUnwindSafe(|| {
        super::run(
            &request,
            &policy,
            &scratch.home(),
            HostVariables::default(),
            &Guard::default(),
            &cancel,
            &mut Broken,
        );
    });
    assert!(std::panic::catch_unwind(call).is_err());
    thread::sleep(Duration::from_millis(1_300));
    assert!(!scratch.workspace().join("late").exists());
}

/// The rows of a page, without its notices.
fn rows(answer: &ToolOutput) -> Vec<String> {
    assert_eq!(answer.status, Status::Ok, "{}", answer.text);
    let rows = answer.text.split("\n\n").next().unwrap_or_default();
    rows.lines().map(str::to_owned).collect()
}

#[test]
fn the_cursor_goes_in_the_order_of_the_walk_part_by_part() {
    let scratch = Scratch::new();
    for name in ["a.txt", "a-b", "a/x"] {
        scratch.file(name, "hit\n");
    }
    // By the bytes of the whole path `a-b` and `a.txt` would come before `a/x`.
    let order = ["a/", "a/x", "a-b", "a.txt"];
    let mut args = json!({"pattern": "*", "limit": 1});
    for row in order {
        assert_eq!(rows(&scratch.run("find", args.clone())), [row]);
        args["after"] = row.into();
    }
    assert_eq!(scratch.run("find", args).text, "No more results");

    let mut args = json!({"pattern": "hit", "limit": 1});
    for file in ["a/x", "a-b", "a.txt"] {
        assert_eq!(rows(&scratch.run("grep", args.clone())), [file, "  1: hit"]);
        args["after"] = format!("{file}:1").into();
    }
    assert_eq!(scratch.run("grep", args).text, "No more results");
}

#[test]
fn a_file_that_comes_or_goes_between_two_pages_moves_no_other_row() {
    for (tool, args) in [
        ("find", json!({"pattern": "*", "limit": 2})),
        ("ls", json!({"limit": 2})),
        ("grep", json!({"pattern": "hit", "limit": 2})),
    ] {
        let scratch = Scratch::new();
        for name in ["b", "d", "f", "h"] {
            scratch.file(name, "hit\n");
        }
        let names = |answer: ToolOutput| {
            let mut rows = rows(&answer);
            rows.retain(|row| !row.starts_with(' '));
            rows
        };
        let after = |row: &str| {
            let mut args = args.clone();
            args["after"] = if tool == "grep" {
                format!("{row}:1").into()
            } else {
                row.into()
            };
            args
        };
        assert_eq!(names(scratch.run(tool, args.clone())), ["b", "d"], "{tool}");
        // A file comes before the row and the file of the row goes: by a number of rows `f` would be skipped.
        scratch.file("a", "hit\n");
        fs::remove_file(scratch.workspace().join("d")).unwrap();
        assert_eq!(names(scratch.run(tool, after("d"))), ["f", "h"], "{tool}");
        // Two files come before the row: by a number of rows `d` and `f` would be shown again.
        scratch.file("c", "hit\n");
        scratch.file("g", "hit\n");
        assert_eq!(names(scratch.run(tool, after("f"))), ["g", "h"], "{tool}");
    }
}

#[test]
fn the_next_page_of_grep_goes_on_inside_a_file() {
    let scratch = Scratch::new();
    scratch.file("a.txt", "hit 1\nhit 2\nhit 3\n");
    for path in [".", "a.txt"] {
        let args = json!({"pattern": "hit", "path": path, "after": "a.txt:2"});
        assert_eq!(scratch.run("grep", args).text, "a.txt\n  3: hit 3", "{path}");
    }
}

#[test]
fn an_empty_cursor_is_no_cursor() {
    let scratch = Scratch::new();
    scratch.file("a.txt", "hit 1\n");
    fs::create_dir(scratch.workspace().join("empty")).unwrap();
    for (tool, args) in [
        ("grep", json!({"pattern": "hit", "path": "a.txt"})),
        ("grep", json!({"pattern": "absent"})),
        ("find", json!({"pattern": "absent"})),
        ("ls", json!({"path": "empty"})),
    ] {
        let mut empty = args.clone();
        empty["after"] = "".into();
        let first = scratch.run(tool, args).text;
        assert_eq!(scratch.run(tool, empty).text, first, "{tool}");
    }
}

#[test]
fn a_cursor_of_grep_without_a_line_is_refused() {
    let scratch = Scratch::new();
    scratch.file("a.txt", "hit 1\nhit 2\nhit 3\nhit 4\n");
    scratch.file("b.txt", "hit\n");
    // A row as an answer shows it, a line number alone, a path alone, and rows whose text ends like a cursor, in
    // both forms.
    let rows = [
        "a.txt:3: hit 3",
        "3",
        "a.txt",
        "a.txt:3: port:8080",
        "  3: port:8080",
        "a.txt:3: at x.js:10:5",
        "  3: at x.js:10:5",
        "a.txt-3- port:8080",
        "  3- port:8080",
    ];
    for row in rows {
        for path in [".", "a.txt"] {
            let args = json!({"pattern": "hit", "path": path, "after": row});
            let refused = error_of(scratch.run("grep", args));
            assert_eq!(
                refused, "`after` must be path:line of the last match shown.",
                "{row} {path}"
            );
        }
    }
}

/// Every line of an answer of `grep` in `form`, as the writer prints it: the rows of matches and of the lines around
/// them, the names of the files, a cut line and the notices. The rows end like a cursor.
fn printed_rows(form: SearchForm) -> Vec<String> {
    let long = format!("{}:8080", "x".repeat(MAX_LINE_UNITS));
    let lines = [
        (2, "port:8080", false),
        (3, "port:8080", true),
        (4, "port:8080", false),
        (5, long.as_str(), false),
        (9, "port:8080", true),
    ];
    let mut rows = Vec::new();
    // The second size cuts the page and brings the notice about bytes.
    for max_bytes in [10_000, 40] {
        let format = MatchFormat {
            form,
            context: 2,
            limit: ResultLimit::new(Some(1.0), DEFAULT_MATCHES),
            max_bytes,
        };
        let found = lines.map(|(number, text, is_match)| FoundLine {
            path: "a.txt",
            number,
            text,
            is_match,
        });
        let answer = format_matches(format, found);
        rows.extend(answer.text.lines().map(str::to_owned));
    }
    rows
}

fn no_printed_row_is_a_cursor(form: SearchForm) {
    let rows = printed_rows(form);
    let like_a_cursor = rows.iter().filter(|row| row.ends_with(":8080")).count();
    assert!(like_a_cursor >= 3, "{rows:?}");
    let taken: Vec<_> = rows
        .iter()
        .filter(|row| cursor::path_and_line(row).is_some())
        .collect();
    assert!(taken.is_empty(), "read as a cursor: {taken:?}");
}

#[test]
fn no_row_of_a_grouped_answer_of_grep_is_a_cursor() {
    no_printed_row_is_a_cursor(SearchForm::Grouped);
}

#[test]
fn no_row_of_an_answer_of_grep_in_lines_is_a_cursor() {
    no_printed_row_is_a_cursor(SearchForm::Lines);
}

#[test]
fn a_pattern_that_does_not_parse_names_literal_only_where_that_would_run() {
    let scratch = Scratch::new();
    scratch.file("a.txt", "call(\n");
    let hint = "To search for this text as it is, set literal: true.";
    let refused = error_of(scratch.run("grep", json!({"pattern": "call("})));
    assert!(refused.ends_with(hint), "{refused}");
    let found = scratch.run("grep", json!({"pattern": "call(", "literal": true}));
    assert_eq!(found.text, "a.txt\n  1: call(");
    // A line feed is refused as plain text too.
    let refused = error_of(scratch.run("grep", json!({"pattern": "a\nb"})));
    assert!(!refused.contains(hint), "{refused}");
}
