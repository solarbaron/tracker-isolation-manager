package guard

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
)

const (
	maxForm   = 1 << 20  // calls without files
	maxUpload = 32 << 20 // torrents/add
	maxFiles  = 20
	maxParts  = 64
	maxField  = 256 << 10
)

var errTooLarge = errors.New("too large")

// readForm reads the query and the body into single values and uploaded files.
func readForm(w http.ResponseWriter, r *http.Request, limit int64) (map[string]string, [][]byte, error) {
	p := map[string]string{}
	if err := addValues(p, r.URL.RawQuery); err != nil {
		return nil, nil, err
	}
	if r.Method != http.MethodPost {
		return p, nil, nil
	}
	if r.ContentLength > limit {
		return nil, nil, errTooLarge
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return nil, nil, errForm
	}
	// cross-seed sends an empty body with any type.
	if len(body) == 0 {
		return p, nil, nil
	}
	if len(r.Header.Values("Content-Type")) != 1 {
		return nil, nil, errForm
	}
	ctype, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, nil, errForm
	}
	switch ctype {
	case "application/x-www-form-urlencoded":
		if err := addValues(p, string(body)); err != nil {
			return nil, nil, err
		}
		return p, nil, nil
	case "multipart/form-data":
		files, err := readMultipart(body, params["boundary"], p)
		if err != nil {
			return nil, nil, err
		}
		return p, files, nil
	}
	return nil, nil, errForm
}

func readMultipart(body []byte, boundary string, p map[string]string) ([][]byte, error) {
	if boundary == "" || len(boundary) > 70 {
		return nil, errForm
	}
	var files [][]byte
	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	for n := 0; ; n++ {
		// Raw: contents are taken as they are, never decoded.
		part, err := mr.NextRawPart()
		if err == io.EOF {
			return files, nil
		}
		if err != nil || n >= maxParts {
			return nil, errForm
		}
		if l := part.Header.Values("Content-Disposition"); len(l) != 1 {
			return nil, errForm
		}
		switch strings.ToLower(part.Header.Get("Content-Transfer-Encoding")) {
		case "", "binary", "8bit", "7bit":
		default:
			return nil, errForm
		}
		d, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		if err != nil || d != "form-data" {
			return nil, errForm
		}
		_, isFile := params["filename"]
		limit := int64(maxField)
		// "torrents" is always a file, even if the app gave it no file name.
		if isFile || params["name"] == "torrents" {
			isFile, limit = true, MaxTorrent
		}
		b, err := io.ReadAll(io.LimitReader(part, limit+1))
		if err != nil {
			return nil, errForm
		}
		if int64(len(b)) > limit || isFile && len(files) >= maxFiles {
			return nil, errTooLarge
		}
		if isFile {
			files = append(files, b)
		} else if err := one(p, params["name"], string(b)); err != nil {
			return nil, err
		}
	}
}
