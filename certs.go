package main

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Known CA bundle files. /etc/ssl/certs comes first because it is the
// directory people mount from the host; the names cover Debian/Ubuntu/Alpine
// (ca-certificates.crt), RHEL/Fedora (ca-bundle.crt, tls-ca-bundle.pem) and SUSE.
var systemBundles = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/ssl/certs/ca-bundle.crt",
	"/etc/ssl/certs/tls-ca-bundle.pem",
	"/etc/ssl/ca-bundle.pem",
	"/etc/ssl/cert.pem",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
}

const systemCertDir = "/etc/ssl/certs"

// setupCACerts finds the CA certificates available in the container (a bundle
// file, or else the single certificates in /etc/ssl/certs, e.g. when that
// directory is mounted from the host), adds extra CAs from extra (a PEM file
// or a directory), writes one bundle to dataDir and points git (libcurl) and
// Go's crypto/x509 (OIDC, Gitea API) at it. This avoids the distro-specific
// default paths (Alpine's git reads /etc/ssl/cert.pem, a symlink into
// /etc/ssl/certs) and needs no root or update-ca-certificates.
func setupCACerts(extra, dataDir string) {
	var bundle bytes.Buffer
	seen := map[string]bool{}
	add := func(b []byte) int {
		n := 0
		for {
			var blk *pem.Block
			blk, b = pem.Decode(b)
			if blk == nil {
				return n
			}
			if blk.Type != "CERTIFICATE" || seen[string(blk.Bytes)] {
				continue
			}
			seen[string(blk.Bytes)] = true
			pem.Encode(&bundle, blk)
			n++
		}
	}

	source := ""
	sysCount := 0
	for _, p := range systemBundles {
		b, err := os.ReadFile(p)
		if err != nil {
			warnDangling(p, err)
			continue
		}
		if n := add(b); n > 0 {
			source, sysCount = p, n
			break
		}
	}
	if source == "" {
		// no bundle file: collect the single certificates in /etc/ssl/certs
		missing := 0
		for _, f := range certFiles(systemCertDir) {
			b, err := os.ReadFile(f)
			if err != nil {
				missing++
				continue
			}
			sysCount += add(b)
		}
		if missing > 0 {
			slog.Warn("Dateien im CA-Verzeichnis nicht lesbar (Symlinks auf Pfade, die nur auf dem Host existieren?)",
				"dir", systemCertDir, "count", missing)
		}
		if sysCount > 0 {
			source = systemCertDir + "/*"
		}
	}
	if source != "" {
		slog.Info("System-CA-Zertifikate gefunden", "source", source, "count", sysCount)
	}

	added := 0
	for _, f := range certFiles(extra) {
		b, err := os.ReadFile(f)
		if err != nil {
			slog.Warn("CA-Datei nicht lesbar", "file", f, "err", err)
			continue
		}
		n, subjects := countCerts(b)
		if n == 0 {
			slog.Warn("CA-Datei enthält kein PEM-Zertifikat (DER? dann mit openssl x509 -inform der umwandeln)", "file", f)
			continue
		}
		added += add(b)
		if len(subjects) > 3 {
			subjects = append(subjects[:3], "…")
		}
		slog.Info("CA-Zertifikate eingelesen", "file", f, "count", n, "subjects", strings.Join(subjects, "; "))
	}
	if bundle.Len() == 0 {
		slog.Error("keine CA-Zertifikate gefunden, HTTPS (git clone, OIDC) wird scheitern; "+
			"CA-Datei mounten, z.B. /etc/ssl/certs/ca-certificates.crt:/certs/ca.crt:ro",
			"EXTRA_CA_CERTS", extra, "searched", strings.Join(systemBundles, ", "))
		return
	}

	out := filepath.Join(dataDir, "ca-bundle.pem")
	if err := os.WriteFile(out, bundle.Bytes(), 0o644); err != nil {
		slog.Error("CA-Bundle konnte nicht geschrieben werden", "file", out, "err", err)
		return
	}
	// git (libcurl) and Go's crypto/x509 both honour these variables
	os.Setenv("GIT_SSL_CAINFO", out)
	os.Setenv("SSL_CERT_FILE", out)
	slog.Info("CA-Bundle für git und OIDC erstellt", "file", out, "count", sysCount+added)
}

// warnDangling explains the common case of a host directory mounted into the
// container whose files are symlinks to paths that only exist on the host
// (RHEL: /etc/ssl/certs/ca-bundle.crt -> /etc/pki/ca-trust/...).
func warnDangling(p string, err error) {
	if os.IsPermission(err) {
		slog.Warn("CA-Bundle nicht lesbar (Rechte?)", "file", p, "err", err)
		return
	}
	if !os.IsNotExist(err) {
		return
	}
	target, lerr := os.Readlink(p)
	// Alpine's /etc/ssl/cert.pem points into /etc/ssl/certs: covered by the mount itself
	if lerr == nil && !strings.HasPrefix(resolveLink(p, target), systemCertDir+"/") {
		slog.Warn("CA-Bundle ist ein Symlink auf einen Pfad, der im Container fehlt", "file", p, "target", target)
	}
}

func resolveLink(p, target string) string {
	if filepath.IsAbs(target) {
		return target
	}
	return filepath.Join(filepath.Dir(p), target)
}

func certFiles(p string) []string {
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
