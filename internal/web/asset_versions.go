package web

import (
	"crypto/sha256"
	"fmt"
	"html/template"
)

// staticAssetVersions fingerprints the stylesheet and scripts the layout
// loads. Static files are served with immutable caching, so a ?v= that only
// carried the release version left a browser on the old stylesheet after a
// local rebuild of the same version.
var staticAssetVersions = func() map[string]string {
	versions := map[string]string{}
	for _, name := range []string{"style.css", "app.js", "theme-init.js"} {
		data, err := staticFS.ReadFile("static/" + name)
		if err != nil {
			panic(err)
		}
		versions[name] = fmt.Sprintf("%x", sha256.Sum256(data))[:16]
	}
	return versions
}()

var assetTemplateFuncs = template.FuncMap{
	"assetVersion": func(name string) string {
		if v, ok := staticAssetVersions[name]; ok {
			return v
		}
		panic("assetVersion: unknown asset " + name)
	},
}
