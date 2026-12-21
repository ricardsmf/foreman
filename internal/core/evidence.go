package core

// Evidence: the directory an agent writes its report and evidence to, what it holds, and the page
// of it that `v` opens beside the board.

import (
	"html/template"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"foreman/internal/state"
)

// ResetEvidence empties the key's evidence directory, so the queue never shows a previous run's
// report.
func ResetEvidence(key string) error {
	dir := state.EvidenceDir(key)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.MkdirAll(dir, 0o755)
}

var (
	imageExt = []string{".png", ".jpg", ".jpeg", ".gif", ".webp"}
	videoExt = []string{".webm", ".mp4", ".mov"}
)

// Evidence lists the media in dir, images and videos first, then terminal captures.
func Evidence(dir string) (media, captures []string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		ext := strings.ToLower(filepath.Ext(e.Name()))
		p := filepath.Join(dir, e.Name())
		switch {
		case slices.Contains(imageExt, ext), slices.Contains(videoExt, ext):
			media = append(media, p)
		case ext == ".txt":
			captures = append(captures, p)
		}
	}
	return media, captures
}

// EvidencePageName is the page in the evidence directory: hidden, so evidence() doesn't count it
// and no agent writes it.
const EvidencePageName = ".evidence.html"

type evidenceFile struct{ Name, Href, Text string }

var evidenceTmpl = template.Must(template.New("evidence").Parse(`<!doctype html>
<html>
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Key}}{{with .Title}}: {{.}}{{end}}</title>
<style>
  * { box-sizing: border-box; }
  body { margin: 0 auto; max-width: 72rem; padding: 1rem; background: #1e1e2e; color: #cdd6f4;
    font: 15px/1.45 -apple-system, BlinkMacSystemFont, system-ui, sans-serif; }
  h1 { font-size: 1.2rem; margin: 0 0 1rem; }
  figure { margin: 0 0 1.5rem; min-width: 0; }
  figcaption { color: #a6adc8; font-size: 0.85rem; margin: 0.3rem 0; overflow-wrap: anywhere; }
  video, img { display: block; max-width: 100%; height: auto; border-radius: 4px; }
  a { color: #89b4fa; }
  pre { margin: 0; padding: 0.75rem; background: #181825; border-radius: 4px; overflow-x: auto;
    white-space: pre-wrap; overflow-wrap: anywhere; font: 13px/1.35 ui-monospace, Menlo, monospace; }
</style>
</head>
<body>
<h1>{{.Key}}{{with .Title}}: {{.}}{{end}}</h1>
{{range .Videos}}<figure><figcaption>{{.Name}}</figcaption><video src="{{.Href}}" controls preload="metadata"></video></figure>
{{end}}{{range .Images}}<figure><figcaption>{{.Name}}</figcaption><a href="{{.Href}}"><img src="{{.Href}}" alt="{{.Name}}"></a></figure>
{{end}}{{range .Captures}}<figure><figcaption>{{.Name}}</figcaption><pre>{{.Text}}</pre></figure>
{{end}}</body>
</html>
`))

// EvidencePage is the page for what evidence() finds in dir: videos, then images, then terminal
// captures inlined, each under its file name. Links are relative to dir, where the page goes.
func EvidencePage(dir, key, title string) (string, error) {
	media, captures := Evidence(dir)
	var data struct {
		Key, Title               string
		Videos, Images, Captures []evidenceFile
	}
	data.Key, data.Title = key, title
	for _, p := range media {
		f := evidenceFile{Name: filepath.Base(p), Href: "./" + url.PathEscape(filepath.Base(p))}
		if slices.Contains(videoExt, strings.ToLower(filepath.Ext(p))) {
			data.Videos = append(data.Videos, f)
		} else {
			data.Images = append(data.Images, f)
		}
	}
	for _, p := range captures {
		b, err := os.ReadFile(p)
		if err != nil {
			return "", err
		}
		data.Captures = append(data.Captures, evidenceFile{Name: filepath.Base(p), Text: string(b)})
	}
	var out strings.Builder
	err := evidenceTmpl.Execute(&out, data)
	return out.String(), err
}
