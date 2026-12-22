//! Reads the recorded vectors of `conformance/tools/` for the tests of this crate. The README there describes the
//! forms.

use std::collections::{BTreeMap, VecDeque};
use std::ffi::OsString;
use std::io;
use std::path::{Path, PathBuf};

use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use serde_json::{Value, json};

use super::truncate::{CutBy, TextLimits, Truncation};

macro_rules! files {
    ($($name:literal),+) => {
        [$(($name, include_str!(concat!("../../../../../conformance/tools/", $name, ".json")))),+]
    };
}

const FILES: [(&str, &str); 12] = files![
    "ansi", "bash", "edit", "find", "grep", "ls", "output", "paths", "policy", "read", "truncate", "write"
];

/// The vectors of one file.
pub(crate) fn vectors(name: &str) -> Vec<Value> {
    let (_, file) = FILES.iter().find(|(known, _)| *known == name).unwrap();
    let mut file: Value = serde_json::from_str(file).unwrap();
    serde_json::from_value(file["vectors"].take()).unwrap()
}

/// The vectors of a file with whole calls, without the ones that `on_disk` names. Those need a disk, a process or
/// the search engine; `tools::vectors` runs them, and all others once more. A name that is in no vector is an error: the list stays true.
pub(crate) fn vectors_except(name: &str, on_disk: &[&str]) -> Vec<Value> {
    let all = vectors(name);
    for id in on_disk {
        assert!(
            all.iter().any(|vector| vector["id"] == *id),
            "{name} has no vector {id}"
        );
    }
    all.into_iter()
        .filter(|vector| !on_disk.contains(&vector["id"].as_str().unwrap()))
        .collect()
}

/// The bytes of a text in any of its forms.
pub(crate) fn bytes(value: &Value) -> Vec<u8> {
    if let Some(text) = value.as_str() {
        return text.into();
    }
    if let Some(encoded) = value["$base64"].as_str() {
        return STANDARD.decode(encoded).unwrap();
    }
    let parts = value["$text"]
        .as_array()
        .unwrap_or_else(|| panic!("no text: {value}"));
    parts.iter().map(part).collect::<String>().into()
}

/// A text in any of its forms.
pub(crate) fn text(value: &Value) -> String {
    String::from_utf8(bytes(value)).unwrap()
}

fn part(part: &Value) -> String {
    if let Some(text) = part.as_str() {
        text.into()
    } else if let Some(text) = part["repeat"].as_str() {
        text.repeat(part["times"].as_u64().unwrap() as usize)
    } else {
        let template = part["count"].as_str().unwrap();
        numbers(part).map(|n| template.replace("{n}", &n)).collect()
    }
}

pub(crate) fn numbers(range: &Value) -> impl Iterator<Item = String> {
    let end = |name: &str| range[name].as_u64().unwrap();
    (end("from")..=end("to")).map(|n| n.to_string())
}

/// The limits in the options of a vector, with the defaults of the old tools.
pub(crate) fn text_limits(options: Option<&Value>) -> TextLimits {
    let option = |names: [&str; 2], default| {
        let given = names.iter().find_map(|name| options?.get(name)?.as_u64());
        given.map_or(default, |n| n as usize)
    };
    TextLimits {
        max_lines: option(["maxLines", "max_lines"], 2_000),
        max_bytes: option(["maxBytes", "max_bytes"], 51_200),
    }
}

/// Compares everything but the content with a recorded `TruncationResult`.
pub(crate) fn assert_counters(cut: &Truncation<&str>, expected: &Value, id: &str) {
    let cut_by = match cut.cut_by {
        None => Value::Null,
        Some(CutBy::Lines) => json!("lines"),
        Some(CutBy::Bytes) => json!("bytes"),
    };
    let actual = [
        ("truncated", json!(cut.cut_by.is_some())),
        ("truncatedBy", cut_by),
        ("totalLines", json!(cut.total_lines)),
        ("totalBytes", json!(cut.total_bytes)),
        ("outputLines", json!(cut.shown_lines)),
        ("outputBytes", json!(cut.content.len())),
        ("lastLinePartial", json!(cut.last_line_partial)),
        ("firstLineExceedsLimit", json!(cut.first_line_too_long)),
    ];
    for (name, value) in actual {
        assert_eq!(value, expected[name], "{id}: {name}");
    }
}

/// The files of a vector, in memory.
pub(crate) struct Tree(BTreeMap<PathBuf, Node>);

enum Node {
    File(Vec<u8>),
    Folder,
    Link(PathBuf),
}

impl Tree {
    /// Reads the field `tree` of a vector.
    pub(crate) fn of(vector: &Value) -> Self {
        let mut nodes = BTreeMap::new();
        for folder in ["/workspace", "/outside/home"] {
            nodes.extend(
                Path::new(folder)
                    .ancestors()
                    .map(|path| (path.to_owned(), Node::Folder)),
            );
        }
        for (name, value) in vector["tree"].as_object().into_iter().flatten() {
            let names: Vec<_> = match value.get("from") {
                Some(_) => numbers(value).map(|n| name.replace("{n}", &n)).collect(),
                None => vec![name.clone()],
            };
            for name in names {
                // An absolute name replaces the workspace.
                let path = Path::new("/workspace").join(&name);
                for folder in path.ancestors().skip(1) {
                    nodes.entry(folder.to_owned()).or_insert(Node::Folder);
                }
                let node = if name.ends_with('/') {
                    Node::Folder
                } else if let Some(target) = value.get("symlink") {
                    Node::Link(text(target).into())
                } else {
                    Node::File(bytes(value.get("content").unwrap_or(value)))
                };
                nodes.insert(path, node);
            }
        }
        Self(nodes)
    }

    /// The files at or below `path` with their paths relative to it, sorted. A file itself has its last name.
    pub(crate) fn files_below(&self, path: &Path) -> Vec<(String, &[u8])> {
        let below = self.0.iter().filter_map(|(file, node)| match node {
            Node::File(content) => Some((file.strip_prefix(path).ok()?, content.as_slice())),
            Node::Folder | Node::Link(_) => None,
        });
        let own_name = path.file_name().map(Path::new).unwrap_or(path);
        below
            .map(|(name, content)| {
                let name = if name.as_os_str().is_empty() {
                    own_name
                } else {
                    name
                };
                (name.to_str().unwrap().to_owned(), content)
            })
            .collect()
    }

    /// The names in a folder, with a slash behind the name of a folder.
    pub(crate) fn names_in(&self, folder: &Path) -> Vec<String> {
        let children = self.0.iter().filter(|(path, _)| path.parent() == Some(folder));
        children
            .map(|(path, node)| {
                let name = path.file_name().unwrap().to_str().unwrap();
                if matches!(node, Node::Folder) {
                    format!("{name}/")
                } else {
                    name.into()
                }
            })
            .collect()
    }

    /// Something has this path. A link is not followed.
    pub(crate) fn has(&self, path: &Path) -> bool {
        self.0.contains_key(path)
    }

    /// `path` is a folder and no link.
    pub(crate) fn is_folder(&self, path: &Path) -> bool {
        matches!(self.0.get(path), Some(Node::Folder))
    }

    /// What `std::fs::canonicalize` answers in this tree.
    pub(crate) fn canonicalize(&self, path: &Path) -> io::Result<PathBuf> {
        let mut real = PathBuf::from("/");
        let mut left: VecDeque<OsString> = path.iter().map(OsString::from).collect();
        let mut links = 0;
        while let Some(name) = left.pop_front() {
            if name == ".." {
                real.pop();
                continue;
            }
            if let Some(Node::File(_)) = self.0.get(&real) {
                return Err(io::ErrorKind::NotADirectory.into());
            }
            let next = real.join(name);
            match self.0.get(&next) {
                None => return Err(io::ErrorKind::NotFound.into()),
                Some(Node::Link(_)) if links == 40 => return Err(io::Error::other("too many links")),
                Some(Node::Link(target)) => {
                    links += 1;
                    for name in target.iter().rev() {
                        left.push_front(name.into());
                    }
                }
                Some(Node::File(_) | Node::Folder) => real = next,
            }
        }
        Ok(real)
    }
}
