// Package smoke is the binary plugin of the release check (plan 0024): it
// registers the command plugin-smoke, and make smoke loads it into the
// built reasonrd with --plugin.
package smoke

import (
	"context"
	"fmt"
	"io"

	"github.com/tycheg/reasonr-engine/port/registry"
)

func init() {
	registry.RegisterCommand("plugin-smoke", func(_ context.Context, _ []string, stdout, _ io.Writer) int {
		fmt.Fprintln(stdout, "plugin-smoke: the binary plugin is loaded")
		return 0
	})
}
