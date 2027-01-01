//! A folder of a test, with a workspace and a place outside of it.

use std::fs::{self, Permissions};
use std::os::unix::fs::{PermissionsExt, symlink};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU32, Ordering};

use serde_json::Value;

use super::OutputFile;
use crate::policy::PathPolicy;
use crate::protocol::{ToolOutput, ToolRequest, tests as messages};
use crate::text::corpus;
use crate::{CancelToken, Guard, HostVariables, Sink};

/// Removes itself with everything in it.
pub(super) struct Scratch(PathBuf);

/// An id that no other call of these tests has.
fn next_id() -> String {
    static NEXT: AtomicU32 = AtomicU32::new(0);
    let number = NEXT.fetch_add(1, Ordering::Relaxed);
    format!("test-{}-{number}", std::process::id())
}

/// Keeps nothing.
pub(super) struct NoSink;

impl Sink for NoSink {
    fn update(&mut self, _: &[u8]) {}
}

impl Scratch {
    pub(super) fn new() -> Self {
        static NEXT: AtomicU32 = AtomicU32::new(0);
        let number = NEXT.fetch_add(1, Ordering::Relaxed);
        let name = format!("fingers-tools-test-{}-{number}", std::process::id());
        // The real path: on some systems the folder for temporary files is a link.
        let root = std::env::temp_dir().canonicalize().unwrap().join(name);
        assert!(
            root.ancestors().all(|folder| !folder.join(".git").exists()),
            "the folder for temporary files lies in a Git repository"
        );
        let scratch = Self(root);
        fs::create_dir_all(scratch.workspace()).unwrap();
        fs::create_dir_all(scratch.home()).unwrap();
        scratch
    }

    /// Holds the workspace and the place outside.
    pub(super) fn root(&self) -> &Path {
        &self.0
    }

    pub(super) fn workspace(&self) -> PathBuf {
        self.0.join("workspace")
    }

    pub(super) fn outside(&self) -> PathBuf {
        self.0.join("outside")
    }

    pub(super) fn home(&self) -> PathBuf {
        self.outside().join("home")
    }

    /// Where a name of a vector is: in the workspace, or outside when it says so.
    pub(super) fn place(&self, name: &str) -> PathBuf {
        match name.strip_prefix("/outside/") {
            Some(name) => self.outside().join(name),
            None => self.workspace().join(name),
        }
    }

    pub(super) fn file(&self, name: &str, content: impl AsRef<[u8]>) -> PathBuf {
        let path = self.place(name);
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(&path, content).unwrap();
        path
    }

    pub(super) fn folder(&self, name: &str) -> PathBuf {
        let path = self.place(name);
        fs::create_dir_all(&path).unwrap();
        path
    }

    pub(super) fn link(&self, name: &str, target: impl AsRef<Path>) -> PathBuf {
        let path = self.place(name);
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        symlink(target, &path).unwrap();
        path
    }

    /// Makes the files of a vector. Returns whether one of them refuses its owner something.
    pub(super) fn fill(&self, tree: &Value) -> bool {
        let mut closed = Vec::new();
        for (name, value) in tree.as_object().into_iter().flatten() {
            if value.get("from").is_some() {
                let content = corpus::bytes(&value["content"]);
                for number in corpus::numbers(value) {
                    self.file(&name.replace("{n}", &number), &content);
                }
                continue;
            }
            let path = if name.ends_with('/') {
                self.folder(name)
            } else if let Some(target) = value.get("symlink") {
                self.link(name, self.real(target.as_str().unwrap()))
            } else {
                self.file(name, corpus::bytes(value.get("content").unwrap_or(value)))
            };
            if let Some(mode) = value.get("mode") {
                closed.push((path, u32::from_str_radix(mode.as_str().unwrap(), 8).unwrap()));
            }
        }
        for (path, mode) in &closed {
            fs::set_permissions(path, Permissions::from_mode(*mode)).unwrap();
        }
        !closed.is_empty()
    }

    /// A text of a vector with the two folders of this test.
    pub(super) fn real(&self, text: &str) -> String {
        for (name, folder) in [("/workspace", self.workspace()), ("/outside", self.outside())] {
            if text == name || text.starts_with(&format!("{name}/")) {
                return text.replacen(name, folder.to_str().unwrap(), 1);
            }
        }
        text.to_owned()
    }

    /// A text of an answer with the names of the two folders in the vectors.
    pub(super) fn recorded(&self, text: &str) -> String {
        text.replace(self.workspace().to_str().unwrap(), "/workspace")
            .replace(self.outside().to_str().unwrap(), "/outside")
    }

    pub(super) fn policy(&self) -> PathPolicy {
        PathPolicy::from_disk(&self.workspace(), &[]).unwrap()
    }

    /// A call in the workspace.
    pub(super) fn request(&self, tool: &str, args: Value) -> ToolRequest {
        ToolRequest {
            tool: tool.to_owned(),
            args: messages::args(args),
            cwd: self.workspace(),
            // Each call has its own id, as in a host: the processes of a command are found by it.
            ..messages::request(&next_id())
        }
    }

    pub(super) fn run(&self, tool: &str, args: Value) -> ToolOutput {
        self.run_with(&self.request(tool, args), &self.policy(), &CancelToken::new())
    }

    pub(super) fn run_with(
        &self,
        request: &ToolRequest,
        policy: &PathPolicy,
        cancel: &CancelToken,
    ) -> ToolOutput {
        let variables = HostVariables::default();
        let guard = Guard::default();
        super::run(
            request,
            policy,
            &self.home(),
            variables,
            &guard,
            &OutputFile::default(),
            cancel,
            &mut NoSink,
        )
    }

    /// Runs a call of `bash` for a host that sets these variables.
    pub(super) fn run_set(&self, args: Value, variables: &[(&str, &str)]) -> ToolOutput {
        let variables = HostVariables::new(variables.iter().copied()).unwrap();
        let (request, policy) = (self.request("bash", args), self.policy());
        let (guard, cancel) = (Guard::default(), CancelToken::new());
        let (home, output) = (self.home(), OutputFile::default());
        super::run(
            &request,
            &policy,
            &home,
            variables,
            &guard,
            &output,
            &cancel,
            &mut NoSink,
        )
    }
}

impl Drop for Scratch {
    fn drop(&mut self) {
        // Nothing can be removed from a folder that is closed.
        let mut folders = vec![self.0.clone()];
        while let Some(folder) = folders.pop() {
            let _ = fs::set_permissions(&folder, Permissions::from_mode(0o700));
            let entries = fs::read_dir(&folder).into_iter().flatten().flatten();
            folders.extend(
                entries
                    .filter(|entry| entry.file_type().is_ok_and(|kind| kind.is_dir()))
                    .map(|entry| entry.path()),
            );
        }
        let _ = fs::remove_dir_all(&self.0);
    }
}
