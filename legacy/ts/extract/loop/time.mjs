// Scripted time. A recording never waits and never reads a clock: timers fire in the order of their due time, each
// one only after everything the previous one started has settled. The same scenario therefore always gives the same
// order of events, and `durationMs` is the scripted duration of a tool.

/** Resolves when no microtask is left to run. */
export const settled = () => new Promise((resolve) => setImmediate(resolve));

export class ScriptedTime {
	#now = 0;
	#timers = [];
	#created = 0;

	/** Replaces the timers and the monotonic clock that the legacy loop, its provider and the script use. */
	install() {
		globalThis.setTimeout = (callback, delay = 0, ...args) => {
			const timer = { at: this.#now + Math.max(0, delay), order: this.#created++, run: () => callback(...args) };
			this.#timers.push(timer);
			return timer;
		};
		globalThis.clearTimeout = (timer) => {
			this.#timers = this.#timers.filter((other) => other !== timer);
		};
		Object.defineProperty(performance, "now", { configurable: true, value: () => this.#now });
	}

	reset() {
		this.#now = 0;
		this.#timers = [];
	}

	sleep(ms) {
		return new Promise((resolve) => setTimeout(resolve, ms));
	}

	/** Moves to the next timer and runs it. Returns false when there is none. */
	advance() {
		if (this.#timers.length === 0) return false;
		this.#timers.sort((a, b) => a.at - b.at || a.order - b.order);
		const timer = this.#timers.shift();
		this.#now = timer.at;
		timer.run();
		return true;
	}
}
