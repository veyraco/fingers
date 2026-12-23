//! Which paths the tools may touch.
//!
//! A path of a call goes through three steps. [`resolve_path`] says which file the text of a model means,
//! [`read_variants`] adds the other spellings that `read` tries, and [`PathPolicy::resolve`] decides about them.
//!
//! The decision holds for the moment it is made. A command that runs at the same time can put a link in the place of
//! a folder right after it. So a tool opens [`AllowedPath::real`] part by part and follows no link on the way: what it
//! opens is what was decided about, or nothing.

mod paths;

use std::path::{Component, Path, PathBuf};
use std::{fmt, io};

pub use paths::{PathError, read_variants, resolve_path};

use crate::text::frozen;

/// The folder a host works in, and the folders inside or around it that stay closed.
///
/// Invariants, checked once when the policy is made:
///
/// - Every root is absolute and has no `..` part.
/// - The workspace does not lie in a protected folder. Otherwise every call would be refused, and the mistake
///   would show only at the first call.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PathPolicy {
    workspace: PathBuf,
    /// Another path of the same folder, through a symbolic link.
    workspace_alias: Option<PathBuf>,
    protected: Vec<PathBuf>,
}

impl PathPolicy {
    /// Makes a policy for the folder `workspace` that keeps every path under one of `protected` closed.
    ///
    /// This compares names only and does not read the disk. The caller passes real paths, with symbolic links
    /// already resolved.
    ///
    /// # Errors
    ///
    /// Returns a [`PolicyError`] when a root breaks one of the invariants above.
    pub fn new(workspace: impl Into<PathBuf>, protected: Vec<PathBuf>) -> Result<Self, PolicyError> {
        let workspace = workspace.into();
        for root in std::iter::once(&workspace).chain(&protected) {
            if !is_plain_absolute(root) {
                return Err(PolicyError::NotAbsolute(root.clone()));
            }
        }
        if let Some(root) = protected.iter().find(|root| workspace.starts_with(root)) {
            return Err(PolicyError::WorkspaceProtected(root.clone()));
        }
        Ok(Self {
            workspace,
            workspace_alias: None,
            protected,
        })
    }

    /// Makes the policy of a host that is started in the folder `workspace`, with the closed folders of its command
    /// line: absolute paths, or relative ones that start at the workspace. They need not exist.
    ///
    /// A closed folder is closed under the name it was given and where it really is.
    ///
    /// # Errors
    ///
    /// Returns a [`PolicyError`] when a path cannot be resolved or breaks one of the invariants above.
    pub fn from_disk(workspace: &Path, protected: &[PathBuf]) -> Result<Self, PolicyError> {
        let real = |path: &Path| {
            real_or_new(path, |path| path.canonicalize()).map_err(|error| PolicyError::Unreadable {
                path: path.to_owned(),
                reason: error.to_string(),
            })
        };
        let workspace = real(workspace)?;
        let mut closed = Vec::with_capacity(protected.len());
        for path in protected {
            let named = paths::without_dots(&workspace.join(path));
            let real = real(&named)?;
            if real != named {
                closed.push(real);
            }
            closed.push(named);
        }
        Self::new(workspace, closed)
    }

    /// Lets calls name the workspace by `alias` too, a path that leads to it through a symbolic link.
    ///
    /// # Errors
    ///
    /// Returns a [`PolicyError`] when the alias breaks one of the invariants above.
    pub fn with_workspace_alias(mut self, alias: impl Into<PathBuf>) -> Result<Self, PolicyError> {
        let alias = Self::new(alias, self.protected.clone())?.workspace;
        self.workspace_alias = Some(alias);
        Ok(self)
    }

    /// The folder the tools work in.
    pub fn workspace(&self) -> &Path {
        &self.workspace
    }

    /// The folders no tool may touch, even inside the workspace.
    pub fn protected(&self) -> &[PathBuf] {
        &self.protected
    }

    /// Decides which files a call may use for `path`, the text of a model.
    ///
    /// The answer has one file, or for [`Spelling::Variants`] every file the text can mean, in the order to try them.
    /// It is never empty. One refused file refuses the call, whether it exists or not.
    ///
    /// Every file is checked twice: as the text names it, and where it really is. `real_path` answers the second,
    /// with every symbolic link resolved, like [`std::fs::canonicalize`]. A file need not exist, for example one that
    /// `write` makes. Then its nearest folder that exists counts.
    ///
    /// # Errors
    ///
    /// Returns the [`Refusal`] that the model sees.
    pub fn resolve(
        &self,
        path: &str,
        spelling: Spelling,
        place: Place<'_>,
        real_path: impl Fn(&Path) -> io::Result<PathBuf>,
    ) -> Result<Vec<AllowedPath>, Refusal> {
        if path.is_empty() || path.contains(['\0', '\r', '\n']) {
            return Err(Refusal::Invalid);
        }
        let named = resolve_path(path, place).map_err(|_| Refusal::Invalid)?;
        let named = match spelling {
            Spelling::Exact => vec![named],
            Spelling::Variants => read_variants(&named),
        };
        named
            .into_iter()
            .map(|named| self.allow(named, &real_path))
            .collect()
    }

    /// Decides about the folder a call works in. It must be an absolute path; its text is taken as it is, because a
    /// program wrote it and no model.
    ///
    /// # Errors
    ///
    /// Returns the [`Refusal`] that the model sees.
    pub fn resolve_folder(
        &self,
        folder: &Path,
        real_path: impl Fn(&Path) -> io::Result<PathBuf>,
    ) -> Result<AllowedPath, Refusal> {
        if !folder.is_absolute() {
            return Err(Refusal::Invalid);
        }
        self.allow(paths::without_dots(folder), real_path)
    }

    fn allow(
        &self,
        named: PathBuf,
        real_path: impl Fn(&Path) -> io::Result<PathBuf>,
    ) -> Result<AllowedPath, Refusal> {
        let real = real_or_new(&named, real_path).map_err(|_| Refusal::Unresolvable)?;
        if self
            .protected
            .iter()
            .any(|root| named.starts_with(root) || real.starts_with(root))
        {
            return Err(Refusal::Protected);
        }
        let mut names = std::iter::once(&self.workspace).chain(&self.workspace_alias);
        if !names.any(|root| named.starts_with(root)) || !real.starts_with(&self.workspace) {
            return Err(Refusal::Outside);
        }
        Ok(AllowedPath { named, real })
    }
}

/// Where the path of a call starts.
#[derive(Clone, Copy, Debug)]
pub struct Place<'a> {
    /// The working folder of the call, an absolute path.
    pub cwd: &'a Path,
    /// The home folder, for a path that starts with `~`.
    pub home: &'a Path,
}

/// Which files a path of a call can mean.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Spelling {
    /// The one it names.
    Exact,
    /// The one it names, or one of its [`read_variants`]. Only `read` looks for those.
    Variants,
}

/// A file that a call may use.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct AllowedPath {
    /// Its absolute path as the call names it, for messages.
    pub named: PathBuf,
    /// Its path without symbolic links, to open it.
    pub real: PathBuf,
}

/// Why a call may not use a path. The text is the answer for the model.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Refusal {
    /// The path is empty, holds a line end or a zero byte, or is a broken file URL.
    Invalid,
    /// Nobody can say where the path leads, for example because links form a circle.
    Unresolvable,
    /// The path is a protected folder or lies in one.
    Protected,
    /// The path lies outside the workspace.
    Outside,
}

impl fmt::Display for Refusal {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(match self {
            Self::Invalid => frozen!("common/path_invalid.txt"),
            Self::Unresolvable => frozen!("common/path_unresolved.txt"),
            Self::Protected => frozen!("common/path_protected.txt"),
            Self::Outside => frozen!("common/path_outside_workspace.txt"),
        })
    }
}

impl std::error::Error for Refusal {}

/// The real path of the nearest part of `path` that exists, with the rest of `path` behind it.
fn real_or_new(path: &Path, real_path: impl Fn(&Path) -> io::Result<PathBuf>) -> io::Result<PathBuf> {
    let mut missing = Vec::new();
    for ancestor in path.ancestors() {
        match real_path(ancestor) {
            Ok(mut real) => {
                real.extend(missing.iter().rev());
                return Ok(real);
            }
            Err(error) if error.kind() == io::ErrorKind::NotFound => missing.extend(ancestor.file_name()),
            Err(error) => return Err(error),
        }
    }
    Err(io::ErrorKind::NotFound.into())
}

/// Reports whether a path is absolute and never steps back up.
fn is_plain_absolute(path: &Path) -> bool {
    path.is_absolute() && !path.components().any(|part| part == Component::ParentDir)
}

/// Why a [`PathPolicy`] cannot be made.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
pub enum PolicyError {
    /// A root is relative or has a `..` part.
    #[error("not a plain absolute path: {}", .0.display())]
    NotAbsolute(PathBuf),
    /// The workspace is this protected folder or lies in it.
    #[error("the workspace lies inside the protected folder {}", .0.display())]
    WorkspaceProtected(PathBuf),
    /// Nobody can say where a path of the command line leads.
    #[error("cannot resolve {}: {reason}", path.display())]
    Unreadable {
        /// The path.
        path: PathBuf,
        /// What the system said.
        reason: String,
    },
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::text::corpus::{self, Tree};

    #[test]
    fn a_protected_folder_may_lie_inside_or_beside_the_workspace() {
        let protected = vec![PathBuf::from("/workspace/.state"), PathBuf::from("/work")];
        let policy = PathPolicy::new("/workspace", protected.clone()).unwrap();
        assert_eq!(policy.workspace(), Path::new("/workspace"));
        assert_eq!(policy.protected(), protected);
    }

    #[test]
    fn a_workspace_in_a_protected_folder_is_refused() {
        for root in ["/", "/srv", "/srv/workspace"] {
            let made = PathPolicy::new("/srv/workspace", vec![root.into()]);
            assert_eq!(made, Err(PolicyError::WorkspaceProtected(root.into())));
        }
    }

    #[test]
    fn a_root_that_depends_on_something_else_is_refused() {
        for root in ["", "workspace", "./workspace", "/workspace/../etc"] {
            assert_eq!(
                PathPolicy::new(root, vec![]),
                Err(PolicyError::NotAbsolute(root.into()))
            );
            let made = PathPolicy::new("/workspace", vec![root.into()]);
            assert_eq!(made, Err(PolicyError::NotAbsolute(root.into())));
        }
    }

    fn place() -> Place<'static> {
        Place {
            cwd: Path::new("/workspace"),
            home: Path::new("/outside/home"),
        }
    }

    /// The policy of a vector. `None` when the disk is needed to see that its workspace is no folder.
    fn policy_of(vector: &serde_json::Value, tree: &Tree) -> Option<Result<PathPolicy, PolicyError>> {
        let named = Path::new(vector["policy"]["workspace"].as_str().unwrap());
        let protected = vector["policy"]["protected"].as_array().unwrap();
        let protected = protected
            .iter()
            .map(|root| root.as_str().unwrap().into())
            .collect();
        let real = tree
            .canonicalize(named)
            .ok()
            .filter(|real| tree.is_folder(real))?;
        Some(PathPolicy::new(real, protected).and_then(|policy| policy.with_workspace_alias(named)))
    }

    #[test]
    fn every_vector_of_the_policy_gives_the_recorded_answer() {
        for vector in corpus::vectors("policy") {
            let id = vector["id"].as_str().unwrap();
            let tree = Tree::of(&vector);
            // DV-70 is about who asks a person before the call. Here the tool refuses the link when it opens the file.
            let expected = match vector.get("deviation") {
                None => &vector["expect"],
                Some(deviation) => {
                    assert_eq!(deviation, "DV-70", "{id}");
                    &vector["legacy"]
                }
            };
            let policy = match policy_of(&vector, &tree) {
                Some(Ok(policy)) => policy,
                refused => {
                    // The host says this in its own words when it starts, to a person and not to a model.
                    let is_protected = matches!(refused, Some(Err(PolicyError::WorkspaceProtected(_))));
                    assert_eq!(is_protected, id == "workspace-in-a-protected-path", "{id}");
                    assert!(expected["policy_error"].is_string(), "{id}");
                    continue;
                }
            };
            let path = vector["input"]["path"].as_str();
            let (path, spelling) = match vector["tool"].as_str().unwrap() {
                "read" => (path, Spelling::Variants),
                "write" | "edit" => (path, Spelling::Exact),
                "grep" | "find" | "ls" => (path.or(Some(".")), Spelling::Exact),
                // These have no path that the policy could check.
                "bash" | "search" => {
                    assert!(expected["refusal"].is_null(), "{id}");
                    continue;
                }
                other => panic!("{id}: unknown tool {other}"),
            };
            // A call without a path that needs one never gets here: its arguments do not read. The answer is the same.
            let place = Place {
                cwd: policy.workspace(),
                ..place()
            };
            let real_path = |path: &Path| tree.canonicalize(path);
            let refusal = path.map_or(Some(Refusal::Invalid), |path| {
                policy.resolve(path, spelling, place, real_path).err()
            });
            let refusal = refusal.map(|refusal| refusal.to_string());
            assert_eq!(refusal.as_deref(), expected["refusal"].as_str(), "{id}");
        }
    }

    #[test]
    fn an_allowed_path_has_both_of_its_names() {
        let tree = Tree::of(&serde_json::json!({ "tree": { "src/a.ts": "", "in": { "symlink": "src" } } }));
        let policy = PathPolicy::new("/workspace", vec![]).unwrap();
        let allowed = policy.resolve("in/new/b.ts", Spelling::Exact, place(), |path| {
            tree.canonicalize(path)
        });
        let expected = AllowedPath {
            named: "/workspace/in/new/b.ts".into(),
            real: "/workspace/src/new/b.ts".into(),
        };
        assert_eq!(allowed, Ok(vec![expected]));
    }
}
