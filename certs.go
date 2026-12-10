package main

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// System CA bundle locations (Alpine, Debian/Ubuntu, RHEL).
var systemBundles = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/ssl/cert.pem",
	"/etc/pki/tls/certs/ca-bundle.crt",
}

// setupCACerts combines the system CAs with extra CA certificates (a PEM file
// or a directory of *.pem/*.crt files, e.g. an internal company CA) into one
// bundle and makes git and Go's TLS stack (OIDC, Gitea API) use it.
// Runs without root, so no update-ca-certificates is needed.
func setupCACerts(extra, dataDir string) {
	var bundle bytes.Buffer
	systemFound := ""
	for _, p := range systemBundles {
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
			bundle.Write(b)
			bundle.WriteByte('\n')
			systemFound = p
			break
		}
	}
	if systemFound == "" {
		log.Printf("WARNUNG: kein System-CA-Bundle gefunden (%s). Wurde ein Volume über /etc/ssl/certs gemountet? "+
			"Eigene Zertifikate bitte nach %s mounten.", strings.Join(systemBundles, ", "), extra)
	}

	files := extraCertFiles(extra)
	added := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			log.Printf("CA-Zertifikat %s nicht lesbar: %v", f, err)
			continue
		}
		n, subjects := countCerts(b)
		if n == 0 {
			log.Printf("WARNUNG: %s enthält kein PEM-Zertifikat (DER? dann: openssl x509 -inform der -in %s -out %s.pem)", f, f, f)
			continue
		}
		bundle.Write(b)
		bundle.WriteByte('\n')
		added += n
		log.Printf("Zusätzliche CA aus %s: %s", f, strings.Join(subjects, "; "))
	}

	if added == 0 {
		if systemFound != "" {
			// make git independent of distro-specific default paths (e.g. /etc/ssl/cert.pem)
			os.Setenv("GIT_SSL_CAINFO", systemFound)
		}
		return
	}
	out := filepath.Join(dataDir, "ca-bundle.pem")
	if err := os.WriteFile(out, bundle.Bytes(), 0o644); err != nil {
		log.Printf("CA-Bundle konnte nicht geschrieben werden: %v", err)
		return
	}
	// git (libcurl) and Go's crypto/x509 both honour these variables
	os.Setenv("GIT_SSL_CAINFO", out)
	os.Setenv("SSL_CERT_FILE", out)
	log.Printf("CA-Bundle %s: System-CAs (%s) + %d zusätzliche Zertifikat(e)", out, orNone(systemFound), added)
}

func orNone(s string) string {
	if s == "" {
		return "keine"
	}
	return s
}

func extraCertFiles(p string) []string {
	if p == "" {
		return nil
	}
	st, err := os.Stat(p)
	if err != nil {
		return nil
	}
	if !st.IsDir() {
		return []string{p}
	}
	var files []string
	entries, _ := os.ReadDir(p)
	for _, e := range entries {
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if !e.IsDir() && (ext == ".pem" || ext == ".crt" || ext == ".cer") {
			files = append(files, filepath.Join(p, e.Name()))
		}
	}
	sort.Strings(files)
	return files
}

func countCerts(b []byte) (int, []string) {
	n := 0
	var subjects []string
	for {
		var blk *pem.Block
		blk, b = pem.Decode(b)
		if blk == nil {
			break
		}
		if blk.Type != "CERTIFICATE" {
			continue
		}
		n++
		if c, err := x509.ParseCertificate(blk.Bytes); err == nil {
			subjects = append(subjects, c.Subject.CommonName)
		} else {
			subjects = append(subjects, fmt.Sprintf("(nicht lesbar: %v)", err))
		}
	}
	return n, subjects
}
