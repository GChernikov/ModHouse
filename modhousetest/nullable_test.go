package modhousetest

import "testing"

func TestNullableOnly(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"CREATE TABLE t (`id` UInt64, `v` UInt8)", "CREATE TABLE t (`id` UInt64, `v` Nullable(UInt8))", true},
		{"CREATE TABLE t (`m` Map(String, Nullable(Array(UInt8))))", "CREATE TABLE t (`m` Map(String, Array(UInt8)))", true},
		{"CREATE TABLE t (`id` UInt64 NOT NULL)", "CREATE TABLE t (`id` Nullable(UInt64))", true},
		{"CREATE TABLE t (`v` UInt8)", "CREATE TABLE t (`v` UInt16)", false},
		{"CREATE TABLE t (`v` UInt8)", "CREATE TABLE t (`v` UInt8)", false},
	} {
		if got := nullableOnly(tc.a, tc.b); got != tc.want {
			t.Errorf("nullableOnly(%s, %s) = %v", tc.a, tc.b, got)
		}
	}
}
