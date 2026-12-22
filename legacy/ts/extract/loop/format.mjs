// The one way a scenario file is written. A value stays on one line when it fits, so an event is a line and a
// difference between two recordings is readable. Two recordings of the same behaviour are equal byte for byte.

const WIDTH = 118;

const KEYS = [
	"format", "id", "title", "source", "note", "entry", "start", "settings", "tools", "model", "toolResults",
	"hooks", "listeners", "inputs", "deviation", "expect", "legacy",
];

function inline(value) {
	if (Array.isArray(value)) return value.length === 0 ? "[]" : `[${value.map(inline).join(", ")}]`;
	if (value !== null && typeof value === "object") {
		const fields = Object.entries(value).map(([key, field]) => `${JSON.stringify(key)}: ${inline(field)}`);
		return fields.length === 0 ? "{}" : `{ ${fields.join(", ")} }`;
	}
	return JSON.stringify(value);
}

function print(value, indent, used) {
	const line = inline(value);
	if (value === null || typeof value !== "object" || used + line.length <= WIDTH) return line;
	const inner = `${indent}  `;
	const items = Array.isArray(value)
		? value.map((item) => inner + print(item, inner, inner.length + 1))
		: Object.entries(value).map(([key, field]) => {
				const name = `${inner}${JSON.stringify(key)}: `;
				return name + print(field, inner, name.length + 1);
			});
	const [open, close] = Array.isArray(value) ? "[]" : "{}";
	return `${open}\n${items.join(",\n")}\n${indent}${close}`;
}

/** Writes a scenario: one top-level field after the other, in the order of FORMAT.md. */
export function formatScenario(scenario) {
	for (const key of Object.keys(scenario)) {
		if (!KEYS.includes(key)) throw new Error(`unknown field ${key}`);
	}
	const fields = KEYS.filter((key) => scenario[key] !== undefined).map((key) => {
		const name = `  ${JSON.stringify(key)}: `;
		return name + print(scenario[key], "  ", name.length + 1);
	});
	return `{\n${fields.join(",\n")}\n}\n`;
}
