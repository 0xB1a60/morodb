package extendedsqlite

import (
	"fmt"
	"net/url"
)

const (
	IntegrityCheckOk = "ok"
)

// FileURI returns the path as a SQLite "file:" URI, SQLite decodes the escaped characters back to the original path.
// Single quotes are escaped as well, so the result can be placed inside a single-quoted SQL string
func FileURI(filePath string) string {
	return "file:" + (&url.URL{Path: filePath}).EscapedPath()
}

func ExecuteFromAttachedDatabase(filePath string, sql string) string {
	return fmt.Sprintf(`ATTACH '%s' AS other;

%s

DETACH other;`, FileURI(filePath), sql)
}
