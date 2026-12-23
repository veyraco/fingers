//! The reader of a recorded answer: the server-sent events of `dialect/sse` and the chunks of
//! `dialect/openaichat`.
//!
//! It takes the same steps as the Go code and leaves out only what the recorded answer never asks for: the
//! fields `event`, `id` and `retry`, the byte order mark, `reasoning_details`, and the classes and texts of
//! errors. A stream that is damaged or holds an error is refused, as in Go.

use memchr::memchr;

/// The largest event the splitter holds.
const MAX_EVENT: usize = 4 << 20;

/// One decoded step of the answer. Its texts are valid until the callback returns.
pub enum Event<'a> {
    /// The next piece of answer text.
    Text(&'a [u8]),
    /// The start of a tool call.
    CallStart {
        /// The number of the call within the answer.
        index: usize,
        /// The provider's id.
        id: &'a [u8],
        /// The name of the tool.
        tool: &'a [u8],
    },
    /// The next piece of the arguments of a call.
    CallArguments {
        /// The number of the call within the answer.
        index: usize,
        /// The piece.
        text: &'a [u8],
    },
    /// The end of a tool call.
    CallEnd {
        /// The number of the call within the answer.
        index: usize,
    },
    /// The token counts so far.
    Usage(Usage),
    /// The end of the answer.
    Stop(Stop),
    /// The next piece of reasoning, or what goes back with it.
    Reasoning {
        /// The piece.
        text: &'a [u8],
        /// What the provider wants back.
        opaque: &'a [u8],
    },
}

/// The token counts a provider reports.
#[derive(Clone, Copy, Default, PartialEq, Eq)]
pub struct Usage {
    /// New input tokens.
    pub input: u64,
    /// Input tokens read from the cache.
    pub cached_input: u64,
    /// Input tokens written to the cache.
    pub cache_write: u64,
    /// Output tokens.
    pub output: u64,
    /// The part of the output spent on reasoning.
    pub reasoning: u64,
}

/// Why an answer ended, with the numbers of `dialect.StopReason`.
#[derive(Clone, Copy, PartialEq, Eq)]
pub enum Stop {
    /// The model finished.
    End = 1,
    /// The model asked for tool calls.
    ToolCalls = 2,
    /// The answer reached the largest output.
    MaxOutput = 3,
    /// The provider or the model refused.
    Refused = 4,
    /// The request did not fit.
    Window = 5,
    /// Another reason.
    Other = 6,
}

/// The stream is damaged, or the provider put an error into it.
#[derive(Clone, Copy, Debug)]
pub struct Broken;

impl std::fmt::Display for Broken {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("the recorded answer is damaged or holds an error")
    }
}

impl std::error::Error for Broken {}

/// Reads one answer. The bytes may come in any split.
#[derive(Default)]
pub struct Reader {
    splitter: Splitter,
    answer: Answer,
}

impl Reader {
    /// Takes the next bytes and calls `emit` for every event they complete.
    pub fn feed(&mut self, chunk: &[u8], emit: &mut impl FnMut(Event<'_>)) -> Result<(), Broken> {
        let Self { splitter, answer } = self;
        if answer.failed {
            return Err(Broken);
        }
        splitter.feed(chunk, &mut |data: &[u8]| answer.event(data, emit))?;
        if answer.failed { Err(Broken) } else { Ok(()) }
    }

    /// Reports whether the answer ended as the format ends one.
    pub fn complete(&self) -> bool {
        self.answer.stopped && !self.answer.failed
    }
}

/// Cuts a stream into server-sent events.
#[derive(Default)]
struct Splitter {
    data: Vec<u8>,
    open: usize,
    some: bool,
    line: Vec<u8>,
    cr: bool,
    failed: bool,
}

impl Splitter {
    fn feed(&mut self, mut chunk: &[u8], emit: &mut impl FnMut(&[u8])) -> Result<(), Broken> {
        if self.failed {
            return Err(Broken);
        }
        if self.open > 0 {
            self.data.drain(..self.open);
            self.open = 0;
        }
        if self.cr && !chunk.is_empty() {
            self.cr = false;
            chunk = chunk.strip_prefix(b"\n").unwrap_or(chunk);
            self.end_line(&[], emit);
        }
        let mut ends = LineEnds::new(chunk);
        let mut start = 0;
        while start < chunk.len() {
            let end = ends.next(start);
            let part = &chunk[start..end];
            if self.data.len() - self.open + self.line.len() + part.len() > MAX_EVENT {
                self.failed = true;
                return Err(Broken);
            }
            if end == chunk.len() || chunk[end] == b'\r' && end == chunk.len() - 1 {
                self.line.extend_from_slice(part);
                self.cr = end < chunk.len();
                return Ok(());
            }
            let mut next = end + 1;
            if chunk[end] == b'\r' && chunk[next] == b'\n' {
                next += 1;
            }
            self.end_line(part, emit);
            start = next;
        }
        Ok(())
    }

    fn end_line(&mut self, part: &[u8], emit: &mut impl FnMut(&[u8])) {
        if self.line.is_empty() {
            self.read_line(part, emit);
            return;
        }
        let mut line = std::mem::take(&mut self.line);
        line.extend_from_slice(part);
        self.read_line(&line, emit);
        line.clear();
        self.line = line;
    }

    fn read_line(&mut self, line: &[u8], emit: &mut impl FnMut(&[u8])) {
        if line.is_empty() {
            let start = std::mem::replace(&mut self.open, self.data.len());
            if std::mem::take(&mut self.some) {
                emit(&self.data[start..]);
            }
            return;
        }
        let (field, value) = match memchr(b':', line) {
            Some(colon) => (&line[..colon], &line[colon + 1..]),
            None => (line, &line[line.len()..]),
        };
        if field == b"data" {
            if self.some {
                self.data.push(b'\n');
            }
            self.some = true;
            self.data
                .extend_from_slice(value.strip_prefix(b" ").unwrap_or(value));
        }
    }
}

/// Finds the ends of the lines in one piece, with the steps of `lineEnds` in `dialect/sse`: LF and CR apart, and
/// each place is kept until the reading has passed it. `memchr2` would find both in one pass, which Go's package
/// `bytes` cannot do with vector instructions, so it must not count for Rust here.
struct LineEnds<'a> {
    piece: &'a [u8],
    lf: usize,
    cr: usize,
}

impl<'a> LineEnds<'a> {
    fn new(piece: &'a [u8]) -> Self {
        Self {
            piece,
            lf: index_from(piece, 0, b'\n'),
            cr: index_from(piece, 0, b'\r'),
        }
    }

    /// The place of the first LF or CR at `start` or behind it, or the length of the piece.
    fn next(&mut self, start: usize) -> usize {
        if self.lf < start {
            self.lf = index_from(self.piece, start, b'\n');
        }
        if self.cr < start {
            self.cr = index_from(self.piece, start, b'\r');
        }
        self.lf.min(self.cr)
    }
}

fn index_from(piece: &[u8], start: usize, c: u8) -> usize {
    memchr(c, &piece[start..]).map_or(piece.len(), |i| start + i)
}

/// The names of the fields that can carry reasoning, in the order in which they are read. The first one is
/// also the one that the record of the model names.
const REASONING_FIELDS: [&[u8]; 3] = [b"reasoning_content", b"reasoning", b"reasoning_text"];

/// What the chunks have said so far.
#[derive(Default)]
struct Answer {
    thought: bool,
    calls: Vec<Call>,
    usage: Usage,
    refused: bool,
    text: Vec<u8>, // the last string with escapes
    stopped: bool,
    done: bool,
    failed: bool,
}

/// One tool call of the answer.
#[derive(Default)]
struct Call {
    number: Option<u64>,
    id: Vec<u8>,
    name: Vec<u8>,
    started: bool,
    waiting: Vec<u8>,
    shape: Shape,
}

impl Answer {
    fn event(&mut self, data: &[u8], emit: &mut impl FnMut(Event<'_>)) {
        if self.failed || self.done {
            return;
        }
        let data = data.trim_ascii();
        if data.is_empty() {
            return;
        }
        if data == b"[DONE]" {
            self.done = true;
            return;
        }
        let mut c = Cursor::new(data);
        if !c.open(b'{') {
            self.failed = true;
            return;
        }
        let (mut choices, mut usage): (&[u8], &[u8]) = (&[], &[]);
        let mut failure = false;
        while let Some(name) = c.key() {
            let value = c.skip();
            match name {
                b"choices" => choices = value,
                b"usage" => usage = value,
                b"error" => failure |= value != b"null",
                b"object" => failure |= value == b"\"error\"",
                _ => {}
            }
        }
        if c.bad || c.peek() != 0 || failure {
            self.failed = true;
            return;
        }
        self.chunk(choices, usage, emit);
    }

    fn chunk<'a>(&mut self, choices: &'a [u8], mut usage: &'a [u8], emit: &mut impl FnMut(Event<'_>)) {
        let (mut delta, mut reason): (&[u8], &[u8]) = (&[], &[]);
        let mut c = Cursor::new(choices);
        if !choices.is_empty() && c.open(b'[') && c.next(b']') && c.open(b'{') {
            while let Some(name) = c.key() {
                match name {
                    b"delta" => delta = c.skip(),
                    b"finish_reason" => reason = c.text().unwrap_or_default(),
                    b"usage" => {
                        let value = c.skip();
                        if usage.first() != Some(&b'{') {
                            usage = value;
                        }
                    }
                    _ => {
                        c.skip();
                    }
                }
            }
        }
        if c.bad {
            self.failed = true;
            return;
        }
        if !self.stopped {
            self.delta(delta, emit);
        }
        self.count(usage, emit);
        if !self.stopped && !reason.is_empty() {
            self.stop(reason, emit);
        }
    }

    fn delta(&mut self, raw: &[u8], emit: &mut impl FnMut(Event<'_>)) {
        let mut thought: &[u8] = &[];
        let mut rank = REASONING_FIELDS.len();
        let (mut content, mut refusal, mut calls): (&[u8], &[u8], &[u8]) = (&[], &[], &[]);
        let mut c = Cursor::new(raw);
        if !c.open(b'{') {
            return;
        }
        while let Some(name) = c.key() {
            match name {
                b"content" => content = c.text().unwrap_or_default(),
                b"refusal" => refusal = c.text().unwrap_or_default(),
                b"tool_calls" => calls = c.skip(),
                _ => match REASONING_FIELDS.iter().position(|field| *field == name) {
                    Some(own) => {
                        let text = c.text().unwrap_or_default();
                        if !text.is_empty() && own < rank {
                            (thought, rank) = (text, own);
                        }
                    }
                    None => {
                        c.skip();
                    }
                },
            }
        }
        if !thought.is_empty() {
            self.thought = true;
            emit(Event::Reasoning {
                text: unescape(&mut self.text, thought),
                opaque: &[],
            });
        }
        if !content.is_empty() {
            emit(Event::Text(unescape(&mut self.text, content)));
        }
        if !refusal.is_empty() {
            self.refused = true;
            emit(Event::Text(unescape(&mut self.text, refusal)));
        }
        if !calls.is_empty() {
            let mut c = Cursor::new(calls);
            if c.open(b'[') {
                while c.next(b']') {
                    self.call(c.skip(), emit);
                }
            }
        }
    }

    fn call(&mut self, raw: &[u8], emit: &mut impl FnMut(Event<'_>)) {
        let mut number = None;
        let (mut id, mut name, mut arguments): (&[u8], &[u8], &[u8]) = (&[], &[], &[]);
        let mut written = false; // the arguments are an object and not a string
        let mut c = Cursor::new(raw);
        if !c.open(b'{') {
            return;
        }
        while let Some(key) = c.key() {
            match key {
                b"index" => number = c.number().filter(|n| *n < (1 << 31)),
                b"id" => id = c.text().unwrap_or_default(),
                b"function" => {
                    if !c.open(b'{') {
                        continue;
                    }
                    while let Some(key) = c.key() {
                        match key {
                            b"name" => name = c.text().unwrap_or_default(),
                            b"arguments" => {
                                written = c.peek() == b'{';
                                arguments = if written {
                                    c.skip()
                                } else {
                                    c.text().unwrap_or_default()
                                };
                            }
                            _ => {
                                c.skip();
                            }
                        }
                    }
                }
                _ => {
                    c.skip();
                }
            }
        }

        let index = self.find(number, id, name).unwrap_or_else(|| {
            self.calls.push(Call {
                number,
                ..Call::default()
            });
            self.calls.len() - 1
        });
        let call = &mut self.calls[index];
        call.number = call.number.or(number);
        if call.id.is_empty() {
            append_unescaped(&mut call.id, id);
        }
        if call.name.is_empty() {
            append_unescaped(&mut call.name, name);
        }
        let arguments = if written {
            arguments
        } else {
            unescape(&mut self.text, arguments)
        };
        call.shape.read(arguments);
        if !call.started && (call.id.is_empty() || call.name.is_empty()) {
            call.waiting.extend_from_slice(arguments);
            return;
        }
        call.start(index, emit);
        if !arguments.is_empty() {
            emit(Event::CallArguments {
                index,
                text: arguments,
            });
        }
    }

    /// Returns the call that an entry belongs to, or nothing for a new one.
    fn find(&mut self, number: Option<u64>, id: &[u8], name: &[u8]) -> Option<usize> {
        if number.is_some()
            && let Some(at) = self.calls.iter().position(|call| call.number == number)
        {
            return Some(at);
        }
        if !id.is_empty() {
            let id = unescape(&mut self.text, id);
            if let Some(at) = self.calls.iter().position(|call| call.id == id) {
                return Some(at);
            }
        }
        if number.is_none() && id.is_empty() && name.is_empty() {
            return self.calls.len().checked_sub(1);
        }
        None
    }

    fn count(&mut self, raw: &[u8], emit: &mut impl FnMut(Event<'_>)) {
        let (mut input, mut output, mut reasoning, mut written) = (0, 0, 0, 0);
        let mut cached = [None; 3];
        let mut c = Cursor::new(raw);
        if !c.open(b'{') {
            return;
        }
        while let Some(name) = c.key() {
            match name {
                b"prompt_tokens" => input = c.number().unwrap_or(0),
                b"completion_tokens" => output = c.number().unwrap_or(0),
                b"prompt_cache_hit_tokens" => cached[1] = c.number(),
                b"cached_tokens" => cached[2] = c.number(),
                b"reasoning_tokens" => {
                    let n = c.number().unwrap_or(0);
                    if reasoning == 0 {
                        reasoning = n;
                    }
                }
                b"prompt_tokens_details" => {
                    let mut details = Cursor::new(c.skip());
                    if details.open(b'{') {
                        while let Some(name) = details.key() {
                            match name {
                                b"cached_tokens" => cached[0] = details.number(),
                                b"cache_write_tokens" => written = details.number().unwrap_or(0),
                                _ => {
                                    details.skip();
                                }
                            }
                        }
                    }
                }
                b"completion_tokens_details" => {
                    let mut details = Cursor::new(c.skip());
                    if details.open(b'{') {
                        while let Some(name) = details.key() {
                            if name != b"reasoning_tokens" {
                                details.skip();
                            } else if let Some(n @ 1..) = details.number() {
                                reasoning = n;
                            }
                        }
                    }
                }
                _ => {
                    c.skip();
                }
            }
        }
        let cached_input = cached.into_iter().flatten().next().unwrap_or(0);
        let usage = Usage {
            input: input.saturating_sub(cached_input + written),
            cached_input,
            cache_write: written,
            output,
            reasoning,
        };
        if usage != self.usage {
            self.usage = usage;
            emit(Event::Usage(usage));
        }
    }

    fn stop(&mut self, raw: &[u8], emit: &mut impl FnMut(Event<'_>)) {
        let reason = match raw {
            b"stop" | b"end" if self.refused => Stop::Refused,
            b"stop" | b"end" => Stop::End,
            b"tool_calls" | b"function_call" => Stop::ToolCalls,
            b"length" => Stop::MaxOutput,
            b"content_filter" => Stop::Refused,
            b"model_context_window_exceeded" => Stop::Window,
            b"error" | b"network_error" => {
                self.failed = true;
                return;
            }
            _ => Stop::Other,
        };
        self.stopped = true;
        if self.thought {
            emit(Event::Reasoning {
                text: &[],
                opaque: REASONING_FIELDS[0],
            });
        }
        for (index, call) in self.calls.iter_mut().enumerate() {
            let ends = match reason {
                Stop::End | Stop::ToolCalls => true,
                Stop::MaxOutput => call.shape.whole(),
                _ => false,
            };
            if ends {
                call.start(index, emit);
                emit(Event::CallEnd { index });
            }
        }
        emit(Event::Stop(reason));
    }
}

impl Call {
    /// Emits the start of the call, once, and the arguments that waited for it.
    fn start(&mut self, index: usize, emit: &mut impl FnMut(Event<'_>)) {
        if self.started {
            return;
        }
        self.started = true;
        emit(Event::CallStart {
            index,
            id: &self.id,
            tool: &self.name,
        });
        if !self.waiting.is_empty() {
            emit(Event::CallArguments {
                index,
                text: &self.waiting,
            });
            self.waiting = Vec::new();
        }
    }
}

/// Follows the brackets of the arguments of a call, and says whether they are one whole object.
#[derive(Default)]
struct Shape {
    depth: i32,
    quoted: bool,
    escape: bool,
    ended: bool,
    broken: bool,
}

impl Shape {
    fn read(&mut self, text: &[u8]) {
        for &c in text {
            if self.escape {
                self.escape = false;
                continue;
            }
            if self.quoted {
                self.escape = c == b'\\';
                self.quoted = c != b'"';
                continue;
            }
            match c {
                b' ' | b'\t' | b'\n' | b'\r' => {}
                _ if self.ended || (self.depth == 0 && c != b'{') => {
                    self.broken = true;
                    return;
                }
                b'"' => self.quoted = true,
                b'{' | b'[' => self.depth += 1,
                b'}' | b']' => {
                    self.depth -= 1;
                    self.ended = self.depth == 0;
                }
                _ => {}
            }
        }
    }

    fn whole(&self) -> bool {
        self.ended && !self.broken
    }
}

/// Walks JSON text where it stands. It finds the ends of values and checks no more than that.
struct Cursor<'a> {
    b: &'a [u8],
    i: usize,
    bad: bool,
}

impl<'a> Cursor<'a> {
    fn new(b: &'a [u8]) -> Self {
        Self { b, i: 0, bad: false }
    }

    /// Returns the first byte of what comes next, 0 at the end.
    fn peek(&mut self) -> u8 {
        while let Some(&c) = self.b.get(self.i) {
            match c {
                b' ' | b'\t' | b'\n' | b'\r' => self.i += 1,
                _ => return c,
            }
        }
        0
    }

    /// Enters the next value when it begins with `bracket`, else skips the value.
    fn open(&mut self, bracket: u8) -> bool {
        if self.peek() != bracket {
            self.skip();
            return false;
        }
        self.i += 1;
        true
    }

    /// Moves to the next element of the array or object that ends with `bracket`.
    fn next(&mut self, bracket: u8) -> bool {
        if self.bad {
            return false;
        }
        if self.peek() == b',' {
            self.i += 1;
        }
        match self.peek() {
            0 => {
                self.bad = true;
                false
            }
            c if c == bracket => {
                self.i += 1;
                false
            }
            _ => true,
        }
    }

    /// Moves to the value of the next member of an object and returns the name of the member.
    fn key(&mut self) -> Option<&'a [u8]> {
        if !self.next(b'}') {
            return None;
        }
        let name = self.text();
        if name.is_none() || self.peek() != b':' {
            self.bad = true;
            return None;
        }
        self.i += 1;
        name
    }

    /// Reads a string and returns what stands between its quotes. Any other value is skipped.
    fn text(&mut self) -> Option<&'a [u8]> {
        if self.peek() != b'"' {
            self.skip();
            return None;
        }
        let start = self.i + 1;
        let Some(end) = string_end(self.b, start) else {
            self.bad = true;
            self.i = self.b.len();
            return None;
        };
        self.i = end + 1;
        Some(&self.b[start..end])
    }

    /// Reads a number that is not negative, without its fraction. Any other value is skipped.
    fn number(&mut self) -> Option<u64> {
        let raw = self.skip();
        if !raw.first()?.is_ascii_digit() {
            return None;
        }
        let mut n = 0_u64;
        for &d in raw {
            if !d.is_ascii_digit() || n > u64::MAX / 10 - 1 {
                let f: f64 = std::str::from_utf8(raw).ok()?.parse().ok()?;
                return (f < i64::MAX as f64).then_some(f as u64);
            }
            n = n * 10 + u64::from(d - b'0');
        }
        Some(n)
    }

    /// Moves behind the next value and returns it as it is written.
    fn skip(&mut self) -> &'a [u8] {
        self.peek();
        let start = self.i;
        let mut depth = 0_usize;
        while let Some(&c) = self.b.get(self.i) {
            match c {
                b'"' => match string_end(self.b, self.i + 1) {
                    Some(end) => self.i = end + 1,
                    None => {
                        self.i = self.b.len();
                        break;
                    }
                },
                b'{' | b'[' => {
                    depth += 1;
                    self.i += 1;
                }
                b'}' | b']' => {
                    if depth == 0 {
                        break;
                    }
                    depth -= 1;
                    self.i += 1;
                }
                b',' | b':' | b' ' | b'\t' | b'\n' | b'\r' => {
                    if depth == 0 {
                        break;
                    }
                    self.i += 1;
                    continue;
                }
                _ => {
                    while self.b.get(self.i).is_some_and(|c| !is_delimiter(*c)) {
                        self.i += 1;
                    }
                }
            }
            if depth == 0 {
                return &self.b[start..self.i];
            }
        }
        self.bad = true;
        &[]
    }
}

/// Reports whether a byte ends a number or a word.
fn is_delimiter(c: u8) -> bool {
    matches!(
        c,
        b'"' | b'{' | b'[' | b'}' | b']' | b',' | b':' | b' ' | b'\t' | b'\n' | b'\r'
    )
}

/// Returns the place of the quote that ends the string whose text begins at `from`.
fn string_end(b: &[u8], from: usize) -> Option<usize> {
    let mut i = from;
    loop {
        i += memchr(b'"', &b[i..])?;
        let escapes = b[from..i].iter().rev().take_while(|c| **c == b'\\').count();
        if escapes % 2 == 0 {
            return Some(i);
        }
        i += 1;
    }
}

/// Returns the text of the inside of a JSON string, in `scratch` when it has escapes.
fn unescape<'a>(scratch: &'a mut Vec<u8>, raw: &'a [u8]) -> &'a [u8] {
    if memchr(b'\\', raw).is_none() {
        return raw;
    }
    scratch.clear();
    append_unescaped(scratch, raw);
    scratch
}

/// Appends the text that the inside of a JSON string stands for. Half of a surrogate pair becomes three
/// bytes.
fn append_unescaped(dst: &mut Vec<u8>, mut raw: &[u8]) {
    loop {
        let Some(n) = memchr(b'\\', raw).filter(|n| n + 1 < raw.len()) else {
            dst.extend_from_slice(raw);
            return;
        };
        dst.extend_from_slice(&raw[..n]);
        let c = raw[n + 1];
        raw = &raw[n + 2..];
        match c {
            b'b' => dst.push(8),
            b'f' => dst.push(12),
            b'n' => dst.push(b'\n'),
            b'r' => dst.push(b'\r'),
            b't' => dst.push(b'\t'),
            b'u' => {
                let Some(unit) = hex4(raw) else {
                    push_character(dst, char::REPLACEMENT_CHARACTER);
                    continue;
                };
                raw = &raw[4..];
                if let Some(c) = char::from_u32(unit) {
                    push_character(dst, c);
                    continue;
                }
                let second = raw.strip_prefix(b"\\u").and_then(hex4);
                if let (0xD800..0xDC00, Some(low @ 0xDC00..0xE000)) = (unit, second) {
                    let pair = 0x10000 + ((unit - 0xD800) << 10) + (low - 0xDC00);
                    push_character(dst, char::from_u32(pair).unwrap_or(char::REPLACEMENT_CHARACTER));
                    raw = &raw[6..];
                    continue;
                }
                dst.extend_from_slice(&[
                    0xE0 | (unit >> 12) as u8,
                    0x80 | ((unit >> 6) as u8 & 0x3F),
                    0x80 | (unit as u8 & 0x3F),
                ]);
            }
            _ => dst.push(c),
        }
    }
}

fn push_character(dst: &mut Vec<u8>, c: char) {
    dst.extend_from_slice(c.encode_utf8(&mut [0; 4]).as_bytes());
}

/// Reads the four digits of an escape.
fn hex4(raw: &[u8]) -> Option<u32> {
    raw.get(..4)?
        .iter()
        .try_fold(0, |unit, c| Some((unit << 4) | char::from(*c).to_digit(16)?))
}
