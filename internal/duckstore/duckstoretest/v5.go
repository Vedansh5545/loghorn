package duckstoretest

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// V5Row is one stored record of a version 5 store. A zero Time is none.
type V5Row struct {
	ID              int64
	Time            time.Time
	Inherited       bool
	Source, App     string
	Severity        string // "" is NULL
	Attributes, Raw string // Attributes is a JSON object
	Test            bool
}

// v5Columns is the version 5 records table, written out: it must not follow
// the current one.
const v5Columns = `_id BIGINT, _time TIMESTAMP_NS, _time_inherited BOOLEAN, _source VARCHAR, _app_key VARCHAR,
	"service.name" VARCHAR, "service.namespace" VARCHAR, "service.instance.id" VARCHAR,
	"deployment.environment.name" VARCHAR, "process.pid" BIGINT, "otel.scope.name" VARCHAR,
	trace_id VARCHAR, span_id VARCHAR, parent_span_id VARCHAR, "span.kind" VARCHAR,
	severity VARCHAR, message VARCHAR, duration_ms DOUBLE, attributes JSON, _raw BLOB, _ts TIMESTAMPTZ,
	"vcs.repository.url.full" VARCHAR, "vcs.ref.head.name" VARCHAR, _env VARCHAR, _test BOOLEAN`

const v5Tables = `
CREATE TABLE f.main._fields (day INTEGER, app_key VARCHAR, source VARCHAR, path VARCHAR, n BIGINT, kinds INTEGER, PRIMARY KEY (day, app_key, source, path));
CREATE TABLE f.main._instances (kind VARCHAR, key VARCHAR, app_key VARCHAR, env_key VARCHAR NOT NULL, host VARCHAR, repo VARCHAR, branch VARCHAR, env VARCHAR, service VARCHAR, "commit" VARCHAR, pid BIGINT, run_value VARCHAR, day INTEGER, first_time TIMESTAMP_NS, last_time TIMESTAMP_NS, first_id BIGINT, last_id BIGINT, n BIGINT, test BOOLEAN DEFAULT false, test_run VARCHAR, PRIMARY KEY (kind, key, env_key));
CREATE TABLE f.main._meta (key VARCHAR PRIMARY KEY, value VARCHAR);
INSERT INTO f.main._meta VALUES ('schema_version', '5'), ('instances_config', 'instances 6');`

// WriteV5 writes dir's stored files as a version 5 loghorn left them: hot in
// the DuckDB file, and each of archives, by file name, in the archive folder.
// Of the columns copied from the attributes, only severity and message are
// filled. The run index is empty.
func WriteV5(dir string, hot []V5Row, archives map[string][]V5Row) (err error) {
	if err := os.MkdirAll(filepath.Join(dir, "duckdb-archive"), 0o700); err != nil {
		return err
	}
	db, err := sql.Open("duckdb", "")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if _, err := db.Exec("ATTACH " + lit(filepath.Join(dir, "loghorn.duckdb")) + " AS f; CREATE TABLE f.main.records (" + v5Columns + ");" + v5Tables); err != nil {
		return err
	}
	if err := insertV5(db, "f.main.records", hot); err != nil {
		return err
	}
	for name, rows := range archives {
		if _, err := db.Exec("CREATE OR REPLACE TABLE f.main.a (" + v5Columns + ")"); err != nil {
			return err
		}
		if err := insertV5(db, "f.main.a", rows); err != nil {
			return err
		}
		if _, err := db.Exec("COPY (SELECT * FROM f.main.a ORDER BY _time NULLS FIRST, _id) TO " + lit(filepath.Join(dir, "duckdb-archive", name)) +
			" (FORMAT parquet, COMPRESSION zstd, ROW_GROUP_SIZE 1024, KV_METADATA {'loghorn.schema_version': '5', 'loghorn.commit': " +
			lit(`{"gen":1,"files":["`+name+`"],"replaces":null}`) + "})"); err != nil {
			return err
		}
	}
	_, err = db.Exec("DROP TABLE IF EXISTS f.main.a; DETACH f")
	return err
}

// insertV5 adds rows to table, a table of f, and counts their fields.
func insertV5(db *sql.DB, table string, rows []V5Row) error {
	type jsonRow struct {
		ID                        int64
		NS                        *int64
		Inh, Test                 bool
		Src, App, Sev, Attrs, Raw string
	}
	for chunk := range slices.Chunk(rows, 500) {
		in := make([]jsonRow, len(chunk))
		for i, r := range chunk {
			in[i] = jsonRow{ID: r.ID, Inh: r.Inherited, Test: r.Test, Src: r.Source, App: r.App, Sev: r.Severity, Attrs: r.Attributes, Raw: r.Raw}
			if !r.Time.IsZero() {
				ns := r.Time.UnixNano()
				in[i].NS = &ns
			}
		}
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		if _, err := db.Exec(`INSERT INTO `+table+` SELECT r.ID, t, r.Inh, r.Src, r.App, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL,
			nullif(r.Sev, ''), CAST(r.Attrs AS JSON) ->> '$.message', NULL, CAST(r.Attrs AS JSON), encode(r.Raw), CAST(timezone('UTC', t) AS TIMESTAMPTZ), NULL, NULL, 'local/dev', r.Test
			FROM (SELECT r, make_timestamp_ns(r.NS) AS t FROM (SELECT unnest(from_json(?,
				'[{"ID":"BIGINT","NS":"BIGINT","Inh":"BOOLEAN","Test":"BOOLEAN","Src":"VARCHAR","App":"VARCHAR","Sev":"VARCHAR","Attrs":"VARCHAR","Raw":"VARCHAR"}]')) AS r))`, string(b)); err != nil {
			return err
		}
	}
	_, err := db.Exec(`INSERT INTO f.main._fields SELECT _id >> 32, _app_key, _source, path, count(*), 1
		FROM (SELECT _id, _app_key, _source, unnest(json_keys(attributes)) AS path FROM ` + table + `) GROUP BY ALL
		ON CONFLICT DO UPDATE SET n = n + excluded.n`)
	return err
}
