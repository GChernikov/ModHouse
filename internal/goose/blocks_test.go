package goose

import "testing"

func TestBlocks(t *testing.T) {
	src := "-- +goose Up\n-- lead\nSELECT 1 // x; y\n, 2; SELECT 'a;\nb'; # c;\n" +
		"-- +goose Down\nSELECT 3 /* d;\n */\n"
	want := "-- +goose Up\n" +
		"-- +goose StatementBegin\nSELECT 1 // x; y\n, 2;\n-- +goose StatementEnd\n" +
		"-- +goose StatementBegin\nSELECT 'a;\nb';\n-- +goose StatementEnd\n" +
		"-- +goose Down\n" +
		"-- +goose StatementBegin\nSELECT 3;\n-- +goose StatementEnd\n"
	if got := blocks(src); got != want {
		t.Errorf("blocks:\n%s\nwant\n%s", got, want)
	}
	if got := blocks("-- +goose Up\n-- nothing\n"); got != "-- +goose Up\n" {
		t.Errorf("no statement: %q", got)
	}
}
