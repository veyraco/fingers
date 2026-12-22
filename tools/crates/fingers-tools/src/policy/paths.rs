//! Which file the text of a model means.

use std::path::{Component, Path, PathBuf};

use unicode_normalization::UnicodeNormalization;

use super::Place;

/// A path that is a `file:` URL and names no file. The texts are the ones of Node.js, which the recorded answers
/// hold.
#[derive(Clone, Copy, Debug, PartialEq, Eq, thiserror::Error)]
pub enum PathError {
    /// The URL names another machine.
    #[error("File URL host must be \"localhost\" or empty on linux")]
    OtherHost,
    /// A `/` is written as `%2F`, so it would become a part of a name.
    #[error("File URL path must not include encoded / characters")]
    EncodedSlash,
    /// A `%` starts no byte, or the bytes are not UTF-8.
    #[error("URI malformed")]
    Malformed,
}

/// Returns the absolute path that `path` means, without `.` and `..`. It reads no disk.
///
/// Models write paths in many ways, so some forms mean the same: every kind of space is a plain one, one `@` in front
/// is dropped, `~` is the home folder, and a `file:` URL is the path in it. A relative path starts at the working
/// folder.
///
/// # Errors
///
/// Returns a [`PathError`] for a URL that names no file here.
pub fn resolve_path(path: &str, place: Place<'_>) -> Result<PathBuf, PathError> {
    let path = path.replace(is_unicode_space, " ");
    let path = path.strip_prefix('@').unwrap_or(&path);
    let absolute = if path == "~" {
        place.home.to_owned()
    } else if let Some(below) = path.strip_prefix("~/") {
        // A second slash must not make the rest an absolute path.
        place.home.join(below.trim_start_matches('/'))
    } else if let Some(url) = path.strip_prefix("file://") {
        path_of_url(url)?.into()
    } else {
        place.cwd.join(path)
    };
    Ok(without_dots(&absolute))
}

/// The files that `read` tries for an absolute path, in this order and each once: the path itself, then the ways in
/// which macOS writes such a name. A screenshot has a narrow space before AM or PM, accents can be characters of
/// their own, and an apostrophe can be curly.
pub fn read_variants(path: &Path) -> Vec<PathBuf> {
    let mut variants = vec![path.to_owned()];
    // A name that is not UTF-8 has no other spelling.
    let Some(text) = path.to_str() else {
        return variants;
    };
    let curly = |text: &str| text.replace('\'', "\u{2019}");
    let decomposed: String = text.nfd().collect();
    for variant in [
        with_narrow_spaces(text),
        decomposed.clone(),
        curly(text),
        curly(&decomposed),
    ] {
        let variant = PathBuf::from(variant);
        if !variants.contains(&variant) {
            variants.push(variant);
        }
    }
    variants
}

fn is_unicode_space(character: char) -> bool {
    matches!(
        character,
        '\u{a0}' | '\u{2000}'..='\u{200a}' | '\u{202f}' | '\u{205f}' | '\u{3000}'
    )
}

/// Writes the space of every ` AM.` and ` PM.` as U+202F, in any case of the letters.
fn with_narrow_spaces(text: &str) -> String {
    let mut result = String::with_capacity(text.len());
    let mut done = 0;
    for (at, _) in text.match_indices(' ') {
        if let [b'a' | b'A' | b'p' | b'P', b'm' | b'M', b'.', ..] = &text.as_bytes()[at + 1..] {
            result.push_str(&text[done..at]);
            result.push('\u{202f}');
            done = at + 1;
        }
    }
    result.push_str(&text[done..]);
    result
}

/// The path in a URL, from the text behind `file://`.
fn path_of_url(url: &str) -> Result<String, PathError> {
    let url = url.trim_end_matches(|character: char| character <= ' ');
    let url = url.split(['?', '#']).next().unwrap_or(url).replace('\\', "/");
    let (host, path) = url.split_at(url.find('/').unwrap_or(url.len()));
    if !host.is_empty() && !host.eq_ignore_ascii_case("localhost") {
        return Err(PathError::OtherHost);
    }
    if path.is_empty() {
        return Ok("/".to_owned());
    }
    decode_percent(path)
}

/// Replaces every `%` and its two digits with the byte they mean.
fn decode_percent(text: &str) -> Result<String, PathError> {
    let mut parts = text.split('%');
    let mut bytes = parts.next().unwrap_or_default().as_bytes().to_vec();
    for part in parts {
        let digits = part.as_bytes().first_chunk::<2>().ok_or(PathError::Malformed)?;
        let digit = |digit: u8| char::from(digit).to_digit(16).ok_or(PathError::Malformed);
        let byte = (digit(digits[0])? * 16 + digit(digits[1])?) as u8;
        if byte == b'/' {
            return Err(PathError::EncodedSlash);
        }
        bytes.push(byte);
        bytes.extend_from_slice(&part.as_bytes()[2..]);
    }
    String::from_utf8(bytes).map_err(|_| PathError::Malformed)
}

/// Takes `.` and `..` out of an absolute path by its names alone. Above the root there is only the root.
pub(super) fn without_dots(path: &Path) -> PathBuf {
    let mut plain = PathBuf::new();
    for part in path.components() {
        match part {
            Component::CurDir => {}
            Component::ParentDir => {
                plain.pop();
            }
            Component::Prefix(_) | Component::RootDir | Component::Normal(_) => plain.push(part),
        }
    }
    plain
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use super::*;
    use crate::text::corpus::{self, Tree};

    fn place(cwd: &str) -> Place<'_> {
        Place {
            cwd: Path::new(cwd),
            home: Path::new("/outside/home"),
        }
    }

    #[test]
    fn every_vector_of_a_path_gives_the_recorded_answer() {
        for vector in corpus::vectors("paths") {
            let id = vector["id"].as_str().unwrap();
            let tree = Tree::of(&vector);
            let cwd = vector
                .get("cwd")
                .map_or("/workspace", |cwd| cwd.as_str().unwrap());
            let named = resolve_path(vector["path"].as_str().unwrap(), place(cwd));
            // `read` takes the first variant that exists, or the path itself.
            let read = named.clone().map(|named| {
                let mut variants = read_variants(&named).into_iter();
                variants.find(|path| tree.has(path)).unwrap_or(named)
            });
            for (kind, answer) in [("tool", named), ("read", read)] {
                let answer = match answer {
                    Ok(path) => json!({ "result": path }),
                    Err(error) => json!({ "error": error.to_string() }),
                };
                assert_eq!(answer, vector["expect"][kind], "{id}: {kind}");
            }
        }
    }

    #[test]
    fn a_url_names_a_file_of_this_machine_or_none() {
        let path = |url| resolve_path(url, place("/workspace"));
        assert_eq!(path("file://LOCALHOST/a/../b%C3%A9?x#y"), Ok("/bé".into()));
        assert_eq!(path("file://"), Ok("/".into()));
        assert_eq!(path("file:///a%2fb"), Err(PathError::EncodedSlash));
        for url in [
            "file:///a%",
            "file:///a%2",
            "file:///a%zz",
            "file:///a%é",
            "file:///%ff",
        ] {
            assert_eq!(path(url), Err(PathError::Malformed), "{url}");
        }
    }

    #[test]
    fn a_path_below_home_stays_there() {
        assert_eq!(
            resolve_path("~//etc/passwd", place("/workspace")),
            Ok("/outside/home/etc/passwd".into())
        );
    }

    #[test]
    fn every_time_in_a_name_gets_its_narrow_space() {
        let variants = read_variants(Path::new("/at 1 pm./at 2 AM.png"));
        assert_eq!(
            variants,
            [
                Path::new("/at 1 pm./at 2 AM.png"),
                Path::new("/at 1\u{202f}pm./at 2\u{202f}AM.png")
            ]
        );
    }
}
