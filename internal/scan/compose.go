package scan

import (
	"regexp"
	"sort"
	"strings"
)

var composeNameRe = regexp.MustCompile(`^(docker-)?compose([.-].+)?\.ya?ml$`)

func isComposeFile(name string) bool { return composeNameRe.MatchString(name) }

// composeRank sorts production-like names first, then plain ones, then files
// meant for development, local runs or tests.
func composeRank(p string) int {
	name := strings.ToLower(p[strings.LastIndex(p, "/")+1:])
	for _, w := range []string{"dev", "local", "test", "override", "debug"} {
		if strings.Contains(name, w) {
			return 2
		}
	}
	if strings.Contains(name, "prod") || strings.Contains(name, "release") {
		return 0
	}
	return 1
}

func sortComposeFiles(files []string) {
	sort.SliceStable(files, func(i, j int) bool {
		ri, rj := composeRank(files[i]), composeRank(files[j])
		if ri != rj {
			return ri < rj
		}
		if di, dj := depth(files[i]), depth(files[j]); di != dj {
			return di < dj
		}
		return files[i] < files[j]
	})
}
