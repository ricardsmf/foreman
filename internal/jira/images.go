package jira

// A ticket's images, saved where an agent can open them. The MCP answers with a short-lived link
// to each, which is fetched here.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Image is an image attached to a ticket: the name of the file it was saved to, or why it wasn't.
type Image struct {
	Name, File string
	Err        error
}

// imageExts are the types of image Claude Code opens, and the extensions it knows each by.
var imageExts = map[string][]string{
	"image/png": {".png"}, "image/jpeg": {".jpg", ".jpeg"}, "image/gif": {".gif"}, "image/webp": {".webp"},
}

const (
	imagesTimeout = time.Minute
	maxImageBytes = 20 << 20
)

// unsafeInName is what a file name from Jira may not bring to a path or a prompt.
var unsafeInName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// SaveImages saves the images attached to the ticket in dir. One that can't be saved is returned
// with its error; the error returned is for a ticket whose attachments can't be listed.
func (j *Jira) SaveImages(ctx context.Context, key, dir string) ([]Image, error) {
	ctx, cancel := context.WithTimeout(ctx, imagesTimeout)
	defer cancel()
	var data struct {
		Fields struct {
			Attachment []struct {
				ID       string `json:"id"`
				Filename string `json:"filename"`
				MimeType string `json:"mimeType"`
			} `json:"attachment"`
		} `json:"fields"`
	}
	if err := j.call(ctx, "getJiraIssue", map[string]any{"issueIdOrKey": key, "fields": []string{"attachment"}}, &data); err != nil {
		return nil, err
	}
	var images []Image
	for _, a := range data.Fields.Attachment {
		exts, ok := imageExts[a.MimeType]
		if !ok {
			continue
		}
		// The ID keeps two images of one name apart.
		name := unsafeInName.ReplaceAllString(a.ID+"-"+a.Filename, "-")
		if !slices.Contains(exts, strings.ToLower(filepath.Ext(name))) {
			name += exts[0]
		}
		image := Image{Name: unsafeInName.ReplaceAllString(a.Filename, "-"), File: name}
		if err := j.saveAttachment(ctx, a.ID, filepath.Join(dir, name)); err != nil {
			image.File, image.Err = "", err
		}
		images = append(images, image)
	}
	return images, nil
}

func (j *Jira) saveAttachment(ctx context.Context, id, file string) error {
	var link struct {
		URL string `json:"downloadUrl"`
	}
	if err := j.executeRead(ctx, "downloadJiraIssueAttachment", map[string]any{"attachmentId": id}, &link); err != nil {
		return err
	}
	if link.URL == "" {
		return errors.New("no link to it came back")
	}
	b, err := fetchImage(ctx, link.URL)
	if err != nil {
		// The link opens the file for whoever has it, and url.Error quotes it.
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		return err
	}
	return os.WriteFile(file, b, 0o600)
}

func fetchImage(ctx context.Context, link string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the download answered %s", res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxImageBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxImageBytes {
		return nil, fmt.Errorf("it is over %d MB", maxImageBytes>>20)
	}
	if !strings.HasPrefix(http.DetectContentType(b), "image/") {
		return nil, errors.New("what came back isn't an image")
	}
	return b, nil
}
