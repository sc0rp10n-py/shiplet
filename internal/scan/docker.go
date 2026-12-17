package scan

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	fromRe   = regexp.MustCompile(`(?im)^\s*FROM\s`)
	exposeRe = regexp.MustCompile(`(?im)^\s*EXPOSE\s+(.+)$`)
)

// exposedPort returns the first numeric port of the last stage that exposes
// one, or 0.
func exposedPort(dockerfile string) int {
	stages := fromRe.Split(dockerfile, -1)
	for i := len(stages) - 1; i >= 0; i-- {
		for _, m := range exposeRe.FindAllStringSubmatch(stages[i], -1) {
			for _, tok := range strings.Fields(m[1]) {
				num, _, _ := strings.Cut(tok, "/")
				if n, err := strconv.Atoi(num); err == nil && n > 0 && n < 65536 {
					return n
				}
			}
		}
	}
	return 0
}
