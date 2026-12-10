package config

import "testing"

func TestCustomBucketsAndRules(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	cfg := Defaults()
	cfg.SetOutputs([]Output{{ID: "out-1", Name: "Headset", Device: "Headset"}})

	b, err := cfg.AddBucket("Music")
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != "music" {
		t.Fatalf("got id %q, want music", b.ID)
	}
	if st := b.Sends["out-1"]; st == nil || !st.On {
		t.Fatalf("new bucket should route to existing outputs: %+v", b.Sends)
	}
	if err := cfg.SetRule("spotify.exe", b.ID); err != nil {
		t.Fatal(err)
	}
	if err := cfg.RemoveBucket("game"); err == nil {
		t.Error("removing default bucket should fail")
	}
	if err := cfg.RemoveBucket(b.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.RuleFor("spotify.exe"); ok {
		t.Error("removing bucket should clear rules pointing to it")
	}
}

func TestPlumbingAndEngineRefused(t *testing.T) {
	cfg := Defaults()
	if err := cfg.SetRule("p1ped.exe", "game"); err != ErrNotRoutable {
		t.Errorf("p1ped.exe err = %v, want ErrNotRoutable", err)
	}
	if err := cfg.SetRule("obs64.exe", "media"); err != ErrPlumbing {
		t.Errorf("obs64.exe err = %v, want ErrPlumbing", err)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	cfg := Defaults()
	cfg.Sink = "Monitor HDMI"
	cfg.SetupDone = true
	cfg.SetOutputs([]Output{{ID: "out-1", Name: "Headset", Device: "Speakers (Headset)", Gain: -3}})
	cfg.SetAppMix("firefox.exe", -6.5, true)
	if _, err := cfg.AddBucket("Browser"); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	re := Load()
	if !re.SetupDone || re.Sink != "Monitor HDMI" || len(re.Outputs) != 1 || len(re.Buckets) != 4 {
		t.Fatalf("reloaded mismatch: setup=%v sink=%q outs=%d buckets=%d", re.SetupDone, re.Sink, len(re.Outputs), len(re.Buckets))
	}
	am := re.AppMixFor("firefox.exe")
	if am.Gain != -6.5 || !am.Mute {
		t.Fatalf("reloaded app mix = %+v, want -6.5 muted", am)
	}
}
