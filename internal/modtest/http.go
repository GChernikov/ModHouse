package modtest

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gchernikov/modhouse/internal/errcode"
)

// HTTP is the ClickHouse HTTP interface of the tests (connection.http_url in
// modhouse.yaml; basic auth with the connection user and password): over the native
// protocol the driver does not return the text of a format.
type HTTP struct {
	URL      string
	User     string
	Password string
	// Database defaults to the current database of Suite.DB.
	Database string
	// Client defaults to http.DefaultClient.
	Client *http.Client
}

// outputSettings fix the text of a result, which a profile or a release changes
// otherwise (docs/spec/TESTS_FORMAT.md, "Output"): with them every type prints the same
// on every release of the matrix (TestOutputText).
var outputSettings = map[string]string{
	"format_csv_delimiter":                                    ",",
	"format_csv_null_representation":                          `\N`,
	"output_format_csv_crlf_end_of_line":                      "0",
	"output_format_csv_serialize_tuple_into_separate_columns": "0",
	"output_format_decimal_trailing_zeros":                    "0",
	"date_time_output_format":                                 "simple",
	"bool_true_representation":                                "true",
	"bool_false_representation":                               "false",
	"output_format_json_quote_64bit_integers":                 "0",
	"output_format_json_escape_forward_slashes":               "0",
	"print_pretty_type_names":                                 "0",
	"session_timezone":                                        "UTC",
}

// httpTimeout bounds one request.
const httpTimeout = 5 * time.Minute

// ErrHTTP is a response of the HTTP interface other than 200.
var ErrHTTP = errcode.New("tests_failed", "clickhouse HTTP interface")

// text runs query in database and returns its result as CSVWithNames, printed with
// outputSettings.
func (h *HTTP) text(ctx context.Context, database, query string) (string, error) {
	body := strings.TrimRight(strings.TrimSpace(query), ";") + "\nFORMAT CSVWithNames"
	out, err := h.post(ctx, database, outputSettings, body)
	if err != nil {
		return "", err
	}

	return string(out), nil
}

// post sends body to database with settings and wait_end_of_query = 1 (without it a
// query failing in the middle of its result can answer 200 with the error in the body)
// and returns the body of the response.
func (h *HTTP) post(ctx context.Context, database string, settings map[string]string, body string) ([]byte, error) {
	u, err := url.Parse(h.URL)
	if err != nil {
		return nil, fmt.Errorf("http_url: %w", err)
	}
	params := u.Query()
	params.Set("database", database)
	params.Set("wait_end_of_query", "1")
	for k, v := range settings {
		params.Set(k, v)
	}
	u.RawQuery = params.Encode()
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	if h.User != "" || h.Password != "" {
		req.SetBasicAuth(h.User, h.Password)
	}
	client := h.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: HTTP %d: %s", ErrHTTP, resp.StatusCode, strings.TrimSpace(string(out)))
	}

	return out, nil
}
