//! The turn kernel, as `kernel.go` has it: read the answer, put the request in line, copy it out, seal the
//! body.

use std::cell::RefCell;
use std::fs;
use std::hint::black_box;
use std::path::Path;

use ring::digest::{Context, SHA256, digest};
use ring::rand::SystemRandom;

use crate::Failure;
use crate::reader::{Event, Reader, Stop, Usage};
use crate::seal::{Nonces, Place, Sealer};

/// The files of an input folder, in the order in which its hash takes them.
const FILES: [&str; 7] = [
    "stream.sse",
    "prefix-tools",
    "prefix-messages",
    "piece-order",
    "piece-answer",
    "piece-results",
    "journal-body",
];

const SEND_BUFFER: usize = 32 << 10;
const KIND_ANSWER: u8 = 2;
const EPOCH: u32 = 3;
const KEY_VERSION: u32 = 1;
const ORGANIZATION: [u8; 16] = [1, 2, 3, 4, 5, 6, 7, 8, 0, 0, 0, 0, 0, 0, 0, 0];

/// The recorded input. The Go program writes it.
pub struct Input {
    /// The stream.
    stream: Vec<u8>,
    /// Where the events of the stream end.
    ends: Vec<usize>,
    tools: Vec<u8>,
    start: Vec<u8>,
    order: Vec<u8>,
    answer: Vec<u8>,
    results: Vec<u8>,
    /// The plain body of a journal entry.
    pub body: Vec<u8>,
    /// SHA-256 over the files.
    pub hash: String,
}

impl Input {
    /// Reads a folder.
    pub fn read(folder: &Path) -> Result<Self, Failure> {
        let mut hash = Context::new(&SHA256);
        let mut files = FILES.map(|_| Vec::new());
        for (name, into) in FILES.iter().zip(&mut files) {
            *into = fs::read(folder.join(name))?;
            hash.update(&(into.len() as u64).to_le_bytes());
            hash.update(into);
        }
        let [stream, tools, start, order, answer, results, body] = files;
        let ends: Vec<usize> = (2..=stream.len())
            .filter(|&end| stream[..end].ends_with(b"\n\n"))
            .collect();
        if ends.last() != Some(&stream.len()) {
            return Err("the stream ends inside an event".into());
        }
        let hash = hex(hash.finish().as_ref());
        Ok(Self {
            stream,
            ends,
            tools,
            start,
            order,
            answer,
            results,
            body,
            hash,
        })
    }

    /// Returns how many events the stream has.
    pub fn stream_events(&self) -> usize {
        self.ends.len()
    }

    /// Returns the stream, one chunk for each event.
    fn events(&self) -> impl Iterator<Item = &[u8]> {
        let mut start = 0;
        self.ends
            .iter()
            .map(move |&end| &self.stream[std::mem::replace(&mut start, end)..end])
    }
}

/// One named part of the content of a request.
pub struct Section<'a> {
    name: &'static str,
    data: Vec<&'a [u8]>,
}

/// What a turn keeps of the stream. Nothing reads it: the benchmark only has to make it.
#[allow(dead_code)]
#[derive(Default)]
pub struct Answer {
    reasoning: Vec<u8>,
    text: Vec<u8>,
    arguments: Vec<u8>,
    usage: Usage,
    stop: Option<Stop>,
}

/// Does the engine's own work of a turn. One kernel serves all runs of the process.
pub struct Kernel {
    input: Input,
    sealer: Sealer,
}

thread_local! {
    static BUFFER: RefCell<Vec<u8>> = RefCell::new(vec![0; SEND_BUFFER]);
}

impl Kernel {
    /// Returns a kernel for the input.
    pub fn new(input: Input, nonces: Nonces) -> Self {
        let key = std::array::from_fn(|i| i as u8);
        Self {
            input,
            sealer: Sealer {
                version: KEY_VERSION,
                key,
                nonces,
            },
        }
    }

    /// Returns a kernel with random nonces.
    pub fn random(input: Input) -> Self {
        Self::new(input, Nonces::Random(SystemRandom::new()))
    }

    /// Reads the recorded answer, event by event.
    pub fn read(&self) -> Result<Answer, Failure> {
        let mut answer = Answer::default();
        let mut reader = Reader::default();
        let mut emit = |event: Event<'_>| match event {
            Event::Reasoning { text, .. } => answer.reasoning.extend_from_slice(text),
            Event::Text(text) => answer.text.extend_from_slice(text),
            Event::CallArguments { text, .. } => answer.arguments.extend_from_slice(text),
            Event::Usage(usage) => answer.usage = usage,
            Event::Stop(stop) => answer.stop = Some(stop),
            Event::CallStart { .. } | Event::CallEnd { .. } => {}
        };
        for chunk in self.input.events() {
            reader.feed(chunk, &mut emit)?;
        }
        if !reader.complete() {
            return Err("the recorded answer is not complete".into());
        }
        Ok(answer)
    }

    /// Puts the prefix and the pieces in line, as `Assemble` does for a provider without cache marks. It
    /// copies nothing.
    pub fn assemble<'a>(&'a self, run: &'a Run) -> Vec<Section<'a>> {
        let start = self.input.start.as_slice();
        let mut data = Vec::with_capacity(2 + 2 * run.pieces.len());
        data.push(start);
        let mut some = start.len() > 1;
        for piece in &run.pieces {
            // The first byte can note that the block asked for a mark.
            let body = match piece.first() {
                Some(b' ' | b'\t') => &piece[1..],
                _ => &piece[..],
            };
            if body.is_empty() {
                continue;
            }
            if some {
                data.push(b",");
            }
            some = true;
            data.push(body);
        }
        data.push(b"]");
        vec![
            Section {
                name: "tools",
                data: vec![self.input.tools.as_slice()],
            },
            Section {
                name: "messages",
                data,
            },
        ]
    }

    /// Copies a request out through a buffer.
    pub fn send(&self, request: &[Section<'_>]) {
        BUFFER.with_borrow_mut(|buffer| {
            let mut filled = 0;
            for mut data in request.iter().flat_map(|section| section.data.iter().copied()) {
                while !data.is_empty() {
                    let n = data.len().min(SEND_BUFFER - filled);
                    buffer[filled..filled + n].copy_from_slice(&data[..n]);
                    data = &data[n..];
                    filled += n;
                    if filled == SEND_BUFFER {
                        black_box(&*buffer);
                        filled = 0;
                    }
                }
            }
            black_box(&*buffer);
        });
    }

    /// Seals the journal body for a position of a run.
    pub fn seal(&self, run: [u8; 16], number: u32) -> Result<Vec<u8>, Failure> {
        let place = Place {
            org: ORGANIZATION,
            run,
            epoch: EPOCH,
            number,
            kind: KIND_ANSWER,
        };
        self.sealer
            .seal(&place, &self.input.body)
            .map_err(|_| "the body cannot be sealed".into())
    }

    /// Returns a run whose transcript has reached `limit` bytes.
    pub fn new_run(&self, n: usize, limit: usize) -> Run {
        let mut id = [0; 16];
        id[8..].copy_from_slice(&(n as u64).to_be_bytes());
        let random = (n as u64).wrapping_mul(0x9E37_79B9_7F4A_7C15) | 1;
        let mut run = Run {
            id,
            number: 0,
            limit,
            size: 0,
            pieces: Vec::new(),
            random,
        };
        run.keep(&self.input.order);
        while run.size < limit {
            run.keep(&self.input.answer);
            run.keep(&self.input.results);
        }
        run
    }

    /// Does the work of one turn. The order is the engine's, and so is the change of the transcript.
    pub fn turn(&self, run: &mut Run) -> Result<(), Failure> {
        self.send(&self.assemble(run));
        let answer = self.read()?;
        run.number += 1;
        let sealed = self.seal(run.id, run.number)?;
        black_box((&answer, &sealed));

        run.keep(&self.input.answer);
        run.keep(&self.input.results);
        let mut old = 1; // behind the order
        loop {
            let pair = run.pieces[old].len() + run.pieces[old + 1].len();
            if run.size - pair < run.limit {
                break;
            }
            run.size -= pair;
            old += 2;
        }
        run.pieces.drain(1..old);
        Ok(())
    }
}

/// One run of a job: its transcript as finished pieces, in memory of its own.
pub struct Run {
    /// The id of the run.
    pub id: [u8; 16],
    number: u32,
    limit: usize,
    size: usize,
    pieces: Vec<Box<[u8]>>,
    random: u64,
}

impl Run {
    fn keep(&mut self, piece: &[u8]) {
        self.pieces.push(piece.into());
        self.size += piece.len();
    }

    /// Returns the next number of the sequence of waiting times (xorshift64).
    pub fn next_random(&mut self) -> u64 {
        self.random ^= self.random << 13;
        self.random ^= self.random >> 7;
        self.random ^= self.random << 17;
        self.random
    }
}

/// The history of the run in the check and in the case "operations".
pub const HISTORY_KB: usize = 200;

/// The size of the chunks in which the check feeds the stream a second time.
const CHECK_CUT: usize = 61;

/// Works on the input once and prints the facts that both programs must agree on. `check` in `kernel.go` says
/// what they are.
pub fn check(input: Input) -> Result<(), Failure> {
    let kernel = Kernel::new(input, Nonces::Fixed);
    let input = &kernel.input;

    let mut count = 0;
    let mut hash = Context::new(&SHA256);
    let mut emit = |event: Event<'_>| {
        count += 1;
        hash_event(&mut hash, &event);
    };
    let mut reader = Reader::default();
    for chunk in input.events() {
        reader.feed(chunk, &mut emit)?;
    }
    if !reader.complete() {
        return Err("the recorded answer is not complete".into());
    }
    reader = Reader::default();
    for chunk in input.stream.chunks(CHECK_CUT) {
        reader.feed(chunk, &mut emit)?;
    }
    let events_hash = hex(hash.finish().as_ref());

    let mut run = kernel.new_run(1, HISTORY_KB << 10);
    let mut request_bytes = 0;
    let mut request = Context::new(&SHA256);
    for section in kernel.assemble(&run) {
        request.update(section.name.as_bytes());
        request.update(b"\n");
        for data in section.data {
            request_bytes += data.len();
            request.update(data);
        }
        request.update(b"\n");
    }
    let sealed = kernel.seal(run.id, 7)?;
    for _ in 0..3 {
        kernel.turn(&mut run)?;
    }

    println!(
        "{{\"input_sha256\":\"{}\",\"stream_events\":{},\"events\":{count},\
         \"events_sha256\":\"{events_hash}\",\"request_bytes\":{request_bytes},\"request_sha256\":\"{}\",\
         \"sealed_bytes\":{},\"sealed_sha256\":\"{}\",\"transcript_bytes\":{},\"transcript_pieces\":{}}}",
        input.hash,
        input.stream_events(),
        hex(request.finish().as_ref()),
        sealed.len(),
        hex(digest(&SHA256, &sealed).as_ref()),
        run.size,
        run.pieces.len(),
    );
    Ok(())
}

/// Writes one event into the hash, in the form of `hashEvent` in `kernel.go`.
fn hash_event(hash: &mut Context, event: &Event<'_>) {
    const NONE: &[u8] = &[];
    let (mut number, mut texts, mut usage, mut stop) = (0, [NONE; 4], Usage::default(), 0);
    let kind = match *event {
        Event::Text(text) => {
            texts[0] = text;
            1
        }
        Event::CallStart { index, id, tool } => {
            number = index;
            (texts[2], texts[3]) = (id, tool);
            2
        }
        Event::CallArguments { index, text } => {
            number = index;
            texts[0] = text;
            3
        }
        Event::CallEnd { index } => {
            number = index;
            4
        }
        Event::Usage(counts) => {
            usage = counts;
            5
        }
        Event::Stop(reason) => {
            stop = reason as u8;
            6
        }
        Event::Reasoning { text, opaque } => {
            (texts[0], texts[1]) = (text, opaque);
            7
        }
    };
    hash.update(&[kind]);
    hash.update(&(number as u32).to_le_bytes());
    for text in texts {
        hash.update(&(text.len() as u32).to_le_bytes());
        hash.update(text);
    }
    // The fifth count, cache tokens with the long lifetime, is not in this format.
    for n in [
        usage.input,
        usage.cached_input,
        usage.cache_write,
        usage.output,
        0,
        usage.reasoning,
    ] {
        hash.update(&n.to_le_bytes());
    }
    hash.update(&[stop]);
}

/// Returns bytes as hexadecimal digits.
fn hex(bytes: &[u8]) -> String {
    bytes.iter().map(|b| format!("{b:02x}")).collect()
}
