package compose

import (
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
)

// sharedImages finds services that run an image another service builds.
//
// A common Compose layout builds an image once and runs it twice:
//
//	migrate:
//	  build: .
//	  image: app-worker:latest
//	worker:
//	  image: app-worker:latest   # no build: it uses what migrate built
//
// Shiplet gives every built image its own tag, so the name in the file means
// nothing on this server and the second service would be pulled from a
// registry. The result maps the service that has only an image to the service
// that builds it. A tag built by more than one service is left alone: there
// is no telling which build is meant.
func sharedImages(services map[string]types.ServiceConfig) map[string]string {
	builders := map[string]string{} // normalized image -> service name
	dup := map[string]bool{}
	for name, cs := range services {
		if cs.Build == nil || cs.Image == "" {
			continue
		}
		ref := normalizeImage(cs.Image)
		if _, ok := builders[ref]; ok {
			dup[ref] = true
		}
		builders[ref] = name
	}
	out := map[string]string{}
	for name, cs := range services {
		if cs.Build != nil || cs.Image == "" {
			continue
		}
		ref := normalizeImage(cs.Image)
		if b, ok := builders[ref]; ok && !dup[ref] {
			out[name] = b
		}
	}
	return out
}

// normalizeImage makes "app" and "app:latest" the same name, as Docker does.
func normalizeImage(ref string) string {
	if strings.Contains(ref, "@") {
		return ref
	}
	// A colon before the last slash belongs to a registry port, not a tag.
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref
	}
	return ref + ":latest"
}
