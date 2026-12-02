// Stands in for Prowlarr in the cross-seed test.
package main

import (
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"os"
	"path/filepath"
)

type release struct {
	Title string
	Size  int64
	File  string
}

const key = "0123456789abcdef0123456789abcdef"

func main() { prowlarr("/fake") }

func prowlarr(dir string) {
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		log.Printf("prowlarr %s t=%s q=%s", r.URL.Path, q.Get("t"), q.Get("q"))
		if q.Get("apikey") != key {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/7/download" {
			b, err := os.ReadFile(filepath.Join(dir, filepath.Base(q.Get("file"))))
			if err != nil {
				w.WriteHeader(404)
				return
			}
			w.Header().Set("Content-Type", "application/x-bittorrent")
			w.Write(b)
			return
		}
		if r.URL.Path != "/7/api" {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		if q.Get("t") == "caps" {
			fmt.Fprint(w, `<?xml version="1.0"?><caps><server title="Prowlarr"/><limits max="100" default="100"/><searching><search available="yes" supportedParams="q"/><tv-search available="yes" supportedParams="q,season,ep"/><movie-search available="yes" supportedParams="q"/></searching><categories><category id="5000" name="TV"/><category id="2000" name="Movies"/></categories></caps>`)
			return
		}
		var rs []release
		b, _ := os.ReadFile(filepath.Join(dir, "releases.json"))
		json.Unmarshal(b, &rs)
		fmt.Fprint(w, `<?xml version="1.0"?><rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel><title>FakeTracker</title>`)
		for _, x := range rs {
			l := html.EscapeString("http://" + r.Host + "/7/download?apikey=" + key + "&file=" + x.File)
			fmt.Fprintf(w, `<item><title>%s</title><guid>http://tracker.invalid/%s</guid><prowlarrindexer id="7">FakeTracker</prowlarrindexer><link>%s</link><pubDate>Tue, 01 Dec 2026 10:00:00 +0000</pubDate><size>%d</size><category>5000</category><enclosure url="%s" length="%d" type="application/x-bittorrent"/></item>`, html.EscapeString(x.Title), x.File, l, x.Size, l, x.Size)
		}
		fmt.Fprint(w, `</channel></rss>`)
	})
	log.Fatal(http.ListenAndServe(":9696", nil))
}
