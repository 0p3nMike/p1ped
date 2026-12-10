// Package apps classifies running audio applications into buckets using
// weighted heuristics (executable name, game-library install path, and game
// engine middleware DLLs). Explicit user rules always override guesses.
package apps

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/0p3nMike/p1ped/internal/config"
)

type Kind string

const (
	KindGame  Kind = "game"
	KindChat  Kind = "chat"
	KindMedia Kind = "media"
)

const (
	weightName   = 10
	weightStore  = 6
	weightEngine = 5
)

var knownNames = func() map[string]Kind {
	m := map[string]Kind{}
	add := func(k Kind, names ...string) {
		for _, n := range names {
			m[n] = k
		}
	}
	add(KindMedia,
		"firefox.exe", "chrome.exe", "msedge.exe", "brave.exe", "opera.exe",
		"vivaldi.exe", "librewolf.exe", "waterfox.exe", "zen.exe", "floorp.exe",
		"arc.exe", "iexplore.exe",
		"applemusic.exe", "amplibraryagent.exe", "itunes.exe", "spotify.exe",
		"tidal.exe", "deezer.exe", "foobar2000.exe", "musicbee.exe", "aimp.exe",
		"winamp.exe", "vlc.exe", "mpv.exe", "mpc-hc.exe", "mpc-hc64.exe",
		"mpc-be64.exe", "potplayermini64.exe", "wmplayer.exe", "music.ui.exe",
		"video.ui.exe", "microsoft.media.player.exe", "plex.exe", "plexamp.exe",
		"kodi.exe", "stremio.exe",
		"alacritty.exe", "wezterm-gui.exe", "windowsterminal.exe",
	)
	add(KindChat,
		"discord.exe", "discordptb.exe", "discordcanary.exe", "vesktop.exe",
		"legcord.exe", "ts3client_win64.exe", "ts3client_win32.exe",
		"teamspeak.exe", "mumble.exe", "slack.exe", "ms-teams.exe", "teams.exe",
		"zoom.exe", "skype.exe", "signal.exe", "telegram.exe", "whatsapp.exe",
		"element.exe", "guilded.exe", "ciscocollabhost.exe", "ventrilo.exe",
	)
	add(KindGame,
		"wow.exe", "wowclassic.exe",
	)
	return m
}()

var storeFolders = []string{
	`\steamapps\common\`,
	`\epic games\`,
	`\gog galaxy\games\`,
	`\gog games\`,
	`\xboxgames\`,
	`\riot games\`,
	`\ubisoft game launcher\games\`,
	`\ea games\`,
	`\origin games\`,
	`\rockstar games\`,
	`\world of warcraft\`,
	`\itch\apps\`,
}

var engineFiles = []string{
	"unityplayer.dll",
	"gameassembly.dll",
	"steam_api64.dll", "steam_api.dll",
	"eossdk-win64-shipping.dll",
	"galaxy64.dll",
	"fmod.dll", "fmodstudio.dll",
	"bink2w64.dll", "binkw64.dll",
	"physx3_x64.dll", "physx_64.dll",
}

func guessKind(exe, path string, exists func(string) bool) (Kind, string) {
	score := map[Kind]int{}
	why := map[Kind]string{}
	note := func(k Kind, w int, reason string) {
		score[k] += w
		if why[k] == "" {
			why[k] = reason
		}
	}

	exe = strings.ToLower(exe)
	if k, ok := knownNames[exe]; ok {
		note(k, weightName, "known app")
	}
	if path != "" {
		lower := strings.ToLower(path)
		for _, f := range storeFolders {
			if strings.Contains(lower, f) {
				note(KindGame, weightStore, "game library ("+strings.Trim(f, `\`)+")")
				break
			}
		}
		dir := filepath.Dir(path)
		for _, f := range engineFiles {
			if exists(filepath.Join(dir, f)) {
				note(KindGame, weightEngine, "ships "+f)
				break
			}
		}
		if strings.HasSuffix(exe, "-shipping.exe") || strings.Contains(lower, `\binaries\win64\`) {
			note(KindGame, weightEngine, "Unreal Engine")
		}
	}

	var best Kind
	bestScore, tie := 0, false
	for k, s := range score {
		switch {
		case s > bestScore:
			best, bestScore, tie = k, s, false
		case s == bestScore:
			tie = true
		}
	}
	if tie {
		return "", ""
	}
	return best, why[best]
}

// GuessBucket returns the guessed bucket ID and reason if that bucket exists.
func GuessBucket(exe, path string, buckets []config.Bucket) (string, string) {
	if k, why := guessKind(exe, path, fileExists); k != "" {
		for _, b := range buckets {
			if b.ID == string(k) {
				return b.ID, why
			}
		}
	}
	return "", ""
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
