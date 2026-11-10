//go:build integration && cross

package modhouse_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/internal/chtest"
)

// TestCrossVersionLock (docs/ROADMAP.md, H6): schema.lock written by schema refresh on
// one version of ClickHouse is compared by adopt (CheckSchemaLock, no scratch database)
// on every other version: equal objects pass, a real difference (a column type) is a
// diff. Objects with secrets, which one release shows and a later one hides (a Kafka
// SASL password, credentials in a URL, s3 keys: docs/research/SOURCE_INSIGHTS.md, A4),
// are equal across releases. MODHOUSE_TEST_CROSS_DSNS lists single servers of different
// versions (`make test-cross`).
func TestCrossVersionLock(t *testing.T) {
	dsns := strings.Fields(os.Getenv("MODHOUSE_TEST_CROSS_DSNS"))
	if len(dsns) < 2 {
		t.Skip("MODHOUSE_TEST_CROSS_DSNS needs two servers or more: `make test-cross`")
	}
	ctx := context.Background()
	zoo := func(env chtest.Env) fstest.MapFS {
		fsys := zooFS(env)
		fsys["z/schema/k_sasl.sql"] = file("CREATE TABLE IF NOT EXISTS k_sasl (a UInt8) ENGINE = Kafka SETTINGS " +
			"kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = 'sasl', kafka_group_name = 'sasl', " +
			"kafka_format = 'JSONEachRow', kafka_security_protocol = 'sasl_plaintext', kafka_sasl_mechanism = 'PLAIN', " +
			"kafka_sasl_username = 'u', kafka_sasl_password = 'kafka-secret'")
		fsys["z/schema/u_cred.sql"] = file("CREATE TABLE IF NOT EXISTS u_cred (a UInt8) " +
			"ENGINE = URL('https://user:url-secret@example.com/x.csv', CSV)")
		fsys["z/schema/s3_cred.sql"] = file("CREATE TABLE IF NOT EXISTS s3_cred (a UInt8) " +
			"ENGINE = S3('https://bucket.s3.amazonaws.com/x.csv', 'AKIDEXAMPLE', 's3-secret', 'CSV')")

		return fsys
	}
	type server struct {
		env     chtest.Env
		version string
		lock    *fstest.MapFile
	}
	servers := make([]*server, len(dsns))
	var wg sync.WaitGroup
	for i, dsn := range dsns {
		s := &server{env: chtest.Env{DSN: dsn, Topology: "single", Cluster: "modhouse"}}
		servers[i] = s
		db := chtest.Database(t, s.env)
		if err := db.QueryRowContext(ctx, "SELECT version()").Scan(&s.version); err != nil {
			t.Fatal(err)
		}
		eng := shopEngine(t, s.env, db, zoo(s.env))
		wg.Go(func() {
			d, err := one(eng.RefreshSchemas(ctx, modhouse.Modules("z")))
			if err != nil {
				t.Errorf("schema refresh on %s: %v", s.version, err)

				return
			}
			s.lock = file(string(d.Lock.Marshal()))
		})
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}

	for _, c := range servers {
		t.Run(c.version, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			db := chtest.Database(t, c.env)
			own := zoo(c.env)
			own["z/schema.lock"] = c.lock
			if _, err := shopEngine(t, c.env, db, own).Install(ctx); err != nil {
				t.Fatal(err)
			}
			check := func(lock *fstest.MapFile) error {
				fsys := maps.Clone(zoo(c.env))
				fsys["z/schema.lock"] = lock

				return shopEngine(t, c.env, db, fsys).CheckSchemaLock(ctx) //nolint:contextcheck // the engine lives as long as the test
			}
			for _, w := range servers {
				if err := check(w.lock); err != nil {
					t.Errorf("schema.lock written on %s, adopt on %s: %v", w.version, c.version, err)
				}
			}

			// A real difference is still one: a column type changed in the lock.
			for _, w := range servers {
				changed := strings.Replace(string(w.lock.Data), "`rate` Float64", "`rate` Float32", 1)
				var lockErr *modhouse.SchemaLockError
				err := check(file(changed))
				if !errors.As(err, &lockErr) || len(lockErr.Diffs) != 1 || lockErr.Diffs[0].Object != "z/out" ||
					!strings.Contains(lockErr.Diffs[0].Diff, "`rate` Float32") ||
					!strings.Contains(lockErr.Diffs[0].Diff, "`rate` Float64") {
					t.Errorf("schema.lock written on %s with a changed column type, adopt on %s: want a diff of "+
						"z/out, got %v", w.version, c.version, err)
				}
			}
		})
	}
}
