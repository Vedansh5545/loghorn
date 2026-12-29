// livebuf.js holds the lines of the Live view: the text of the visible columns
// only, oldest first, within a limit of lines and of bytes. No DOM and no
// globals, so node can test it.

export const MAX_LINES = 50000, MAX_BYTES = 100 * 1024 * 1024, MAX_CELL = 2048;

// What a cell must not hold as it is: line breaks, control characters, bidi
// marks and lone surrogates (with the u flag, a paired one is not matched).
const UNSAFE = /\r\n|[\r\n\u2028\u2029]|[\x00-\x1f\x7f-\x9f\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]|\p{Surrogate}/gu;
const BREAK = /^[\r\n\u2028\u2029]/;

// cutAt is the length of s's first n characters, in UTF-16 units.
function cutAt(s, n) {
  let at = 0;
  for (let i = 0; i < n && at < s.length; i++) at += s.codePointAt(at) > 0xffff ? 2 : 1;
  return at;
}

// cellText is s as one line of inert text, at most MAX_CELL characters and then
// "…". A tab, which indents stack traces, becomes one space. The cut is decided
// from s as it came: serve marks a cut cell only by sending one character too
// many, which collapsing CRLF could hide.
export function cellText(s) {
  let tail = "";
  if (s.length > MAX_CELL) {
    const end = cutAt(s, MAX_CELL);
    if (end < s.length) {
      s = s.slice(0, end);
      tail = "…";
    }
  }
  return s.replace(UNSAFE, (m) => (m === "\t" ? " " : BREAK.test(m) ? "⏎" : "\ufffd")) + tail;
}

const WIDE = /[^\x00-\xff]/;
const textBytes = (s) => 16 + s.length * (WIDE.test(s) ? 2 : 1);

function sizeOf(line) {
  if (line.notice !== undefined) return textBytes(line.notice);
  let n = 0;
  for (const c of line.cells) n += textBytes(c);
  return n;
}

// LineBuffer is the held lines. A line is { id, cells, bad, sev } or a notice
// { id, notice }. Ids never decrease along the buffer: a notice borrows the id
// of the record line next to it.
export class LineBuffer {
  #items = [];
  #head = 0; // items before it are dropped; compacted now and then
  #bytes = 0;
  #columns;

  constructor(columns, { maxLines = MAX_LINES, maxBytes = MAX_BYTES } = {}) {
    this.#columns = columns.slice();
    this.maxLines = maxLines;
    this.maxBytes = maxBytes;
  }

  get length() { return this.#items.length - this.#head; }
  get bytes() { return this.#bytes; }
  get columns() { return this.#columns.slice(); }
  // The ids of the oldest and newest record lines; 0 when there is none.
  get firstId() {
    for (let i = this.#head; i < this.#items.length; i++) {
      if (this.#items[i].notice === undefined) return this.#items[i].id;
    }
    return 0;
  }
  get lastId() {
    for (let i = this.#items.length - 1; i >= this.#head; i--) {
      if (this.#items[i].notice === undefined) return this.#items[i].id;
    }
    return 0;
  }

  at(i) {
    return i >= 0 && i < this.length ? this.#items[this.#head + i] : undefined;
  }

  // indexOf is the index of the record line with id, or -1.
  indexOf(id) {
    let lo = this.#head, hi = this.#items.length;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (this.#items[mid].id < id) lo = mid + 1;
      else hi = mid;
    }
    for (let i = lo; i < this.#items.length && this.#items[i].id === id; i++) {
      if (this.#items[i].notice === undefined) return i - this.#head;
    }
    return -1;
  }

  #measure(line) {
    line.size = sizeOf(line);
    this.#bytes += line.size;
  }

  // #number gives the notices added before any line was held the id of the
  // lines now coming next to them, so that ids keep ascending.
  #number(id) {
    for (let i = this.#head; i < this.#items.length && this.#items[i].id === 0; i++) this.#items[i].id = id;
  }

  #dropFront() {
    this.#bytes -= this.#items[this.#head].size;
    this.#items[this.#head++] = null;
    if (this.#head > 1024 && this.#head * 2 > this.#items.length) {
      this.#items = this.#items.slice(this.#head);
      this.#head = 0;
    }
  }

  // append adds newer lines and drops the oldest over the limits, unless hold.
  // added counts the new lines still held, dropped the older ones that went.
  append(lines, { hold = false } = {}) {
    const before = this.length;
    if (lines.length) this.#number(lines[0].id);
    for (const line of lines) {
      this.#measure(line);
      this.#items.push(line);
    }
    let gone = 0;
    while (!hold && this.length && (this.length > this.maxLines || this.#bytes > this.maxBytes)) {
      this.#dropFront();
      gone++;
    }
    const dropped = Math.min(gone, before);
    return { added: lines.length - (gone - dropped), dropped };
  }

  // prepend adds older lines: the newest of them that fit, and full once no
  // more will. A notice takes no notice of the byte limit: a gap must show.
  prepend(lines) {
    let room = this.maxLines - this.length;
    let from = lines.length;
    while (from > 0 && room > 0) {
      const line = lines[from - 1];
      const size = sizeOf(line);
      if (line.notice === undefined && this.#bytes + size > this.maxBytes) break;
      line.size = size;
      this.#bytes += size;
      room--;
      from--;
    }
    const added = lines.length - from;
    if (added) this.#number(lines[lines.length - 1].id);
    if (added <= this.#head) {
      this.#head -= added;
      for (let i = 0; i < added; i++) this.#items[this.#head + i] = lines[from + i];
    } else {
      this.#items = lines.slice(from).concat(this.#items.slice(this.#head));
      this.#head = 0;
    }
    return { added, full: from > 0 || room <= 0 || this.#bytes >= this.maxBytes };
  }

  // notice adds a notice line after the newest. It drops nothing; the next
  // append brings the buffer back within its limits.
  notice(text) {
    const line = { id: this.at(this.length - 1)?.id ?? 0, notice: text };
    this.#measure(line);
    this.#items.push(line);
  }

  addColumn(path) {
    this.setColumns([...this.#columns, path]);
  }

  removeColumn(path) {
    this.setColumns(this.#columns.filter((p) => p !== path));
  }

  // setColumns reorders, drops and adds columns, and returns the added paths:
  // their cells are "" until fillColumn gives them.
  setColumns(paths) {
    const from = paths.map((p) => this.#columns.indexOf(p));
    for (let i = this.#head; i < this.#items.length; i++) {
      const line = this.#items[i];
      if (line.notice !== undefined) continue;
      const { cells, bad } = line;
      line.cells = from.map((j) => (j < 0 ? "" : cells[j]));
      if (bad) {
        const moved = [];
        from.forEach((j, k) => { if (bad.includes(j)) moved.push(k); });
        line.bad = moved.length ? moved : null;
      }
      this.#bytes -= line.size;
      this.#measure(line);
    }
    const added = paths.filter((p, i) => from[i] < 0);
    this.#columns = paths.slice();
    return added;
  }

  // fillColumn sets path's cell of the held lines from rows
  // [[id, text, bad, sev]]. bad and sev may be left out: bad marks a value that
  // didn't fit its type, sev is the line's severity number, which comes only
  // with severity_text.
  fillColumn(path, rows) {
    const col = this.#columns.indexOf(path);
    if (col < 0) return;
    for (const [id, text, bad, sev] of rows) {
      const i = this.indexOf(id);
      if (i < 0) continue;
      const line = this.at(i);
      line.cells[col] = text;
      if (sev) line.sev = sev;
      if (bad && !line.bad?.includes(col)) line.bad = [...(line.bad ?? []), col];
      this.#bytes -= line.size;
      this.#measure(line);
    }
  }

  // trim brings bytes within the limit by dropping from the end farther from
  // the line at anchorIndex, never a visible one (visible is { first, last },
  // indexes, last included). It returns how many went from each end.
  trim(anchorIndex, visible) {
    let anchor = anchorIndex, { first, last } = visible;
    let front = 0, back = 0;
    while (this.#bytes > this.maxBytes) {
      const end = this.length - 1;
      const canFront = first > 0 && anchor > 0;
      const canBack = last < end && anchor < end;
      if (canFront && (!canBack || anchor >= end - anchor)) {
        this.#dropFront();
        front++;
        anchor--;
        first--;
        last--;
      } else if (canBack) {
        this.#bytes -= this.#items.pop().size;
        back++;
      } else break;
    }
    return { front, back };
  }

  clear() {
    this.#items = [];
    this.#head = 0;
    this.#bytes = 0;
  }
}
