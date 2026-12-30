# Several Values in a Filter Row: Design

**Status:** approved 2026-12-29.

## Why

A filter row is a field, an operator and a value. To match one of several values the
user had to use `in`, or press "+ or" under a row and pick the field and operator again.
`contains` had only the second way. The rule should be one sentence: **rows are ANDed;
several values in one row are ORed.**

## Rules

| Operators | Values | Meaning | SQL |
|---|---|---|---|
| `=` | several | any of them | `=`, `IN (…)` |
| `!=` | several | none of them | `<>`, `NOT IN (…)` |
| `contains`, `starts-with`, `like` | several | any of them | ORed matches |
| `not-contains`, `not-like` | several | none of them | the ORed matches, negated |
| `<` `<=` `>` `>=`, `regex` | one | as before | |
| `empty`, `not-empty` | none | as before | |

- A boolean or timestamp field takes one value in `=` and `!=`. Integer, float,
  duration and string fields take several.
- An empty field still matches `!=`, `not-contains` and `not-like`.
- `starts-with` ignores case, as `contains` does. `like` and `not-like` are SQL's `LIKE`:
  case-sensitive, over the whole value, `%` and `_` as wildcards, `\` before a literal
  one. A pattern ending in a lone `\` is refused with a message.
- `starts-with`, `like` and `not-like` are for string fields. JSON fields keep
  `contains`, `not-contains` and `regex`.
- `in` and `not-in` leave the menu. They stay readable everywhere a query comes in
  (API, page URL, saved favorite, the browser's remembered query) and mean `=` and `!=`.
  What loghorn writes uses `=` and `!=`.

## The page

- A row whose operator takes several values shows them as tags with a text box.
  Enter adds the text as a value and runs the query, as Enter does in every box. Apply
  takes text not added yet. A comma is part of the value, and spaces are kept.
- Suggestions of values from the results show only for `=` and `!=`, while the box has
  the focus.
- Operators read with a space ("starts with", "not like"); the stored name has a hyphen.
- "+ or" is gone. A filter with alternatives on other fields (built-in favorites such as
  Server · HTTP, and saved ones) keeps working: its "or" rows show as text and can be
  removed, not edited.
- The Trace view's trace_id row is unchanged.

## Approaches

- **Longer value lists for the operators (chosen).** One filter stays one row in the
  page, the URL and the saved file.
- **The page expands several values into `or` alternatives.** Less work in serve, but
  clumsy URLs, and "none of them" can't be said with alternatives.
- **Remove alternatives from the engine too.** Simplest, but four built-in favorites
  match either of two fields and would have to be split or match less.
