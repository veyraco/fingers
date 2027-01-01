//! Opens files without following links, and says what went wrong in the words of the recorded answers.

use std::ffi::OsStr;
use std::fs::File;
use std::io::{self, Read, Seek, Write};
use std::os::fd::OwnedFd;
use std::path::{Component, Path};

use rustix::fs::{AtFlags, CWD, Dir, Mode, OFlags, mkdirat, openat, unlinkat};
use rustix::io::Errno;
use sha2::{Digest, Sha256};

use super::stop::{Failure, Stop};
use crate::protocol::ContentHash;

/// How a folder on the way is opened. On Linux that needs no permission to list it.
#[cfg(target_os = "linux")]
const ON_THE_WAY: OFlags = OFlags::PATH;
#[cfg(not(target_os = "linux"))]
const ON_THE_WAY: OFlags = OFlags::RDONLY;

/// How much of a file is read at once.
pub(super) const PIECE_BYTES: usize = 64 * 1024;

/// An open folder. What is opened through it lies in it, whatever happens to its name meanwhile.
#[derive(Debug)]
pub(super) struct Folder(OwnedFd);

impl Folder {
    /// Opens the folder at `real`, an absolute path without links and dots.
    pub(super) fn open(real: &Path) -> io::Result<Self> {
        Self::root()?.walk(real, Self::enter)
    }

    /// The same, but makes the folders that are missing.
    pub(super) fn open_or_make(real: &Path) -> io::Result<Self> {
        Self::root()?.make_below(real)
    }

    /// Opens the folder `below` this one, and makes what is missing of it. No part of it may be a link.
    pub(super) fn make_below(self, below: &Path) -> io::Result<Self> {
        self.walk(below, |folder, name| match folder.enter(name) {
            Err(error) if error.kind() == io::ErrorKind::NotFound => {
                match mkdirat(&folder.0, name, Mode::from_raw_mode(0o777)) {
                    // Another call may have made it a moment ago.
                    Ok(()) | Err(Errno::EXIST) => folder.enter(name),
                    Err(error) => Err(error.into()),
                }
            }
            entered => entered,
        })
    }

    /// Makes the file `name` in this folder, which only the user of the host can read. It fails when something has the
    /// name already, also a link, and leaves that as it is.
    pub(super) fn create_new(&self, name: &OsStr) -> io::Result<File> {
        let flags = OFlags::WRONLY | OFlags::CREATE | OFlags::EXCL | OFlags::NOFOLLOW | OFlags::CLOEXEC;
        Ok(openat(&self.0, name, flags, Mode::from_raw_mode(0o600))?.into())
    }

    /// Removes the file `name` of this folder. A link is removed itself, not what it leads to.
    pub(super) fn remove(&self, name: &OsStr) -> io::Result<()> {
        Ok(unlinkat(&self.0, name, AtFlags::empty())?)
    }

    fn root() -> io::Result<Self> {
        let flags = ON_THE_WAY | OFlags::DIRECTORY | OFlags::CLOEXEC;
        Ok(Self(openat(CWD, "/", flags, Mode::empty())?))
    }

    fn walk(self, path: &Path, enter: impl Fn(&Self, &OsStr) -> io::Result<Self>) -> io::Result<Self> {
        path.components().try_fold(self, |folder, part| match part {
            Component::Normal(name) => enter(&folder, name),
            _ => Ok(folder),
        })
    }

    fn enter(&self, name: &OsStr) -> io::Result<Self> {
        let flags = ON_THE_WAY | OFlags::DIRECTORY | OFlags::NOFOLLOW | OFlags::CLOEXEC;
        Ok(Self(openat(&self.0, name, flags, Mode::empty())?))
    }

    /// Opens `name` in this folder, with `access` as one of the ways to read or write.
    ///
    /// A link has no file here: the policy has resolved every link that leads somewhere.
    fn open_in(&self, name: &OsStr, access: OFlags) -> io::Result<File> {
        // Without NONBLOCK the opening of a pipe waits for its other end.
        let flags = access | OFlags::NOFOLLOW | OFlags::NONBLOCK | OFlags::NOCTTY | OFlags::CLOEXEC;
        match openat(&self.0, name, flags, Mode::from_raw_mode(0o666)) {
            Ok(file) => regular(file.into()),
            Err(Errno::LOOP) => Err(Errno::NOENT.into()),
            Err(error) => Err(error.into()),
        }
    }

    /// Opens a file below this folder. `below` has no links and dots.
    pub(super) fn file(&self, below: &Path, access: OFlags) -> io::Result<File> {
        let Some(name) = below.file_name() else {
            return Err(Errno::ISDIR.into());
        };
        match below.parent() {
            Some(parent) if parent != Path::new("") => {
                let here = Self(self.0.try_clone()?);
                here.walk(parent, Self::enter)?.open_in(name, access)
            }
            _ => self.open_in(name, access),
        }
    }

    /// Opens this folder to list it.
    pub(super) fn list(&self) -> io::Result<Dir> {
        let flags = OFlags::RDONLY | OFlags::DIRECTORY | OFlags::CLOEXEC;
        Ok(Dir::new(openat(&self.0, ".", flags, Mode::empty())?)?)
    }

    /// Reports whether `name` in this folder is a folder or a link to one.
    pub(super) fn has_folder(&self, name: &std::ffi::CStr) -> io::Result<bool> {
        let found = rustix::fs::statat(&self.0, name, AtFlags::empty())?;
        Ok(rustix::fs::FileType::from_raw_mode(found.st_mode).is_dir())
    }
}

/// Opens the file at `real`, an absolute path without links and dots.
pub(super) fn open(real: &Path, access: OFlags) -> io::Result<File> {
    match real.parent() {
        Some(folder) => Folder::open(folder)?.file(Path::new(real.file_name().unwrap_or_default()), access),
        None => Err(Errno::ISDIR.into()),
    }
}

/// The file, when it is a regular one.
fn regular(file: File) -> io::Result<File> {
    let kind = file.metadata()?.file_type();
    if kind.is_file() {
        Ok(file)
    } else if kind.is_dir() {
        Err(Errno::ISDIR.into())
    } else {
        Err(io::Error::new(io::ErrorKind::InvalidInput, "not a regular file"))
    }
}

/// Fills `buffer` from the file and returns how much there was. Less than its size means the end of the file.
pub(super) fn fill_from(file: &mut impl Read, buffer: &mut [u8]) -> io::Result<usize> {
    let mut filled = 0;
    while filled < buffer.len() {
        match file.read(&mut buffer[filled..]) {
            Ok(0) => break,
            Ok(read) => filled += read,
            Err(error) if error.kind() == io::ErrorKind::Interrupted => {}
            Err(error) => return Err(error),
        }
    }
    Ok(filled)
}

/// Gives the content of a file to `take`, piece by piece, and returns the hash and the size of the whole.
pub(super) fn read_pieces(
    file: &mut impl Read,
    stop: &Stop<'_>,
    mut take: impl FnMut(&[u8]),
) -> Result<(ContentHash, u64), Failure> {
    let mut hash = Sha256::new();
    let mut bytes = 0;
    let mut buffer = vec![0; PIECE_BYTES];
    loop {
        stop.check()?;
        let read = fill_from(file, &mut buffer).map_err(|error| told(&error, "read", None))?;
        let piece = &buffer[..read];
        hash.update(piece);
        bytes += read as u64;
        take(piece);
        if read < buffer.len() {
            return Ok((ContentHash(hash.finalize().into()), bytes));
        }
    }
}

/// Puts `content` in the place of what the file holds. The file keeps its identity and its permissions.
pub(super) fn replace_content(file: &mut File, content: &[u8]) -> io::Result<()> {
    file.rewind()?;
    file.write_all(content)?;
    file.set_len(content.len() as u64)
}

/// The hash of a whole content.
pub(super) fn hash_of(content: &[u8]) -> ContentHash {
    ContentHash(Sha256::digest(content).into())
}

/// The names and the texts that Node.js has for the errors of the system. The recorded answers hold them.
const KNOWN_ERRORS: [(Errno, &str, &str); 17] = [
    (Errno::NOENT, "ENOENT", "no such file or directory"),
    (Errno::ACCESS, "EACCES", "permission denied"),
    (Errno::PERM, "EPERM", "operation not permitted"),
    (Errno::ISDIR, "EISDIR", "illegal operation on a directory"),
    (Errno::NOTDIR, "ENOTDIR", "not a directory"),
    (Errno::EXIST, "EEXIST", "file already exists"),
    (Errno::NAMETOOLONG, "ENAMETOOLONG", "name too long"),
    (Errno::NOSPC, "ENOSPC", "no space left on device"),
    (Errno::ROFS, "EROFS", "read-only file system"),
    (Errno::MFILE, "EMFILE", "too many open files"),
    (Errno::NFILE, "ENFILE", "file table overflow"),
    (Errno::BUSY, "EBUSY", "resource busy or locked"),
    (Errno::TXTBSY, "ETXTBSY", "text file is busy"),
    (Errno::FBIG, "EFBIG", "file too large"),
    (Errno::IO, "EIO", "i/o error"),
    (Errno::NXIO, "ENXIO", "no such device or address"),
    (Errno::TOOBIG, "E2BIG", "argument list too long"),
];

fn known(error: &io::Error) -> Option<(&'static str, &'static str)> {
    let number = Errno::from_io_error(error)?;
    let (_, code, text) = KNOWN_ERRORS.iter().find(|(known, _, _)| *known == number)?;
    Some((code, text))
}

/// The name of the error, such as `ENOENT`, when the system reported a known one.
pub(super) fn code_of(error: &io::Error) -> Option<&'static str> {
    known(error).map(|(code, _)| code)
}

/// The text for a failed operation: `EACCES: permission denied, open '/workspace/a.txt'`.
pub(super) fn text_of(error: &io::Error, operation: &str, path: Option<&Path>) -> String {
    let mut text = match known(error) {
        Some((code, text)) => format!("{code}: {text}, {operation}"),
        None => format!("{error}, {operation}"),
    };
    if let Some(path) = path {
        text += &format!(" '{}'", path.display());
    }
    text
}

/// The same as a [`Failure`].
pub(super) fn told(error: &io::Error, operation: &str, path: Option<&Path>) -> Failure {
    Failure::Told(text_of(error, operation, path))
}
