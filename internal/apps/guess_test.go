package apps

import (
	"testing"

	"github.com/0p3nMike/p1ped/internal/config"
)

func TestGuessKind(t *testing.T) {
	never := func(string) bool { return false }
	if k, _ := guessKind("firefox.exe", "", never); k != KindMedia {
		t.Errorf("firefox -> %q, want media", k)
	}
	if k, _ := guessKind("discord.exe", "", never); k != KindChat {
		t.Errorf("discord -> %q, want chat", k)
	}
	if k, _ := guessKind("eldenring.exe", `C:\Games\steamapps\common\ELDEN RING\Game\eldenring.exe`, never); k != KindGame {
		t.Errorf("steam game -> %q, want game", k)
	}
	if k, _ := guessKind("indie.exe", `C:\Games\Indie\indie.exe`, func(p string) bool { return p == `C:\Games\Indie\unityplayer.dll` }); k != KindGame {
		t.Errorf("unity game -> %q, want game", k)
	}
	buckets, _, _, _ := config.Defaults().Snapshot()
	if id, _ := GuessBucket("spotify.exe", "", buckets); id != "media" {
		t.Errorf("GuessBucket spotify -> %q, want media", id)
	}
}
