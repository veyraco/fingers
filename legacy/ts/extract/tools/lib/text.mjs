// How the corpus writes text. conformance/tools/README.md, "Text", is the description for readers.
//
// A string stands for itself. A long, regular text is `{ "$text": [piece, ...] }`, where a piece is a string,
// `{ "repeat": text, "times": n }` or `{ "count": template, "from": a, "to": b }` (`{n}` in the template is the
// number). Bytes that are not UTF-8 are `{ "$base64": "..." }`.
//
// Invariant: fold() is a pure function of its text and unfold(fold(text)) === text; fold() checks this itself.

/** Texts up to this length are always written out. */
const PLAIN_LENGTH = 400;
/** The least number of lines a repeat or a count replaces. */
const RUN_LINES = 4;
/** 64 or more equal characters inside a line become a repeat. */
const CHARACTER_RUN = /([^\ud800-\udfff])\1{63,}/gu;

const NUMBER = "{n}";

function unfoldPiece(piece) {
	if (typeof piece === "string") return piece;
	if (typeof piece.repeat === "string") return piece.repeat.repeat(piece.times);
	if (typeof piece.count === "string") {
		let text = "";
		for (let n = piece.from; n <= piece.to; n++) text += piece.count.split(NUMBER).join(String(n));
		return text;
	}
	throw new Error(`unknown piece of text: ${JSON.stringify(piece)}`);
}

/** The value with every written text replaced by the text, and every written byte string by a Buffer. */
export function unfold(value) {
	if (Array.isArray(value)) return value.map(unfold);
	if (value === null || typeof value !== "object" || Buffer.isBuffer(value)) return value;
	if (Array.isArray(value.$text)) return value.$text.map(unfoldPiece).join("");
	if (typeof value.$base64 === "string") return Buffer.from(value.$base64, "base64");
	return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, unfold(item)]));
}

/**
 * The template that gives `first` for n and `second` for n + 1, with that n. Every number that grows must be n
 * itself, so that one number is enough.
 */
function countingTemplate(first, second) {
	if (first.includes(NUMBER)) return undefined;
	const a = first.split(/(\d+)/);
	const b = second.split(/(\d+)/);
	if (a.length !== b.length) return undefined;
	let n;
	for (let i = 0; i < a.length; i++) {
		if (a[i] === b[i]) continue;
		if (i % 2 === 0 || !/^(0|[1-9]\d{0,8})$/.test(a[i]) || b[i] !== String(Number(a[i]) + 1)) return undefined;
		if (n !== undefined && n !== Number(a[i])) return undefined;
		n = Number(a[i]);
	}
	if (n === undefined) return undefined;
	return { n, template: a.map((part, i) => (part === b[i] ? part : NUMBER)).join("") };
}

/** The text as `{ "$text": ... }` when that is clearly shorter, else the text itself. */
export function fold(text) {
	if (text.length <= PLAIN_LENGTH) return text;
	const pieces = [];
	const add = (piece) => {
		if (typeof piece === "string" && typeof pieces.at(-1) === "string") pieces.push(pieces.pop() + piece);
		else pieces.push(piece);
	};
	const lines = text.split(/(?<=\n)/);
	for (let i = 0; i < lines.length; ) {
		const line = lines[i];
		let end = i + 1;
		while (end < lines.length && lines[end] === line) end++;
		if (end - i >= RUN_LINES) {
			add({ repeat: line, times: end - i });
			i = end;
			continue;
		}
		const counting = i + 1 < lines.length ? countingTemplate(line, lines[i + 1]) : undefined;
		if (counting) {
			const { n, template } = counting;
			end = i + 2;
			while (end < lines.length && lines[end] === template.split(NUMBER).join(String(n + end - i))) end++;
			if (end - i >= RUN_LINES) {
				add({ count: template, from: n, to: n + end - i - 1 });
				i = end;
				continue;
			}
		}
		let position = 0;
		for (const run of line.matchAll(CHARACTER_RUN)) {
			if (run.index > position) add(line.slice(position, run.index));
			add({ repeat: run[1], times: run[0].length / run[1].length });
			position = run.index + run[0].length;
		}
		if (position < line.length) add(line.slice(position));
		i++;
	}
	const folded = { $text: pieces };
	if (JSON.stringify(folded).length > 0.7 * JSON.stringify(text).length) return text;
	if (unfold(folded) !== text) throw new Error("fold() changed a text");
	return folded;
}

/** Bytes as text when they are valid UTF-8, else as base64. */
export function foldBytes(bytes) {
	const text = bytes.toString("utf8");
	return Buffer.from(text, "utf8").equals(bytes) ? fold(text) : { $base64: bytes.toString("base64") };
}

/** The value with every string folded and every property without a value left out. */
export function foldAll(value) {
	if (typeof value === "string") return fold(value);
	if (Buffer.isBuffer(value)) return foldBytes(value);
	if (Array.isArray(value)) return value.map(foldAll);
	if (value === null || typeof value !== "object") return value;
	return Object.fromEntries(
		Object.entries(value)
			.filter(([, item]) => item !== undefined)
			.map(([key, item]) => [key, foldAll(item)]),
	);
}

/** Characters a reader cannot see or cannot tell apart are written as escapes. */
const INVISIBLE =
	/[\u007f-\u00a0\u00ad\u0300-\u036f\u061c\u2000-\u200f\u2028-\u202f\u205f-\u206f\u3000\ufe00-\ufe0f\ufeff\ufff0-\uffff]/g;

/** JSON as the corpus writes it: two spaces, one final newline, invisible characters escaped. */
export function toText(value) {
	const json = JSON.stringify(value, null, 2).replace(
		INVISIBLE,
		(character) => `\\u${character.charCodeAt(0).toString(16).padStart(4, "0")}`,
	);
	return `${json}\n`;
}
