package clickhouse

import (
	"fmt"
	"regexp"
)

var identifierRe = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// validateIdentifier rejects a name that is not safe to put into SQL text.
// The tables come from the migrations 0002 and 0003 in internal/collector/store/migrations.
func validateIdentifier(name string) error {
	if !identifierRe.MatchString(name) {
		return fmt.Errorf("invalid ClickHouse database name %q: use only A-Z, a-z, 0-9 and _", name)
	}
	return nil
}
