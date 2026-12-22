//! The built program in the environment of a user who has settings for Git.
//!
//! A test cannot change the home folder of its own process without unsafe code, but it can choose the one of another
//! program.

use std::io::{BufRead, BufReader, Write};
use std::process::{Command, Stdio};
use std::{env, fs, process};

use serde_json::{Value, json};

/// What a search finds depends on the project alone (DV-65). The ignore file of the project counts, and the one that the
/// Git settings of the user name does not.
#[test]
fn a_search_does_not_follow_the_ignore_file_of_the_users_git_settings() {
    let name = format!("fingers-toolhost-test-{}", process::id());
    let root = env::temp_dir().canonicalize().unwrap().join(name);
    let (workspace, home) = (root.join("workspace"), root.join("home"));
    // Ignore files of Git count only inside a repository, and this folder makes the workspace one.
    fs::create_dir_all(workspace.join(".git")).unwrap();
    fs::write(workspace.join(".gitignore"), "by-project.txt\n").unwrap();
    fs::write(workspace.join("by-project.txt"), "found\n").unwrap();
    fs::write(workspace.join("by-user.txt"), "found\n").unwrap();
    fs::create_dir_all(&home).unwrap();
    let ignore = home.join("ignore");
    fs::write(&ignore, "by-user.txt\n").unwrap();
    let settings = format!("[core]\n\texcludesFile = {}\n", ignore.display());
    fs::write(home.join(".gitconfig"), settings).unwrap();

    let mut host = Command::new(env!("CARGO_BIN_EXE_fingers-toolhost"))
        .current_dir(&workspace)
        .env("HOME", &home)
        // It could name other settings, those of the machine that runs the test.
        .env_remove("XDG_CONFIG_HOME")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    let mut requests = host.stdin.take().unwrap();
    let mut answers = BufReader::new(host.stdout.take().unwrap()).lines();
    for (tool, args, found) in [
        ("grep", json!({"pattern": "found"}), "by-user.txt\n  1: found"),
        ("find", json!({"pattern": "*.txt"}), "by-user.txt"),
    ] {
        let exec = json!({
            "v": 1, "op": "exec", "id": tool, "tool": tool, "args": args, "cwd": workspace,
            "limits": {"maxBytes": 51200, "maxLines": 2000, "timeoutMs": 120_000, "maxImageBytes": 3_750_000},
        });
        writeln!(requests, "{exec}").unwrap();
        let answer: Value = serde_json::from_str(&answers.next().unwrap().unwrap()).unwrap();
        assert_eq!(answer["text"], found, "{tool}");
    }
    // The end of the input ends the host.
    drop(requests);
    assert!(host.wait().unwrap().success());
    fs::remove_dir_all(&root).unwrap();
}
