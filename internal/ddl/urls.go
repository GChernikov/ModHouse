package ddl

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// urlKey keys the markers of hideURLs: random for each process, so that a marker says
// nothing of its URL outside the process that made it.
var urlKey = func() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b)

	return b
}()

// hideURLs returns ddl with the literal at each place whose value is a URL
// (sqlfile.URLPlaces) replaced by a marker literal, and the text each marker stands for:
// the URL with the password of its userinfo hidden (maskPassword), quoted as the server
// formats a literal. Every text the server formats or explains goes through it (format,
// explainAST): the server never sees a URL, which may hold a secret it would log
// (releases before 26.10 show it, and no release hides a token in a query). The marker
// is derived from that text, so two URLs that differ have different markers: EXPLAIN AST
// still tells them apart. A marker occurs nowhere in ddl.
func hideURLs(ddl string) (string, map[string]string, error) {
    places,err:=urlPlacesChecked(ddl)
    if err!=nil{return "",nil,err}
    if len(places)==0{return ddl,nil,nil}
	prefix := "modhouse_url_"
	for strings.Contains(ddl, prefix) {
		prefix += "x_"
	}
	markers := make(map[string]string, len(places))
	edits := make([]edit, 0, len(places))
	for _, p := range places {
		v := ddl[p.Off:p.End]
		if !strings.HasPrefix(v, "'") {
			continue
		}
		text := sqlfile.QuoteString(maskPassword(sqlfile.Unquote(v)))
		mac := hmac.New(sha256.New, urlKey)
		mac.Write([]byte(text))
		marker := sqlfile.QuoteString(prefix + hex.EncodeToString(mac.Sum(nil))[:32])
		markers[marker] = text
		edits = append(edits, edit{p.Off, p.End, marker})
	}
	slices.SortFunc(edits, func(a, b edit) int { return a.off - b.off })

	return apply(ddl, edits), markers, nil
}

// maskPassword returns url with the password of its userinfo (scheme://user:password@)
// written [HIDDEN], as 26.10 shows it: where a URL points does not depend on it. The
// rest (scheme, user, host, path, query) stays, so that two URLs compare in full.
func maskPassword(url string) string {
	scheme := strings.Index(url, "://")
	if scheme < 0 {
		return url
	}
	start := scheme + 3
	end := len(url)
	if i := strings.IndexAny(url[start:], "/?#"); i >= 0 {
		end = start + i
	}
	at := strings.LastIndexByte(url[start:end], '@')
	if at < 0 {
		return url
	}
	colon := strings.IndexByte(url[start:start+at], ':')
	if colon < 0 {
		return url
	}

	return url[:start+colon+1] + hidden + url[start+at:]
}

// ShowURLs returns ddl as modhouse shows it to a person (a diff, its Source and Target):
// the query of each URL at a place (sqlfile.URLPlaces) written [HIDDEN:tag], tag derived
// from the query with the key of the process. A token in a query reaches no terminal and
// no log of a CI; two queries that differ still show different tags.
func ShowURLs(ddl string) string {
    if ddl==""{return ""}
    places,err:=urlPlacesChecked(ddl)
    if err!=nil{return "[DDL hidden: URL inspection failed]"}
    var edits []edit
    for _, p := range places {
		v := ddl[p.Off:p.End]
		if !strings.HasPrefix(v, "'") {
			continue
		}
		url := sqlfile.Unquote(v)
		q := strings.IndexByte(url, '?')
		if q < 0 {
			continue
		}
		mac := hmac.New(sha256.New, urlKey)
		mac.Write([]byte(url[q:]))
		shown := url[:q+1] + "[HIDDEN:" + hex.EncodeToString(mac.Sum(nil))[:8] + "]"
		edits = append(edits, edit{p.Off, p.End, sqlfile.QuoteString(shown)})
	}
	slices.SortFunc(edits, func(a, b edit) int { return a.off - b.off })

	return apply(ddl, edits)
}

// Only an inspected statement may reach the remote formatter. No legacy
// fallback, and no raw SQL in errors. Role classification is unchanged.
func urlPlacesChecked(text string)([]sqlfile.Place,error){
 sts:=sqlfile.Statements(text)
 if len(sts)!=1{return nil,fmt.Errorf("cannot verify URL locations in DDL")}
 in,err:=sqlfile.InspectAST(sts[0],text)
 if err!=nil{
  // An older server may accept a statement the newer grammar removed (LIVE
  // VIEW). A statement without any string-delimiter, escape, template or URL
  // syntax has no literal URL to mask. Keep this deliberately conservative:
  // do not attempt to classify an unsupported statement containing literals.
  if !strings.ContainsAny(text, "'\"$\\?") && !strings.Contains(text,"://"){return nil,nil}
  return nil,fmt.Errorf("cannot verify URL locations in DDL")
 }
 var out []sqlfile.Place
 for _,p:=range in.Places{if sqlfile.PlaceRole(in.Engine,p.Address).Kind==sqlfile.RoleURL{out=append(out,p)}}
 return out,nil
}
