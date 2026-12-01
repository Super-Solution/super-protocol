import { describe, expect, it } from "vitest";
import { didYouMean, validateRunEvent } from "./index.js";

describe("didYouMean on a very long value", () => {
  it("still finds a near miss, and costs the value's length once, not once per candidate", () => {
    const kinds = Array.from({ length: 2000 }, (_, i) => `kind-${i}`);
    expect(didYouMean("kind-17x", kinds)).toBe('did you mean "kind-17"?');
    const big = "x".repeat(1_000_000);
    const start = performance.now();
    expect(didYouMean(big, kinds)).toBeUndefined();
    // It took 15 s with 2,000 candidates when the value was counted again for each one; now about 10 ms.
    expect(performance.now() - start).toBeLessThan(1500);
  });

  it("is quick for a megabyte-long event type", () => {
    const start = performance.now();
    expect(validateRunEvent({ type: "y".repeat(1_000_000) }).length).toBeGreaterThan(0);
    expect(performance.now() - start).toBeLessThan(1500);
  });
});
