package main

import (
	"errors"
	"strings"
	"testing"
)

func TestOIDCHint(t *testing.T) {
	err := errors.New(`oidc: malformed jwt: unexpected signature algorithm "HS256"; expected ["RS256"]`)
	if h := oidcHint(err); !strings.Contains(h, "Signing Key") {
		t.Fatalf("no signing key hint: %q", h)
	}
	if oidcHint(nil) != "" || oidcHint(errors.New("something else")) != "" {
		t.Fatal("unexpected hint")
	}
}
