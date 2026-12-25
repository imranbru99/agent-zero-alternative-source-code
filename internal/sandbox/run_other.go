//go:build !linux

package sandbox

import (
	"context"
	"errors"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/wire"
)

// Check reports whether the chosen mode works on this machine.
func (c Config) Check(context.Context) error { return errors.New("the runner needs Linux") }

// Run is available on Linux only.
func (c Config) Run(context.Context, wire.Op, func(string)) wire.Done {
	return wire.Done{Exit: -1, Error: "the runner needs Linux"}
}
