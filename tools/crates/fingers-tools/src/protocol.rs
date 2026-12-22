//! The messages of `toolhost.v1`. `tools/PROTOCOL.md` is the contract; this module is its Rust form.
//!
//! Requests are read strictly: an unknown field, a missing field or another version is an error, because a host
//! that ignores a part of an order would do something else than it was asked. Answers are read loosely: a reader
//! ignores fields it does not know, so that a newer host can say more.

use std::fmt;
use std::num::NonZeroU32;
use std::path::PathBuf;
use std::str::FromStr;

use serde::{Deserialize, Deserializer, Serialize, Serializer};
use serde_json::value::RawValue;
use serde_json::{Map, Value};

/// The version every request carries in `v`.
pub const VERSION: u32 = 1;

/// The longest request line in bytes, without its line feed. A host refuses a longer one and does not store it.
pub const MAX_REQUEST_BYTES: usize = 4 * 1024 * 1024;

/// The longest answer line in bytes, without its line feed. A client treats a longer one as a damaged stream.
///
/// The host does not have to count: the ranges of [`Limits`], [`MAX_DIFF_BYTES`] and the rule that a picture and a
/// diff never stand in one answer keep every answer below it.
pub const MAX_ANSWER_BYTES: usize = 8 * 1024 * 1024;

/// The upper end of `limits.maxBytes`.
pub const MAX_SHOWN_BYTES: u32 = 256 * 1024;

/// The upper end of `limits.maxImageBytes`: 6,000,000 characters of base64.
pub const MAX_IMAGE_BYTES: u32 = 4_500_000;

/// The largest diff of `edit` in bytes. A longer one is cut at a line end.
pub const MAX_DIFF_BYTES: usize = 256 * 1024;

/// The largest number of raw bytes in one `update`.
pub const MAX_UPDATE_BYTES: usize = 32 * 1024;

/// The longest reason in a fault, in bytes. An error message can repeat text of the client, up to a whole line.
/// JSON may write one byte as six, and the line of a fault still stays below the 4 KiB of the protocol.
const MAX_REASON_BYTES: usize = 512;

/// The name of one call: the text form of the engine's tool key, or an id a local client made up.
///
/// Invariant: 1 to [`CallId::MAX_BYTES`] visible ASCII characters, no space. The empty id is therefore free for
/// answers that belong to no call.
#[derive(Clone, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(try_from = "String", into = "String")]
pub struct CallId(String);

impl CallId {
    /// The longest id. The text form of a tool key fits.
    pub const MAX_BYTES: usize = 128;

    /// The id as text.
    pub fn as_str(&self) -> &str {
        &self.0
    }
}

impl TryFrom<String> for CallId {
    type Error = InvalidCallId;

    fn try_from(text: String) -> Result<Self, InvalidCallId> {
        let valid = (1..=Self::MAX_BYTES).contains(&text.len()) && text.bytes().all(|b| b.is_ascii_graphic());
        if valid { Ok(Self(text)) } else { Err(InvalidCallId) }
    }
}

impl From<CallId> for String {
    fn from(id: CallId) -> Self {
        id.0
    }
}

impl fmt::Display for CallId {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.0)
    }
}

/// The text is no [`CallId`].
#[derive(Clone, Copy, Debug, PartialEq, Eq, thiserror::Error)]
#[error("an id has 1 to {} visible ASCII characters", CallId::MAX_BYTES)]
pub struct InvalidCallId;

/// The arguments of a call: their text as it stood in the request, and the object read from it.
///
/// Invariants:
///
/// - The object is what the text says. Both are private and never change, so they cannot disagree.
/// - The text is that of the request, byte for byte. A client sends canonical JSON (RFC 8785), so equal arguments
///   are equal bytes, and a host recognises a repeated call by them. Two `Args` are equal when their texts are.
/// - Of a name that occurs twice the last value counts. A client must not send one, and nothing looks for it.
#[derive(Clone, Debug, Deserialize)]
#[serde(try_from = "Box<RawValue>")]
pub struct Args {
    text: Box<RawValue>,
    fields: Map<String, Value>,
}

impl Args {
    /// The text of the arguments as the client wrote it.
    pub fn text(&self) -> &str {
        self.text.get()
    }

    /// The arguments by name.
    pub fn fields(&self) -> &Map<String, Value> {
        &self.fields
    }
}

impl TryFrom<Box<RawValue>> for Args {
    type Error = serde_json::Error;

    fn try_from(text: Box<RawValue>) -> serde_json::Result<Self> {
        let fields = serde_json::from_str(text.get())?;
        Ok(Self { text, fields })
    }
}

impl Serialize for Args {
    fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        self.text.serialize(serializer)
    }
}

impl PartialEq for Args {
    fn eq(&self, other: &Self) -> bool {
        self.text() == other.text()
    }
}

impl Eq for Args {}

/// A size in bytes from 1 to `MAX`. The upper end is a part of the type, because it is what makes every answer
/// fit into [`MAX_ANSWER_BYTES`].
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(try_from = "u32", into = "u32")]
pub struct SizeLimit<const MAX: u32>(u32);

impl<const MAX: u32> SizeLimit<MAX> {
    /// The number of bytes.
    pub const fn get(self) -> u32 {
        self.0
    }
}

impl<const MAX: u32> TryFrom<u32> for SizeLimit<MAX> {
    type Error = InvalidSizeLimit;

    fn try_from(value: u32) -> Result<Self, InvalidSizeLimit> {
        if (1..=MAX).contains(&value) {
            Ok(Self(value))
        } else {
            Err(InvalidSizeLimit { value, max: MAX })
        }
    }
}

impl<const MAX: u32> From<SizeLimit<MAX>> for u32 {
    fn from(limit: SizeLimit<MAX>) -> Self {
        limit.0
    }
}

/// The number is no [`SizeLimit`] of this range.
#[derive(Clone, Copy, Debug, PartialEq, Eq, thiserror::Error)]
#[error("the size limit {value} is not from 1 to {max}")]
pub struct InvalidSizeLimit {
    value: u32,
    max: u32,
}

/// How much a call may return and how long it may take. No limit can be left out or be zero.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Limits {
    /// The largest size of the shown output in bytes. Notes the tool adds come on top.
    pub max_bytes: SizeLimit<MAX_SHOWN_BYTES>,
    /// The largest number of shown lines, for `read` and `bash`. The other tools count results, not lines.
    pub max_lines: NonZeroU32,
    /// The time after which the host stops the call, in milliseconds.
    pub timeout_ms: NonZeroU32,
    /// The largest picture `read` returns, in bytes before base64. For a larger one it returns only text.
    pub max_image_bytes: SizeLimit<MAX_IMAGE_BYTES>,
}

/// How `grep` writes what it found. The other tools do not read it.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum SearchForm {
    /// The path of a file once, with its lines below it. A request that names no form means this one.
    #[default]
    Grouped,
    /// The path in front of every line.
    Lines,
}

/// One tool call: the content of an `exec` message.
#[derive(Clone, Debug, PartialEq)]
pub struct ToolRequest {
    /// The name of the call. A host runs one id at most once.
    pub id: CallId,
    /// The name of the tool. [`ToolRequest::call`] checks it together with the arguments.
    pub tool: String,
    /// The arguments as the engine planned them.
    pub args: Args,
    /// The working folder, inside the workspace of the host.
    ///
    /// It must be absolute, but reading a request does not check that: a call with a relative folder is well formed
    /// and cannot run, so its answer is an error under its id and not a fault.
    pub cwd: PathBuf,
    /// The limits of this call.
    pub limits: Limits,
    /// The form of the answer of `grep`.
    pub search_form: SearchForm,
}

/// A message from the client to the host.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(try_from = "RequestFields", into = "RequestFields")]
pub enum Request {
    /// Run this call, or answer with the stored result when the id was seen before.
    Exec(ToolRequest),
    /// Stop a running call. The call still gets its result.
    Cancel {
        /// The call to stop.
        id: CallId,
    },
    /// Stop all calls and end the host.
    Close,
}

impl Request {
    /// Reads one line, with or without its line feed.
    ///
    /// # Errors
    ///
    /// Any error is a fault of the protocol, see [`Response::fault`].
    pub fn from_line(line: &[u8]) -> serde_json::Result<Self> {
        serde_json::from_slice(line)
    }
}

/// The fields of all requests together. A flat struct has no need of the buffer of a tagged enum, in which the text
/// of the arguments would be lost, and it rejects a field that occurs twice. `null` is an error too, see
/// [`present`].
#[derive(Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
struct RequestFields {
    v: u32,
    op: Op,
    #[serde(default, deserialize_with = "present")]
    #[serde(skip_serializing_if = "Option::is_none")]
    id: Option<CallId>,
    #[serde(default, deserialize_with = "present")]
    #[serde(skip_serializing_if = "Option::is_none")]
    tool: Option<String>,
    #[serde(default, deserialize_with = "present")]
    #[serde(skip_serializing_if = "Option::is_none")]
    args: Option<Args>,
    #[serde(default, deserialize_with = "present")]
    #[serde(skip_serializing_if = "Option::is_none")]
    cwd: Option<PathBuf>,
    #[serde(default, deserialize_with = "present")]
    #[serde(skip_serializing_if = "Option::is_none")]
    limits: Option<Limits>,
    #[serde(rename = "searchForm", default, deserialize_with = "present")]
    #[serde(skip_serializing_if = "Option::is_none")]
    search_form: Option<SearchForm>,
}

/// Reads a field that is in the message. Without this an `Option` would read `null` as an absent field.
fn present<'de, D: Deserializer<'de>, T: Deserialize<'de>>(deserializer: D) -> Result<Option<T>, D::Error> {
    T::deserialize(deserializer).map(Some)
}

#[derive(Clone, Copy, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
enum Op {
    Exec,
    Cancel,
    Close,
}

/// The fields are readable but do not make a request.
#[derive(Debug, thiserror::Error)]
enum RequestError {
    #[error("version {0} is not supported, this host speaks version {VERSION}")]
    Version(u32),
    #[error("exec needs id, tool, args, cwd and limits")]
    Exec,
    #[error("cancel needs an id and nothing else")]
    Cancel,
    #[error("close takes no other field")]
    Close,
}

impl TryFrom<RequestFields> for Request {
    type Error = RequestError;

    fn try_from(fields: RequestFields) -> Result<Self, RequestError> {
        let RequestFields {
            v,
            op,
            id,
            tool,
            args,
            cwd,
            limits,
            search_form,
        } = fields;
        if v != VERSION {
            return Err(RequestError::Version(v));
        }
        match (op, id, tool, args, cwd, limits, search_form) {
            (Op::Exec, Some(id), Some(tool), Some(args), Some(cwd), Some(limits), search_form) => {
                Ok(Self::Exec(ToolRequest {
                    id,
                    tool,
                    args,
                    cwd,
                    limits,
                    search_form: search_form.unwrap_or_default(),
                }))
            }
            (Op::Cancel, Some(id), None, None, None, None, None) => Ok(Self::Cancel { id }),
            (Op::Close, None, None, None, None, None, None) => Ok(Self::Close),
            (Op::Exec, ..) => Err(RequestError::Exec),
            (Op::Cancel, ..) => Err(RequestError::Cancel),
            (Op::Close, ..) => Err(RequestError::Close),
        }
    }
}

impl From<Request> for RequestFields {
    fn from(request: Request) -> Self {
        let empty = Self {
            v: VERSION,
            op: Op::Close,
            id: None,
            tool: None,
            args: None,
            cwd: None,
            limits: None,
            search_form: None,
        };
        match request {
            Request::Exec(call) => Self {
                op: Op::Exec,
                id: Some(call.id),
                tool: Some(call.tool),
                args: Some(call.args),
                cwd: Some(call.cwd),
                limits: Some(call.limits),
                // The default is written as an absent field, the way the engine sends it.
                search_form: Some(call.search_form).filter(|form| *form != SearchForm::default()),
                ..empty
            },
            Request::Cancel { id } => Self {
                op: Op::Cancel,
                id: Some(id),
                ..empty
            },
            Request::Close => empty,
        }
    }
}

/// A message from the host to the client.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(tag = "t", rename_all = "lowercase")]
pub enum Response {
    /// The next piece of the output of a running command.
    Update {
        /// The running call.
        id: CallId,
        /// Raw bytes, at most [`MAX_UPDATE_BYTES`]; base64 on the wire.
        #[serde(with = "base64_text")]
        chunk: Vec<u8>,
    },
    /// The answer of a call, or a fault when there is no id.
    Result {
        /// The answered call. `None`, the empty id on the wire, means that the host could not read a request.
        #[serde(with = "optional_id")]
        id: Option<CallId>,
        /// The answer.
        #[serde(flatten)]
        output: ToolOutput,
    },
}

impl Response {
    /// Reports a request that the host could not read or accept.
    ///
    /// A fault answers no call, not even when the broken request named one: a call of that name may still run,
    /// and its client would take the fault for its result.
    ///
    /// A long reason is cut, because no `maxBytes` of a call limits it.
    pub fn fault(reason: impl fmt::Display) -> Self {
        let mut reason = reason.to_string();
        reason.truncate(reason.floor_char_boundary(MAX_REASON_BYTES));
        Self::Result {
            id: None,
            output: ToolOutput::error(format!("protocol fault: {reason}")),
        }
    }

    /// Appends the message and its line feed to `line`. The message itself contains no line feed.
    ///
    /// # Errors
    ///
    /// The types of this module always serialize, so an error means that memory for the line is missing.
    pub fn write_line(&self, line: &mut Vec<u8>) -> serde_json::Result<()> {
        serde_json::to_writer(&mut *line, self)?;
        line.push(b'\n');
        Ok(())
    }
}

/// How a call ended.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum Status {
    /// The tool did what it was asked.
    Ok,
    /// The tool failed, was stopped, or its command returned another exit code than 0.
    Error,
}

/// The answer of a tool.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct ToolOutput {
    /// How the call ended.
    pub status: Status,
    /// Exactly what the model sees.
    pub text: String,
    /// `text` leaves out a part of what the call asked for, because a limit was reached.
    pub truncated: bool,
    /// A file on the machine of the host with the complete output, or empty when there is none.
    pub full: String,
    /// The picture of `read`: at most one, and at most `limits.maxImageBytes` large. Every other answer has none,
    /// and then the field is absent on the wire.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub images: Vec<Image>,
    /// Facts for the program that made the call. The model does not see them.
    pub details: Details,
}

impl ToolOutput {
    /// A complete answer of a tool that did its work.
    pub fn ok(text: impl Into<String>) -> Self {
        Self::complete(Status::Ok, text.into())
    }

    /// A complete answer of a tool that failed.
    pub fn error(text: impl Into<String>) -> Self {
        Self::complete(Status::Error, text.into())
    }

    fn complete(status: Status, text: String) -> Self {
        Self {
            status,
            text,
            truncated: false,
            full: String::new(),
            images: Vec::new(),
            details: Details::default(),
        }
    }
}

/// A picture for the model.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Image {
    /// The media type, for example `image/png`.
    pub media_type: String,
    /// The bytes of the picture; base64 on the wire.
    #[serde(with = "base64_text")]
    pub data: Vec<u8>,
}

/// Facts about a result. A fact that a tool does not have is absent; it is never sent as zero.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", default)]
pub struct Details {
    /// The hash of the whole file: as `read` found it, or as `edit` or `write` left it. It covers every byte of
    /// the file, whatever part the call showed.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub content_hash: Option<ContentHash>,
    /// The size of that file, or of the complete output of the other tools, before anything was cut.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub bytes: Option<u64>,
    /// The exit code of the command of `bash`; 128 plus the signal number when a signal ended it.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub exit_code: Option<i32>,
    /// What `edit` changed, with 4 lines of context, at most [`MAX_DIFF_BYTES`].
    #[serde(skip_serializing_if = "Option::is_none")]
    pub diff: Option<String>,
    /// `diff` was cut at a line end. Absent on the wire when it was not.
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub diff_truncated: bool,
    /// The first line `edit` changed, counted from 1 in the new file.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub first_changed_line: Option<u64>,
}

/// A SHA-256 hash; 64 lower-case hexadecimal digits on the wire.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(try_from = "String", into = "String")]
pub struct ContentHash(pub [u8; 32]);

impl fmt::Display for ContentHash {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        self.0.iter().try_for_each(|byte| write!(f, "{byte:02x}"))
    }
}

impl FromStr for ContentHash {
    type Err = InvalidContentHash;

    fn from_str(text: &str) -> Result<Self, InvalidContentHash> {
        if text.len() != 64 {
            return Err(InvalidContentHash);
        }
        let mut hash = [0; 32];
        let (pairs, _) = text.as_bytes().as_chunks::<2>();
        for (byte, &[high, low]) in hash.iter_mut().zip(pairs) {
            *byte = (hex_digit(high)? << 4) | hex_digit(low)?;
        }
        Ok(Self(hash))
    }
}

fn hex_digit(digit: u8) -> Result<u8, InvalidContentHash> {
    match digit {
        b'0'..=b'9' => Ok(digit - b'0'),
        b'a'..=b'f' => Ok(digit - b'a' + 10),
        _ => Err(InvalidContentHash),
    }
}

impl TryFrom<String> for ContentHash {
    type Error = InvalidContentHash;

    fn try_from(text: String) -> Result<Self, InvalidContentHash> {
        text.parse()
    }
}

impl From<ContentHash> for String {
    fn from(hash: ContentHash) -> Self {
        hash.to_string()
    }
}

/// The text is no [`ContentHash`].
#[derive(Clone, Copy, Debug, PartialEq, Eq, thiserror::Error)]
#[error("a content hash has 64 lower-case hexadecimal digits")]
pub struct InvalidContentHash;

/// Raw bytes as standard base64 with padding.
mod base64_text {
    use base64::Engine as _;
    use base64::engine::general_purpose::STANDARD;
    use serde::{Deserialize, Deserializer, Serializer, de};

    pub(super) fn serialize<S: Serializer>(bytes: &[u8], serializer: S) -> Result<S::Ok, S::Error> {
        serializer.serialize_str(&STANDARD.encode(bytes))
    }

    pub(super) fn deserialize<'de, D: Deserializer<'de>>(deserializer: D) -> Result<Vec<u8>, D::Error> {
        let text = String::deserialize(deserializer)?;
        STANDARD.decode(text).map_err(de::Error::custom)
    }
}

/// An id, or the empty string for none.
mod optional_id {
    use serde::{Deserialize, Deserializer, Serializer, de};

    use super::CallId;

    pub(super) fn serialize<S: Serializer>(id: &Option<CallId>, serializer: S) -> Result<S::Ok, S::Error> {
        serializer.serialize_str(id.as_ref().map_or("", CallId::as_str))
    }

    pub(super) fn deserialize<'de, D: Deserializer<'de>>(
        deserializer: D,
    ) -> Result<Option<CallId>, D::Error> {
        let text = String::deserialize(deserializer)?;
        if text.is_empty() {
            return Ok(None);
        }
        CallId::try_from(text).map(Some).map_err(de::Error::custom)
    }
}

#[cfg(test)]
pub(crate) mod tests {
    use proptest::collection::{btree_map, vec};
    use proptest::option;
    use proptest::prelude::*;
    use serde_json::json;

    use super::*;

    /// Arguments whose text is `value` without spaces.
    pub(crate) fn args(value: Value) -> Args {
        serde_json::from_value(value).unwrap()
    }

    /// A valid request without arguments.
    pub(crate) fn request(id: &str) -> ToolRequest {
        ToolRequest {
            id: CallId::try_from(id.to_owned()).unwrap(),
            tool: "ls".to_owned(),
            args: args(json!({})),
            cwd: "/workspace".into(),
            limits: Limits {
                max_bytes: SizeLimit::try_from(51_200).unwrap(),
                max_lines: NonZeroU32::new(2_000).unwrap(),
                timeout_ms: NonZeroU32::new(120_000).unwrap(),
                max_image_bytes: SizeLimit::try_from(3_750_000).unwrap(),
            },
            search_form: SearchForm::Grouped,
        }
    }

    fn text() -> impl Strategy<Value = String> {
        any::<Vec<char>>().prop_map(String::from_iter)
    }

    fn call_id() -> impl Strategy<Value = CallId> {
        "[!-~]{1,128}".prop_map(|id| CallId::try_from(id).unwrap())
    }

    /// JSON without fractions: whether a number keeps its last digit is the business of `serde_json`.
    fn json_value() -> impl Strategy<Value = Value> {
        let leaf = prop_oneof![
            Just(Value::Null),
            any::<bool>().prop_map(Value::from),
            any::<i64>().prop_map(Value::from),
            text().prop_map(Value::from),
        ];
        leaf.prop_recursive(3, 24, 4, |inner| {
            prop_oneof![
                vec(inner.clone(), 0..4).prop_map(Value::from),
                btree_map(text(), inner, 0..4).prop_map(|map| Value::Object(map.into_iter().collect())),
            ]
        })
    }

    fn any_request() -> impl Strategy<Value = Request> {
        let limit = || (1..=u32::MAX).prop_map(|value| NonZeroU32::new(value).unwrap());
        let max_bytes = (1..=MAX_SHOWN_BYTES).prop_map(|value| SizeLimit::try_from(value).unwrap());
        let max_image_bytes = (1..=MAX_IMAGE_BYTES).prop_map(|value| SizeLimit::try_from(value).unwrap());
        let limits = (max_bytes, limit(), limit(), max_image_bytes).prop_map(
            |(max_bytes, max_lines, timeout_ms, max_image_bytes)| Limits {
                max_bytes,
                max_lines,
                timeout_ms,
                max_image_bytes,
            },
        );
        let search_form = prop_oneof![Just(SearchForm::Grouped), Just(SearchForm::Lines)];
        let exec = (
            call_id(),
            text(),
            btree_map(text(), json_value(), 0..4),
            text(),
            limits,
            search_form,
        )
            .prop_map(|(id, tool, fields, cwd, limits, search_form)| {
                Request::Exec(ToolRequest {
                    id,
                    tool,
                    args: args(Value::Object(fields.into_iter().collect())),
                    cwd: cwd.into(),
                    limits,
                    search_form,
                })
            });
        prop_oneof![4 => exec, 1 => call_id().prop_map(|id| Request::Cancel { id }), 1 => Just(Request::Close)]
    }

    fn any_response() -> impl Strategy<Value = Response> {
        let update = (call_id(), any::<Vec<u8>>()).prop_map(|(id, chunk)| Response::Update { id, chunk });
        let details = (
            option::of(any::<[u8; 32]>()),
            option::of(any::<u64>()),
            option::of(any::<i32>()),
            option::of(text()),
            any::<bool>(),
            option::of(any::<u64>()),
        )
            .prop_map(
                |(hash, bytes, exit_code, diff, diff_truncated, first_changed_line)| Details {
                    content_hash: hash.map(ContentHash),
                    bytes,
                    exit_code,
                    diff,
                    diff_truncated,
                    first_changed_line,
                },
            );
        let image = (text(), any::<Vec<u8>>()).prop_map(|(media_type, data)| Image { media_type, data });
        let status = prop_oneof![Just(Status::Ok), Just(Status::Error)];
        let output = (status, text(), any::<bool>(), text(), vec(image, 0..3), details).prop_map(
            |(status, text, truncated, full, images, details)| ToolOutput {
                status,
                text,
                truncated,
                full,
                images,
                details,
            },
        );
        let result = (option::of(call_id()), output).prop_map(|(id, output)| Response::Result { id, output });
        prop_oneof![update, result]
    }

    proptest! {
        #[test]
        fn every_request_survives_the_wire(request in any_request()) {
            let line = serde_json::to_vec(&request).unwrap();
            prop_assert!(!line.contains(&b'\n'));
            prop_assert_eq!(Request::from_line(&line).unwrap(), request);
        }

        #[test]
        fn every_response_is_one_line_and_survives_the_wire(response in any_response()) {
            let mut line = Vec::new();
            response.write_line(&mut line).unwrap();
            prop_assert_eq!(line.iter().position(|&byte| byte == b'\n'), Some(line.len() - 1));
            prop_assert_eq!(serde_json::from_slice::<Response>(&line).unwrap(), response);
        }
    }

    fn reason(message: Value) -> String {
        Request::from_line(message.to_string().as_bytes())
            .unwrap_err()
            .to_string()
    }

    fn exec() -> Value {
        json!({"v": 1, "op": "exec", "id": "c1", "tool": "ls", "args": {}, "cwd": "/workspace",
               "limits": {"maxBytes": 51200, "maxLines": 2000, "timeoutMs": 120000, "maxImageBytes": 3_750_000}})
    }

    fn exec_with(field: &str, value: Value) -> Value {
        let mut message = exec();
        message[field] = value;
        message
    }

    fn exec_with_limit(name: &str, value: Value) -> Value {
        let mut message = exec();
        message["limits"][name] = value;
        message
    }

    fn read_call(message: &Value) -> ToolRequest {
        match Request::from_line(message.to_string().as_bytes()).unwrap() {
            Request::Exec(call) => call,
            other => panic!("not a call: {other:?}"),
        }
    }

    #[test]
    fn a_request_means_what_the_document_says() {
        let line = exec().to_string();
        assert_eq!(
            Request::from_line(line.as_bytes()).unwrap(),
            Request::Exec(request("c1"))
        );
    }

    #[test]
    fn a_request_that_is_not_fully_understood_is_refused() {
        let broken = |field: &str, value: Value| reason(exec_with(field, value));
        assert!(broken("v", json!(2)).starts_with("version 2 is not supported"));
        assert!(broken("op", json!("run")).starts_with("unknown variant `run`"));
        assert!(broken("shell", json!("sh")).starts_with("unknown field `shell`"));
        assert!(broken("args", json!([])).starts_with("invalid type"));
        assert!(broken("searchForm", json!("files")).starts_with("unknown variant `files`"));
        assert!(broken("searchForm", Value::Null).starts_with("expected value"));
        for field in ["id", "tool", "args", "cwd", "limits"] {
            assert!(
                broken(field, Value::Null).starts_with("invalid type: null"),
                "{field}"
            );
        }
        assert!(reason(json!({"op": "close"})).starts_with("missing field `v`"));
        assert!(reason(json!({"v": 1, "op": "close", "id": "c1"})).starts_with("close takes"));
        assert!(reason(json!({"v": 1, "op": "cancel"})).starts_with("cancel needs"));
        assert!(
            reason(json!({"v": 1, "op": "cancel", "id": "c1", "tool": "ls"})).starts_with("cancel needs")
        );
        assert!(
            reason(json!({"v": 1, "op": "cancel", "id": "c1", "tool": null})).starts_with("invalid type")
        );
        assert!(
            reason(json!({"v": 1, "op": "cancel", "id": "c1", "searchForm": "lines"}))
                .starts_with("cancel needs")
        );
        assert!(reason(json!({"v": 1, "op": "close", "id": null})).starts_with("invalid type"));
        let twice = br#"{"v":1,"op":"cancel","id":"c1","id":"c2"}"#;
        assert!(Request::from_line(twice).is_err());
    }

    #[test]
    fn a_call_sends_all_four_limits_and_each_one_is_in_its_range() {
        let unlimited = u64::from(u32::MAX);
        for (name, largest) in [
            ("maxBytes", 262_144),
            ("maxLines", unlimited),
            ("timeoutMs", unlimited),
            ("maxImageBytes", 4_500_000),
        ] {
            for value in [1, largest] {
                let limits = read_call(&exec_with_limit(name, json!(value))).limits;
                assert_eq!(serde_json::to_value(limits).unwrap()[name], json!(value));
            }
            for value in [json!(0), json!(largest + 1), json!(-1), json!(1.5), Value::Null] {
                let message = exec_with_limit(name, value).to_string();
                assert!(Request::from_line(message.as_bytes()).is_err(), "{message}");
            }
            let mut message = exec();
            message["limits"].as_object_mut().unwrap().remove(name);
            assert!(reason(message).starts_with(&format!("missing field `{name}`")));
        }
        let over = |name, value| reason(exec_with_limit(name, json!(value)));
        assert!(over("maxBytes", 262_145).starts_with("the size limit 262145 is not from 1 to 262144"));
        assert!(
            over("maxImageBytes", 4_500_001).starts_with("the size limit 4500001 is not from 1 to 4500000")
        );
        assert!(over("maxFiles", 1).starts_with("unknown field `maxFiles`"));
    }

    #[test]
    fn a_search_form_that_is_not_named_is_the_grouped_one() {
        assert_eq!(read_call(&exec()).search_form, SearchForm::Grouped);
        for (name, form) in [("grouped", SearchForm::Grouped), ("lines", SearchForm::Lines)] {
            assert_eq!(read_call(&exec_with("searchForm", json!(name))).search_form, form);
        }
        let written = serde_json::to_value(Request::Exec(request("c1"))).unwrap();
        assert_eq!(written, exec());
    }

    #[test]
    fn a_relative_folder_is_a_request_like_any_other() {
        assert_eq!(
            read_call(&exec_with("cwd", json!("src"))).cwd,
            PathBuf::from("src")
        );
    }

    #[test]
    fn the_text_of_the_arguments_is_kept_byte_for_byte() {
        // Spaces, the order of the names, the form of numbers and escapes, and a name that occurs twice.
        let text = r#"{ "b":1.0,"b" : 2.50e0,  "a":"\u0041\/é", "A":[ ] }"#;
        let line = exec()
            .to_string()
            .replace(r#""args":{}"#, &format!(r#""args":  {text} "#));
        let Request::Exec(call) = Request::from_line(line.as_bytes()).unwrap() else {
            panic!("not a call")
        };
        assert_eq!(call.args.text(), text);
        let fields = Value::Object(call.args.fields().clone());
        assert_eq!(fields, json!({"A": [], "a": "A/\u{e9}", "b": 2.5}));
        assert_ne!(call.args, args(fields));
        let written = serde_json::to_string(&Request::Exec(call)).unwrap();
        assert!(written.contains(&format!(r#""args":{text},"#)), "{written}");
    }

    #[test]
    fn an_id_is_short_visible_ascii() {
        let key = format!(
            "v1:{0}:{0}:{1}:{1}:{2}",
            "00000000-0000-0000-0000-000000000000",
            u32::MAX,
            u16::MAX
        );
        assert_eq!(key.len(), 104);
        for id in ["1", key.as_str(), "~".repeat(128).as_str()] {
            assert_eq!(CallId::try_from(id.to_owned()).unwrap().as_str(), id);
        }
        for id in ["", "a b", "a\n", "\u{e9}", "a".repeat(129).as_str()] {
            assert_eq!(CallId::try_from(id.to_owned()), Err(InvalidCallId), "{id:?}");
        }
    }

    #[test]
    fn a_hash_is_64_lower_case_digits() {
        let text = "0123456789abcdef".repeat(4);
        assert_eq!(text.parse::<ContentHash>().unwrap().to_string(), text);
        for text in [
            "",
            &"0".repeat(63),
            &"0".repeat(65),
            &"A".repeat(64),
            &"\u{e9}".repeat(32),
        ] {
            assert_eq!(text.parse::<ContentHash>(), Err(InvalidContentHash), "{text}");
        }
    }

    #[test]
    fn an_answer_with_unknown_fields_is_readable_and_absent_facts_stay_absent() {
        let line = json!({"id": "c1", "t": "result", "status": "ok", "text": "a", "truncated": false, "full": "",
                          "later": 1, "details": {"exitCode": 0, "later": [1]}});
        let Response::Result { id, output } = serde_json::from_value(line).unwrap() else {
            panic!("not a result")
        };
        assert_eq!(id.unwrap().as_str(), "c1");
        assert_eq!(
            output.details,
            Details {
                exit_code: Some(0),
                ..Details::default()
            }
        );
        assert_eq!(
            serde_json::to_value(output.details).unwrap(),
            json!({"exitCode": 0})
        );
        assert!(output.images.is_empty());
        assert_eq!(serde_json::to_value(Details::default()).unwrap(), json!({}));
    }

    #[test]
    fn a_picture_and_a_diff_have_the_names_of_the_document() {
        let output = ToolOutput {
            images: vec![Image {
                media_type: "image/png".to_owned(),
                data: vec![0, 255],
            }],
            details: Details {
                diff: Some("+1 a".to_owned()),
                diff_truncated: true,
                first_changed_line: Some(1),
                ..Details::default()
            },
            ..ToolOutput::ok("a")
        };
        assert_eq!(
            serde_json::to_value(output).unwrap(),
            json!({"status": "ok", "text": "a", "truncated": false, "full": "",
                   "images": [{"mediaType": "image/png", "data": "AP8="}],
                   "details": {"diff": "+1 a", "diffTruncated": true, "firstChangedLine": 1}})
        );
    }

    #[test]
    fn the_largest_answers_fit_in_one_line() {
        // JSON writes this character as six bytes. The other fields and the notes of a tool get 64 KiB.
        let worst = |bytes: usize| "\u{1}".repeat(bytes);
        let shown = worst(MAX_SHOWN_BYTES as usize) + &"n".repeat(60 * 1024);
        let picture = ToolOutput {
            images: vec![Image {
                media_type: "image/webp".to_owned(),
                data: vec![0; MAX_IMAGE_BYTES as usize],
            }],
            ..ToolOutput::ok(shown.clone())
        };
        let diff = ToolOutput {
            details: Details {
                diff: Some(worst(MAX_DIFF_BYTES)),
                diff_truncated: true,
                ..Details::default()
            },
            ..ToolOutput::ok(shown)
        };
        for output in [picture, diff] {
            let id = Some(request(&"~".repeat(CallId::MAX_BYTES)).id);
            let mut line = Vec::new();
            Response::Result { id, output }.write_line(&mut line).unwrap();
            assert!(line.len() <= MAX_ANSWER_BYTES, "{} bytes", line.len());
        }
    }

    #[test]
    fn a_fault_is_short_even_when_json_writes_every_byte_as_six() {
        let fault = Response::fault("\u{1}".repeat(MAX_REQUEST_BYTES / 6));
        let mut line = Vec::new();
        fault.write_line(&mut line).unwrap();
        assert!(line.len() <= 4 * 1024, "{} bytes", line.len());
        let Response::Result { output, .. } = fault else {
            panic!("not a result")
        };
        assert!(output.text.len() <= 1024, "{} bytes", output.text.len());
    }

    #[test]
    fn a_fault_has_the_empty_id() {
        assert_eq!(
            serde_json::to_value(Response::fault("no")).unwrap(),
            json!({"id": "", "t": "result", "status": "error", "text": "protocol fault: no",
                   "truncated": false, "full": "", "details": {}})
        );
    }
}
