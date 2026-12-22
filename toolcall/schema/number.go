package schema

import (
	"math"
	"math/big"
	"strconv"
	"strings"
)

// isSpace reports the white space that JavaScript's String.trim removes and Number() ignores.
func isSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

// numberOf turns a text into a number the way JavaScript's Number() does: blank is 0, "0x10" is 16. ok is false for a
// text that is no number and for one that is not finite.
func numberOf(s string) (f float64, ok bool) {
	s = strings.TrimFunc(s, isSpace)
	if s == "" {
		return 0, true
	}
	if len(s) > 2 && s[0] == '0' {
		if bits := map[byte]int{'x': 4, 'X': 4, 'o': 3, 'O': 3, 'b': 1, 'B': 1}[s[1]]; bits != 0 {
			base := 1 << bits
			for i := 2; i < len(s); i++ {
				if d := hexDigit(s[i]); d < 0 || int(d) >= base {
					return 0, false
				}
			}
			// The conversion takes time that grows with the square of the length. With more than 256 significant hexadecimal
			// digits, or as many bits in another base, the number is 2^1024 or more, which no double can hold.
			if significant := strings.TrimLeft(s[2:], "0"); bits*(len(significant)-1) >= 1024 {
				return 0, false
			}
			n, valid := new(big.Int).SetString(s[2:], base)
			if !valid {
				return 0, false
			}
			f, _ = new(big.Float).SetInt(n).Float64()
			return f, !math.IsInf(f, 0)
		}
	}
	unsigned := strings.TrimLeft(s, "+-")
	if len(s)-len(unsigned) > 1 || !isDecimal(unsigned) {
		return 0, false
	}
	f = parseFloat(s)
	return f, !math.IsInf(f, 0)
}

// isDecimal reports whether s is a decimal number of JavaScript without a sign: "1", "1.", ".5", "1e3".
func isDecimal(s string) bool {
	mantissa, exponent, hasExponent := strings.Cut(strings.Replace(s, "E", "e", 1), "e")
	if hasExponent {
		if exponent != "" && (exponent[0] == '+' || exponent[0] == '-') {
			exponent = exponent[1:]
		}
		if !allDigits(exponent) {
			return false
		}
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	return (whole != "" || fraction != "") && (whole == "" || allDigits(whole)) && (fraction == "" || allDigits(fraction))
}

func allDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

func isFinite(f float64) bool { return !math.IsInf(f, 0) && !math.IsNaN(f) }

func isInteger(f float64) bool { return f == math.Trunc(f) && isFinite(f) }

// isMultiple reports whether v is a multiple of d, exactly for decimals: 0.0075 divided by 0.0001 is
// 74.99999999999999 in floating point.
func isMultiple(v, d float64) bool {
	q := v / d
	if isInteger(q) {
		return true
	}
	if d == 0 || !isFinite(v) || !isFinite(d) {
		return math.Mod(v, d) == 0
	}
	vc, ve := decimal(v)
	dc, de := decimal(d)
	ten := big.NewInt(10)
	if ve >= de {
		vc.Mul(vc, ten.Exp(ten, big.NewInt(int64(ve-de)), nil))
	} else {
		dc.Mul(dc, ten.Exp(ten, big.NewInt(int64(de-ve)), nil))
	}
	return vc.Mod(vc, dc).Sign() == 0
}

// decimal returns the shortest decimal form of |f| as a whole number and a power of ten.
func decimal(f float64) (*big.Int, int) {
	s := strconv.FormatFloat(math.Abs(f), 'e', -1, 64)
	mantissa, exponent, _ := strings.Cut(s, "e")
	whole, fraction, _ := strings.Cut(mantissa, ".")
	n, _ := new(big.Int).SetString(whole+fraction, 10)
	e, _ := strconv.Atoi(exponent)
	return n, e - len(fraction)
}
