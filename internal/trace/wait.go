package trace

// Waits returns, for each span of t (keyed by Node.ID), how long it waited
// to start: its StartMs minus the latest of its parent's StartMs (0, the
// trace start, at the top level) and the end of every span sibling before
// it in Nodes order, floored at 0. Logs, events and placeholders have no
// entry.
func Waits(t *Trace) map[string]float64 {
	start := make(map[string]float64, len(t.Nodes))
	for _, n := range t.Nodes {
		start[n.ID] = n.StartMs
	}
	latest := map[string]float64{} // parent ID -> latest end of the spans seen so far
	seen := map[string]bool{}
	waits := map[string]float64{}
	for _, n := range t.Nodes {
		if n.Kind != KindSpan {
			continue
		}
		from := 0.0
		if n.Parent != "" {
			from = start[n.Parent]
		}
		if seen[n.Parent] && latest[n.Parent] > from {
			from = latest[n.Parent]
		}
		w := n.StartMs - from
		if w < 0 {
			w = 0
		}
		waits[n.ID] = w
		end := n.StartMs + n.DurationMs
		if !seen[n.Parent] || end > latest[n.Parent] {
			latest[n.Parent] = end
			seen[n.Parent] = true
		}
	}
	return waits
}
