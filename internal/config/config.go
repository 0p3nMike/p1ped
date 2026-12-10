// Package config persists p1ped's settings at %APPDATA%\p1ped\config.json.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	Version = 1
	GainMin = -60.0
	GainMax = 12.0
)

var (
	ErrNotRoutable = errors.New("that process is part of the audio engine and cannot be placed in a bucket")
	ErrPlumbing    = errors.New("that process is audio plumbing and is excluded from bucketing")
)

// DefaultPlumbing lists executables that should never be captured into buckets
// or rerouted (voice changers / broadcast tools that manage their own devices).
var DefaultPlumbing = []string{"voicemod.exe", "obs64.exe", "obs32.exe", "obs.exe"}

// Output is one playback destination: a headset, speakers, or a muted stream
// output captured by OBS ("Audio Output Capture").
type Output struct {
	ID     string  `json:"id"`               // stable key, e.g. "out-1", "stream"
	Name   string  `json:"name"`             // display label
	Device string  `json:"device"`           // Windows endpoint friendly name
	Gain   float64 `json:"gain"`             // output master trim, dB
	Mute   bool    `json:"mute,omitempty"`   // output master mute
	Stream bool    `json:"stream,omitempty"` // muted endpoint for OBS capture
}

// SendState holds one bucket's route and gain trim toward one Output.
type SendState struct {
	On   bool    `json:"on"`
	Gain float64 `json:"gain"` // dB, used when Bucket.Linked is false
}

// Bucket is a logical mixer channel (e.g. Game, Chat, Media, or user-created).
type Bucket struct {
	ID        string                `json:"id"`
	Name      string                `json:"name"`
	IsDefault bool                  `json:"isDefault,omitempty"`
	Gain      float64               `json:"gain"`
	Mute      bool                  `json:"mute,omitempty"`
	Linked    bool                  `json:"linked"`
	Sends     map[string]*SendState `json:"sends"`
}

// MicSettings holds the microphone DSP chain controls.
type MicSettings struct {
	Gain     float64 `json:"gain"`
	Mute     bool    `json:"mute,omitempty"`
	Gate     float64 `json:"gate"`
	Comp     float64 `json:"comp"`
	Denoiser float64 `json:"denoiser"`
	EQOn     bool    `json:"eqOn,omitempty"`
	EQBass   float64 `json:"eqBass"`
	EQMid    float64 `json:"eqMid"`
	EQHigh   float64 `json:"eqHigh"`
	Limit    float64 `json:"limit"`
	Channel  string  `json:"channel,omitempty"` // "left", "right", "both"
}

// MicConfig describes the optional microphone capture and DSP chain.
type MicConfig struct {
	Device   string          `json:"device,omitempty"`
	Settings MicSettings     `json:"settings"`
	Routes   map[string]bool `json:"routes,omitempty"` // output ID -> routed
}

// MonitorConfig describes an optional auxiliary capture input (for example a
// virtual cable carrying a soundboard monitor) mixed to local outputs.
type MonitorConfig struct {
	Device string          `json:"device,omitempty"`
	Gain   float64         `json:"gain"`
	Mute   bool            `json:"mute,omitempty"`
	Routes map[string]bool `json:"routes,omitempty"`
}

// AppMix holds per-application level and mute overrides inside p1ped.
type AppMix struct {
	Gain float64 `json:"gain"` // dB, -60..+12
	Mute bool    `json:"mute,omitempty"`
}

// Config is the complete persisted state of p1ped.
type Config struct {
	Version   int                `json:"version"`
	SetupDone bool               `json:"setupDone"`
	Theme     string             `json:"theme"`
	AutoSort  bool               `json:"autoSort"`
	Sink      string             `json:"sink"` // silent Windows default output apps play into
	Outputs   []Output           `json:"outputs"`
	Buckets   []*Bucket          `json:"buckets"`
	Rules     map[string]string  `json:"rules"`    // lowercased exe -> bucket ID
	AppMixes  map[string]*AppMix `json:"appMixes"` // lowercased exe -> gain/mute
	Plumbing  []string           `json:"plumbing"`
	Mic       MicConfig          `json:"mic"`
	Monitor   MonitorConfig      `json:"monitor"`

	mu   sync.Mutex
	path string
}

// Defaults returns a clean starting configuration with three standard buckets.
func Defaults() *Config {
	mk := func(id, name string, def bool) *Bucket {
		return &Bucket{
			ID: id, Name: name, IsDefault: def, Linked: true,
			Sends: map[string]*SendState{},
		}
	}
	return &Config{
		Version:  Version,
		Theme:    "dark",
		AutoSort: true,
		Outputs:  []Output{},
		Buckets: []*Bucket{
			mk("game", "Game", true),
			mk("chat", "Chat", false),
			mk("media", "Media", false),
		},
		Rules:    map[string]string{},
		AppMixes: map[string]*AppMix{},
		Plumbing: append([]string(nil), DefaultPlumbing...),
		Mic: MicConfig{
			Settings: MicSettings{Limit: 12, Channel: "both"},
			Routes:   map[string]bool{},
		},
		Monitor: MonitorConfig{
			Routes: map[string]bool{},
		},
	}
}

// Path returns %APPDATA%\p1ped\config.json.
func Path() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "p1ped", "config.json"), nil
}

// Load reads config.json from disk, falling back to Defaults if absent or corrupt.
func Load() *Config {
	cfg := Defaults()
	p, err := Path()
	if err != nil {
		log.Printf("config: user config dir unavailable (%v); using defaults", err)
		return cfg
	}
	cfg.path = p
	raw, err := os.ReadFile(p)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("config: read %s failed (%v); using defaults", p, err)
		}
		return cfg
	}
	cfg.Buckets = nil
	if err := json.Unmarshal(raw, cfg); err != nil {
		kept := p + ".corrupt-" + time.Now().Format("20060102-150405")
		_ = os.WriteFile(kept, raw, 0o644)
		log.Printf("config: parse %s failed (%v); kept backup at %s", p, err, kept)
		fresh := Defaults()
		fresh.path = p
		return fresh
	}
	cfg.normalise()
	return cfg
}

func (c *Config) normalise() {
	if len(c.Buckets) == 0 {
		c.Buckets = Defaults().Buckets
	}
	hasDefault := false
	for _, b := range c.Buckets {
		if b.IsDefault {
			hasDefault = true
			break
		}
	}
	if !hasDefault {
		c.Buckets[0].IsDefault = true
	}
	if c.Rules == nil {
		c.Rules = map[string]string{}
	}
	if c.AppMixes == nil {
		c.AppMixes = map[string]*AppMix{}
	}
	if c.Plumbing == nil {
		c.Plumbing = append([]string(nil), DefaultPlumbing...)
	}
	if c.Mic.Routes == nil {
		c.Mic.Routes = map[string]bool{}
	}
	if c.Mic.Settings.Channel == "" {
		c.Mic.Settings.Channel = "both"
	}
	if c.Mic.Settings.Limit == 0 {
		c.Mic.Settings.Limit = 12
	}
	if c.Monitor.Routes == nil {
		c.Monitor.Routes = map[string]bool{}
	}
	if c.Theme != "light" && c.Theme != "dark" {
		c.Theme = "dark"
	}
	for i := range c.Outputs {
		c.Outputs[i].Gain = ClampGain(c.Outputs[i].Gain)
	}
	validBuckets := map[string]bool{}
	for _, b := range c.Buckets {
		validBuckets[b.ID] = true
		b.Gain = ClampGain(b.Gain)
		if b.Sends == nil {
			b.Sends = map[string]*SendState{}
		}
		for _, o := range c.Outputs {
			st, ok := b.Sends[o.ID]
			if !ok {
				b.Sends[o.ID] = &SendState{On: true, Gain: b.Gain}
			} else {
				st.Gain = ClampGain(st.Gain)
			}
		}
	}
	for exe, id := range c.Rules {
		if !validBuckets[id] || !Routable(exe) || c.IsPlumbing(exe) {
			delete(c.Rules, exe)
		}
	}
	for exe, am := range c.AppMixes {
		if am == nil {
			delete(c.AppMixes, exe)
			continue
		}
		am.Gain = ClampGain(am.Gain)
	}
}

// ClampGain clamps v to [GainMin, GainMax], mapping NaN to 0.
func ClampGain(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	if v < GainMin {
		return GainMin
	}
	if v > GainMax {
		return GainMax
	}
	return v
}

// Routable reports whether an executable may be placed in a bucket.
func Routable(exe string) bool {
	e := strings.ToLower(strings.TrimSpace(exe))
	switch {
	case e == "":
		return false
	case e == "audiodg.exe", e == "p1ped.exe", strings.HasPrefix(e, "voicemeeter"):
		return false
	}
	return true
}

// IsPlumbing reports whether an executable is on the Plumbing exclusion list.
func (c *Config) IsPlumbing(exe string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	lower := strings.ToLower(exe)
	for _, p := range c.Plumbing {
		if strings.ToLower(p) == lower {
			return true
		}
	}
	return false
}

// RuleFor returns the explicit bucket rule for exe, if any.
func (c *Config) RuleFor(exe string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.Rules[strings.ToLower(exe)]
	return v, ok
}

// SetRule assigns exe to bucketID (or clears the rule when bucketID == "").
func (c *Config) SetRule(exe, bucketID string) error {
	if bucketID != "" && !Routable(exe) {
		return ErrNotRoutable
	}
	if bucketID != "" && c.IsPlumbing(exe) {
		return ErrPlumbing
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	lower := strings.ToLower(exe)
	if bucketID == "" {
		delete(c.Rules, lower)
		return nil
	}
	c.Rules[lower] = bucketID
	return nil
}

// AppMixFor returns the per-app gain/mute override (defaults to 0 dB, unmuted).
func (c *Config) AppMixFor(exe string) AppMix {
	c.mu.Lock()
	defer c.mu.Unlock()
	if am := c.AppMixes[strings.ToLower(exe)]; am != nil {
		return *am
	}
	return AppMix{}
}

// SetAppMix updates the per-app gain and mute for exe.
func (c *Config) SetAppMix(exe string, gain float64, mute bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	lower := strings.ToLower(exe)
	gain = ClampGain(gain)
	if gain == 0 && !mute {
		delete(c.AppMixes, lower)
		return
	}
	c.AppMixes[lower] = &AppMix{Gain: gain, Mute: mute}
}

// DefaultBucketID returns the ID of the default bucket.
func (c *Config) DefaultBucketID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, b := range c.Buckets {
		if b.IsDefault {
			return b.ID
		}
	}
	if len(c.Buckets) > 0 {
		return c.Buckets[0].ID
	}
	return ""
}

// AddBucket adds a custom bucket with a unique slug ID and routes it to every
// configured output at unity.
func (c *Config) AddBucket(name string) (*Bucket, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("bucket name cannot be empty")
	}
	base := slugify(name)
	c.mu.Lock()
	defer c.mu.Unlock()
	id := base
	for n := 2; c.bucketLocked(id) != nil; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	b := &Bucket{
		ID: id, Name: name, Linked: true,
		Sends: map[string]*SendState{},
	}
	for _, o := range c.Outputs {
		b.Sends[o.ID] = &SendState{On: true, Gain: 0}
	}
	c.Buckets = append(c.Buckets, b)
	return b, nil
}

// RemoveBucket deletes a non-default bucket and clears any rules pointing to it.
func (c *Config) RemoveBucket(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.Buckets) <= 1 {
		return errors.New("cannot remove the last bucket")
	}
	idx := -1
	for i, b := range c.Buckets {
		if b.ID == id {
			if b.IsDefault {
				return errors.New("cannot remove the default bucket")
			}
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("bucket %q not found", id)
	}
	c.Buckets = append(c.Buckets[:idx], c.Buckets[idx+1:]...)
	for exe, bid := range c.Rules {
		if bid == id {
			delete(c.Rules, exe)
		}
	}
	return nil
}

// SetOutputs replaces the output list, preserving send settings for surviving IDs.
func (c *Config) SetOutputs(outs []Output) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := make([]Output, len(outs))
	copy(cp, outs)
	live := map[string]bool{}
	for i := range cp {
		cp[i].Gain = ClampGain(cp[i].Gain)
		live[cp[i].ID] = true
	}
	c.Outputs = cp
	for _, b := range c.Buckets {
		if b.Sends == nil {
			b.Sends = map[string]*SendState{}
		}
		for oid := range b.Sends {
			if !live[oid] {
				delete(b.Sends, oid)
			}
		}
		for _, o := range cp {
			if _, ok := b.Sends[o.ID]; !ok {
				b.Sends[o.ID] = &SendState{On: true, Gain: b.Gain}
			}
		}
	}
}

// Snapshot returns a thread-safe deep-ish copy of buckets and outputs for reading.
func (c *Config) Snapshot() (buckets []Bucket, outputs []Output, sink string, autoSort bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	outputs = append([]Output(nil), c.Outputs...)
	buckets = make([]Bucket, len(c.Buckets))
	for i, b := range c.Buckets {
		cp := *b
		cp.Sends = make(map[string]*SendState, len(b.Sends))
		for k, v := range b.Sends {
			st := *v
			cp.Sends[k] = &st
		}
		buckets[i] = cp
	}
	return buckets, outputs, c.Sink, c.AutoSort
}

// Mutate runs fn under the config mutex so callers can update fields safely.
func (c *Config) Mutate(fn func(cfg *Config)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fn(c)
}

func (c *Config) bucketLocked(id string) *Bucket {
	for _, b := range c.Buckets {
		if b.ID == id {
			return b
		}
	}
	return nil
}

func slugify(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '_':
			if b.Len() > 0 && b.String()[b.Len()-1] != '-' {
				b.WriteByte('-')
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "bucket"
	}
	return out
}

// Save writes config.json atomically via temp + rename.
func (c *Config) Save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.path == "" {
		p, err := Path()
		if err != nil {
			return err
		}
		c.path = p
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, c.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// SaveQuiet saves and logs any error without interrupting UI actions.
func (c *Config) SaveQuiet() {
	if err := c.Save(); err != nil {
		log.Printf("config: save failed: %v", err)
	}
}
