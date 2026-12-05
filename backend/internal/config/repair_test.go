package config

import (
	"path/filepath"
	"testing"
)

func TestReplaceProRollsBackOnDiskFailure(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	old := &BridgePro{Host: "192.168.1.135", AppKey: "old"}
	if err := c.SetPro(old); err != nil {
		t.Fatal(err)
	}
	if err := c.Commit(); err != nil {
		t.Fatal(err)
	}
	c.path = t.TempDir() // an existing directory cannot be replaced with a file
	called := false
	replaced, err := c.ReplacePro(old, &BridgePro{AppKey: "new"}, func() { called = true })
	if err == nil || replaced || called || c.GetPro() != old {
		t.Fatal("disk failure changed the active pairing/provider")
	}
}

func TestReplaceProRejectsStalePairing(t *testing.T) {
	c := &Config{}
	old, current := &BridgePro{AppKey: "old"}, &BridgePro{AppKey: "current"}
	if err := c.SetPro(current); err != nil {
		t.Fatal(err)
	}
	called := false
	replaced, err := c.ReplacePro(old, &BridgePro{AppKey: "new"}, func() { called = true })
	if err != nil || replaced || called || c.GetPro() != current {
		t.Fatal("stale pairing replaced the current one")
	}
}
