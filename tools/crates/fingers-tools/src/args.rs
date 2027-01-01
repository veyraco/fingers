//! The arguments of each tool.
//!
//! Names, meaning and optional fields are those of the tool schemas the model sees. The engine has checked and
//! repaired the arguments before it sends a call, so this module repairs nothing. It accepts what those schemas
//! accept: numbers may have a fraction or be negative, `null` is the same as a missing optional field, and
//! unknown fields are ignored. What an odd number means is decided by the tool.
//!
//! Strings borrow from the request, so a large file body is not copied to be read.

use std::fmt;

use serde::de::value::SeqAccessDeserializer;
use serde::de::{SeqAccess, Visitor};
use serde::{Deserialize, Deserializer};

use crate::protocol::ToolRequest;

/// The names of the seven tools.
pub const TOOL_NAMES: [&str; 7] = ["bash", "read", "edit", "write", "grep", "find", "ls"];

/// One planned call with its arguments.
#[derive(Clone, Debug, PartialEq)]
pub enum ToolCall<'a> {
    /// Runs a shell command.
    Bash(BashArgs<'a>),
    /// Reads a file.
    Read(ReadArgs<'a>),
    /// Replaces text in a file.
    Edit(EditArgs<'a>),
    /// Creates or overwrites a file.
    Write(WriteArgs<'a>),
    /// Searches file contents.
    Grep(GrepArgs<'a>),
    /// Searches file names.
    Find(FindArgs<'a>),
    /// Lists a folder.
    Ls(LsArgs<'a>),
}

/// Arguments of `bash`.
#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct BashArgs<'a> {
    /// The command line for the shell.
    pub command: &'a str,
    /// Time limit in seconds. The limit of the request still holds when this one is longer or missing.
    pub timeout: Option<f64>,
}

/// Arguments of `read`.
#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct ReadArgs<'a> {
    /// The file, absolute or relative to the working folder.
    pub path: &'a str,
    /// The first line to show, counted from 1.
    pub offset: Option<f64>,
    /// The largest number of lines to show.
    pub limit: Option<f64>,
}

/// Arguments of `edit`.
#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct EditArgs<'a> {
    /// The file, absolute or relative to the working folder.
    pub path: &'a str,
    /// The replacements. Each one is matched against the file as it was before the call. A missing list, and a text in
    /// its place, count as an empty list: the recorded answer to all three is the same.
    #[serde(borrow, default, deserialize_with = "list_or_text")]
    pub edits: Vec<Replacement<'a>>,
}

/// Reads the list of `edit`. The client has already taken a list out of a text that holds one, so a text here has none.
fn list_or_text<'de: 'a, 'a, D: Deserializer<'de>>(source: D) -> Result<Vec<Replacement<'a>>, D::Error> {
    struct ListOrText;

    impl<'de> Visitor<'de> for ListOrText {
        type Value = Vec<Replacement<'de>>;

        fn expecting(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
            f.write_str("a list of replacements")
        }

        fn visit_seq<A: SeqAccess<'de>>(self, list: A) -> Result<Self::Value, A::Error> {
            Vec::deserialize(SeqAccessDeserializer::new(list))
        }

        fn visit_str<E: serde::de::Error>(self, _: &str) -> Result<Self::Value, E> {
            Ok(Vec::new())
        }
    }

    source.deserialize_any(ListOrText)
}

/// One replacement of `edit`.
#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Replacement<'a> {
    /// The text to replace. It must occur once in the file.
    pub old_text: &'a str,
    /// The text to put in its place.
    pub new_text: &'a str,
}

/// Arguments of `write`.
#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
pub struct WriteArgs<'a> {
    /// The file, absolute or relative to the working folder.
    pub path: &'a str,
    /// The whole new content of the file.
    pub content: &'a str,
}

/// Arguments of `grep`.
#[derive(Clone, Debug, PartialEq, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct GrepArgs<'a> {
    /// The regular expression, or the text when `literal` is true.
    pub pattern: &'a str,
    /// The file or folder to search. Missing means the working folder.
    pub path: Option<&'a str>,
    /// Only files whose path matches this glob.
    pub glob: Option<&'a str>,
    /// Upper and lower case count as equal.
    pub ignore_case: Option<bool>,
    /// The pattern is plain text.
    pub literal: Option<bool>,
    /// Lines to show before and after each match.
    pub context: Option<f64>,
    /// The largest number of matches.
    pub limit: Option<f64>,
    /// The last row that the page before showed. The search goes on behind it.
    pub after: Option<&'a str>,
}

/// Arguments of `find`.
#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct FindArgs<'a> {
    /// The glob for the file names.
    pub pattern: &'a str,
    /// The folder to search. Missing means the working folder.
    pub path: Option<&'a str>,
    /// The largest number of results.
    pub limit: Option<f64>,
    /// The last row that the page before showed. The search goes on behind it.
    pub after: Option<&'a str>,
}

/// Arguments of `ls`.
#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct LsArgs<'a> {
    /// The folder to list. Missing means the working folder.
    pub path: Option<&'a str>,
    /// The largest number of entries.
    pub limit: Option<f64>,
    /// The last row that the page before showed. The search goes on behind it.
    pub after: Option<&'a str>,
}

/// Why a request names no call that can run.
#[derive(Debug, thiserror::Error)]
pub enum CallError {
    /// There is no tool of this name.
    #[error("unknown tool {0}")]
    UnknownTool(String),
    /// A field is missing or has the wrong type.
    #[error("invalid arguments for {tool}: {source}")]
    Arguments {
        /// The name of the tool.
        tool: String,
        /// What is wrong with them.
        source: serde_json::Error,
    },
}

impl ToolRequest {
    /// Reads the tool name and the arguments of the request.
    ///
    /// # Errors
    ///
    /// Returns a [`CallError`] for a tool that does not exist and for arguments that do not fit it. The host
    /// answers such a call with an error result under its id; it is not a fault of the protocol.
    pub fn call(&self) -> Result<ToolCall<'_>, CallError> {
        let args = self.args.fields();
        let call = match self.tool.as_str() {
            "bash" => BashArgs::deserialize(args).map(ToolCall::Bash),
            "read" => ReadArgs::deserialize(args).map(ToolCall::Read),
            "edit" => EditArgs::deserialize(args).map(ToolCall::Edit),
            "write" => WriteArgs::deserialize(args).map(ToolCall::Write),
            "grep" => GrepArgs::deserialize(args).map(ToolCall::Grep),
            "find" => FindArgs::deserialize(args).map(ToolCall::Find),
            "ls" => LsArgs::deserialize(args).map(ToolCall::Ls),
            unknown => return Err(CallError::UnknownTool(unknown.to_owned())),
        };
        call.map_err(|source| CallError::Arguments {
            tool: self.tool.clone(),
            source,
        })
    }
}

#[cfg(test)]
mod tests {
    use serde_json::{Value, json};

    use super::*;
    use crate::protocol::tests::{args, request};

    fn with(tool: &str, fields: Value) -> ToolRequest {
        ToolRequest {
            tool: tool.to_owned(),
            args: args(fields),
            ..request("call")
        }
    }

    #[test]
    fn arguments_follow_the_schemas_the_model_sees() {
        let grep = with(
            "grep",
            json!({"pattern": "a", "ignoreCase": true, "context": 2, "limit": 1.5, "glob": null, "extra": 1}),
        );
        assert_eq!(
            grep.call().unwrap(),
            ToolCall::Grep(GrepArgs {
                pattern: "a",
                path: None,
                glob: None,
                ignore_case: Some(true),
                literal: None,
                context: Some(2.0),
                limit: Some(1.5),
                after: None,
            })
        );
        let edit = with(
            "edit",
            json!({"path": "a", "edits": [{"oldText": "x", "newText": ""}]}),
        );
        assert_eq!(
            edit.call().unwrap(),
            ToolCall::Edit(EditArgs {
                path: "a",
                edits: vec![Replacement {
                    old_text: "x",
                    new_text: ""
                }],
            })
        );
    }

    #[test]
    fn a_call_that_fits_no_tool_is_refused_with_a_reason() {
        let reason = |tool, args| with(tool, args).call().unwrap_err().to_string();
        assert_eq!(reason("powershell", json!({})), "unknown tool powershell");
        assert_eq!(reason("Bash", json!({})), "unknown tool Bash");
        assert_eq!(
            reason("write", json!({"path": "a"})),
            "invalid arguments for write: missing field `content`"
        );
        assert!(reason("read", json!({"path": 1})).starts_with("invalid arguments for read: invalid type"));
    }
}
