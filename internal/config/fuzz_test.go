package config_test

import (
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/config"
)

// FuzzParse: no content of a config file makes Parse panic.
func FuzzParse(f *testing.F) {
	f.Add([]byte(""))
	f.Add([]byte("connection:\n  dsn: clickhouse://u@h:9000/db\n  password: ${P}\n"))
	f.Add([]byte("layers:\n  standard: recommended\n  other_databases: {\"s.*\": raw}\nx-a: &a 1\nvars: {a: *a}\n"))
	f.Add([]byte("rules: {naming: {level: warning, params: {table: '^[a-z]+$'}}}\nlock: {ttl: 2m}\n"))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = config.Parse(data, env(map[string]string{"P": "x"}))
	})
}

// FuzzDSNPassword: the password of a DSN is in no error about the DSN, whatever the
// DSN around it (generalises TestDSNErrorHidesPassword).
func FuzzDSNPassword(f *testing.F) {
	f.Add("", "@h:9000/db")
	f.Add("%zz", "@h:9000/db")
	f.Add("", "@h:bad/db?dial_timeout=x")
	f.Add("", "@[h:9000/db")
	f.Add("", "@h:9000")
	f.Fuzz(func(t *testing.T, inPassword, after string) {
		const before = "clickhouse://u:"
		const secret = "Zq7mark7qZ"
		if strings.Contains(inPassword+after, secret[:4]) {
			return
		}
		dsn := before + secret + inPassword + after
		_, err := (&config.Connection{DSN: dsn}).ClickHouseOptions("")
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Fatalf("%s: %v", dsn, err)
		}
	})
}
