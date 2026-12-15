package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// TestPortableNames: the variable of a place is the object and its role, upper-cased,
// [A-Z][A-Z0-9_]*; two places of one name get a suffix, in the order they come.
func TestPortableNames(t *testing.T) {
	p := &PortableDump{used: map[string]bool{}}
	got := []string{
		p.name("kafka_orders", "KAFKA_BROKER_LIST"), p.name("dict.customers", "SOURCE_PASSWORD"),
		p.name("dict_customers", "SOURCE_PASSWORD"), p.name("1st", "URL"), p.name("Événements", "HOST"),
	}
	want := []string{
		"KAFKA_ORDERS_KAFKA_BROKER_LIST", "DICT_CUSTOMERS_SOURCE_PASSWORD", "DICT_CUSTOMERS_SOURCE_PASSWORD_2",
		"V_1ST_URL", "V__V_NEMENTS_HOST",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestGroupedAllocator(t *testing.T) {
	a := groupedAllocator{names: &PortableDump{used: map[string]bool{"KAFKA_GROUP": true}}}
	place := ddl.PortablePlace{Address: "setting.kafka_group_name", Role: "GROUP", Value: "reporting"}
	first := a.allocate("KAFKA", "orders", place)
	second := a.allocate("KAFKA", "payments", place)
	if first.Name != "KAFKA_GROUP_2" || second.Name != first.Name || second.Object != "payments" {
		t.Fatalf("equal visible values did not share a collision-safe name: %+v %+v", first, second)
	}
	place.Value = "billing"
	if v := a.allocate("KAFKA", "billing", place); v.Name == first.Name {
		t.Fatal("distinct values were merged")
	}
	place.Value = "reporting"
	if v := a.allocate("OTHER", "orders", place); v.Name == first.Name {
		t.Fatal("unrelated resource scopes were merged")
	}
	place.Role = "TOPIC"
	if v := a.allocate("KAFKA", "orders", place); v.Name == first.Name {
		t.Fatal("distinct semantic roles were merged")
	}
	place.Required, place.Value = true, ""
	one := a.allocate("KAFKA", "orders", place)
	two := a.allocate("KAFKA", "payments", place)
	if !one.Required || !two.Required || one.Name == two.Name {
		t.Fatal("unknown secrets were merged")
	}
}

func TestParameterizationKafkaRoles(t *testing.T) {
	const settings = "CREATE TABLE q (id UInt64) ENGINE = Kafka SETTINGS kafka_broker_list = 'localhost:9092', kafka_topic_list = 'prod.orders', kafka_group_name = 'reporting', kafka_format = 'JSONEachRow'"
	const positional = "CREATE TABLE q (id UInt64) ENGINE = Kafka('localhost:9092', 'prod.orders', 'reporting', 'JSONEachRow')"
	for _, sql := range []string{settings, positional} {
		found := ddl.PortableOf("q", "Kafka", sql, "")
		got := map[string]string{}
		for _, p := range found.Places {
			got[p.Role] = p.Value
		}
		if len(found.Places) != 3 || got["BROKERS"] != "localhost:9092" || got["TOPIC"] != "prod.orders" || got["GROUP"] != "reporting" {
			t.Fatalf("unexpected Kafka roles: %+v", found.Places)
		}
	}
}

func TestGroupedPrefixes(t *testing.T) {
	for _, tc := range []struct {
		values []string
		want   string
	}{
		{[]string{"prod.orders", "prod.payments", "prod.orders"}, "prod."},
		{[]string{"reporting", "reporting"}, ""},
		{[]string{"prod.", "prod.orders"}, ""},
		{[]string{"prod.orders,prod.users", "prod.payments"}, ""},
		{[]string{"orders", "payments"}, ""},
	} {
		a := groupedAllocator{names: &PortableDump{used: map[string]bool{}}}
		var places []ddl.PortablePlace
		for _, value := range tc.values {
			places = append(places, ddl.PortablePlace{Role: "TOPIC", Value: value, Prefix: true})
		}
		a.planPrefixes("Kafka", places)
		for _, place := range places {
			v, expression := a.binding("Kafka", "q", place)
			if tc.want == "" {
				if v.Value != place.Value || expression != v.expression() {
					t.Fatal("unexpected prefix")
				}
			} else if v.Name != "KAFKA_TOPIC_PREFIX" || v.Value != tc.want ||
				expression != "'${KAFKA_TOPIC_PREFIX}"+strings.TrimPrefix(place.Value, tc.want)+"'" {
				t.Fatalf("unexpected prefix binding: %+v %s", v, expression)
			}
		}
	}
}

func TestGroupedReuse(t *testing.T) {
	a := groupedAllocator{names: &PortableDump{used: map[string]bool{"CUSTOM": true, "PFX": true, "OTHER": true}}}
	place := ddl.PortablePlace{Role: "TOPIC", Value: "prod.orders", Prefix: true}
	values := Vars{"CUSTOM": "prod.orders", "PFX": "prod.", "OTHER": "prod."}
	a.remember("Kafka", place, "'${CUSTOM}'", values)
	a.remember("Kafka", place, "'${PFX}orders'", values)
	v, expression := a.binding("Kafka", "q", place)
	if v.Name != "CUSTOM" || expression != "'${CUSTOM}'" {
		t.Fatal("exact authored binding not preferred")
	}
	place.Value = "prod.payments"
	v, expression = a.binding("Kafka", "q", place)
	if v.Name != "PFX" || expression != "'${PFX}payments'" {
		t.Fatal("authored prefix not reused")
	}
	a.remember("Kafka", place, "'${OTHER}payments'", values)
	v, _ = a.binding("Kafka", "q", place)
	if v.Name == "PFX" || v.Name == "OTHER" {
		t.Fatal("ambiguous prefixes reused")
	}
}

func TestGroupedSemanticPolicy(t *testing.T) {
	a := groupedAllocator{names: &PortableDump{used: map[string]bool{}}}
	first := ddl.PortablePlace{Role: "RESOURCE", Value: "prod.orders", Prefix: true}
	second := ddl.PortablePlace{Role: "RESOURCE", Value: "prod.payments", Prefix: true}
	a.planPrefixes("OtherEngine", []ddl.PortablePlace{first, second})
	v, expression := a.binding("OtherEngine", "q", first)
	if v.Name != "OTHERENGINE_RESOURCE_PREFIX" || v.Value != "prod." || expression != "'${OTHERENGINE_RESOURCE_PREFIX}orders'" {
		t.Fatal("prefix policy depends on engine instead of semantics")
	}
	a.remember("OtherEngine", first, expression, Vars{v.Name: v.Value})
	v, expression = a.binding("OtherEngine", "q2", second)
	if v.Name != "OTHERENGINE_RESOURCE_PREFIX" || expression != "'${OTHERENGINE_RESOURCE_PREFIX}payments'" {
		t.Fatal("semantic prefix reuse failed")
	}
	first.Role, second.Role = "HOST", "HOST"
	first.Prefix, second.Prefix = false, false
	a.planPrefixes("OtherEngine", []ddl.PortablePlace{first, second})
	v, expression = a.binding("OtherEngine", "q", first)
	if v.Value != first.Value || expression != v.expression() {
		t.Fatal("endpoint was split without semantic permission")
	}
}

func TestParameterizationDictionaryRoles(t *testing.T) {
	a := groupedAllocator{names: &PortableDump{used: map[string]bool{}}}
	var firstName string
	for _, source := range []string{"CLICKHOUSE", "MYSQL", "POSTGRESQL"} {
		sql := "CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE("+source+"(HOST 'db' USER 'reader' PASSWORD 'private' DB 'data' TABLE 'items')) LIFETIME(0) LAYOUT(FLAT())"
		found := ddl.PortableOf("d", "Dictionary", sql, "")
		if len(found.Places) != 3 {
			t.Fatalf("unexpected dictionary places: %+v", found.Places)
		}
		for _, place := range found.Places {
			switch place.Address {
			case "source.password":
				if !place.Required || place.Value != "" {
					t.Fatal("visible credential exported")
				}
			case "source.host", "source.user":
				if place.Required || place.Prefix || place.ResourceScope("Dictionary") != source+"_SOURCE" {
					t.Fatal("invalid source role")
				}
				v, _ := a.binding(place.ResourceScope("Dictionary"), "d", place)
				repeat, _ := a.binding(place.ResourceScope("Dictionary"), "other", place)
				if v.Name != repeat.Name {
					t.Fatal("same source role did not share a variable")
				}
				if place.Address == "source.host" {
					switch firstName {
					case "":
						firstName = v.Name
					case v.Name:
						t.Fatal("different source families merged")
					}
				}
			default:
				t.Fatal("unexpected parameterized source field")
			}
		}
	}
}

func TestMaterializeBindings(t *testing.T) {
	const src = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS max_threads = 2"
	const canonical = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id"
	file := DumpFile{Content: []byte(src)}
	lock := project.LockObject{DDL: canonical}
	bindings := map[string]string{"setting.max_threads": "${THREADS}"}
	missing := DumpFile{Content: []byte(canonical)}
	if err, lockSide := bindObject(&missing, &lock, bindings); err == nil || lockSide ||
		string(missing.Content) != canonical || lock.DDL != canonical {
		t.Fatal("missing file address must take precedence over missing lock address")
	}
	if err, lockSide := bindObject(&file, &lock, bindings); err == nil || !lockSide ||
		string(file.Content) != src || lock.DDL != canonical {
		t.Fatal("missing lock address did not refuse atomically")
	}
	if err, _ := materializeBindings(&file, &lock, bindings, nil); err != nil ||
		!strings.Contains(string(file.Content), "${THREADS}") || lock.DDL != canonical {
		t.Fatal("explicit CREATE-only binding not retained")
	}
}

// Removed storage clauses and unsupported expressions are different cases.
func TestPruneRemovedStorageBindings(t *testing.T) {
	t.Parallel()
	const table = "CREATE TABLE t (id UInt64, d Date) ENGINE = MergeTree ORDER BY id"
	for _, tc := range []struct {
		name, engine, address, file, lock string
		removed                           bool
	}{
		{"removed TTL", "MergeTree", "ttl", table, table, true},
		{"reset setting", "MergeTree", "setting.parts_to_throw_insert", table, table, true},
		{"retained TTL", "MergeTree", "ttl", table + " TTL d + INTERVAL 1 DAY", table, false},
		{"retained setting in lock", "MergeTree", "setting.x", table, table + " SETTINGS x = 1", false},
		{"complex setting", "MergeTree", "setting.x", table + " SETTINGS x = f(1)", table, false},
		{"resource binding", "Kafka", "setting.kafka_topic_list", table, table, false},
		{"engine argument", "MergeTree", "engine.0", table, table, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bindings := map[string]string{tc.address: "${N}"}
			pruneRemovedStorageBindings(tc.engine, tc.file, tc.lock, bindings)
			_, present := bindings[tc.address]
			if present == tc.removed {
				t.Fatalf("unexpected remaining bindings: %v", bindings)
			}
		})
	}
}

func TestAuthoredCreationOnlyBindings(t *testing.T) {
	t.Parallel()
	const table = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id"
	const lc = "allow_suspicious_low_cardinality_types"
	for _, tc := range []struct {
		setting, value string
		ok             bool
	}{
		{lc, "1", true},
		{lc, "0", false},
		{"max_threads", "2", true},
		{"max_threads", "-1", false},
		{"max_threads", "2 + 1", false},
	} {
		t.Run(tc.setting+"/"+tc.value, func(t *testing.T) {
			src := table + " SETTINGS " + tc.setting + " = ${N}"
			d, err := independentBindingDefinition(src, "", Vars{"N": tc.value})
			if (err == nil) != tc.ok {
				t.Fatalf("unexpected result: %v", err)
			}
			if !tc.ok {
				return
			}
			address := "setting." + tc.setting
			if len(d.creationSettings) != 1 || d.bindings[address] != "${N}" {
				t.Fatalf("lost authored creation setting: %+v", d)
			}
			content := restoreCreationFacts(table, false, d.creationSettings)
			file, lock := DumpFile{Content: []byte(content)}, project.LockObject{DDL: table}
			// Other addresses must never disappear from the lock binding map.
			d.bindings["ttl"] = "${TTL}"
			bound := creationLockBindings(lock.DDL, d.bindings, d.creationSettings)
			if bound["ttl"] == "" || bound[address] != "" || d.bindings[address] == "" {
				t.Fatalf("unexpected lock bindings: %v", bound)
			}
			delete(d.bindings, "ttl")
			delete(bound, "ttl")
			if err, _ := materializeBindings(&file, &lock, d.bindings, bound); err != nil ||
				!strings.Contains(string(file.Content), tc.setting+" = ${N}") || lock.DDL != table {
				t.Fatalf("could not materialize file-only binding: %v", err)
			}
		})
	}
}

func TestMatchingModelPlaces(t *testing.T) {
	t.Parallel()
	const definition = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id " +
		"SETTINGS parts_to_throw_insert = ${N}"
	model := map[string]*File{"t": {Content: []byte(definition)}}
	for _, tc := range []struct {
		name, migration string
		matches         int
	}{
		{"same address", "ALTER TABLE t MODIFY SETTING parts_to_throw_insert = ${N}", 1},
		{"same variable elsewhere", "ALTER TABLE t MODIFY SETTING max_parts_in_total = ${N}", 0},
		{"different variable", "ALTER TABLE t MODIFY SETTING parts_to_throw_insert = ${M}", 0},
		{"different object", "ALTER TABLE other MODIFY SETTING parts_to_throw_insert = ${N}", 0},
		{"different database", "ALTER TABLE other.t MODIFY SETTING parts_to_throw_insert = ${N}", 0},
		{"direct create", definition, 1},
		{"mixed settings", "ALTER TABLE t MODIFY SETTING parts_to_throw_insert = ${N}, max_parts_in_total = ${N}", 1},
		{"data statement", "INSERT INTO t VALUES (${N})", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := sqlfile.Statements(tc.migration)[0]
			if got := matchingModelPlaces(tc.migration, st, model, ""); len(got) != tc.matches {
				t.Fatalf("got %v, want %d matched places", got, tc.matches)
			}
		})
	}
}
