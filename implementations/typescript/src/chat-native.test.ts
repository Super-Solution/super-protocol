import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { validateNativeCardPresentation } from "./chat-native.js";

const data = JSON.parse(readFileSync(new URL("../../../conformance/chat-native.v1.json", import.meta.url), "utf8")) as {
  native_card_presentation: { input: unknown; issues: { path: string; code: string }[] }[];
};

describe("native card presentation", () => {
  it.each(data.native_card_presentation)("validates $input", ({ input, issues }) => {
    expect(validateNativeCardPresentation(input).map(({ path, code }) => ({ path, code }))).toEqual(issues);
  });
});
