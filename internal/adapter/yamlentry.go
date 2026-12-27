package adapter

import (
	"bytes"
	"errors"
	"strconv"
	"strings"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/entry"
	"gopkg.in/yaml.v3"
)

// YAMLAdapter parses gcloud logging read's `--format=yaml` output: one
// LogEntry per document. ingest.Records already splits the stream into
// per-document records on the "---" separator between them, keeping each
// record's leading separator, so Detect only needs to check for that prefix.
// In carries the same field-naming and severity settings as LogEntryAdapter;
// a zero value behaves as "auto".
type YAMLAdapter struct{ In config.Input }

func (YAMLAdapter) Detect(rec []byte) bool {
	t := bytes.TrimSpace(rec)
	return len(t) >= 2 && t[0] == '-' && t[1] == '-'
}

func (a YAMLAdapter) Parse(rec []byte) (entry.Entry, error) {
	obj, err := DecodeYAML(rec)
	if err != nil {
		return entry.Entry{}, err
	}
	return fromLogEntryObject(rec, normalizeYAML(obj).(map[string]any), a.In), nil
}

const (
	// What a document may write out beyond its own text: yamlGrowthBase bytes
	// and yamlGrowthRatio for each byte of the document.
	yamlGrowthBase  = 8 << 10
	yamlGrowthRatio = 16
	// yamlNodeCost stands for the punctuation around a repeated value, and
	// makes a repeated empty one cost something.
	yamlNodeCost = 8
)

var errYAMLGrowth = errors.New("yaml: document repeats too much by alias")

// DecodeYAML decodes the first document of rec. It refuses one that would
// write out far more than its size: an alias is a few bytes and stands for all
// of its anchor, so 80 KB could become 500 MB of fields. yaml.v3 limits how
// many values aliases make, not how long they are. The check comes before
// decoding, which already copies some values (binary ones).
func DecodeYAML(rec []byte) (map[string]any, error) {
	// A record is stored trimmed; it must decode the same when read back.
	rec = bytes.TrimSpace(rec)
	var doc yaml.Node
	if err := yaml.Unmarshal(rec, &doc); err != nil {
		return nil, err
	}
	g := yamlGrowth{left: yamlGrowthBase + yamlGrowthRatio*len(rec), open: map[*yaml.Node]bool{}}
	if !g.afford(&doc, false) {
		return nil, errYAMLGrowth
	}
	var obj map[string]any
	if err := doc.Decode(&obj); err != nil {
		return nil, err
	}
	return obj, nil
}

// yamlGrowth counts what a document writes out beyond its own text.
type yamlGrowth struct {
	left int
	open map[*yaml.Node]bool // anchored nodes whose alias is being followed
}

// afford takes n's growth out of the budget and reports whether it fit,
// stopping at the first node that doesn't. Under an alias everything counts;
// elsewhere only a float does, as 1e308 is written with all its digits. A
// document without either always fits.
func (g *yamlGrowth) afford(n *yaml.Node, repeated bool) bool {
	if n.Kind == yaml.AliasNode {
		if g.open[n.Alias] {
			return false // it contains itself, which yaml.v3 refuses too
		}
		g.open[n.Alias] = true
		defer delete(g.open, n.Alias)
		return g.afford(n.Alias, true)
	}
	if repeated {
		g.left -= yamlNodeCost + len(n.Value)
	}
	if n.Kind == yaml.ScalarNode {
		g.left -= floatGrowth(n)
	}
	if g.left < 0 {
		return false
	}
	for _, c := range n.Content {
		if !g.afford(c, repeated) {
			return false
		}
	}
	return true
}

// floatGrowth is how much longer than its text a float with an exponent is
// written.
func floatGrowth(n *yaml.Node) int {
	// The length test spares long strings a look at their type.
	if len(n.Value) > 64 || !strings.ContainsAny(n.Value, "eE") || n.ShortTag() != "!!float" {
		return 0
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(n.Value, "_", ""), 64)
	if err != nil {
		return 0
	}
	return max(0, len(strconv.FormatFloat(f, 'f', -1, 64))-len(n.Value))
}

// normalizeYAML aligns yaml.v3's decoded types with encoding/json's, so every
// downstream consumer — HTTPStatus's type assertion, the detail pane's number
// colouring — treats an entry the same regardless of source format. Plain
// YAML integers decode as int (json.Unmarshal always produces float64);
// everything else already matches.
func normalizeYAML(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			t[k] = normalizeYAML(val)
		}
		return t
	case []any:
		for i, val := range t {
			t[i] = normalizeYAML(val)
		}
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case uint64:
		return float64(t)
	default:
		return v
	}
}
