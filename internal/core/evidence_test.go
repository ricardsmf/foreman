package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The page shows videos, then images, then captures, each under its file name, escaped, and
// nothing else in the directory.
func TestEvidencePage(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"flow.mp4": "", "a-shot.png": "", `it's "quoted".png`: "", "screen.txt": "if a < b {",
		"report.md": "the report", "prompt.md": "the prompt", "notes.json": "{}", EvidencePageName: "old page",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	page, err := EvidencePage(dir, "FLD-1", "Fix <the> login")
	if err != nil {
		t.Fatal(err)
	}
	video, image, capture := strings.Index(page, `<video src="./flow.mp4" controls`), strings.Index(page, `<a href="./a-shot.png"><img src="./a-shot.png"`), strings.Index(page, "<pre>if a &lt; b {</pre>")
	if video < 0 || image < video || capture < image {
		t.Errorf("video at %d, image at %d, capture at %d:\n%s", video, image, capture, page)
	}
	for _, unwanted := range []string{"autoplay", `it's "quoted"`, "if a < b", "<the>", "the report", "the prompt", "notes.json", "old page", dir} {
		if strings.Contains(page, unwanted) {
			t.Errorf("the page holds %q:\n%s", unwanted, page)
		}
	}
	for _, want := range []string{"<figcaption>it&#39;s &#34;quoted&#34;.png</figcaption>", "./it%27s%20%22quoted%22.png", "<figcaption>screen.txt</figcaption>", "Fix &lt;the&gt; login"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}
}
