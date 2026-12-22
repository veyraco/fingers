package schema

import (
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The parts of the grammars of RFC 3986 and RFC 3987. An IRI is a URI that may hold every character above ASCII.
const (
	percent    = `%[0-9a-f]{2}`
	subDelims  = `!$&'()*+,;=`
	unreserved = `a-z0-9\-._~`
	beyond     = `\x{80}-\x{10FFFF}`
	ipv4Part   = `(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])`
	ipv4       = ipv4Part + `(?:\.` + ipv4Part + `){3}`
	dnsLabel   = `[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?`
	mailWord   = `[a-z0-9!#$%&'*+/=?^_\x60{|}~-]+`
	timeSpan   = `(?:[0-9]+H(?:[0-9]+M(?:[0-9]+S)?)?|[0-9]+M(?:[0-9]+S)?|[0-9]+S)`
	pointerRef = `(?:/(?:[^~/]|~0|~1)*)*`
	variable   = `(?:[a-z0-9_]|` + percent + `)+(?:\.(?:[a-z0-9_]|` + percent + `)+)*(?::[1-9][0-9]{0,3}|\*)?`
)

var (
	dateRegexp     = regexp.MustCompile(`^([0-9]{4})-([0-9]{2})-([0-9]{2})$`)
	timeRegexp     = regexp.MustCompile(`^([0-9]{2}):([0-9]{2}):([0-9]{2})(?:\.[0-9]+)?(?:[Zz]|([+-])([0-9]{2}):([0-9]{2}))$`)
	durationRegexp = regexp.MustCompile(
		`^P(?:(?:[0-9]+Y(?:[0-9]+M(?:[0-9]+D)?)?|[0-9]+M(?:[0-9]+D)?|[0-9]+D)(?:T` + timeSpan + `)?|T` + timeSpan + `|[0-9]+W)$`)
	emailRegexp = regexp.MustCompile(
		`(?i)^(?:` + mailWord + `(?:\.` + mailWord + `)*|"(?:[^"\\]|\\[\x20-\x7e])*")@(?:` + dnsLabel + `(?:\.` + dnsLabel +
			`)*|\[(?:IPv6:[a-f0-9:]+|` + ipv4 + `)\])$`)
	idnEmailRegexp        = regexp.MustCompile(`^(?:[^\s"@\\]+|"(?:[^"\\]|\\.)*")@[^@\s]+$`)
	hostnameRegexp        = regexp.MustCompile(`(?i)^` + dnsLabel + `(?:\.` + dnsLabel + `)*$`)
	ipv4Regexp            = regexp.MustCompile(`^` + ipv4 + `$`)
	uuidRegexp            = regexp.MustCompile(`(?i)^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$`)
	pointerRegexp         = regexp.MustCompile(`^` + pointerRef + `$`)
	pointerFragmentRegexp = regexp.MustCompile(`(?i)^#(?:/(?:[a-z0-9_\-.!$&'()*+,;:=@]|` + percent + `|~0|~1)*)*$`)
	relativePointerRegexp = regexp.MustCompile(`^(?:0|[1-9][0-9]*)(?:#|` + pointerRef + `)$`)
	templateRegexp        = regexp.MustCompile(
		`(?i)^(?:[^\x00-\x20"<>%\\^\x60{|}\x7f]|` + percent + `|\{[+#./;?&=,!@|]?` + variable + `(?:,` + variable + `)*\})*$`)
	urlRegexp          = regexp.MustCompile(`(?i)^[\x00-\x20]*[a-z][a-z0-9+.-]*:`)
	hostlessRegexp     = regexp.MustCompile(`(?i)^[\x00-\x20]*(?:https?|wss?|ftp):[/\\]*(?:[?#\s]|$)`)
	uriRegexp          = uriGrammar("", true)
	uriReferenceRegexp = uriGrammar("", false)
	iriRegexp          = uriGrammar(beyond, true)
	iriReferenceRegexp = uriGrammar(beyond, false)
)

// uriGrammar returns the grammar of RFC 3986 for a URI, or for a reference, which may lack the scheme.
func uriGrammar(more string, absolute bool) *regexp.Regexp {
	char := func(extra string) string {
		return `(?:[` + unreserved + subDelims + more + extra + `]|` + percent + `)`
	}
	path := `(?:/` + char(":@") + `*)*`
	authority := `(?:` + char(":") + `*@)?(?:\[(?:[0-9a-f:.]+|v[0-9a-f]+\.[` + unreserved + subDelims + `:]+)\]|` + char("") + `*)(?::[0-9]*)?`
	hierarchy := func(first string) string {
		return `(?://` + authority + path + `|/(?:` + char(":@") + `+` + path + `)?|` + first + `+` + path + `)?`
	}
	tail := `(?:\?` + char(":@/?") + `*)?(?:#` + char(":@/?") + `*)?$`
	withScheme := `[a-z][a-z0-9+.\-]*:` + hierarchy(char(":@"))
	if absolute {
		return regexp.MustCompile(`(?i)^` + withScheme + tail)
	}
	return regexp.MustCompile(`(?i)^(?:` + withScheme + `|` + hierarchy(char("@")) + `)` + tail)
}

// hasFormat reports whether s has a format of JSON Schema 2020-12, or one of the names url and
// json-pointer-uri-fragment. An unknown format asks for nothing. Where a full check needs large tables (names beyond
// ASCII), the check here accepts more than the standard does; the owner of the tool checks its arguments again.
func hasFormat(name, s string) bool {
	switch name {
	case "date":
		return isDate(s)
	case "time":
		return isTime(s)
	case "date-time":
		i := strings.IndexAny(s, "Tt")
		return i >= 0 && isDate(s[:i]) && isTime(s[i+1:])
	case "duration":
		return durationRegexp.MatchString(s)
	case "email":
		return emailRegexp.MatchString(s)
	case "idn-email":
		return idnEmailRegexp.MatchString(s)
	case "hostname":
		return len(s) <= 253 && hostnameRegexp.MatchString(s)
	case "idn-hostname":
		return isIDNHostname(s)
	case "ipv4":
		return ipv4Regexp.MatchString(s)
	case "ipv6":
		addr, err := netip.ParseAddr(s)
		return err == nil && !addr.Is4() && addr.Zone() == ""
	case "uri":
		return uriRegexp.MatchString(s)
	case "uri-reference":
		return uriReferenceRegexp.MatchString(s)
	case "iri":
		return iriRegexp.MatchString(s)
	case "iri-reference":
		return iriReferenceRegexp.MatchString(s)
	case "uri-template":
		return templateRegexp.MatchString(s)
	case "url":
		return urlRegexp.MatchString(s) && !hostlessRegexp.MatchString(s)
	case "uuid":
		return uuidRegexp.MatchString(s)
	case "json-pointer":
		return pointerRegexp.MatchString(s)
	case "json-pointer-uri-fragment":
		return pointerFragmentRegexp.MatchString(s)
	case "relative-json-pointer":
		return relativePointerRegexp.MatchString(s)
	case "regex":
		return isPattern(s)
	}
	return true
}

func isDate(s string) bool {
	m := dateRegexp.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	year, month, day := number(m[1]), number(m[2]), number(m[3])
	days := 31
	switch month {
	case 4, 6, 9, 11:
		days = 30
	case 2:
		days = 28
		if year%4 == 0 && (year%100 != 0 || year%400 == 0) {
			days = 29
		}
	}
	return month >= 1 && month <= 12 && day >= 1 && day <= days
}

// isTime reports whether s is a time of day with its offset. A leap second exists only at the end of a day in UTC.
func isTime(s string) bool {
	m := timeRegexp.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	hour, minute, second := number(m[1]), number(m[2]), number(m[3])
	offsetHour, offsetMinute := number(m[5]), number(m[6])
	if hour > 23 || minute > 59 || second > 60 || offsetHour > 23 || offsetMinute > 59 {
		return false
	}
	if second < 60 {
		return true
	}
	offset := offsetHour*60 + offsetMinute
	if m[4] == "-" {
		offset = -offset
	}
	const day = 24 * 60
	return (hour*60+minute-offset+2*day)%day == day-1
}

// number reads digits; "" is 0.
func number(digits string) int {
	n, _ := strconv.Atoi(digits)
	return n
}

// isIDNHostname checks the length and the characters of each label.
func isIDNHostname(s string) bool {
	labels := strings.FieldsFunc(s+"\x00", func(r rune) bool { return r == '.' || r == 0x3002 || r == 0xFF0E || r == 0xFF61 })
	if len(labels) != 1+strings.Count(s, ".")+strings.Count(s, "\u3002")+strings.Count(s, "\uFF0E")+strings.Count(s, "\uFF61") {
		return false // an empty label
	}
	for i, label := range labels {
		if i == len(labels)-1 {
			label = strings.TrimSuffix(label, "\x00")
		}
		if label == "" || utf8.RuneCountInString(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			switch {
			case r == '-' || r == 0xB7 || r == 0x375 || r == 0x5F3 || r == 0x5F4 || r == 0x30FB || r == 0x200C || r == 0x200D:
			case !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r):
				return false
			}
		}
	}
	return true
}
