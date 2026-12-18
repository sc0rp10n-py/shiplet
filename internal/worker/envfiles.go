package worker

import (
	"encoding/base64"
	"errors"
	"io/fs"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
	"github.com/sc0rp10n-py/shiplet/internal/scan"
)

// sealedEnvFiles finds the .env files of a checkout and seals every value.
// The scan is stored and shown in the dashboard, so no value may leave this
// function in clear. Example files keep their keys only: their values are
// placeholders.
func sealedEnvFiles(fsys fs.FS, seal core.Sealer) ([]core.EnvFile, error) {
	srcs, err := scan.FindEnvFiles(fsys)
	if err != nil {
		return nil, err
	}
	out := make([]core.EnvFile, 0, len(srcs))
	for _, s := range srcs {
		f := s.EnvFile
		f.Vars = make([]core.EnvFileVar, 0, len(s.Pairs))
		for _, p := range s.Pairs {
			v := core.EnvFileVar{Key: p.Key}
			if f.Kind != core.EnvFileExample {
				ct, err := seal.Seal([]byte(p.Value))
				if err != nil {
					return nil, errors.New("seal env file values")
				}
				v.Sealed = base64.StdEncoding.EncodeToString(ct)
				v.Empty = strings.TrimSpace(p.Value) == ""
			}
			f.Vars = append(f.Vars, v)
		}
		out = append(out, f)
	}
	return out, nil
}
