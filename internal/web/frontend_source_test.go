package web

import (
	"os"
	"path/filepath"
	"sort"
)

// frontendSource returns the dashboard's JavaScript source, not the generated
// static/app.js: the tests assert on the source's exact text, and esbuild
// reprints it (quotes, numbers, no comments). The entry module main.js only
// holds imports, so it is left out; the rest is concatenated, which is what the
// tests that run the script in Node need as well.
func frontendSource() ([]byte, error) {
	files, err := filepath.Glob(filepath.Join("frontend", "*.js"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []byte
	for _, f := range files {
		if filepath.Base(f) == "main.js" {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		out = append(out, data...)
		out = append(out, '\n')
	}
	return out, nil
}
