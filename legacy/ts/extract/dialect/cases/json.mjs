// Texts for the incremental JSON parser, the final parse of tool arguments and the repair of broken JSON text.

const STREAMING_TEST = "legacy/ts/packages/ai/test/streaming-json.test.ts";
const PARSE_TEST = "legacy/ts/packages/ai/test/json-parse.test.ts";
const PARSE = "legacy/ts/packages/ai/src/utils/json-parse.ts";
const SURROGATES = "legacy/ts/packages/ai/src/utils/sanitize-unicode.ts";

const group = (source, inputs) => inputs.map((input) => ({ input, source }));

/** The final value of an incomplete or malformed text. */
export const INCOMPLETE = [
	// The tables of other parsers' tests, as the legacy test holds them.
	...group(STREAMING_TEST, [
		'"', '["', '{"": "', "n", "t", "f", "0", "-1.25e+4", "-1.25e+", "-1.25e", '" \\x12', "I", "-I", "N",
		"", "nul", "fals", "12.2", "-12", "-", "2.5e", "2.5e-", "2.5e3", "-2.5e3", "2.5E", "2.5E-", "2.5E3", "-2.5E3",
		"12.34e", "5e", '"abc', '"value with \\"quoted\\" text and \\\\ escape', '"value with \\', '"\\u', '"\\u12',
		'"text \\u00', '{"a":"\\u12', '"value with unicode \u003C"', "[", "[[1], [2", '[["1"], ["2', "[[false], [nu",
		"[[[]], [[]", "[[{}], [{", "[1, ", "[[], 123", '{"key":', '{"a": {"b": 1}, "c": {"d": 2',
		'{"a": {"b": "1"}, "c": {"d": 2', '{"a": {"b": false}, "c": {"d": 2', '{"a": {"b": []}, "c": {"d": 2',
		'{"a": {"b": {}}, "c": {"d": 2', '{"ke', '{"k1": 1, "k2', '{"k1": 1, "k2":', '{"key": "value"  ',
		'{"a": {"b": {}', "[1, [2, 3, [", "[false, [true, [", '{"key": {"subKey":', '{"key": 123, "key2": {"subKey":',
		'{"key": null, "key2": {"subKey":', '{"key": [1, 2, {', '[1, 2, {"key": "value",',
		'{"a": {"b": ["c", {"d": "e",', '{"a": {"b": {"c": {"d":', '{"a": 1, "b": [', '{"a": 1, "b": {', '{"a": 1, "b": "',
		'{"type":"div","children":[{"type":"Card","props":{}', "12.", "12.e",
		'{"a":1,"b":2,"a":"three"}', '{"__proto__":{"polluted":true}}',
	]),
	...group(STREAMING_TEST, [
		'{"a":1 "b":2}', '{"a" 1, "b": 2}', "{a:1, 'b': 2}", '{"a":1,,"b":2,}', "[1 2, , 3,]", '{"a":[1,2}, "b":3]',
		"]]]}}}{", '{"a":NaN,"b":Infinity,"c":-Infinity,"d":undefined,"e":1}',
		'{"a":01,"b":1.,"c":.5,"d":+1,"e":0x10,"f":1e}', '{"a":"x"} trailing garbage {"b":2}',
		'{"a": tru, "b": nulll, "c": falsey}', '{"a":{"b":{"c":', '{"a\\": 1}', '"unterminated \\', '// comment\n{"a":1}',
		'\u0000{\u0001"a"\u0002:\u00031}', '{"a":"x"}}}]]]',
	]),
];

/** Arguments as they stream in: the partial value after every character that changes it. */
export const STREAMED = [
	...group(STREAMING_TEST, [
		'{"path":"src/app.ts","limit":10}',
		'{"command":"echo \\"hi\\" \\\\ \\u00e7 \\ud83d\\ude48 \\n","timeout":-1.5e2}',
		'{"edits":[{"old":"a","new":"b"},{"old":"","new":null}],"all":true,"none":false}',
		'{"nested":{"deep":{"list":[1,[2,[3]]]}},"empty":{},"text":"日本 👩‍💻"}',
		' { "spaced" : [ 1 , 2 ] } ',
	]),
];

/** The complete arguments of a finished call. */
export const ARGUMENTS = [
	...group(PARSE_TEST, [
		"", "   ", "{}", '{"path":"a.txt"}', ' {"path":"a.txt"}\n', '{"path":"A:\\H"}', '{"text":"col1\tcol2"}',
		'{"text":"line1\nline2"}', '{"path":"a.txt"', '{"command": ls}', '{"a":1,}', '{"a":1} {"b":2}', "[1,2]", "null",
		"42", '"text"', '{"a":"\\u12"}', '{"a":"\\q"}', '{"a":"\u0001"}', '{"a":1,"a":2}', "{'a':1}", '{"a":NaN}',
	]),
];

export const REPAIRS = [
	...group(PARSE, [
		'{"a":"b"}', '{"a":"tab\there"}', '{"a":"line\nbreak\r\u0008\u000c"}', '{"a":"\u0000\u001f"}', '{"p":"A:\\H\\x"}',
		'{"p":"\\u12G4"}', '{"p":"\\u00e7\\n\\"ok\\""}', '{"p":"end\\', "\tno text outside is touched\t", '{"a":"open\t',
	]),
];

export const SURROGATE_TEXTS = [
	...group(SURROGATES, [
		"plain", "Hello 🙈 World", "Text \ud83d here", "\ude48 at the start", "at the end \ud83d", "\ud83d\ud83d\ude48", "\ude48\ud83d", "",
	]),
];
