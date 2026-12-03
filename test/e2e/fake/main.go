// A pretend tracker used only by the tests. It records the address every
// request came from. It answers on http and on https; /cert is the certificate
// to trust.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// selfSigned makes a certificate for one site that is also its own authority.
func selfSigned(host string) (tls.Certificate, []byte) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(0, 1, 0), BasicConstraintsValid: true, IsCA: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		log.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func bs(x string) string { return fmt.Sprintf("%d:%s", len(x), x) }

func main() {
	name, host := os.Args[1], os.Args[2]
	cert, pemText := selfSigned(host)
	var mu sync.Mutex
	var lines []string
	tor := func(h string) []byte {
		return []byte("d8:announce" + bs("http://"+h+"/announce/PASSKEY"+name) + "4:infod6:lengthi16384e4:name" + bs("Test.Show.S01E01.1080p."+name) + "12:piece lengthi16384e6:pieces20:aaaaaaaaaaaaaaaaaaaa7:privatei1eee")
	}
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		if r.URL.Path == "/log" {
			mu.Lock()
			defer mu.Unlock()
			fmt.Fprint(w, strings.Join(lines, "\n")+"\n")
			return
		}
		if r.URL.Path == "/cert" {
			w.Write(pemText)
			return
		}
		mu.Lock()
		lines = append(lines, ip+" "+r.URL.Path+" "+r.URL.Query().Get("t"))
		mu.Unlock()
		switch {
		case r.URL.Path == "/ip":
			fmt.Fprint(w, ip)
		case strings.HasPrefix(r.URL.Path, "/announce"):
			fmt.Fprint(w, "d8:intervali1800e5:peers0:e")
		case strings.HasPrefix(r.URL.Path, "/dl"):
			w.Header().Set("Content-Type", "application/x-bittorrent")
			w.Write(tor(host))
		case r.URL.Path == "/json": // for the tracker definition in prowlarr.sh
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"data":[{"title":"Test.Show.S01E01.1080p.%s","link":"https://%s/dl/1.torrent","size":16384}]}`, name, host)
		case strings.HasPrefix(r.URL.Path, "/api"):
			scheme := "http"
			if r.TLS != nil {
				scheme = "https"
			}
			w.Header().Set("Content-Type", "application/xml")
			if r.URL.Query().Get("t") == "caps" {
				fmt.Fprint(w, `<?xml version="1.0"?><caps><server title="fake"/><limits max="100" default="50"/><searching><search available="yes" supportedParams="q"/><tv-search available="yes" supportedParams="q,season,ep"/><movie-search available="yes" supportedParams="q"/></searching><categories><category id="5000" name="TV"><subcat id="5040" name="HD"/></category><category id="2000" name="Movies"/></categories></caps>`)
				return
			}
			fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel><title>fake</title><item><title>Test.Show.S01E01.1080p.%[1]s</title><guid>%[3]s://%[2]s/dl/1</guid><link>%[3]s://%[2]s/dl/1.torrent</link><pubDate>Tue, 01 Dec 2026 10:00:00 +0000</pubDate><size>16384</size><category>5040</category><enclosure url="%[3]s://%[2]s/dl/1.torrent" length="16384" type="application/x-bittorrent"/><torznab:attr name="seeders" value="5"/><torznab:attr name="peers" value="6"/><torznab:attr name="category" value="5040"/></item></channel></rss>`, name, host, scheme)
		default:
			fmt.Fprint(w, "fake tracker "+name)
		}
	})
	go func() {
		s := &http.Server{Addr: ":443", TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}}}
		log.Fatal(s.ListenAndServeTLS("", ""))
	}()
	log.Fatal(http.ListenAndServe(":80", nil))
}
