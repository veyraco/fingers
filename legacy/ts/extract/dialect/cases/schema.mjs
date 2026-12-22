// Schemas and values for the coercion and validation of tool arguments.

const COERCE_TEST = "legacy/ts/packages/schema/test/coerce.test.ts";
const VALIDATION_TEST = "legacy/ts/packages/ai/test/validation.test.ts";
const VALIDATION = "legacy/ts/packages/ai/src/utils/validation.ts";

const object = (properties, required = Object.keys(properties), more = {}) => ({ type: "object", properties, required, ...more });

/** Every schema of the grid is applied to every value. */
export const GRID_SCHEMAS = [
	{ type: "string" },
	{ type: "number" },
	{ type: "integer" },
	{ type: "boolean" },
	{ type: "null" },
	{ type: "array", items: { type: "string" } },
	{ type: "array", items: { type: "number" } },
	{ type: "object" },
	{ type: ["number", "string"] },
	{ type: ["boolean", "number"] },
	{ type: ["integer", "null"] },
	{ type: ["array", "null"], items: { type: "string" } },
	{ anyOf: [{ type: "number" }, { type: "null" }] },
	{ oneOf: [{ type: "boolean" }, { type: "number" }] },
	{ enum: [1, 2, "hello", true, null] },
	{ const: 1 },
	{ const: "1" },
	{},
];

export const GRID_VALUES = [
	null, true, false, 0, 1, 42, -7, 1.5, 1e21, "", " ", "0", "1", "42", " 42 ", "42.1", "-3.5", "1e3", "0x10", "4x", "true", "false",
	"TRUE", "FALSE", "yes", "null", "hello", [], [1], ["1", "2"], [null], {}, { a: 1 },
];

const tree = {
	type: "object",
	properties: { t: { $ref: "#/$defs/Tree" } },
	$defs: { Tree: { anyOf: [{ type: "string" }, { type: "array", items: { $ref: "#/$defs/Tree" } }] } },
};
const anyJson = {
	type: "object",
	properties: { data: { $ref: "#/$defs/Json" } },
	required: ["data"],
	$defs: {
		Json: {
			anyOf: [
				{ type: "string" },
				{ type: "number" },
				{ type: "boolean" },
				{ type: "array", items: { $ref: "#/$defs/Json" } },
				{ type: "object", additionalProperties: { $ref: "#/$defs/Json" } },
			],
		},
	},
};
const scalarOrArray = object({ value: { anyOf: [{ type: "number" }, { type: "array", items: { $ref: "#/properties/value" } }] } });
const branches = (keyword) => ({
	type: "object",
	[keyword]: [
		object({ a: { type: "array", items: { type: "integer" } } }),
		object({ b: { type: "boolean" } }),
	],
	properties: { c: { type: "integer" } },
	required: ["c"],
});
const entry = object({ n: { type: "integer", minimum: 1 } }, []);
const twoBranches = {
	anyOf: [
		{ type: "object", additionalProperties: { $ref: "#/$defs/S" }, required: ["a"] },
		{ type: "object", additionalProperties: { $ref: "#/$defs/S" }, required: ["b"] },
	],
};
/** Without a memory per call this value costs 2^40 steps. */
let deep = { x: 1 };
for (let index = 0; index < 40; index++) deep = { c: deep };

const coercion = (name, schema, value) => ({ name, source: COERCE_TEST, schema, value });

export const COERCIONS = [
	coercion("a number and a single value for an array", object({ count: { type: "number" }, tags: { type: "array", items: { type: "string" } } }), { count: "42", tags: "a" }),
	coercion("only the changed path", object({ a: object({ b: { type: "array", items: { type: "number" } } }), c: object({ d: { type: "number" } }) }), { a: { b: [1, 2] }, c: { d: "1" } }),
	coercion("a value nothing can coerce", object({ count: { type: "number" }, name: { type: "string" } }), { count: "many", name: 7 }),
	coercion("optional nulls are dropped, also nested", object({
		path: { type: "string" },
		offset: { type: "number" },
		nullable: { anyOf: [{ type: "string" }, { type: "null" }] },
		metadata: object({ enabled: { type: "boolean" } }, []),
	}, ["path", "metadata"]), { path: "file.txt", offset: null, nullable: null, metadata: { enabled: null } }),
	coercion("a null whose property is a reference stays", { type: "object", properties: { value: { $ref: "#/$defs/value" } }, $defs: { value: { anyOf: [{ type: "number" }, { type: "null" }] } } }, { value: null }),
	coercion("optional nulls in array items", { type: "array", items: object({ a: { type: "string" }, b: { type: "integer" } }, ["a"]) }, [{ a: "x", b: null }]),
	coercion("an optional null is dropped before it is converted", object({ name: { type: "string" } }, []), { name: null }),
	coercion("a required null becomes the text null", object({ name: { type: "string" } }), { name: null }),
	coercion("tuple items are converted in place", object({ value: { type: "array", prefixItems: [{ type: "number" }, { type: "boolean" }], items: false } }), { value: ["1", "true"] }),
	coercion("a single value is not wrapped for a tuple", object({ value: { type: "array", prefixItems: [{ type: "number" }, { type: "boolean" }], items: false } }), { value: "1" }),
	coercion("tuple items by a type list", { type: "array", prefixItems: [{ type: ["integer", "null"] }, { type: ["boolean", "null"] }] }, ["5", "true"]),
	coercion("optional nulls in tuple items", { type: "array", prefixItems: [entry] }, [{ n: null }]),
	coercion("a member of an enum", object({ value: { enum: [1, 2, "hello"] } }), { value: "2" }),
	coercion("not a member of an enum", object({ value: { enum: [1, 2, "hello"] } }), { value: "world" }),
	coercion("a union keeps what one branch accepts", object({ value: { anyOf: [{ type: "number" }, { type: "null" }] } }), { value: null }),
	coercion("a union takes the first branch that converts", object({ value: { oneOf: [{ type: "boolean" }, { type: "number" }] } }), { value: "1" }),
	coercion("every member of allOf converts", { allOf: [object({ a: { type: "number" } }), object({ b: { type: "boolean" } })] }, { a: "1", b: "true" }),
	coercion("through a reference", { type: "object", properties: { item: { $ref: "#/$defs/item" } }, $defs: { item: object({ id: { type: "integer" } }, []) } }, { item: { id: "7" } }),
	coercion("pattern and additional properties", { type: "object", properties: { a: { type: "number" } }, patternProperties: { "^n_": { type: "number" } }, additionalProperties: { type: "boolean" } }, { a: "1", n_x: "2", other: "true" }),
	coercion("a pattern keeps a property from the additional ones", { type: "object", patternProperties: { "^n_": { type: ["integer", "null"] } }, additionalProperties: { type: "string" } }, { n_a: "5", other: 7 }),
	coercion("optional nulls inside a pattern property", { type: "object", patternProperties: { "^entry$": entry }, additionalProperties: false }, { entry: { n: null } }),
	coercion("optional nulls inside an additional property", { type: "object", additionalProperties: entry }, { entry: { n: null } }),
	coercion("a null of an additional property stays", { type: "object", additionalProperties: { type: ["integer", "null"] } }, { n: null }),
	coercion("a recursive union: nothing to do", tree, { t: ["a", ["b"]] }),
	coercion("a recursive union: a number", tree, { t: 5 }),
	coercion("a recursive union: a number inside", tree, { t: [5] }),
	coercion("a recursive union: no branch fits", tree, { t: { a: 1 } }),
	coercion("any JSON, null becomes text", anyJson, { data: { a: [1, null] } }),
	coercion("a number or a list of itself", scalarOrArray, { value: ["1", ["2"]] }),
	coercion("a number or a list of itself: no branch fits", scalarOrArray, { value: {} }),
	coercion("a deep value every branch rejects", { type: "object", properties: { s: { $ref: "#/$defs/S" } }, $defs: { S: twoBranches } }, { s: deep }),
	coercion("properties beside a union", { type: "object", properties: { a: { type: "integer" }, b: { type: "integer" } }, anyOf: [{ required: ["a"] }, { required: ["b"] }] }, { a: "3.5" }),
	coercion("anyOf branches after the own properties", branches("anyOf"), { a: "3", c: "2" }),
	coercion("oneOf branches after the own properties", branches("oneOf"), { a: "3", c: "2" }),
];

const bash = object({ command: { type: "string" }, timeout: { type: "number" } }, ["command"]);
const edits = object({
	path: { type: "string" },
	edits: { type: "array", minItems: 1, items: object({ oldText: { type: "string", minLength: 1 }, newText: { type: "string" } }) },
});

export const VALIDATIONS = [
	{ name: "valid as sent", source: VALIDATION_TEST, schema: bash, arguments: { command: "ls", timeout: 5 } },
	{ name: "coerced and valid", source: VALIDATION_TEST, schema: bash, arguments: { command: "ls", timeout: "5" } },
	{ name: "null for an optional argument", source: VALIDATION_TEST, schema: bash, arguments: { command: "ls", timeout: null } },
	{ name: "wrong type", source: VALIDATION_TEST, schema: object({ value: { type: "number" } }), arguments: { value: "many" } },
	{ name: "missing argument", source: VALIDATION_TEST, schema: object({ value: { type: "string" } }), arguments: {} },
	{ name: "two failing paths, one good", source: VALIDATION, schema: object({ a: { type: "number" }, b: { type: "string" }, c: { type: "integer" } }), arguments: { a: "x", b: "fine", c: {} } },
	{ name: "a path inside an array", source: VALIDATION, schema: edits, arguments: { path: "a.txt", edits: [{ oldText: "a", newText: "b" }, { newText: "c" }] } },
	{ name: "an empty list and an empty text", source: VALIDATION, schema: edits, arguments: { path: "a.txt", edits: [] } },
	{ name: "a value below its smallest length", source: VALIDATION, schema: edits, arguments: { path: "a.txt", edits: [{ oldText: "", newText: "b" }] } },
	{ name: "a name with a slash and a tilde in the path", source: VALIDATION, schema: object({ "a/b~c": { type: "number" } }), arguments: { "a/b~c": "x" } },
	{ name: "an argument the schema does not know", source: VALIDATION, schema: { ...bash, additionalProperties: false }, arguments: { command: "ls", shell: "zsh" } },
	{ name: "limits of a number", source: VALIDATION, schema: object({ n: { type: "integer", minimum: 1, maximum: 10 } }), arguments: { n: 11 } },
	{ name: "not in the enum", source: VALIDATION, schema: object({ mode: { enum: ["read", "write"] } }), arguments: { mode: "delete" } },
	{ name: "a pattern", source: VALIDATION, schema: object({ id: { type: "string", pattern: "^[a-z]+$" } }), arguments: { id: "A1" } },
	{ name: "a format", source: VALIDATION, schema: object({ day: { type: "string", format: "date" } }), arguments: { day: "2026-02-30" } },
	{ name: "a union without a fitting branch", source: VALIDATION, schema: object({ v: { anyOf: [{ type: "number" }, { type: "null" }] } }), arguments: { v: "x" } },
	{ name: "the root itself", source: VALIDATION, schema: { type: "object", minProperties: 1 }, arguments: {} },
	{
		name: "a reference to nothing rejects only its place",
		source: VALIDATION,
		schema: object({ good: { type: "string" }, bad: { $ref: "#/$defs/missing" } }, ["good"]),
		arguments: { good: "x" },
	},
	{
		name: "a value at a reference to nothing",
		source: VALIDATION,
		schema: object({ good: { type: "string" }, bad: { $ref: "#/$defs/missing" } }, ["good"]),
		arguments: { good: "x", bad: 1 },
	},
	{
		name: "arguments that were not JSON",
		source: VALIDATION_TEST,
		schema: object({ value: { type: "string" } }, []),
		arguments: {},
		arguments_error: "Unexpected token",
	},
];
