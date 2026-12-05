package main

import "testing"

func TestUIHostnameDefaultsAndValidation(t *testing.T) {
	opts, err := parseServeOptions(nil)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := deriveServeConfig(opts)
	if err != nil || sc.uiHostname != "relume-tv.local" {
		t.Fatalf("default=%q error=%v", sc.uiHostname, err)
	}
	opts.uiHostname = "Living-Room.local."
	sc, err = deriveServeConfig(opts)
	if err != nil || sc.uiHostname != "living-room.local" {
		t.Fatalf("custom=%q error=%v", sc.uiHostname, err)
	}
	opts.uiHostname = ""
	sc, err = deriveServeConfig(opts)
	if err != nil || sc.uiHostname != "" {
		t.Fatal("could not disable local name")
	}
	opts.uiHostname = "evil.example"
	if _, err = deriveServeConfig(opts); err == nil {
		t.Fatal("accepted arbitrary DNS name")
	}
	opts.headless = true
	sc, err = deriveServeConfig(opts)
	if err != nil || sc.uiHostname != "" {
		t.Fatal("headless did not disable/ignore local name")
	}
}
