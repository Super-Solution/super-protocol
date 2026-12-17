/**
 * Evidence quotes: the exact words an answer, a note or a review rests on, the source they were read in, and whether the
 * words really are in that source. One shape for every product that has to show "this is where it says so" (docs/EVIDENCE.md).
 *
 * The shape says nothing about what a source is. A source is an `id` the host can open again plus an optional `kind`, `title`,
 * `uri` and `revision`; a court judgment, a contract clause, a filing and a web page are all sources. How a citation is
 * written in prose (`ref:` links, a statute's article number, a case number) is the host's own grammar and is not here.
 *
 * Checking is a pure function of the quote and the text it claims to come from: no model, no I/O, the same answer in every
 * language (`conformance/evidence.v0.json`). Two texts that read the same to a person fold to the same string, so a quote is
 * not "not found" because the source uses full-width digits, other spacing or different punctuation.
 */
import { filled, isObject, obj, oneOf, short, text } from "./check.js";
import { collector, type Issue } from "./issue.js";

/** What became of one quote. `unchecked` is not a failure: nothing was compared (no source text, or too little to count as evidence). */
export const EVIDENCE_STATUSES = ["matched", "not_found", "unchecked"] as const;
export type EvidenceStatus = (typeof EVIDENCE_STATUSES)[number];

/** Where the words were read. `id` is whatever lets the host open the source again. */
export interface EvidenceSource {
  id: string;
  /** The host's own word for what the source is (`judgment`, `file`, `page`); the protocol does not list them. */
  kind?: string;
  title?: string;
  uri?: string;
  /** The version of the source that was read, when the host has versions. A quote is checked against that version. */
  revision?: string;
}

export interface EvidenceQuote {
  source: EvidenceSource;
  /** The words, as read in the source. */
  quote: string;
  /** Where in the source, in the source's own words: a page, a section, a paragraph. */
  locator?: string;
  /** Text just before and after the quote in the source, to tell apart a quote that occurs more than once. */
  prefix?: string;
  suffix?: string;
  status: EvidenceStatus;
  /** Who or what compared it: `runtime`, a person's id. Free text; empty when `status` is `unchecked`. */
  checkedBy?: string;
}

export const EVIDENCE_LIMITS = {
  /** UTF-16 units. */
  id: 256,
  field: 256,
  quote: 4000,
  context: 400,
} as const;

/** A quote with fewer folded characters than this is a term, not a passage: it is `too_short` and its status stays `unchecked`. */
export const EVIDENCE_MIN_CHARS = 4;

/** The marks a quoter uses to say "text skipped here". Each part between them must be in the source, in order. */
const ELLIPSIS = /(?:…|⋯|\.\.\.)+/u;
/** What survives folding: letters, numbers and the marks that belong to them (accents, vowel signs). */
const KEPT = /^[\p{L}\p{N}\p{M}]$/u;
const MARK = /^\p{M}$/u;
/** Where the candidates for the first part of a quote are looked for, at most. */
const MAX_CANDIDATES = 200;

/** Validate the data-only shape. Whether the quote is in the source is `checkEvidence`, not this. */
export function validateEvidenceQuote(value: unknown): Issue[] {
  const { add, issues } = collector();
  if (!isObject(value)) {
    obj(add, "$", value);
    return issues;
  }
  const source = value.source;
  if (!isObject(source)) obj(add, "$.source", source);
  else {
    short(add, "$.source.id", source.id, EVIDENCE_LIMITS.id, `must be a string of at most ${EVIDENCE_LIMITS.id} characters`);
    if (typeof source.id === "string" && source.id === "") add("$.source.id", "empty", "must be a non-empty string");
    for (const key of ["kind", "title", "uri", "revision"] as const) {
      if (source[key] !== undefined) short(add, `$.source.${key}`, source[key], EVIDENCE_LIMITS.field, `must be a string of at most ${EVIDENCE_LIMITS.field} characters`);
    }
  }
  filled(add, "$.quote", value.quote, "must be a non-empty string");
  if (typeof value.quote === "string" && value.quote.length > EVIDENCE_LIMITS.quote) add("$.quote", "length", `must be at most ${EVIDENCE_LIMITS.quote} characters`);
  if (value.locator !== undefined) short(add, "$.locator", value.locator, EVIDENCE_LIMITS.field, `must be a string of at most ${EVIDENCE_LIMITS.field} characters`);
  for (const key of ["prefix", "suffix"] as const) {
    if (value[key] !== undefined) short(add, `$.${key}`, value[key], EVIDENCE_LIMITS.context, `must be a string of at most ${EVIDENCE_LIMITS.context} characters`);
  }
  oneOf(add, "$.status", value.status, EVIDENCE_STATUSES);
  if (value.checkedBy !== undefined) text(add, "$.checkedBy", value.checkedBy);
  return issues;
}

// ---- folding -------------------------------------------------------------------------------------------------------

type Folded = {
  /** The folded text. */
  text: string;
  /** For each UTF-16 unit of `text` (and one past the end): the index of its code point in the folded text. */
  unitToPoint: number[];
  /** For each code point of the folded text: where it came from in the original, as a code point range [from, to). */
  from: number[];
  to: number[];
};

/**
 * Fold text so that what reads the same to a person is equal: Unicode NFKC (full-width digits, ligatures, compatibility forms),
 * then lower case, then every character that is not a letter, a number or a mark is dropped (spaces, punctuation, quotation
 * marks, zero-width characters). A base character and the marks after it are folded together, so a precomposed `é` and `e`
 * plus a combining accent fold alike. A host that also wants its own equivalences (a variant character) maps the text before
 * folding it; this function never changes what a word means.
 */
export function foldEvidenceText(input: string): string {
  return fold(input).text;
}

function fold(input: string): Folded {
  const points = Array.from(input);
  const out: string[] = [];
  const from: number[] = [];
  const to: number[] = [];
  for (let i = 0; i < points.length; ) {
    let j = i + 1;
    while (j < points.length && MARK.test(points[j]!)) j++;
    const cluster = points.slice(i, j).join("").normalize("NFKC").toLowerCase();
    for (const ch of cluster) {
      if (!KEPT.test(ch)) continue;
      out.push(ch);
      from.push(i);
      to.push(j);
    }
    i = j;
  }
  const folded = out.join("");
  const unitToPoint: number[] = new Array(folded.length + 1);
  let unit = 0;
  for (let p = 0; p < out.length; p++) {
    for (let k = 0; k < out[p]!.length; k++) unitToPoint[unit++] = p;
  }
  unitToPoint[unit] = out.length;
  return { text: folded, unitToPoint, from, to };
}

// ---- locating ------------------------------------------------------------------------------------------------------

export type QuoteLocation =
  /** `start` and `end` are code point offsets into the ORIGINAL source text (`end` exclusive); `matches` is how many places hold the whole quote. */
  | { status: "matched"; start: number; end: number; matches: number }
  | { status: "not_found" }
  /** Fewer than `minChars` folded characters: too little to count as evidence. */
  | { status: "too_short" };

export interface LocateOptions {
  /** Text just before and after the quote, to choose between places (folded the same way). The first place wins a tie. */
  prefix?: string;
  suffix?: string;
  /** Default `EVIDENCE_MIN_CHARS`. */
  minChars?: number;
}

/**
 * Where `quote` is in `source`. Spacing, width, case and punctuation do not matter (see `foldEvidenceText`). `…`, `⋯` and `...` mark
 * text the quoter skipped: every part around them must be in the source, in that order. A quote that occurs more than once is
 * told apart by `prefix` and `suffix` (the place whose surrounding text agrees with them for the most characters wins; with nothing
 * to decide, the first place does).
 */
export function locateQuote(source: string, quote: string, options: LocateOptions = {}): QuoteLocation {
  const parts = quote
    .split(ELLIPSIS)
    .map((p) => foldEvidenceText(p))
    .filter((p) => p !== "");
  const minChars = options.minChars ?? EVIDENCE_MIN_CHARS;
  const total = parts.reduce((n, p) => n + Array.from(p).length, 0);
  if (total === 0 || total < minChars) return { status: "too_short" };

  const doc = fold(source);
  const prefix = Array.from(foldEvidenceText(options.prefix ?? ""));
  const suffix = Array.from(foldEvidenceText(options.suffix ?? ""));

  let best: { start: number; end: number; score: number } | undefined;
  let matches = 0;
  const first = parts[0]!;
  for (let at = doc.text.indexOf(first), tried = 0; at !== -1 && tried < MAX_CANDIDATES; at = doc.text.indexOf(first, at + 1), tried++) {
    let pos = at + first.length;
    let complete = true;
    for (let k = 1; k < parts.length; k++) {
      const found = doc.text.indexOf(parts[k]!, pos);
      if (found === -1) {
        complete = false;
        break;
      }
      pos = found + parts[k]!.length;
    }
    // A later candidate starts later and has less text left for the parts after the first: if this one fails, so do the rest.
    if (!complete) break;
    matches++;
    let score = 0;
    if (prefix.length > 0) {
      const before = Array.from(doc.text.slice(Math.max(0, at - prefix.length * 2), at));
      for (let n = 1; n <= prefix.length && n <= before.length && before[before.length - n] === prefix[prefix.length - n]; n++) score++;
    }
    if (suffix.length > 0) {
      const after = Array.from(doc.text.slice(pos, pos + suffix.length * 2));
      for (let n = 0; n < suffix.length && n < after.length && after[n] === suffix[n]; n++) score++;
    }
    if (best === undefined || score > best.score) {
      best = { start: doc.from[doc.unitToPoint[at]!]!, end: doc.to[doc.unitToPoint[pos]! - 1]!, score };
    }
  }
  return best === undefined ? { status: "not_found" } : { status: "matched", start: best.start, end: best.end, matches };
}

/**
 * The same quote with its `status` set from what the source says. No text to compare (`sourceText` undefined), or too little
 * quote to count, leaves it `unchecked`. `checkedBy` is set only when something was compared.
 */
export function checkEvidence(evidence: EvidenceQuote, sourceText: string | undefined, options: LocateOptions & { checkedBy?: string } = {}): EvidenceQuote {
  const { checkedBy, ...locate } = options;
  const { checkedBy: _previous, ...rest } = evidence;
  if (sourceText === undefined) return { ...rest, status: "unchecked" };
  const found = locateQuote(sourceText, evidence.quote, { prefix: evidence.prefix, suffix: evidence.suffix, ...locate });
  if (found.status === "too_short") return { ...rest, status: "unchecked" };
  return { ...rest, status: found.status === "matched" ? "matched" : "not_found", ...(checkedBy === undefined ? {} : { checkedBy }) };
}
