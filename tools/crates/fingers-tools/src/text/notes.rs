//! The texts of `read` and `bash`: what fits, and a note about the rest.

use std::ops::Range;

use super::number::{ScriptNumber, format_size};
use super::template::{fill, frozen};
use super::truncate::{CutBy, TextLimits, Truncation, count_line_feeds, truncate_head};

/// What `bash` shows for a command that printed nothing.
pub const NO_OUTPUT: &str = frozen!("bash/no_output.txt");

/// The answer of `read` for a text file.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ReadText {
    /// The lines and the note.
    pub text: String,
    /// A limit of the tool cut the lines. Lines that the call did not ask for do not count.
    pub truncated: bool,
}

/// The line that a read should start at does not exist.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[error("{0}")]
pub struct OffsetAfterEnd(String);

/// Which part of a file a call of `read` asks for.
///
/// Both numbers come from a model and may be anything. An offset below 1 means the start, a fraction selects like the
/// slice of a JavaScript array and is written as it is, and a negative limit counts from the end of the file.
#[derive(Clone, Copy, Debug, PartialEq)]
pub struct ReadWindow<'a> {
    /// The path as the call gives it.
    pub path: &'a str,
    /// The first line to show, from 1.
    pub offset: Option<f64>,
    /// The largest number of lines.
    pub limit: Option<f64>,
}

impl ReadWindow<'_> {
    /// The lines before the window.
    fn start(&self) -> f64 {
        self.offset.map_or(0.0, |offset| (offset - 1.0).max(0.0))
    }

    /// The lines up to the end of the window, in a file of `total` lines.
    fn end(&self, total: usize) -> f64 {
        let total = total as f64;
        self.limit
            .map_or(total, |limit| (self.start() + limit).min(total))
    }

    /// The number of the first line, from 0. A slice drops the fraction of its ends.
    pub(super) fn first(&self) -> usize {
        self.start() as usize
    }

    /// The lines of the window in a file of `total` lines, from 0. The end may lie before the start, and then there
    /// are none.
    pub(super) fn lines_of(&self, total: usize) -> Range<usize> {
        // A negative end counts from the last line.
        let end = self.end(total).trunc();
        let end = if end < 0.0 {
            total.saturating_sub(-end as usize)
        } else {
            end as usize
        };
        self.first()..end
    }
}

/// The lines of a window that fit into an answer. [`WindowReader`](super::WindowReader) selects them from a file that is
/// read in pieces.
///
/// The empty text behind the last line feed of a file is a line here.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SelectedLines<'a> {
    /// The number of lines of the whole file.
    pub total_lines: usize,
    /// The size of the first line of the window.
    pub first_line_bytes: usize,
    /// The first lines of the window within the limits. Only the window counts for its numbers.
    pub shown: Truncation<&'a str>,
}

impl<'a> SelectedLines<'a> {
    /// Selects from the whole text of a file.
    pub fn of(text: &'a str, window: &ReadWindow<'_>, limits: TextLimits) -> Self {
        let total_lines = count_line_feeds(text) + 1;
        let lines = window.lines_of(total_lines);
        let selected = lines_between(text, lines.start, lines.end);
        Self {
            total_lines,
            first_line_bytes: selected.split('\n').next().map_or(0, str::len),
            shown: truncate_head(selected, limits),
        }
    }
}

/// Writes the answer of `read` for a text file: the lines, and a note when there are more.
///
/// # Errors
///
/// The window starts behind the last line.
pub fn read_text(
    window: &ReadWindow<'_>,
    lines: &SelectedLines<'_>,
    limits: TextLimits,
) -> Result<ReadText, OffsetAfterEnd> {
    let (shown, total_lines) = (&lines.shown, lines.total_lines);
    let first_line = window.start() + 1.0;
    if window.start() >= total_lines as f64 {
        let error = fill(
            frozen!("read/error_offset.txt"),
            &[
                ("offset", &ScriptNumber(first_line)),
                ("total_lines", &total_lines),
            ],
        );
        return Err(OffsetAfterEnd(error));
    }
    if shown.first_line_too_long {
        let text = fill(
            frozen!("read/note_line_too_long.txt"),
            &[
                ("start_line", &ScriptNumber(first_line)),
                ("line_size", &format_size(lines.first_line_bytes)),
                ("max_size", &format_size(limits.max_bytes)),
                ("path", &window.path),
                ("max_bytes", &limits.max_bytes),
            ],
        );
        return Ok(ReadText {
            text,
            truncated: true,
        });
    }
    if let Some(cut_by) = shown.cut_by {
        let note = match cut_by {
            CutBy::Lines => frozen!("read/note_lines.txt"),
            CutBy::Bytes => frozen!("read/note_bytes.txt"),
        };
        let next_line = first_line + shown.shown_lines as f64;
        let note = fill(
            note,
            &[
                ("start_line", &ScriptNumber(first_line)),
                ("end_line", &ScriptNumber(next_line - 1.0)),
                ("total_lines", &total_lines),
                ("max_size", &format_size(limits.max_bytes)),
                ("next_offset", &ScriptNumber(next_line)),
            ],
        );
        return Ok(ReadText {
            text: shown.content.to_owned() + &note,
            truncated: true,
        });
    }
    let end = window.end(total_lines);
    let left = total_lines as f64 - end;
    let text = if left > 0.0 {
        fill(
            frozen!("read/note_more_lines.txt"),
            &[
                ("content", &shown.content),
                ("remaining_lines", &ScriptNumber(left)),
                ("next_offset", &ScriptNumber(end + 1.0)),
            ],
        )
    } else {
        shown.content.to_owned()
    };
    Ok(ReadText {
        text,
        truncated: false,
    })
}

/// The lines from number `first` up to, but not including, number `end`, both from 0, joined by line feeds.
pub(super) fn lines_between(text: &str, first: usize, end: usize) -> &str {
    if end <= first {
        return "";
    }
    let mut starts = std::iter::once(0).chain(text.match_indices('\n').map(|(at, _)| at + 1));
    let Some(start) = starts.nth(first) else {
        return "";
    };
    // The next line starts one line feed behind the end of these.
    let stop = starts.nth(end - first - 1).map_or(text.len(), |next| next - 1);
    &text[start..stop]
}

/// Shows the end of the output of a command, with a note when it is cut.
///
/// `shown` and `last_line_bytes` come from an [`Accumulator`](super::Accumulator), `full_output` is the path of the
/// file with the whole output, and `if_empty` stands in for no output: [`NO_OUTPUT`] for a command that ended, and
/// nothing for one that was stopped.
pub fn shell_text(
    shown: &Truncation<&str>,
    last_line_bytes: usize,
    if_empty: &str,
    limits: TextLimits,
    full_output: &str,
) -> String {
    let mut text = if shown.content.is_empty() {
        if_empty
    } else {
        shown.content
    }
    .to_owned();
    let Some(cut_by) = shown.cut_by else {
        return text;
    };
    let note = match cut_by {
        _ if shown.last_line_partial => frozen!("bash/note_partial_line.txt"),
        CutBy::Lines => frozen!("bash/note_lines.txt"),
        CutBy::Bytes => frozen!("bash/note_bytes.txt"),
    };
    text += &fill(
        note,
        &[
            ("shown_size", &format_size(shown.content.len())),
            ("line_size", &format_size(last_line_bytes)),
            ("start_line", &(shown.total_lines - shown.shown_lines + 1)),
            ("end_line", &shown.total_lines),
            ("total_lines", &shown.total_lines),
            ("max_size", &format_size(limits.max_bytes)),
            ("full_output_path", &full_output),
        ],
    );
    text
}

/// Puts a line about how the command ended below its output.
pub fn append_status(text: &str, status: &str) -> String {
    if text.is_empty() {
        status.to_owned()
    } else {
        format!("{text}\n\n{status}")
    }
}

#[cfg(test)]
mod tests {
    use serde_json::Value;

    use super::*;
    use crate::text::{Accumulator, corpus};

    /// Pictures, and files that cannot be opened.
    const READ_WITH_A_DISK: [&str; 8] = [
        "missing-file",
        "a-folder",
        "no-permission",
        "image-png",
        "image-by-content",
        "image-gif",
        "image-resized",
        "image-bmp",
    ];

    #[test]
    fn every_vector_of_a_read_text_gives_the_recorded_answer() {
        for vector in corpus::vectors_except("read", &READ_WITH_A_DISK) {
            let (id, args) = (vector["id"].as_str().unwrap(), &vector["args"]);
            // The file is the only one of its tree; which one a path means is tested in `policy`.
            let files: Vec<_> = vector["tree"]
                .as_object()
                .unwrap()
                .values()
                .filter_map(content)
                .collect();
            let [file] = files.as_slice() else {
                panic!("{id} has not one file")
            };
            let text = String::from_utf8_lossy(file);
            let window = ReadWindow {
                path: args["path"].as_str().unwrap(),
                offset: args["offset"].as_f64(),
                limit: args["limit"].as_f64(),
            };
            let limits = corpus::text_limits(None);
            let answer = read_text(&window, &SelectedLines::of(&text, &window, limits), limits);
            let expected = &vector["expect"];
            let is_cut = expected["details"]["truncation"]["truncated"] == true;
            assert_eq!(answer.is_err(), expected["is_error"], "{id}");
            assert_eq!(answer.as_ref().is_ok_and(|read| read.truncated), is_cut, "{id}");
            let text = answer.map_or_else(|error| error.to_string(), |read| read.text);
            assert_eq!(text, corpus::text(&expected["text"]), "{id}");
        }
    }

    /// The content of a file; a link has none.
    fn content(node: &Value) -> Option<Vec<u8>> {
        node.get("symlink").is_none().then(|| corpus::bytes(node))
    }

    /// Only a cut output is in the corpus as a whole. The other vectors need a shell to say what it is.
    #[test]
    fn every_vector_of_a_cut_shell_output_gives_the_recorded_answer() {
        let limits = corpus::text_limits(None);
        let mut seen = 0;
        for vector in corpus::vectors("bash") {
            let expected = &vector["expect"];
            let Some(output) = expected.get("full_output") else {
                continue;
            };
            let id = vector["id"].as_str().unwrap();
            let mut kept = Accumulator::new(limits);
            corpus::bytes(output)
                .chunks(4096)
                .for_each(|chunk| kept.append(chunk));
            kept.finish();
            let shown = kept.snapshot();
            corpus::assert_counters(&shown, &expected["details"]["truncation"], id);
            let mut text = shell_text(&shown, kept.last_line_bytes(), NO_OUTPUT, limits, "<full-output>");
            if expected["is_error"] == true {
                let status = fill(frozen!("bash/status_exit_code.txt"), &[("exit_code", &2)]);
                text = append_status(&text, &status);
            }
            assert_eq!(text, corpus::text(&expected["text"]), "{id}");
            seen += 1;
        }
        assert_eq!(seen, 6);
    }

    #[test]
    fn a_command_without_output_says_so_only_when_it_ended() {
        let limits = corpus::text_limits(None);
        let shown = |if_empty| shell_text(&Accumulator::new(limits).snapshot(), 0, if_empty, limits, "");
        assert_eq!(shown(NO_OUTPUT), "(no output)");
        assert_eq!(append_status(&shown(""), "Command aborted"), "Command aborted");
    }
}
