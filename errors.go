package modhouse

import (
	"errors"
	"fmt"

	"github.com/gchernikov/modhouse/internal/loader"
)

var (
	// ErrNoModules is returned when the modules fs.FS contains no modules.
	ErrNoModules = loader.ErrNoModules
	// ErrNilFS is returned by New when the modules fs.FS is nil.
	ErrNilFS = errors.New("modhouse: modules fs.FS is nil")
	// ErrNoDatabase is returned by operations that need a database when the Engine
	// was created without one.
	ErrNoDatabase = errors.New("no database connection")
)

// UnknownModuleError is returned when a selected module does not exist.
type UnknownModuleError struct {
	Name string
}

func (e *UnknownModuleError) Error() string { return fmt.Sprintf("unknown module %q", e.Name) }
