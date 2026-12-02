package modtest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// HTTP is the ClickHouse HTTP interface of the scenarios (connection.http_url in
// modhouse.yaml; basic auth with the connection user and password): over the native
// protocol the driver does not return the text of a format, and data files go as the
// body of a request.
type HTTP struct {
	URL      string
	User     string
	Password string
	// Client defaults to http.DefaultClient. Requests always stay at the configured endpoint.
	Client *http.Client
}

// settings go with every request (docs/spec/TESTS_FORMAT.md, "Output"): they fix the
// text of a result, which a profile or a release changes otherwise, and the loading of
// data files, which must not drop a column it does not know (the server's default) and
// must be visible when the INSERT answers (a profile with async_insert, a Distributed
// table sending in the background). With them every type prints the same on every
// release of the matrix (TestOutputText).
var settings = map[string]string{
	"wait_end_of_query":                                       "1",
	"input_format_skip_unknown_fields":                        "0",
	"async_insert":                                            "0",
	"distributed_foreground_insert":                           "1",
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

// serverError is a request the server refused: the code of the header
// X-ClickHouse-Exception-Code (0 when the response has none) and the body.
type serverError struct {
	Number  int
	Message string
}

func (e *serverError) Error() string { return e.Message }

// Code is the code of the error for a program (docs/spec/OUTPUT.md, "Error codes").
func (e *serverError) Code() string { return "sql_failed" }

// text runs query in database and returns its result as CSVWithNames.
func (h *HTTP) text(ctx context.Context, database, query string) (string, error) {
	out, err := h.post(ctx, database, "", query+"\nFORMAT CSVWithNames")
	if err != nil {
		return "", err
	}

	return string(out), nil
}

// errorName returns the name of the error with code n (errorCodeToName).
func (h *HTTP) errorName(ctx context.Context, database string, n int) (string, error) {
	out, err := h.post(ctx, database, "", "SELECT errorCodeToName("+strconv.Itoa(n)+") FORMAT TSVRaw")

	return strings.TrimSpace(string(out)), err
}

// post sends body to database with settings (and query in the URL when not empty: body
// is then its data) and returns the body of a response of status 200.
func (h *HTTP) post(ctx context.Context, database, query, body string) ([]byte, error) {
	u, err := url.Parse(h.URL)
	if err != nil {
		return nil, fmt.Errorf("http_url: %w", err)
	}
	params := u.Query()
	params.Set("database", database)
	for k, v := range settings {
		params.Set(k, v)
	}
	if query != "" {
		params.Set("query", query)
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
	requestClient := *client
	requestClient.CheckRedirect = refuseRedirect
	resp, err := requestClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusMultipleChoices && resp.StatusCode < http.StatusBadRequest {
		message := fmt.Sprintf("ClickHouse HTTP endpoint returned status %d. Configure its final URL.", resp.StatusCode)
		return nil, &serverError{Message: message}
	}
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		n, _ := strconv.Atoi(resp.Header.Get("X-Clickhouse-Exception-Code"))
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = "HTTP " + resp.Status
		}

		return nil, &serverError{Number: n, Message: msg}
	}

	return out, nil
}

func refuseRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// errorNumber returns the code of a refusal of the server, 0 for another error.
func errorNumber(err error) int {
	var se *serverError
	if errors.As(err, &se) {
		return se.Number
	}

	return 0
}
