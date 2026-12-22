//! Which paths the tools may touch.
//!
//! This is the type and the check of its roots. The rule that decides about a single path, and the use of a file
//! in one step with that decision, come with jobs FX-18 and FX-23.

use std::path::{Component, Path, PathBuf};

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
        Ok(Self { workspace, protected })
    }

    /// The folder the tools work in.
    pub fn workspace(&self) -> &Path {
        &self.workspace
    }

    /// The folders no tool may touch, even inside the workspace.
    pub fn protected(&self) -> &[PathBuf] {
        &self.protected
    }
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
}

#[cfg(test)]
mod tests {
    use super::*;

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
}
