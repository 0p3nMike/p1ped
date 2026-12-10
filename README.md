# p1ped

a first iteration of a virtual audio mixer to help you pipe and control desktop audio — standalone native windows audio mixing with no voicemeeter, no steelseries gg, and no custom kernel driver required.

## what it does

- **per-app audio buckets:** group running apps into `game`, `chat`, `media`, or your own custom buckets.
- **weighted auto-sorting:** automatically classifies browsers, music players, chat apps, and games (by name, game-store folder, or engine DLLs). explicit rules always override guesses.
- **per-app volume & mute:** adjust or mute any individual app inside `p1ped` without touching windows volume mixer.
- **multi-output mixing:** play to multiple headphones and speakers simultaneously with linked or independent per-output bucket levels (plus an optional muted output for OBS audio output capture).
- **microphone DSP & monitor input:** built-in mic chain (gain, gate, compressor, downward-expander denoiser, 3-band EQ, limiter) plus an optional auxiliary monitor input (for example a virtual cable carrying a soundboard monitor).
- **engine health telemetry:** live per-device buffer fill, crystal clock-drift correction (ppm), underrun/reset counters, and one-click device reconnect.

## how it works (no kernel driver)

1. windows' default playback device is set to an unused silent **sink** (an unused monitor HDMI/DP audio output, steam streaming speakers, or free VB-CABLE).
2. `p1ped` captures each running application individually using windows' documented **WASAPI per-process loopback** API (`ActivateAudioInterfaceAsync`, windows 10 build 20348+ / windows 11).
3. a dedicated MMCSS `"Pro Audio"` high-resolution mixer thread sums each bucket and renders via shared-mode WASAPI to every configured headset/speaker with adaptive cubic resampling for clock drift.
4. for OBS streaming, `p1ped` mutes a chosen spare output endpoint and renders your stream mix into it; OBS records it cleanly via **Audio Output Capture** (windows loopback ignores endpoint mute).

## requirements

- windows 10 (build 20348 or later) or windows 11 (x64)
- at least one unused audio output to act as the silent sink (an unused HDMI/DP monitor output, steam streaming speakers, or [VB-CABLE](https://vb-audio.com/Cable/))

## building from source

requires Go 1.24+ and a C compiler (MinGW-w64 / GCC for fyne).

```powershell
git clone https://github.com/0p3nMike/p1ped.git
cd p1ped
go test -race ./...
go build -trimpath -tags migrated_fynedo -ldflags "-H=windowsgui -s -w -X 'github.com/0p3nMike/p1ped/internal/ui.Version=v1.0.0'" -o p1ped.exe ./cmd/p1ped
```

> **windows smartscreen note:** release binaries downloaded from github are currently unsigned. on first launch, windows smartscreen may show *"Windows protected your PC"* — click **More info → Run anyway** (or build from source above).

## license

GNU General Public License v3.0 — see [LICENSE](LICENSE).
