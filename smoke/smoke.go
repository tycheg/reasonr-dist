// Package smoke is the binary plugin of the release check (plan 0024): it
// registers the command plugin-smoke, and make smoke loads it into the
// built reasonrd with --plugin. It also links every plugin of reasonrd: a
// binary plugin is built position independent, and a package the host
// links but a plugin cannot be built with (assembly that breaks under
// dynamic linking) fails the release instead of the plugins built for it.
package smoke

import (
	"context"
	"fmt"
	"io"

	"github.com/tycheg/reasonr-engine/port/registry"

	_ "github.com/tycheg/reasonr-kafka/src"
	_ "github.com/tycheg/reasonr-mongodb/src"
	_ "github.com/tycheg/reasonr-postgres/src"
	_ "github.com/tycheg/reasonr-stateless/src"
	_ "github.com/tycheg/reasonr-vault/src"
	_ "github.com/tycheg/reasonr-web/bundle/src"
	_ "github.com/tycheg/reasonr-web/driver/src"
)

func init() {
	registry.RegisterCommand("plugin-smoke", func(_ context.Context, _ []string, stdout, _ io.Writer) int {
		fmt.Fprintln(stdout, "plugin-smoke: the binary plugin is loaded")
		return 0
	})
}
