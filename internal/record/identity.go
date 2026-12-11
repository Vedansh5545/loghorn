package record

import (
	"net/url"
	"strings"
)

// Identity attributes loghorn stamps on a run's records: the machine, and the
// git checkout the run started in.
const (
	AttrHost   = "host.name"
	AttrRepo   = "vcs.repository.url.full"
	AttrBranch = "vcs.ref.head.name"
	AttrCommit = "vcs.ref.head.revision"
	// AttrCloudProvider is where a record ran: the first part of its _env.
	AttrCloudProvider = "cloud.provider"
)

// EnvDefault is the _env of a record that names neither its cloud.provider
// nor its deployment.environment.name. A record's _env is
// "<cloud.provider or local>/<deployment.environment.name or dev>", each read
// resource first and used as received (never split on '/').
const EnvDefault = "local/dev"

// Legacy environment keys: before schema version 5, _env was dev/test for a
// record that carried a test.* key and dev/app for any other. Links and
// remembered state that name them are read for one release.
const (
	EnvDevApp  = "dev/app"
	EnvDevTest = "dev/test"
)

// IdentityColumns are the identity attributes the table model (logs, spans)
// has a column for, in column order: promoted ones from their own columns,
// the others from the attributes, all read resource first. process.pid is a
// BIGINT, the rest VARCHAR.
var IdentityColumns = []string{
	"service.instance.id", "process.pid", "service.name", "deployment.environment.name",
	AttrHost, AttrRepo, AttrBranch, AttrCommit, RunIDField,
}

// Kinds of row in the store's instance index (duckstore._instances): a
// service.instance.id, a process.pid session, a run launch with neither, and
// a per-day group of records with no identity at all.
const (
	IndexInstance = "instance"
	IndexPid      = "pid"
	IndexLaunch   = "launch"
	IndexGroup    = "group"
)

// LaunchKey is the index key of a launch's records in one app and service:
// "launch:<id>", then the app and the service, each after a \x1f. One launch
// has a row per app and service because its captured lines join the child's
// app and service once the child's first OTLP arrives.
func LaunchKey(id, app, service string) string {
	return "launch:" + id + "\x1f" + app + "\x1f" + service
}

// LaunchID is the launch id in a LaunchKey.
func LaunchID(key string) string {
	id, _, _ := strings.Cut(strings.TrimPrefix(key, "launch:"), "\x1f")
	return id
}

// Identity returns the string value of attr in fields, read resource first as
// PromotedOf does: otel.resource.<attr>, else <attr>, else "". A value that is
// not a string, or is empty, counts as absent.
func Identity(fields map[string]any, attr string) string {
	for _, k := range []string{"otel.resource." + attr, attr} {
		if s, _ := fields[k].(string); s != "" {
			return s
		}
	}
	return ""
}

// RepoURL is the form of a git remote URL loghorn stores as AttrRepo: an
// http(s) or ssh URL loses its userinfo (a user or an access token), query
// and fragment. An scp-style address (git@host:path) or a local path is
// returned as it is. Everything that compares a checkout's repo with stored
// records must compute it with this.
func RepoURL(raw string) string {
	if !strings.Contains(raw, "://") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		// Unparseable: keep only scheme://host/path, cutting anything up to
		// the last '@' (a password may hold '/', '?' or '#'; a path's '@' is
		// lost) and anything after '?' or '#'.
		scheme, rest, _ := strings.Cut(raw, "://")
		if i := strings.LastIndex(rest, "@"); i >= 0 {
			rest = rest[i+1:]
		}
		if i := strings.IndexAny(rest, "?#"); i >= 0 {
			rest = rest[:i]
		}
		host, path, _ := strings.Cut(rest, "/")
		if path != "" {
			return scheme + "://" + host + "/" + path
		}
		return scheme + "://" + host
	}
	u.User = nil
	u.RawQuery, u.ForceQuery = "", false
	u.Fragment, u.RawFragment = "", ""
	return u.String()
}
