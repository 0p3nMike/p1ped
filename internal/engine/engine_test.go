//go:build windows

package engine

import (
	"testing"

	"github.com/0p3nMike/p1ped/internal/config"
	"github.com/0p3nMike/p1ped/internal/coreaudio"
)

func TestDynamicBucketsAndPerAppGain(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	cfg := config.Defaults()
	cfg.SetOutputs([]config.Output{{ID: "out-1", Name: "Headset", Device: "Headset"}})
	b, err := cfg.AddBucket("Music")
	if err != nil {
		t.Fatal(err)
	}
	e := New(cfg)
	defer e.Close()

	if err := e.SetAppBucket("spotify.exe", b.ID); err != nil {
		t.Fatal(err)
	}
	e.SetAppMix("spotify.exe", -12, false)
	if am := cfg.AppMixFor("spotify.exe"); am.Gain != -12 || am.Mute {
		t.Fatalf("app mix = %+v, want -12 unmuted", am)
	}
	if got := e.resolveBucketLocked("firefox.exe"); got != "media" {
		t.Errorf("auto-sort firefox.exe -> %q, want media", got)
	}
	if got := e.resolveBucketLocked("spotify.exe"); got != b.ID {
		t.Errorf("explicit rule spotify.exe -> %q, want %q", got, b.ID)
	}
}

func TestHasRecordedAncestorSameExeOnly(t *testing.T) {
	parents := map[uint32]uint32{200: 100, 300: 200, 401: 400}
	rec := map[uint32]string{100: "steam.exe", 300: "steamwebhelper.exe", 400: "discord.exe", 401: "discord.exe"}
	if hasRecordedAncestor(300, "steamwebhelper.exe", parents, rec) {
		t.Error("steam.exe must not suppress steamwebhelper.exe")
	}
	if !hasRecordedAncestor(401, "discord.exe", parents, rec) {
		t.Error("discord.exe parent should suppress discord.exe child")
	}
}

func TestResolveDeviceStripsNumericPrefix(t *testing.T) {
	devs := []coreaudio.Device{
		{ID: "1", Full: "Speakers (3- USB Headset)"},
		{ID: "2", Full: "Speakers (2- Studio DAC)"},
	}
	d, ok := resolveDevice(devs, "Speakers (USB Headset)")
	if !ok || d.ID != "1" {
		t.Errorf("resolve stripped prefix: got %+v, %v", d, ok)
	}
}
