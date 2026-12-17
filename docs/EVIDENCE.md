# Evidence quotes

The exact words an answer, a note or a review rests on, where they were read, and whether they really are there. One
shape for every product that has to show "this is where it says so": a research answer, a contract review, a report
that cites its filings. It is `@supersolutions/super-protocol/evidence` in TypeScript; `conformance/evidence.v0.json`
(draft) pins it for every other language.

## The shape

```ts
{
  source: { id: "doc-1", kind: "file", title: "Lease", uri?: "https://…", revision?: "3" },
  quote: "給付租金",                  // the words, as read in the source
  locator?: "p. 2",                   // where, in the source's own words
  prefix?: "每月5日", suffix?: "。",   // text around the quote, to tell repeats apart
  status: "matched",                  // matched | not_found | unchecked
  checkedBy?: "runtime"               // who or what compared it
}
```

| Field | Rule |
| --- | --- |
| `source.id` | Whatever lets the host open the source again. 1 to 256 characters. |
| `source.kind`, `title`, `uri`, `revision` | Optional, at most 256 characters each. The protocol lists no kinds: a judgment, a clause and a web page are all sources. `revision` is the version that was read; a quote is checked against that version. |
| `quote` | Not blank, at most 4000 characters. |
| `locator` | Optional, at most 256 characters. Display only; it is never searched. |
| `prefix`, `suffix` | Optional, at most 400 characters. Used only to choose between places. |
| `status` | `matched`: the words are in the source text. `not_found`: they were compared and are not. `unchecked`: nothing was compared (no text, or too little quote). |

`validateEvidenceQuote(value)` returns the usual issue list and checks only this shape. Unknown extra fields are allowed.

## Checking

A check is a pure function of the quote and the text it claims to come from.

- `foldEvidenceText(text)`: NFKC, lower case, then every character that is not a letter, a number or a mark is dropped.
  Full-width digits, spacing, punctuation, quotation marks and zero-width characters do not make two texts differ. A base
  character and its marks fold together, so `é` and `e` plus a combining accent are equal. Nothing else is equated: a host
  that treats two variant characters as one maps its text before folding.
- `locateQuote(source, quote, { prefix?, suffix?, minChars? })` returns `matched` with `start` and `end` (code point
  offsets into the **original** source, `end` exclusive, so a viewer can highlight it) and `matches`, how many places hold
  the whole quote (counted up to 200); `not_found`; or `too_short`, when the quote has fewer than `minChars` (default 4)
  folded characters: a term is not evidence.
- `…`, `⋯` and `...` in a quote mean "text skipped here". Every part must be in the source, in order.
- A quote that occurs more than once resolves to the place whose surrounding text agrees with `prefix` and `suffix` for the
  most characters; with nothing to decide, the first place.
- `checkEvidence(evidence, sourceText, { checkedBy? })` returns the evidence with `status` set: `matched`, `not_found`, or
  `unchecked` when `sourceText` is undefined or the quote is `too_short`. `checkedBy` is kept only when something was
  compared. The input is never changed.

## What stays with the host

The grammar of a citation in prose (an article number, a case number, a `ref:` link), what counts as a source, how a
source's text is read out of a file or a database, and what a mismatch means for the user. The protocol only says whether
these words are in that text.

## Where it comes from

Super Editor's annotation anchors (`quote`, `prefix`, `suffix`), Super Chat's `citations` card (`snippet`, `locator`) and
the quote checks of products built on them each had their own version of "is this sentence really in the source". This is
the common part.
