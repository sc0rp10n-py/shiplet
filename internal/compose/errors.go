package compose

import (
	"fmt"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

// PolicyError is returned by Render when the Compose file asks for something
// the policy does not allow.
type PolicyError struct {
	Violations []core.Violation
}

func (e *PolicyError) Error() string {
	parts := make([]string, 0, len(e.Violations))
	for _, v := range e.Violations {
		who := v.Service
		if who == "" {
			who = "project"
		}
		parts = append(parts, fmt.Sprintf("%s: %s: %s", who, v.Option, v.Reason))
	}
	return "compose file is not allowed: " + strings.Join(parts, "; ")
}
