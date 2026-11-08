package state

import (
	"context"
	"fmt"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// RepeatableKey identifies a repeatable.
type RepeatableKey struct {
	Module string
	Name   string
}

// Repeatables returns the current checksum of every recorded repeatable: the checksum
// of its latest row.
func (s *Store) Repeatables(ctx context.Context) (map[RepeatableKey]string, error) {
	q := "SELECT module, name, argMax(checksum, applied_at) FROM " + sqlfile.QuoteName(s.cfg.Tables.Repeatables) +
		" GROUP BY module, name"
	rctx, err := s.readContext(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(rctx, q)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", s.cfg.Tables.Repeatables, err)
	}
	defer rows.Close()
	out := make(map[RepeatableKey]string)
	for rows.Next() {
		var k RepeatableKey
		var sum string
		if err := rows.Scan(&k.Module, &k.Name, &sum); err != nil {
			return nil, fmt.Errorf("read %s: %w", s.cfg.Tables.Repeatables, err)
		}
		out[k] = sum
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", s.cfg.Tables.Repeatables, err)
	}

	return out, nil
}

// RecordRepeatable appends a row for a repeatable.
func (s *Store) RecordRepeatable(ctx context.Context, module, name, checksum string) error {
	q := "INSERT INTO " + sqlfile.QuoteName(s.cfg.Tables.Repeatables) +
		" (module, name, checksum, applied_by, tool_version) VALUES " + placeholders(5)
	wctx, err := s.writeContext(ctx)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(wctx, q, module, name, checksum, s.cfg.AppliedBy, s.cfg.ToolVersion)
	if err != nil {
		return fmt.Errorf("record repeatable %s/%s: %w", module, name, err)
	}

	return nil
}
