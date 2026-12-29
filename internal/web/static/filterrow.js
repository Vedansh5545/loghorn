// filterrow.js is the pure logic of the sidebar's filter rows: which operators
// take several values, how they read, and what an edit keeps. It knows nothing
// of the DOM; its tests are in internal/web/jstest/.

// takesMany reports whether op, under its current name (canonOp), takes several
// values on a field of type: Go's query.MultiValue, so change both. It doesn't
// say that op is valid for type; the schema's ops do.
export function takesMany(type, op) {
  switch (op) {
    case "=":
    case "!=":
      return type !== "bool" && type !== "timestamp";
    case "contains":
    case "not-contains":
    case "starts-with":
    case "like":
    case "not-like":
      return true;
  }
  return false;
}

// opLabel is an operator as the page shows it: "not-like" is "not like".
export const opLabel = (op) => op.replaceAll("-", " ");

// withPending is tags plus the text typed in their box, exactly as typed,
// unless it is empty or already one of them.
export function withPending(tags, text) {
  return text === "" || tags.includes(text) ? tags.slice() : [...tags, text];
}

// carryValues is a row's values after its operator changed to one that takes
// several (many: a value becomes the only tag) or one (the first tag becomes
// the value).
export function carryValues(tags, value, many) {
  if (many) return { tags: value === "" ? [] : [value], value: "" };
  return { tags: [], value: tags[0] ?? "" };
}

// filterWords is one filter as text, field operator values, without its
// alternatives.
export function filterWords(f) {
  const values = Array.isArray(f.values) ? f.values.join(", ") : "";
  return [f.field, opLabel(String(f.op ?? "")), values].filter((s) => s !== "").join(" ");
}
