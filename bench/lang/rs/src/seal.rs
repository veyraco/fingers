//! The sealed body of a journal entry, format 1, as `journal/seal.go` writes it: compressed, then encrypted
//! with AES-256-GCM under a cipher that is made anew for every body.

use std::cell::RefCell;

use ring::aead::{AES_256_GCM, Aad, LessSafeKey, Nonce, UnboundKey};
use ring::error::Unspecified;
use ring::rand::{SecureRandom, SystemRandom};

use crate::zstd::Encoder;

const ENVELOPE_FORMAT: u8 = 1;
const ENVELOPE_HEADER: usize = 1 + 4 + 12;
const TAG_BYTES: usize = 16;
const BOUND_BYTES: usize = 16 + 16 + 4 + 4 + 1;
const MAX_POOLED_BYTES: usize = 256 << 10;

/// The place of an entry in the journals. It is bound into the seal.
pub struct Place {
    /// The organization.
    pub org: [u8; 16],
    /// The run.
    pub run: [u8; 16],
    /// The epoch of the shard.
    pub epoch: u32,
    /// The number of the entry within the run.
    pub number: u32,
    /// The kind of the entry.
    pub kind: u8,
}

/// Where a nonce comes from.
pub enum Nonces {
    /// The generator of the operating system.
    Random(SystemRandom),
    /// The byte 7 twelve times. Only the check uses it, which seals one body.
    Fixed,
}

/// Seals bodies under one key.
pub struct Sealer {
    /// The version of the key.
    pub version: u32,
    /// The data key.
    pub key: [u8; 32],
    /// The nonces.
    pub nonces: Nonces,
}

/// What one call needs and the next one can use again.
struct Scratch {
    encoder: Encoder,
    frame: Vec<u8>,
}

thread_local! {
    static SCRATCH: RefCell<Scratch> = RefCell::new(Scratch { encoder: Encoder::new(), frame: Vec::new() });
}

impl Sealer {
    /// Compresses `plain` and encrypts it for its place.
    pub fn seal(&self, place: &Place, plain: &[u8]) -> Result<Vec<u8>, Unspecified> {
        let key = LessSafeKey::new(UnboundKey::new(&AES_256_GCM, &self.key)?);
        let mut nonce = [7; 12];
        if let Nonces::Random(random) = &self.nonces {
            random.fill(&mut nonce)?;
        }
        SCRATCH.with_borrow_mut(|scratch| {
            scratch.encoder.append_frame(&mut scratch.frame, plain);
            let mut sealed = Vec::with_capacity(ENVELOPE_HEADER + scratch.frame.len() + TAG_BYTES);
            sealed.push(ENVELOPE_FORMAT);
            sealed.extend_from_slice(&self.version.to_be_bytes());
            sealed.extend_from_slice(&nonce);
            sealed.extend_from_slice(&scratch.frame);
            scratch.release();
            let tag = key.seal_in_place_separate_tag(
                Nonce::assume_unique_for_key(nonce),
                Aad::from(place.bound()),
                &mut sealed[ENVELOPE_HEADER..],
            )?;
            sealed.extend_from_slice(tag.as_ref());
            Ok(sealed)
        })
    }
}

impl Scratch {
    /// Clears the buffer, whose bytes belong to an organization.
    fn release(&mut self) {
        if self.frame.capacity() > MAX_POOLED_BYTES {
            self.frame = Vec::new();
        }
        self.frame.clear();
        self.frame.resize(self.frame.capacity(), 0);
        self.frame.clear();
    }
}

impl Place {
    /// Returns the additional data of the seal.
    fn bound(&self) -> [u8; BOUND_BYTES] {
        let mut bound = [0; BOUND_BYTES];
        bound[..16].copy_from_slice(&self.org);
        bound[16..32].copy_from_slice(&self.run);
        bound[32..36].copy_from_slice(&self.epoch.to_be_bytes());
        bound[36..40].copy_from_slice(&self.number.to_be_bytes());
        bound[40] = self.kind;
        bound
    }
}
