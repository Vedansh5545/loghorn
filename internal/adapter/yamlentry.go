package adapter

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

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
	// yamlKeyPairs is how many comparisons of two keys decoding may take: about
	// 0.1 s, one mapping of 8,000 keys.
	yamlKeyPairs = 32 << 20
)

var errYAMLRefused = errors.New("yaml: document repeats a key or costs too much to decode")

// DecodeYAML decodes the first document of rec. It refuses one that would
// write out far more than its size: an alias is a few bytes and stands for all
// of its anchor, so 80 KB could become 500 MB of fields. yaml.v3 limits how
// many values aliases make, not how long they are. It also refuses one with
// too many keys in a mapping, as yaml.v3 compares every two of them. The check
// comes before decoding, which does those comparisons and already copies some
// values (binary ones). Every key decodes to its text, whatever its type.
func DecodeYAML(rec []byte) (map[string]any, error) {
	// A record is stored trimmed; it must decode the same when read back.
	rec = bytes.TrimSpace(rec)
	var doc yaml.Node
	if err := yaml.Unmarshal(rec, &doc); err != nil {
		return nil, err
	}
	b := yamlBudget{growth: yamlGrowthBase + yamlGrowthRatio*len(rec), pairs: yamlKeyPairs, open: map[*yaml.Node]bool{}}
	if !b.afford(&doc, false) {
		return nil, errYAMLRefused
	}
	var obj map[string]any
	if err := doc.Decode(&obj); err != nil {
		return nil, err
	}
	return obj, nil
}

// yamlBudget is what decoding a document may still cost.
type yamlBudget struct {
	growth int                 // bytes written out beyond the document's own text
	pairs  int                 // comparisons of two keys
	open   map[*yaml.Node]bool // anchored nodes whose alias is being followed
}

// afford takes n's cost out of the budget and reports whether it fit,
// stopping at the first node that doesn't. Under an alias everything counts as
// growth; elsewhere only a float does, as 1e308 is written with all its
// digits.
func (b *yamlBudget) afford(n *yaml.Node, repeated bool) bool {
	if n.Kind == yaml.AliasNode {
		if b.open[n.Alias] {
			return false // it contains itself, which yaml.v3 refuses too
		}
		b.open[n.Alias] = true
		defer delete(b.open, n.Alias)
		return b.afford(n.Alias, true)
	}
	if n.Kind == yaml.ScalarNode {
		scalarText(n)
		b.growth -= floatGrowth(n)
	}
	if repeated {
		b.growth -= yamlNodeCost + len(n.Value)
	}
	if b.growth < 0 {
		return false
	}
	if n.Kind == yaml.MappingNode && !b.affordKeys(n) {
		return false
	}
	for _, c := range n.Content {
		if !b.afford(c, repeated) {
			return false
		}
	}
	if n.Kind == yaml.MappingNode {
		stringKeys(n)
	}
	return true
}

// stringKeys makes every key of n a string, its text, as yaml.v3 does for the
// document's own keys. Else a mapping with a key such as 1 or true decodes to a
// map[any]any, which is neither flattened nor JSON, and two spellings of one
// value (1 and 0x1) are one key. A key gets a new node: an alias elsewhere may
// stand for the old one's value. It comes after n's cost was taken, for which a
// key that is an alias counts as repeated.
func stringKeys(n *yaml.Node) {
	for i := 0; i < len(n.Content); i += 2 {
		k := n.Content[i]
		if k.Kind == yaml.AliasNode {
			k = k.Alias
		} else if k.Value == "<<" && k.ShortTag() == "!!merge" {
			continue
		}
		n.Content[i] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: scalarText(k), Line: k.Line, Column: k.Column}
	}
}

// affordKeys takes the comparisons of n's keys out of the budget. It also
// reports false for what yaml.v3 refuses at a high price: equal keys (an error
// text for every two) and a key that is no scalar (a panic in a merged
// mapping).
func (b *yamlBudget) affordKeys(n *yaml.Node) bool {
	seen := make(map[string]bool, min(len(n.Content)/2, 1<<10))
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if k.Kind == yaml.AliasNode {
			k = k.Alias // stringKeys puts its text here
		}
		// Long keys of one length may differ only at their end.
		b.pairs -= (len(n.Content)/2 - 1 - i/2) * (1 + len(k.Value)/64)
		if b.pairs < 0 {
			return false
		}
		if k.Kind != yaml.ScalarNode {
			return false
		}
		text := scalarText(k)
		if seen[text] {
			return false
		}
		seen[text] = true
	}
	return true
}

// scalarText returns the text of n, decoded when n is !!binary. Binary data
// that isn't UTF-8 becomes text in n itself, with U+FFFD for each bad byte as
// encoding/json does: DuckDB would refuse the whole record.
func scalarText(n *yaml.Node) string {
	if !strings.HasSuffix(n.Tag, "binary") || n.ShortTag() != "!!binary" {
		return n.Value
	}
	data, err := base64.StdEncoding.DecodeString(n.Value)
	if err != nil {
		return n.Value // decoding the document reports it
	}
	if utf8.Valid(data) {
		return string(data)
	}
	n.Tag, n.Value = "!!str", string([]rune(string(data)))
	return n.Value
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
