//! The place of the whole output that a host names, with real processes and a real disk.

use std::fs::{self, Permissions};
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};

use serde_json::json;

use super::scratch::{NoSink, Scratch};
use crate::protocol::{Status, ToolOutput};
use crate::{CancelToken, Guard, GuardLimits, HostVariables, OutputFile, OutputFolder, OutputPlaceError};

/// More lines than an answer shows.
const LONG: &str = "seq 1 5000";
const FOLDER: &str = ".veyra/outputs";
const NOT_KEPT: &str = "Full output: could not be saved";

fn run(scratch: &Scratch, guard: &Guard, output: &OutputFile, command: &str) -> ToolOutput {
    let request = scratch.request("bash", json!({ "command": command }));
    let variables = HostVariables::default();
    let (policy, cancel) = (scratch.policy(), CancelToken::new());
    let guard = guard.keeping(output.clone());
    guard.run(&request, &policy, variables, &cancel, &mut NoSink)
}

fn folder(scratch: &Scratch) -> OutputFolder {
    OutputFolder::new(&scratch.workspace(), Path::new(FOLDER)).unwrap()
}

fn kept_at(scratch: &Scratch, name: &str) -> PathBuf {
    scratch.workspace().join(FOLDER).join(name)
}

fn whole() -> String {
    (1..=5000).map(|number| format!("{number}\n")).collect()
}

/// The command ran to its end and shows the end of its output, and no file holds all of it.
fn assert_not_kept(output: &ToolOutput) {
    assert_eq!(output.status, Status::Ok, "{}", output.text);
    assert!(output.text.contains("\n5000"), "{}", output.text);
    assert!(output.text.contains(NOT_KEPT), "{}", output.text);
    assert_eq!(output.full, "");
}

fn is_empty(folder: &Path) -> bool {
    fs::read_dir(folder).unwrap().next().is_none()
}

#[test]
fn the_whole_output_is_in_the_file_that_the_host_named() {
    let scratch = Scratch::new();
    let file = folder(&scratch).file("call-1").unwrap();
    let output = run(&scratch, &Guard::default(), &file, LONG);
    let path = kept_at(&scratch, "call-1");
    assert_eq!(output.full, path.to_str().unwrap());
    assert!(output.text.contains(&output.full), "{}", output.text);
    assert_eq!(fs::read_to_string(&path).unwrap(), whole());
    assert_eq!(fs::metadata(&path).unwrap().permissions().mode() & 0o777, 0o600);
}

#[test]
fn a_short_output_makes_nothing_on_the_disk() {
    let scratch = Scratch::new();
    let file = folder(&scratch).file("call-1").unwrap();
    let output = run(&scratch, &Guard::default(), &file, "echo short");
    assert_eq!(output.full, "");
    assert!(!scratch.workspace().join(".veyra").exists());
}

#[test]
fn without_a_word_of_the_host_the_file_is_in_the_folder_for_temporary_files() {
    let scratch = Scratch::new();
    let output = run(&scratch, &Guard::default(), &OutputFile::default(), LONG);
    let path = PathBuf::from(&output.full);
    assert_eq!(path.parent(), Some(std::env::temp_dir().as_path()));
    let name = path.file_name().unwrap().to_str().unwrap();
    assert!(
        name.starts_with("fingers-bash-") && name.ends_with(".log"),
        "{name}"
    );
    assert_eq!(fs::read_to_string(&path).unwrap(), whole());
    fs::remove_file(path).unwrap();
}

#[test]
fn a_file_without_a_name_of_the_host_gets_a_random_one_in_the_folder() {
    let scratch = Scratch::new();
    let file = folder(&scratch).any_file();
    let first = run(&scratch, &Guard::default(), &file, LONG);
    let second = run(&scratch, &Guard::default(), &file, LONG);
    assert_ne!(first.full, second.full);
    for output in [first, second] {
        assert!(Path::new(&output.full).starts_with(scratch.workspace().join(FOLDER)));
        assert_eq!(fs::read_to_string(&output.full).unwrap(), whole());
    }
}

#[test]
fn a_place_that_could_lead_out_of_the_root_is_refused() {
    let scratch = Scratch::new();
    let root = scratch.workspace();
    let outside = scratch.outside();
    for folder in ["..", "../outside", "a/../../outside", outside.to_str().unwrap()] {
        let refused = OutputFolder::new(&root, Path::new(folder)).map(|_| ());
        assert_eq!(refused, Err(OutputPlaceError::Folder), "{folder}");
    }
    let file = scratch.file("a-file", "");
    for root in [Path::new("workspace"), &root.join("missing"), &file] {
        let refused = OutputFolder::new(root, Path::new(FOLDER)).map(|_| ());
        assert_eq!(refused, Err(OutputPlaceError::Root), "{}", root.display());
    }
}

#[test]
fn a_name_that_is_not_a_plain_file_name_is_refused() {
    let scratch = Scratch::new();
    let folder = folder(&scratch);
    for name in ["", ".", "..", "a/b", "../a", "a..b", "/a", "a\0b"] {
        let refused = folder.file(name).map(|_| ());
        assert_eq!(refused, Err(OutputPlaceError::Name), "{name:?}");
    }
    assert!(folder.file("toolu_01.AbC-9").is_ok());
}

#[test]
fn a_folder_that_is_a_link_gets_nothing() {
    // The first and the last part, leading out of the root and staying in it.
    for (link, inside) in [(".veyra", false), (FOLDER, false), (FOLDER, true)] {
        let scratch = Scratch::new();
        let target = if inside {
            scratch.folder("elsewhere")
        } else {
            scratch.folder("/outside/elsewhere")
        };
        scratch.link(link, &target);
        let file = folder(&scratch).file("call-1").unwrap();
        assert_not_kept(&run(&scratch, &Guard::default(), &file, LONG));
        assert!(is_empty(&target), "{link}, inside: {inside}");
    }
}

#[test]
fn a_link_that_the_command_laid_under_the_name_is_not_followed() {
    let scratch = Scratch::new();
    let victim = scratch.file("/outside/victim", "untouched");
    let missing = scratch.outside().join("missing");
    for (name, target) in [("call-1", &victim), ("call-2", &missing)] {
        let file = folder(&scratch).file(name).unwrap();
        let lay = format!(
            "mkdir -p {FOLDER} && ln -s '{}' {FOLDER}/{name} && {LONG}",
            target.display()
        );
        assert_not_kept(&run(&scratch, &Guard::default(), &file, &lay));
    }
    assert_eq!(fs::read_to_string(victim).unwrap(), "untouched");
    assert!(!missing.exists());
}

#[test]
fn two_calls_never_share_a_file() {
    let scratch = Scratch::new();
    let file = folder(&scratch).file("call-1").unwrap();
    run(&scratch, &Guard::default(), &file, LONG);
    let second = run(&scratch, &Guard::default(), &file, "seq 1 5000; echo more");
    assert!(second.text.contains(NOT_KEPT), "{}", second.text);
    assert_eq!(second.full, "");
    assert_eq!(fs::read_to_string(kept_at(&scratch, "call-1")).unwrap(), whole());
}

#[test]
fn a_folder_that_cannot_be_written_ends_no_command() {
    let scratch = Scratch::new();
    let closed = scratch.folder(FOLDER);
    fs::set_permissions(&closed, Permissions::from_mode(0o500)).unwrap();
    let file = folder(&scratch).file("call-1").unwrap();
    assert_not_kept(&run(&scratch, &Guard::default(), &file, LONG));

    // A file in the way stops every user, also one whom no permission stops.
    let scratch = Scratch::new();
    scratch.file(".veyra", "in the way");
    let file = folder(&scratch).file("call-1").unwrap();
    assert_not_kept(&run(&scratch, &Guard::default(), &file, LONG));
}

fn guard(all_outputs_bytes: u64) -> Guard {
    Guard::new(GuardLimits {
        all_outputs_bytes: Some(all_outputs_bytes),
        ..GuardLimits::default()
    })
}

#[test]
fn the_limit_of_all_outputs_counts_the_files_of_the_folder_of_the_host() {
    let scratch = Scratch::new();
    // Room for one whole output, not for two.
    let guard = guard(whole().len() as u64 * 3 / 2);
    for name in ["call-1", "call-2"] {
        run(&scratch, &guard, &folder(&scratch).file(name).unwrap(), LONG);
    }
    assert!(!kept_at(&scratch, "call-1").exists());
    assert!(kept_at(&scratch, "call-2").exists());
}

#[test]
fn removing_an_old_output_follows_no_link() {
    let scratch = Scratch::new();
    let guard = guard(whole().len() as u64 * 3 / 2);
    run(&scratch, &guard, &folder(&scratch).file("call-1").unwrap(), LONG);
    // A command puts a link in the place of the folder, to a folder with a file of the same name.
    let victim = scratch.file("/outside/elsewhere/call-1", "untouched");
    fs::remove_dir_all(scratch.workspace().join(FOLDER)).unwrap();
    scratch.link(FOLDER, victim.parent().unwrap());
    let second = run(&scratch, &guard, &OutputFile::default(), LONG);
    fs::remove_file(second.full).unwrap();
    assert_eq!(fs::read_to_string(victim).unwrap(), "untouched");
}
