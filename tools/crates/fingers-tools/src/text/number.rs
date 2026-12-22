//! Numbers as the texts write them.

use std::fmt;

use super::template::{fill, frozen};

const KIB: u64 = 1024;
const MIB: u64 = 1024 * 1024;

/// A size for people: `1023B`, `50.0KB`, `1.5MB`. A half is rounded up.
pub fn format_size(bytes: usize) -> String {
    let bytes = bytes as u64;
    if bytes < KIB {
        fill(frozen!("common/size_bytes.txt"), &[("bytes", &bytes)])
    } else if bytes < MIB {
        fill(
            frozen!("common/size_kb.txt"),
            &[("kib_1dp", &one_decimal(bytes, KIB))],
        )
    } else {
        fill(
            frozen!("common/size_mb.txt"),
            &[("mib_1dp", &one_decimal(bytes, MIB))],
        )
    }
}

/// `bytes / unit` with one digit after the point. Whole numbers, because `{:.1}` would round 1.25 down to 1.2.
fn one_decimal(bytes: u64, unit: u64) -> String {
    let whole = bytes / unit;
    let tenths = (bytes % unit * 20 + unit) / (2 * unit);
    format!("{}.{}", whole + tenths / 10, tenths % 10)
}

/// A number of the arguments of a call, written the way JavaScript writes it, which the recorded texts follow.
///
/// It differs from the `Display` of `f64` only for very large and very small numbers and for minus zero.
#[derive(Clone, Copy, Debug)]
pub(crate) struct ScriptNumber(pub(crate) f64);

impl fmt::Display for ScriptNumber {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let size = self.0.abs();
        if size == 0.0 {
            f.write_str("0")
        } else if size >= 1e21 {
            f.write_str(&format!("{:e}", self.0).replace('e', "e+"))
        } else if size < 1e-6 {
            write!(f, "{:e}", self.0)
        } else {
            write!(f, "{}", self.0)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_half_is_rounded_up() {
        assert_eq!(format_size(1280), "1.3KB");
        assert_eq!(format_size(1792), "1.8KB");
        assert_eq!(format_size(2047), "2.0KB");
        assert_eq!(format_size(1_310_720), "1.3MB");
    }

    #[test]
    fn a_number_is_written_like_in_javascript() {
        let written = [
            (0.0, "0"),
            (-0.0, "0"),
            (-1.0, "-1"),
            (2.5, "2.5"),
            (2_147_483.647, "2147483.647"),
            (1e20, "100000000000000000000"),
            (1.5e30, "1.5e+30"),
            (1.5e-7, "1.5e-7"),
        ];
        for (number, text) in written {
            assert_eq!(ScriptNumber(number).to_string(), text);
        }
    }
}
