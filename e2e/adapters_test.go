package e2e

// The adapters of the standard reasonrd.
import (
	_ "github.com/tycheg/reasonr-mongodb/src"
	_ "github.com/tycheg/reasonr-postgres/src"
	_ "github.com/tycheg/reasonr-stateless/src"
	_ "github.com/tycheg/reasonr-vault/src"
)
