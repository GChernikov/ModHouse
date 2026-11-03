package ddl

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

var (
	// Replicated engines lose their arguments: ZooKeeper path and replica name differ
	// between databases. The optional version argument of ReplicatedReplacingMergeTree
	// is stripped as well (known trade-off, as in the internal tool).
	replicatedArgsRe = regexp.MustCompile(`(?i)\b(Replicated\w*MergeTree)\s*\([^)]*\)`)
	whitespaceRe     = regexp.MustCompile(`\s+`)
	backtickDBRe     = regexp.MustCompile("`[^`]+`\\.`")
	escapedSpaceRe   = regexp.MustCompile(`\\[nt]`)
	// QUERY ' SELECT ...' → QUERY 'SELECT ...' after whitespace collapse.
	queryLeadingRe  = regexp.MustCompile(`(?i)\b((?:INVALIDATE_)?QUERY\s+') `)
	queryTrailingRe = regexp.MustCompile(` ('(?:\s+INVALIDATE_QUERY|\s*\)))`)
	dictSourceDBRe  = regexp.MustCompile(`(?i)\bDB\s+(?:currentDatabase\(\)|'[^']*')`)
	passwordRe      = regexp.MustCompile(`(?i)\bPASSWORD\s+'[^']*'`)
	definerRe       = regexp.MustCompile(`(?i)\s*\bDEFINER\s*=\s*\S+\s+SQL\s+SECURITY\s+DEFINER\b`)
)

// Normalise strips the parts of SHOW CREATE output that differ between equivalent
// schemas (docs/spec/TESTS_FORMAT.md, "DDL normalisation"); db is the database the DDL
// was read from.
//
//  1. database prefixes: `x`.`name`, db.name, `default`. / default.;
//  2. literal \n and \t, then all whitespace collapsed;
//  3. spaces at the edges of QUERY '...' / INVALIDATE_QUERY '...';
//  4. dictionary SOURCE(... DB ...) → DB '<db>';
//  5. arguments of replicated engines;
//  6. password values (PASSWORD '...') emptied;
//  7. DEFINER = <user> SQL SECURITY DEFINER, which ClickHouse adds with the creating
//     user and which therefore differs between environments.
func Normalise(ddl, db string) string {
	ddl = stripDBPrefix(ddl, db)
	ddl = escapedSpaceRe.ReplaceAllString(ddl, " ")
	ddl = whitespaceRe.ReplaceAllString(strings.TrimSpace(ddl), " ")
	ddl = queryLeadingRe.ReplaceAllString(ddl, "${1}")
	ddl = queryTrailingRe.ReplaceAllString(ddl, "$1")
	ddl = dictSourceDBRe.ReplaceAllString(ddl, "DB '<db>'")
	ddl = replicatedArgsRe.ReplaceAllString(ddl, "$1()")
	ddl = passwordRe.ReplaceAllString(ddl, "PASSWORD ''")
	ddl = definerRe.ReplaceAllString(ddl, "")

	return ddl
}

// stripDBPrefix removes qualifications with db and with default.
func stripDBPrefix(ddl, db string) string {
	ddl = backtickDBRe.ReplaceAllString(ddl, "`")
	for _, d := range []string{db, "default"} {
		if d == "" {
			continue
		}
		q := regexp.QuoteMeta(d)
		ddl = regexp.MustCompile("`"+q+"`\\.").ReplaceAllString(ddl, "")
		ddl = regexp.MustCompile(`(^|[^\w.])`+q+`\.`).ReplaceAllString(ddl, "$1")
	}

	return ddl
}

// Hash is the hex SHA-256 of normalised DDL, the ddl_sha256 of schema.lock.
func Hash(normalised string) string {
	sum := sha256.Sum256([]byte(normalised))

	return hex.EncodeToString(sum[:])
}
