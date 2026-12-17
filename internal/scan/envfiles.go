package scan

import (
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/dotenv"
)

const (
	maxEnvFiles       = 24  // files kept from one repo
	maxEnvVarsPerFile = 200 // keys kept from one file
)

// EnvSource is a .env file with its values in the clear. Whoever holds one
// must seal the values before they are stored or sent anywhere.
type EnvSource struct {
	core.EnvFile // Vars is not set
	Pairs        []dotenv.Pair
	// Rank orders the files of one folder and environment: a higher rank
	// overrides a lower one (.env, .env.local, .env.production, ...).
	Rank int
}

// ClassifyEnvFile says which environment a file name stands for. ok is false
// for names that are not .env files Shiplet knows. rank orders files of one
// kind in one folder, the way frameworks load them: .env is overridden by
// .env.local, then by .env.<mode>, then by .env.<mode>.local.
//
// .env and .env.local belong to prod: they are what a deployed app reads
// unless a mode file says otherwise.
func ClassifyEnvFile(name string) (kind string, rank int, ok bool) {
	switch name {
	case ".env":
		return core.EnvFileProd, 0, true
	case ".env.local":
		return core.EnvFileProd, 1, true
	case ".env.example", ".env.sample", ".env.template":
		return core.EnvFileExample, 0, true
	}
	rest, found := strings.CutPrefix(name, ".env.")
	if !found {
		return "", 0, false
	}
	rank = 2
	if base, local := strings.CutSuffix(rest, ".local"); local {
		rest, rank = base, 3
	}
	switch rest {
	case "production", "prod":
		return core.EnvFileProd, rank, true
	case "development", "dev":
		return core.EnvFileDev, rank, true
	case "test":
		return core.EnvFileTest, rank, true
	}
	return "", 0, false
}

// FindEnvFiles lists the .env files of the repo, to the same depth as Scan.
// Files come folder by folder, and in load order inside a folder, so applying
// them in order lets later files win.
// Symlinks are never followed.
func FindEnvFiles(fsys fs.FS) ([]EnvSource, error) {
	var out []EnvSource
	var visit func(f *folder)
	visit = func(f *folder) {
		var here []EnvSource
		for name := range f.files {
			kind, rank, ok := ClassifyEnvFile(name)
			if !ok || len(out)+len(here) >= maxEnvFiles {
				continue
			}
			src := EnvSource{Rank: rank, EnvFile: core.EnvFile{Path: f.join(name), Dir: f.path, Name: name, Kind: kind}}
			data, err := readFile(fsys, src.Path)
			if err != nil {
				src.Problems = []string{"could not read the file"}
				here = append(here, src)
				continue
			}
			pairs, errs := dotenv.Parse(string(data))
			src.Pairs = pairs
			if len(src.Pairs) > maxEnvVarsPerFile {
				src.Pairs = src.Pairs[:maxEnvVarsPerFile]
				src.Problems = append(src.Problems, "only the first "+strconv.Itoa(maxEnvVarsPerFile)+" values are used")
			}
			for _, e := range errs {
				src.Problems = append(src.Problems, "line "+strconv.Itoa(e.Line)+": "+e.Msg)
			}
			here = append(here, src)
		}
		sort.Slice(here, func(i, j int) bool {
			if here[i].Rank != here[j].Rank {
				return here[i].Rank < here[j].Rank
			}
			return here[i].Name < here[j].Name
		})
		out = append(out, here...)
		if f.path != "." && depth(f.path) >= maxDepth {
			return
		}
		for _, d := range f.dirs {
			child, err := listFolder(fsys, f.join(d))
			if err != nil {
				continue
			}
			visit(child)
		}
	}
	root, err := listFolder(fsys, ".")
	if err != nil {
		return nil, err
	}
	visit(root)
	return out, nil
}
