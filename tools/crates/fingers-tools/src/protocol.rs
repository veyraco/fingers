//! The messages of `toolhost.v1`. `tools/PROTOCOL.md` is the contract; this module is its Rust form.
//!
//! Requests are read strictly: an unknown field, a missing field or another version is an error, because a host
//! that ignores a part of an order would do something else than it was asked. Answers are read loosely: a reader
//! ignores fields it does not know, so that a newer host can say more.

use std::fmt;
use std::num::NonZeroU32;
use std::path::PathBuf;
use std::str::FromStr;

use serde::{Deserialize, Deserializer, Serialize};
use serde_json::{Map, Value};

/// The version every request carries in `v`.
pub const VERSION: u32 = 1;

/// The longest request line in bytes, without its line feed. A host refuses a longer one and does not store it.
pub const MAX_REQUEST_BYTES: usize = 4 * 1024 * 1024;

/// The largest number of raw bytes in one `update`.
pub const MAX_UPDATE_BYTES: usize = 32 * 1024;

/// The longest reason in a fault, in bytes. An error message can repeat text of the client, up to a whole line.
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

/// How much a call may return and how long it may take. No limit can be left out or be zero.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Limits {
    /// The largest size of the shown output in bytes. Notes the tool adds come on top.
    pub max_bytes: NonZeroU32,
    /// The largest number of shown lines, for `read` and `bash`. The other tools count results, not lines.
    pub max_lines: NonZeroU32,
    /// The time after which the host stops the call, in milliseconds.
    pub timeout_ms: NonZeroU32,
}

/// One tool call: the content of an `exec` message.
#[derive(Clone, Debug, PartialEq)]
pub struct ToolRequest {
    /// The name of the call. A host runs one id at most once.
    pub id: CallId,
    /// The name of the tool. [`ToolRequest::call`] checks it together with the arguments.
    pub tool: String,
    /// The arguments as the engine planned them.
    pub args: Map<String, Value>,
    /// The working folder, absolute, inside the workspace of the host.
    pub cwd: PathBuf,
    /// The limits of this call.
    pub limits: Limits,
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

/// The fields of all requests together. A flat struct reads a large argument once, without the buffer that a
/// tagged enum needs, and it rejects a field that occurs twice. `null` is an error too, see [`present`].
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
    args: Option<Map<String, Value>>,
    #[serde(default, deserialize_with = "present")]
    #[serde(skip_serializing_if = "Option::is_none")]
    cwd: Option<PathBuf>,
    #[serde(default, deserialize_with = "present")]
    #[serde(skip_serializing_if = "Option::is_none")]
    limits: Option<Limits>,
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
    #[error("cwd is not an absolute path")]
    Cwd,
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
        } = fields;
        if v != VERSION {
            return Err(RequestError::Version(v));
        }
        match (op, id, tool, args, cwd, limits) {
            (Op::Exec, Some(id), Some(tool), Some(args), Some(cwd), Some(limits)) => {
                if !cwd.is_absolute() {
                    return Err(RequestError::Cwd);
                }
                Ok(Self::Exec(ToolRequest {
                    id,
                    tool,
                    args,
                    cwd,
                    limits,
                }))
            }
            (Op::Cancel, Some(id), None, None, None, None) => Ok(Self::Cancel { id }),
            (Op::Close, None, None, None, None, None) => Ok(Self::Close),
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
        };
        match request {
            Request::Exec(call) => Self {
                op: Op::Exec,
                id: Some(call.id),
                tool: Some(call.tool),
                args: Some(call.args),
                cwd: Some(call.cwd),
                limits: Some(call.limits),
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
            details: Details::default(),
        }
    }
}

/// Facts about a result. A fact that a tool does not have is absent; it is never sent as zero.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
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

    /// A valid request without arguments.
    pub(crate) fn request(id: &str) -> ToolRequest {
        let limit = |value| NonZeroU32::new(value).unwrap();
        ToolRequest {
            id: CallId::try_from(id.to_owned()).unwrap(),
            tool: "ls".to_owned(),
            args: Map::new(),
            cwd: "/workspace".into(),
            limits: Limits {
                max_bytes: limit(51_200),
                max_lines: limit(2_000),
                timeout_ms: limit(120_000),
            },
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
        let limits = (limit(), limit(), limit()).prop_map(|(max_bytes, max_lines, timeout_ms)| Limits {
            max_bytes,
            max_lines,
            timeout_ms,
        });
        let exec = (
            call_id(),
            text(),
            btree_map(text(), json_value(), 0..4),
            text(),
            limits,
        )
            .prop_map(|(id, tool, args, folder, limits)| {
                let cwd = PathBuf::from(format!("/{folder}"));
                Request::Exec(ToolRequest {
                    id,
                    tool,
                    args: args.into_iter().collect(),
                    cwd,
                    limits,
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
        )
            .prop_map(|(hash, bytes, exit_code)| Details {
                content_hash: hash.map(ContentHash),
                bytes,
                exit_code,
            });
        let status = prop_oneof![Just(Status::Ok), Just(Status::Error)];
        let output = (status, text(), any::<bool>(), text(), details).prop_map(
            |(status, text, truncated, full, details)| ToolOutput {
                status,
                text,
                truncated,
                full,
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
               "limits": {"maxBytes": 51200, "maxLines": 2000, "timeoutMs": 120000}})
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
        let broken = |field: &str, value: Value| {
            let mut message = exec();
            message[field] = value;
            reason(message)
        };
        assert!(broken("v", json!(2)).starts_with("version 2 is not supported"));
        assert!(broken("op", json!("run")).starts_with("unknown variant `run`"));
        assert!(broken("shell", json!("sh")).starts_with("unknown field `shell`"));
        assert!(broken("args", json!([])).starts_with("invalid type"));
        assert!(broken("cwd", json!("src")).starts_with("cwd is not an absolute path"));
        for field in ["id", "tool", "args", "cwd", "limits"] {
            assert!(
                broken(field, Value::Null).starts_with("invalid type: null"),
                "{field}"
            );
        }
        let limits = [
            json!({"maxBytes": 0, "maxLines": 1, "timeoutMs": 1}),
            json!({"maxBytes": 1, "maxLines": 1}),
            json!({"maxBytes": 1, "maxLines": 1, "timeoutMs": 1, "maxFiles": 1}),
        ];
        for value in limits {
            assert!(
                Request::from_line(exec_with_limits(&value).as_bytes()).is_err(),
                "{value}"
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
        assert!(reason(json!({"v": 1, "op": "close", "id": null})).starts_with("invalid type"));
        let twice = br#"{"v":1,"op":"cancel","id":"c1","id":"c2"}"#;
        assert!(Request::from_line(twice).is_err());
    }

    fn exec_with_limits(limits: &Value) -> String {
        let mut message = exec();
        message["limits"] = limits.clone();
        message.to_string()
    }

    #[test]
    fn an_id_is_short_visible_ascii() {
        let key = format!(
            "v1:{0}:{0}:{1}:{1}:{2}",
            "00000000-0000-0000-0000-000000000000",
            u32::MAX,
            u16::MAX
        );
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
        assert_eq!(serde_json::to_value(Details::default()).unwrap(), json!({}));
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
