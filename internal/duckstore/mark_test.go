package duckstore

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// The SQL forms of envOf and isTestMark over the stored columns, which the
// tests hold the Go forms to.

// testKeysSQL is isTestRecord over the attributes column: the SQL form of
// its key list, testMarkKeys, written out.
const testKeysSQL = `coalesce(len(list_filter(json_keys(attributes), lambda k: starts_with(k, 'test.') OR starts_with(k, 'otel.resource.test.') OR k IN ('gh.job_id', 'otel.resource.gh.job_id', 'gh.run_attempt', 'otel.resource.gh.run_attempt', 'gh.artifact_id', 'otel.resource.gh.artifact_id', 'loghorn.test', 'otel.resource.loghorn.test'))) > 0, false)`

// envSQL is _env as SQL computes it (envOf is the Go form):
// "<cloud.provider or local>/<deployment.environment.name or dev>". The
// provider is read from attributes, resource first, strings only
// (attrIdentitySQL); the environment from its promoted column. Both are used
// as received.
var envSQL = "coalesce(" + attrIdentitySQL(record.AttrCloudProvider) + `, 'local') || '/' || coalesce(nullif("deployment.environment.name", ''), 'dev')`

// markSQL is isTestMark over the stored columns: a test.* key, or the
// environment named test.
const markSQL = "(" + testKeysSQL + ` OR coalesce("deployment.environment.name" = 'test', false))`

// markCase is a record's attributes and the _env and _test stored for it.
type markCase struct {
	name   string
	fields map[string]any
	env    string
	test   bool
}

// markCases are the shapes envOf/envSQL and isTestMark/markSQL must agree
// on: a test key, the environment named test, a resource provider and
// environment, a record-level provider, empty values, a name holding '/',
// the sender's own "local", an app's own test key, and the GitHub import's keys
// (presence marks a test, not a value; the run ID alone does not).
func markCases() []markCase {
	return []markCase{
		{"r1", map[string]any{"test.case.name": "T"}, "local/dev", true},
		{"r2", map[string]any{"otel.resource.deployment.environment.name": "test"}, "local/test", true},
		{"r3", map[string]any{"otel.resource.cloud.provider": "gcp", "otel.resource.deployment.environment.name": "staging"}, "gcp/staging", false},
		{"r4", map[string]any{"cloud.provider": "aws"}, "aws/dev", false},
		{"r5", map[string]any{"otel.resource.cloud.provider": "", "deployment.environment.name": ""}, "local/dev", false},
		{"r6", map[string]any{"otel.resource.deployment.environment.name": "a/b"}, "local/a/b", false},
		{"r7", map[string]any{"otel.resource.deployment.environment.name": "local"}, "local/local", false},
		{"r8", map[string]any{"shop.test.file": "x"}, "local/dev", false},
		{"r9", map[string]any{"gh.job_id": "11"}, "local/dev", true},
		{"r10", map[string]any{"otel.resource.gh.run_attempt": "2"}, "local/dev", true},
		{"r11", map[string]any{"loghorn.test": "false"}, "local/dev", true},
		{"r12", map[string]any{"cicd.pipeline.run.id": "900"}, "local/dev", false},
		{"r13", map[string]any{"gh.artifact_id": "7"}, "local/dev", true},
		{"r14", map[string]any{"otel.resource.gh.artifact_id": nil}, "local/dev", true},
		{"r15", map[string]any{"otel.resource.gh.artifact_name": "x"}, "local/dev", false},
	}
}

// markRecs are the cases as records of app shop, from seq base+1, timed.
func markRecs(base int) []record.Record {
	var out []record.Record
	for i, c := range markCases() {
		out = append(out, record.Record{
			Seq: base + i + 1, AppKey: "shop", Time: time.Date(2025, 11, 20, 10, 0, i, 0, time.UTC),
			Fields: c.fields, Raw: []byte(fmt.Sprintf("mark %s", c.name)),
		})
	}
	return out
}

// TestEnvOfMatchesSQL: for each mark case, and a provider that is a number,
// envOf and isTestMark equal envSQL and markSQL over the row row() writes
// for the record.
func TestEnvOfMatchesSQL(t *testing.T) {
	e := rawEngine(t)
	cases := append(markCases(), markCase{"num", map[string]any{"otel.resource.cloud.provider": json.Number("7")}, "local/dev", false})
	for i, c := range cases {
		tbl := fmt.Sprintf("envcase%d", i)
		if err := e.exec(tableDDL("memory.main." + tbl)); err != nil {
			t.Fatal(err)
		}
		rec := record.Record{Seq: i + 1, AppKey: "shop", Time: time.Date(2025, 11, 20, 10, 0, 0, 0, time.UTC), Fields: c.fields, Raw: []byte("x")}
		if err := e.appendTo(e.wc, "memory", tbl, []record.Record{rec}, []bool{false}); err != nil {
			t.Fatal(err)
		}
		var env string
		var mark bool
		if err := e.wc.QueryRowContext(bg, "SELECT "+envSQL+", "+markSQL+" FROM memory.main."+tbl).Scan(&env, &mark); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := envOf(rec); got != env || got != c.env {
			t.Errorf("%s: SQL %q, envOf %q, want %q", c.name, env, got, c.env)
		}
		if got := isTestMark(rec); got != mark || got != c.test {
			t.Errorf("%s: markSQL %v, isTestMark %v, want %v", c.name, mark, got, c.test)
		}
	}
}

// TestCheckStoredTest: checkStored fails on a row whose _test is NULL.
func TestCheckStoredTest(t *testing.T) {
	e, err := OpenMemory(config.Input{}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	addSync(t, e, markRecs(archDay<<32)...)
	if err := e.checkStored("SELECT * FROM all_records"); err != nil {
		t.Fatalf("checkStored on the written rows: %v", err)
	}
	if _, err := e.DB().Exec("UPDATE " + e.mem.ref() + " SET _test = NULL WHERE _id = (SELECT min(_id) FROM " + e.mem.ref() + ")"); err != nil {
		t.Fatal(err)
	}
	err = e.checkStored("SELECT * FROM all_records")
	if err == nil || !strings.Contains(err.Error(), "rows with _test NULL") {
		t.Errorf("checkStored after _test NULL: %v", err)
	}
}
