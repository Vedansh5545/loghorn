// livesearch.js searches the lines of a LineBuffer: the text of its cells,
// literally and ignoring case. No DOM and no globals.

// lowerBound is the index of the first of a that is at least v.
export function lowerBound(a, v) {
  let lo = 0, hi = a.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (a[mid] < v) lo = mid + 1;
    else hi = mid;
  }
  return lo;
}

// LineSearch keeps which lines of buffer match. After the buffer changes, say
// so: dropped(n) for n lines gone from the front (and after any trim, even with
// 0), then added(n) for lines appended, or prepended(n). After its columns or
// cells change, run() again.
//
// Matches are kept as positions, index + #base, which a line keeps while others
// come and go. #matches holds every match in [#base, #next), ascending; lines
// from #next on are not searched yet.
export class LineSearch {
  #buffer;
  #re = null;
  #matches = [];
  #base = 0;
  #next = 0;
  #pass = 0;

  constructor(buffer) {
    this.#buffer = buffer;
  }

  // set takes the text to find; "" matches nothing. run does the searching.
  set(text) {
    this.#re = text ? new RegExp(text.replace(/[\\^$.*+?()[\]{}|]/g, "\\$&"), "iu") : null;
    this.#restart();
  }

  #restart() {
    this.#pass++;
    this.#matches = [];
    this.#next = this.#base;
  }

  #hits(i) {
    const line = this.#buffer.at(i);
    return !!this.#re && line.notice === undefined && line.cells.some((c) => this.#re.test(c));
  }

  #scan(from, to, out) {
    for (let i = from; i < to; i++) {
      if (this.#hits(i)) out.push(i + this.#base);
    }
  }

  // run searches the buffer anew, yielding after each slice of lines so the
  // caller can give the frame back. A later set or run ends it.
  *run({ slice = 5000 } = {}) {
    this.#restart();
    const pass = this.#pass;
    while (pass === this.#pass && this.#next < this.#base + this.#buffer.length) {
      const from = this.#next - this.#base;
      const to = Math.min(from + slice, this.#buffer.length);
      this.#scan(from, to, this.#matches);
      this.#next = to + this.#base;
      yield;
    }
  }

  added(n) {
    const length = this.#buffer.length;
    // A pass that has not reached these lines yet will find them itself.
    if (this.#next < this.#base + length - n) return;
    this.#scan(this.#next - this.#base, length, this.#matches);
    this.#next = this.#base + length;
  }

  dropped(n) {
    this.#base += n;
    const end = this.#base + this.#buffer.length;
    const from = lowerBound(this.#matches, this.#base);
    const to = lowerBound(this.#matches, end);
    if (from > 0 || to < this.#matches.length) this.#matches = this.#matches.slice(from, to);
    this.#next = Math.min(Math.max(this.#next, this.#base), end);
  }

  prepended(n) {
    this.#base -= n;
    const found = [];
    this.#scan(0, n, found);
    if (found.length) this.#matches = found.concat(this.#matches);
  }

  get count() {
    return this.#matches.length;
  }

  matches(i) {
    const at = i + this.#base;
    return this.#matches[lowerBound(this.#matches, at)] === at;
  }

  // before is how many matches lie before buffer index i.
  before(i) {
    return lowerBound(this.#matches, i + this.#base);
  }

  // nth is the buffer index of the kth match, or -1.
  nth(k) {
    const at = this.#matches[k];
    return at === undefined ? -1 : at - this.#base;
  }

  // next is the index of the match after from (dir 1) or before it (dir -1),
  // wrapping at the ends; -1 when nothing matches.
  next(from, dir) {
    const n = this.#matches.length;
    if (!n) return -1;
    const at = from + this.#base;
    const k = dir > 0 ? lowerBound(this.#matches, at + 1) : lowerBound(this.#matches, at) - 1;
    return this.#matches[(k + n) % n] - this.#base;
  }
}
