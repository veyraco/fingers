//! Where a command keeps its whole output, when an answer cannot show all of it.
//!
//! Without a word of the host that is a new file with a random name in the folder for temporary files. A host can name
//! a folder, and the name of the file of a call, instead. Invariants of such a place:
//!
//! - The folder lies below the root that the host names. No part of the way to it may be a link: a command can lay one
//!   at any time, and the output is then not kept rather than written, or removed, behind it.
//! - The file is always new and only its owner reads it. Two calls never share a file, and what lies under the name
//!   already, a link included, is neither opened nor changed.
//! - A file that cannot be made ends no command: its answer says that the whole output could not be saved.

use std::collections::hash_map::RandomState;
use std::env;
use std::ffi::OsStr;
use std::fs::{self, File, OpenOptions};
use std::hash::{BuildHasher, Hasher};
use std::io;
use std::os::unix::fs::OpenOptionsExt;
use std::path::{Component, Path, PathBuf};

use super::disk::Folder;

/// Why a host cannot have the place that it named.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
pub enum OutputPlaceError {
    /// The root is relative, missing or no folder.
    #[error("the root of the output folder is not an absolute path of a folder")]
    Root,
    /// The folder is absolute or has `..`, so it could lie outside of the root.
    #[error("the output folder does not lie below its root")]
    Folder,
    /// The name is empty or `.`, or has a slash, `..` or a zero byte.
    #[error("the name of an output file is not a plain file name")]
    Name,
}

/// The folder in which a host keeps the whole outputs of commands.
///
/// Make one for a sandbox, take an [`OutputFile`] from it for each call, and run the call through
/// [`Guard::keeping`](crate::Guard::keeping). The folder does not have to exist: what is missing of it below
/// the root is made when an output is first saved.
#[derive(Clone, Debug)]
pub struct OutputFolder {
    /// Without links and dots.
    root: PathBuf,
    /// Plain names only.
    below: PathBuf,
}

impl OutputFolder {
    /// The folder `folder`, given relative to `root`. An empty `folder` is the root itself.
    ///
    /// A link on the way to `root` is resolved now, once. A link in `folder`, also one that stays below the root, is
    /// looked for each time a file is made.
    pub fn new(root: &Path, folder: &Path) -> Result<Self, OutputPlaceError> {
        if !root.is_absolute() {
            return Err(OutputPlaceError::Root);
        }
        let root = root.canonicalize().map_err(|_| OutputPlaceError::Root)?;
        if !root.is_dir() {
            return Err(OutputPlaceError::Root);
        }
        let mut below = PathBuf::new();
        for part in folder.components() {
            match part {
                Component::Normal(name) => below.push(name),
                Component::CurDir => {}
                _ => return Err(OutputPlaceError::Folder),
            }
        }
        Ok(Self { root, below })
    }

    /// The file `name` of this folder, for one call. A host takes a name that no other call has, such as the id of the
    /// call: when the name is taken, the output is not kept.
    pub fn file(&self, name: &str) -> Result<OutputFile, OutputPlaceError> {
        if matches!(name, "" | ".") || name.contains("..") || name.contains(['/', '\0']) {
            return Err(OutputPlaceError::Name);
        }
        Ok(OutputFile {
            folder: Some(self.clone()),
            name: Some(name.to_owned()),
        })
    }

    /// A file of this folder with a random name.
    pub fn any_file(&self) -> OutputFile {
        OutputFile {
            folder: Some(self.clone()),
            name: None,
        }
    }
}

/// Where the command of one call keeps its whole output. The default is a new file with a random name in the folder
/// for temporary files.
///
/// Nothing is made on the disk before a command has more output than its answer shows.
#[derive(Clone, Debug, Default)]
pub struct OutputFile {
    folder: Option<OutputFolder>,
    name: Option<String>,
}

impl OutputFile {
    /// Makes the file and opens it for writing.
    pub(super) fn create(&self) -> io::Result<(File, Kept)> {
        let name = self.name.clone().unwrap_or_else(random_name);
        let Some(OutputFolder { root, below }) = &self.folder else {
            let path = env::temp_dir().join(name);
            // `create_new` fails if the name exists, also as a link.
            let file = OpenOptions::new()
                .write(true)
                .create_new(true)
                .mode(0o600)
                .open(&path)?;
            return Ok((
                file,
                Kept {
                    path,
                    is_walked: false,
                },
            ));
        };
        let file = Folder::open(root)?
            .make_below(below)?
            .create_new(OsStr::new(&name))?;
        let path = root.join(below).join(name);
        Ok((
            file,
            Kept {
                path,
                is_walked: true,
            },
        ))
    }
}

/// A name that nobody can guess: the keys of the hasher are random.
fn random_name() -> String {
    let number = RandomState::new().build_hasher().finish();
    format!("fingers-bash-{number:016x}.log")
}

/// A file with a whole output.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct Kept {
    path: PathBuf,
    /// It lies in a folder of the host, which is gone through part by part without following a link.
    is_walked: bool,
}

impl Kept {
    pub(super) fn path(&self) -> &Path {
        &self.path
    }

    /// Removes the file, if it is still where it was made. It may be gone already, removed by a command.
    pub(crate) fn remove(&self) {
        if !self.is_walked {
            let _ = fs::remove_file(&self.path);
        } else if let (Some(folder), Some(name)) = (self.path.parent(), self.path.file_name()) {
            let _ = Folder::open(folder).and_then(|folder| folder.remove(name));
        }
    }
}
