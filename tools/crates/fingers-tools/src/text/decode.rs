//! Bytes that arrive in pieces, as text.

/// Reads UTF-8 from pieces that may end inside a character.
///
/// Bytes that are not UTF-8 become U+FFFD, one for each longest part that starts like a character. A byte order
/// mark at the very start is dropped. How the bytes are cut into pieces changes nothing about the text.
#[derive(Clone, Debug, Default)]
pub(super) struct Decoder {
    /// The start of a character whose other bytes have not arrived: at most 3 bytes.
    unfinished: Vec<u8>,
    /// Some text was written, so a byte order mark is an ordinary character now.
    started: bool,
}

impl Decoder {
    /// A decoder that keeps a byte order mark at the start, because it belongs to the text that is shown.
    pub(super) fn with_mark() -> Self {
        Self {
            unfinished: Vec::new(),
            started: true,
        }
    }

    /// Appends the text of the next piece to `out`.
    pub(super) fn decode(&mut self, mut piece: &[u8], out: &mut String) {
        while let (false, Some((&byte, rest))) = (self.unfinished.is_empty(), piece.split_first()) {
            self.unfinished.push(byte);
            let character = std::mem::take(&mut self.unfinished);
            match std::str::from_utf8(&character) {
                Ok(text) => self.write(text, out),
                Err(error) if error.error_len().is_none() => self.unfinished = character,
                Err(_) => {
                    // The bytes before this one can never become a character. This one may start the next.
                    self.write("\u{fffd}", out);
                    break;
                }
            }
            piece = rest;
        }
        let end = piece.len();
        let mut read = 0;
        for chunk in piece.utf8_chunks() {
            self.write(chunk.valid(), out);
            let invalid = chunk.invalid();
            read += chunk.valid().len() + invalid.len();
            if invalid.is_empty() {
                continue;
            }
            let may_go_on = std::str::from_utf8(invalid).is_err_and(|error| error.error_len().is_none());
            if read == end && may_go_on {
                self.unfinished = invalid.to_vec();
            } else {
                self.write("\u{fffd}", out);
            }
        }
    }

    /// Ends the text: a character that is still unfinished becomes one U+FFFD.
    pub(super) fn finish(&mut self, out: &mut String) {
        if !self.unfinished.is_empty() {
            self.unfinished.clear();
            self.write("\u{fffd}", out);
        }
    }

    fn write(&mut self, text: &str, out: &mut String) {
        if self.started || text.is_empty() {
            out.push_str(text);
            return;
        }
        self.started = true;
        out.push_str(text.strip_prefix('\u{feff}').unwrap_or(text));
    }
}

/// Joins the first and the last bytes of a long output with a mark that says how many bytes between them are
/// missing. A character that the cut split is left out.
pub fn join_ends(head: &[u8], tail: &[u8], omitted_bytes: u64) -> String {
    let mut joined = String::new();
    // Without `finish` the split character at the end stays out.
    Decoder::default().decode(head, &mut joined);
    joined.push_str(&format!("\n\n[... {omitted_bytes} bytes omitted ...]\n\n"));
    let is_inside_character = |byte: &u8| byte & 0xc0 == 0x80;
    let start = tail
        .iter()
        .position(|byte| !is_inside_character(byte))
        .unwrap_or(tail.len());
    let mut decoder = Decoder::default();
    decoder.decode(&tail[start..], &mut joined);
    decoder.finish(&mut joined);
    joined
}

#[cfg(test)]
mod tests {
    use proptest::collection::vec;
    use proptest::prelude::*;

    use super::*;

    proptest! {
        #[test]
        fn pieces_give_the_text_of_the_whole(
            pieces in vec(
                vec(prop_oneof![any::<u8>(), Just(0xe2), Just(0x82), Just(0xf0), Just(0x9f), Just(b'a')], 0..6),
                0..8,
            ),
        ) {
            let mut decoder = Decoder::default();
            let mut text = String::new();
            for piece in &pieces {
                decoder.decode(piece, &mut text);
            }
            decoder.finish(&mut text);
            let whole = pieces.concat();
            let whole = String::from_utf8_lossy(&whole);
            prop_assert_eq!(text, whole.strip_prefix('\u{feff}').unwrap_or(&whole));
        }
    }
}
