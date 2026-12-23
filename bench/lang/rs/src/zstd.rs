//! The zstd frames of journal entries, written exactly as `journal/internal/zstd` writes them: the same
//! search, the same blocks, the same bytes. Reading them is left out.

use std::sync::LazyLock;

const HASH_BITS: u32 = 14;
const MIN_MATCH: usize = 5;
const WORD_BYTES: usize = 4;
const SKIP_SHIFT: usize = 6;

const FRAME_MAGIC: u32 = 0xFD2F_B528;
const MAX_BLOCK: usize = 128 << 10;
const BLOCK_STORED: u32 = 0;
const BLOCK_COMPRESSED: u32 = 2;
const OFFSET_SHIFT: u32 = 3;
const MAX_SYMBOLS: usize = 53;
const MAX_STATES: usize = 64;

/// Writes frames. It keeps positions and lengths of the last input and none of its bytes.
pub struct Encoder {
    seen: Box<[u32]>,
    sequences: Vec<Sequence>,
}

/// A run of literals followed by a repetition of earlier bytes.
#[derive(Clone, Copy)]
struct Sequence {
    literals: u32,
    length: u32,
    offset: u32,
}

impl Encoder {
    /// Returns an encoder that is ready.
    pub fn new() -> Self {
        Self {
            seen: vec![0; 1 << HASH_BITS].into_boxed_slice(),
            sequences: Vec::new(),
        }
    }

    /// Appends `src` as one frame to `dst`.
    pub fn append_frame(&mut self, dst: &mut Vec<u8>, src: &[u8]) {
        const SINGLE_SEGMENT: u8 = 1 << 5;
        self.seen.fill(0);
        dst.extend_from_slice(&FRAME_MAGIC.to_le_bytes());
        match src.len() {
            n if n < 256 => dst.extend_from_slice(&[SINGLE_SEGMENT, n as u8]),
            n if n < 256 + (1 << 16) => {
                dst.push((1 << 6) | SINGLE_SEGMENT);
                dst.extend_from_slice(&((n - 256) as u16).to_le_bytes());
            }
            n => {
                dst.push((2 << 6) | SINGLE_SEGMENT);
                dst.extend_from_slice(&(n as u32).to_le_bytes());
            }
        }
        let mut start = 0;
        loop {
            let end = (start + MAX_BLOCK).min(src.len());
            self.append_block(dst, src, start, end);
            if end == src.len() {
                return;
            }
            start = end;
        }
    }

    /// Appends one block: compressed when that is shorter, stored as it is otherwise.
    fn append_block(&mut self, dst: &mut Vec<u8>, src: &[u8], start: usize, end: usize) {
        let head = dst.len();
        dst.extend_from_slice(&[0; 3]);
        let mut kind = BLOCK_STORED;
        self.find(src, start, end);
        if !self.sequences.is_empty() {
            self.append_compressed(dst, src, start, end);
            kind = BLOCK_COMPRESSED;
        }
        if kind == BLOCK_STORED || dst.len() - head - 3 >= end - start {
            dst.truncate(head + 3);
            dst.extend_from_slice(&src[start..end]);
            kind = BLOCK_STORED;
        }
        let mut header = (kind << 1) | (((dst.len() - head - 3) as u32) << 3);
        if end == src.len() {
            header |= 1;
        }
        dst[head..head + 3].copy_from_slice(&header.to_le_bytes()[..3]);
    }

    /// Fills `self.sequences` with the repetitions of `src[start..end]`.
    fn find(&mut self, src: &[u8], start: usize, end: usize) {
        self.sequences.clear();
        let mut literals = start; // the first byte that no sequence covers yet
        let mut i = start;
        while i + WORD_BYTES <= end {
            let word = word_at(src, i);
            let slot = (word.wrapping_mul(2_654_435_761) >> (32 - HASH_BITS)) as usize;
            let seen = self.seen[slot] as usize;
            self.seen[slot] = (i + 1) as u32;
            if seen > 0 && word_at(src, seen - 1) == word {
                let j = seen - 1;
                let before = src[literals..i].iter().rev().zip(src[..j].iter().rev());
                let back = before.take_while(|(a, b)| a == b).count();
                let after = src[i + WORD_BYTES..end].iter().zip(&src[j + WORD_BYTES..]);
                let ahead = WORD_BYTES + after.take_while(|(a, b)| a == b).count();
                if back + ahead >= MIN_MATCH {
                    self.sequences.push(Sequence {
                        literals: (i - back - literals) as u32,
                        length: (back + ahead) as u32,
                        offset: (i - j) as u32,
                    });
                    i += ahead;
                    literals = i;
                    continue;
                }
            }
            i += 1 + ((i - literals) >> SKIP_SHIFT);
        }
    }

    /// Appends the content of a compressed block: the literals, then the sequences.
    fn append_compressed(&self, dst: &mut Vec<u8>, src: &[u8], start: usize, end: usize) {
        let literals = end - start - self.sequences.iter().map(|s| s.length as usize).sum::<usize>();
        if literals < 1 << 5 {
            dst.push((literals << 3) as u8);
        } else if literals < 1 << 12 {
            dst.extend_from_slice(&(((1 << 2) | (literals << 4)) as u16).to_le_bytes());
        } else {
            dst.extend_from_slice(&(((3 << 2) | (literals << 4)) as u32).to_le_bytes()[..3]);
        }
        let mut at = start;
        for s in &self.sequences {
            dst.extend_from_slice(&src[at..at + s.literals as usize]);
            at += (s.literals + s.length) as usize;
        }
        dst.extend_from_slice(&src[at..end]);

        let n = self.sequences.len();
        if n < 128 {
            dst.extend_from_slice(&[n as u8, 0]);
        } else {
            dst.extend_from_slice(&[((n >> 8) + 128) as u8, n as u8, 0]);
        }
        self.append_sequences(dst);
    }

    /// Appends the bit stream of the sequences, the last one first.
    fn append_sequences(&self, dst: &mut Vec<u8>) {
        let tables = &*TABLES;
        let mut w = BitWriter {
            out: dst,
            pending: 0,
            count: 0,
        };
        let mut sequences = self.sequences.iter().rev().map(|s| Coded::new(tables, *s));
        let Some(last) = sequences.next() else { return };
        let mut literals = tables.literals.encode[last.literal_symbol][0];
        let mut lengths = tables.lengths.encode[last.length_symbol][0];
        let mut offsets = tables.offsets.encode[last.offset_symbol][0];
        w.add_extra(tables, &last);
        for s in sequences {
            offsets = w.add_state(&tables.offsets, s.offset_symbol, offsets);
            lengths = w.add_state(&tables.lengths, s.length_symbol, lengths);
            literals = w.add_state(&tables.literals, s.literal_symbol, literals);
            w.add_extra(tables, &s);
        }
        w.add(lengths.into(), tables.lengths.log);
        w.add(offsets.into(), tables.offsets.log);
        w.add(literals.into(), tables.literals.log);
        w.finish();
    }
}

fn word_at(src: &[u8], at: usize) -> u32 {
    let mut word = [0; WORD_BYTES];
    word.copy_from_slice(&src[at..at + WORD_BYTES]);
    u32::from_le_bytes(word)
}

/// A sequence with the symbols of its three values.
struct Coded {
    sequence: Sequence,
    literal_symbol: usize,
    length_symbol: usize,
    offset_symbol: usize,
}

impl Coded {
    fn new(tables: &Predefined, mut s: Sequence) -> Self {
        s.offset += OFFSET_SHIFT;
        Self {
            sequence: s,
            literal_symbol: tables.literals.symbol(s.literals),
            length_symbol: tables.lengths.symbol(s.length),
            offset_symbol: tables.offsets.symbol(s.offset),
        }
    }
}

/// Appends values of up to 32 bits, lowest bit first.
struct BitWriter<'a> {
    out: &'a mut Vec<u8>,
    pending: u64,
    count: u8,
}

impl BitWriter<'_> {
    fn add(&mut self, value: u32, bits: u8) {
        self.pending |= u64::from(value) << self.count;
        self.count += bits;
        while self.count >= 8 {
            self.out.push(self.pending as u8);
            self.pending >>= 8;
            self.count -= 8;
        }
    }

    fn add_extra(&mut self, tables: &Predefined, s: &Coded) {
        let (l, m, o) = (s.literal_symbol, s.length_symbol, s.offset_symbol);
        self.add(
            s.sequence.literals - tables.literals.base[l],
            tables.literals.extra[l],
        );
        self.add(
            s.sequence.length - tables.lengths.base[m],
            tables.lengths.extra[m],
        );
        self.add(
            s.sequence.offset - tables.offsets.base[o],
            tables.offsets.extra[o],
        );
    }

    /// Returns the state of `symbol` that leads to the state `next`.
    fn add_state(&mut self, table: &Table, symbol: usize, next: u8) -> u8 {
        let from = table.encode[symbol][usize::from(next)];
        let state = table.decode[usize::from(from)];
        self.add(u32::from(next - state.base), state.bits);
        from
    }

    fn finish(mut self) {
        self.add(1, 1);
        if self.count > 0 {
            self.out.push(self.pending as u8);
        }
    }
}

#[derive(Clone, Copy, Default)]
struct State {
    symbol: u8,
    bits: u8,
    base: u8,
}

/// One predefined table of the format in both directions.
struct Table {
    log: u8,
    symbols: usize,
    base: [u32; MAX_SYMBOLS],
    extra: [u8; MAX_SYMBOLS],
    decode: [State; MAX_STATES],
    encode: [[u8; MAX_STATES]; MAX_SYMBOLS],
}

struct Predefined {
    literals: Table,
    offsets: Table,
    lengths: Table,
}

static TABLES: LazyLock<Predefined> = LazyLock::new(|| Predefined {
    literals: Table::new(
        6,
        0,
        &[
            4, 3, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 1, 1, 1, 2, 2, 2, 2, 2, 2, 2, 2, 2, 3, 2, 1, 1, 1, 1, 1,
            -1, -1, -1, -1,
        ],
        &[
            0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 3, 3, 4, 6, 7, 8, 9, 10, 11,
            12, 13, 14, 15, 16,
        ],
    ),
    offsets: Table::new(
        5,
        1,
        &[
            1, 1, 1, 1, 1, 1, 2, 2, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, -1, -1, -1, -1, -1,
        ],
        &[
            0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26,
            27, 28,
        ],
    ),
    lengths: Table::new(
        6,
        3,
        &[
            1, 4, 3, 2, 2, 2, 2, 2, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
            1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, -1, -1, -1, -1, -1, -1, -1,
        ],
        &[
            0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
            1, 1, 1, 1, 2, 2, 3, 3, 4, 4, 5, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16,
        ],
    ),
});

impl Table {
    /// Builds a table from the distribution of its symbols and the extra bits of each. `first` is the value
    /// of symbol 0.
    fn new(log: u8, first: u32, distribution: &[i8], extra: &[u8]) -> Self {
        let mut t = Self {
            log,
            symbols: distribution.len(),
            base: [0; MAX_SYMBOLS],
            extra: [0; MAX_SYMBOLS],
            decode: [State::default(); MAX_STATES],
            encode: [[0; MAX_STATES]; MAX_SYMBOLS],
        };
        let mut value = first;
        for (s, &bits) in extra.iter().enumerate() {
            t.base[s] = value;
            t.extra[s] = bits;
            value += 1 << bits;
        }

        let size = 1_usize << log;
        let mut high = size - 1;
        let mut next = [0_u32; MAX_SYMBOLS];
        for (s, &n) in distribution.iter().enumerate() {
            next[s] = n.max(1) as u32;
            if n < 0 {
                t.decode[high].symbol = s as u8;
                high -= 1;
            }
        }
        let (mut at, step) = (0, (size >> 1) + (size >> 3) + 3);
        for (s, &n) in distribution.iter().enumerate() {
            for _ in 0..n.max(0) {
                t.decode[at].symbol = s as u8;
                at = (at + step) & (size - 1);
                while at > high {
                    at = (at + step) & (size - 1);
                }
            }
        }
        for i in 0..size {
            let s = usize::from(t.decode[i].symbol);
            let n = next[s];
            next[s] += 1;
            let width = u32::from(log) - n.ilog2();
            let base = ((n as usize) << width) - size;
            t.decode[i].bits = width as u8;
            t.decode[i].base = base as u8;
            t.encode[s][base..base + (1 << width)].fill(i as u8);
        }
        t
    }

    /// Returns the symbol whose range holds `value`.
    fn symbol(&self, value: u32) -> usize {
        let (mut low, mut high) = (0, self.symbols - 1);
        while low < high {
            let middle = (low + high).div_ceil(2);
            if self.base[middle] <= value {
                low = middle;
            } else {
                high = middle - 1;
            }
        }
        low
    }
}
