import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { EVIDENCE_MIN_CHARS, checkEvidence, foldEvidenceText, locateQuote, validateEvidenceQuote, type EvidenceQuote, type LocateOptions } from "./evidence.js";

const data = JSON.parse(readFileSync(new URL("../../../conformance/evidence.v0.json", import.meta.url), "utf8")) as {
  min_chars: number;
  evidence_fold: { input: string; expect: string }[];
  evidence_locate: ({ name: string; source: string; quote: string; expect: unknown } & LocateOptions)[];
  evidence_check: { name: string; evidence: EvidenceQuote; sourceText?: string; checkedBy?: string; expect: EvidenceQuote }[];
  evidence_quote: { input: unknown; issues: { path: string; code: string; message: string; hint?: string }[] }[];
};

describe("evidence quotes", () => {
  it("pins the default minimum", () => expect(EVIDENCE_MIN_CHARS).toBe(data.min_chars));
  it.each(data.evidence_fold)("folds $input", ({ input, expect: want }) => expect(foldEvidenceText(input)).toBe(want));
  it.each(data.evidence_locate)("locates: $name", ({ source, quote, prefix, suffix, minChars, expect: want }) => {
    expect(locateQuote(source, quote, { prefix, suffix, minChars })).toEqual(want);
  });
  it.each(data.evidence_check)("checks: $name", ({ evidence, sourceText, checkedBy, expect: want }) => {
    expect(checkEvidence(evidence, sourceText, { checkedBy })).toEqual(want);
  });
  it.each(data.evidence_quote.map((c, i) => ({ ...c, i })))("validates case $i", ({ input, issues }) => {
    expect(validateEvidenceQuote(input)).toEqual(issues);
  });

  it("does not change the evidence it checks", () => {
    const evidence: EvidenceQuote = { source: { id: "a" }, quote: "給付租金", status: "unchecked" };
    checkEvidence(evidence, "每月給付租金", { checkedBy: "runtime" });
    expect(evidence).toEqual({ source: { id: "a" }, quote: "給付租金", status: "unchecked" });
  });

  it("finds the same words in a long source quickly", () => {
    const source = "租金條款。".repeat(40_000) + "這一句只出現一次，在最後面。";
    const started = Date.now();
    expect(locateQuote(source, "這一句只出現一次")).toMatchObject({ status: "matched", matches: 1 });
    expect(Date.now() - started).toBeLessThan(2000);
  });

  it("looks at no more than 200 places for a quote that is everywhere", () => {
    const source = "租金條款。".repeat(1000);
    expect(locateQuote(source, "租金條款")).toMatchObject({ status: "matched", start: 0, matches: 200 });
  });
});
