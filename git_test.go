package main

import "testing"

func TestBuildCommitMessage(t *testing.T) {
	got := buildCommitMessage("Job geändert: node\n\n- details\n", "[Config UI]", "Erika Muster", "erika@example.com", "Prometheus Config UI (https://promgui.example.com)")
	want := "[Config UI] Job geändert: node\n\n- details\n\n" +
		"Changed-By: Erika Muster <erika@example.com>\n" +
		"Changed-Via: Prometheus Config UI (https://promgui.example.com)"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	// no double prefix, no prefix when disabled, no email
	if got := buildCommitMessage("[Config UI] x", "[Config UI]", "Erika", "", "UI"); got != "[Config UI] x\n\nChanged-By: Erika\nChanged-Via: UI" {
		t.Fatalf("got %q", got)
	}
	if got := buildCommitMessage("x", "", "Erika", "", "UI"); got != "x\n\nChanged-By: Erika\nChanged-Via: UI" {
		t.Fatalf("got %q", got)
	}
}
