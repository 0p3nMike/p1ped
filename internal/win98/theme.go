// Package win98 provides p1ped's beveled Windows 98 dark/light Fyne chrome.
package win98

import (
	_ "embed"
	"image/color"
	"sync/atomic"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
)

//go:embed fonts/BigBlueTerm437NerdFontMono-Regular.ttf
var pixelFontBytes []byte

var pixelFont = &fyne.StaticResource{
	StaticName:    "BigBlueTerm437NerdFontMono-Regular.ttf",
	StaticContent: pixelFontBytes,
}

func Font() fyne.Resource { return pixelFont }

type Palette struct {
	Desktop     color.NRGBA
	ButtonFace  color.NRGBA
	BevelWhite  color.NRGBA
	BevelLight  color.NRGBA
	BevelShadow color.NRGBA
	BevelDark   color.NRGBA
	Text        color.NRGBA
	Muted       color.NRGBA
	Navy        color.NRGBA
	White       color.NRGBA
	Accent      color.NRGBA
	FieldBG     color.NRGBA
	OK          color.NRGBA
	Bad         color.NRGBA
	Warn        color.NRGBA
	Black       color.NRGBA
}

var Light = Palette{
	Desktop:     rgb(0x008080),
	ButtonFace:  rgb(0xC0C0C0),
	BevelWhite:  rgb(0xFFFFFF),
	BevelLight:  rgb(0xDFDFDF),
	BevelShadow: rgb(0x808080),
	BevelDark:   rgb(0x0A0A0A),
	Text:        rgb(0x222222),
	Muted:       rgb(0x4A4A4A),
	Navy:        rgb(0x000080),
	White:       rgb(0xFFFFFF),
	Accent:      rgb(0x008080),
	FieldBG:     rgb(0xFFFFFF),
	OK:          rgb(0x007A00),
	Bad:         rgb(0xA80000),
	Warn:        rgb(0x8A6D00),
	Black:       rgb(0x000000),
}

var Dark = Palette{
	Desktop:     rgb(0x05070A),
	ButtonFace:  rgb(0x111823),
	BevelWhite:  rgb(0x26333F),
	BevelLight:  rgb(0x1A2430),
	BevelShadow: rgb(0x070B10),
	BevelDark:   rgb(0x000000),
	Text:        rgb(0xD8D4C4),
	Muted:       rgb(0x8B8778),
	Navy:        rgb(0x1A2430),
	White:       rgb(0xC8FFD0),
	Accent:      rgb(0x62E670),
	FieldBG:     rgb(0x0A0E14),
	OK:          rgb(0x62E670),
	Bad:         rgb(0xB8453A),
	Warn:        rgb(0xD4A843),
	Black:       rgb(0x000000),
}

var current atomic.Pointer[Palette]

func init() { current.Store(&Dark) }

func Active() *Palette { return current.Load() }
func IsDark() bool     { return current.Load() == &Dark }
func SetDark(dark bool) {
	if dark {
		current.Store(&Dark)
		return
	}
	current.Store(&Light)
}

func Desktop() color.NRGBA     { return Active().Desktop }
func ButtonFace() color.NRGBA  { return Active().ButtonFace }
func BevelWhite() color.NRGBA  { return Active().BevelWhite }
func BevelLight() color.NRGBA  { return Active().BevelLight }
func BevelShadow() color.NRGBA { return Active().BevelShadow }
func BevelDark() color.NRGBA   { return Active().BevelDark }
func Text() color.NRGBA        { return Active().Text }
func Muted() color.NRGBA       { return Active().Muted }
func Navy() color.NRGBA        { return Active().Navy }
func White() color.NRGBA       { return Active().White }
func Accent() color.NRGBA      { return Active().Accent }
func FieldBG() color.NRGBA     { return Active().FieldBG }
func OK() color.NRGBA          { return Active().OK }
func Bad() color.NRGBA         { return Active().Bad }
func Warn() color.NRGBA        { return Active().Warn }
func Black() color.NRGBA       { return Active().Black }

func rgb(v uint32) color.NRGBA {
	return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 0xFF}
}

type Theme struct{}

var _ fyne.Theme = Theme{}

func (Theme) Color(name fyne.ThemeColorName, _ fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNameBackground, theme.ColorNameButton, theme.ColorNameDisabledButton,
		theme.ColorNameOverlayBackground, theme.ColorNameMenuBackground:
		return ButtonFace()
	case theme.ColorNameForeground:
		return Text()
	case theme.ColorNameForegroundOnPrimary:
		return White()
	case theme.ColorNameDisabled, theme.ColorNameScrollBar, theme.ColorNameSeparator:
		return BevelShadow()
	case theme.ColorNamePlaceHolder:
		return Muted()
	case theme.ColorNamePrimary, theme.ColorNameSelection, theme.ColorNameHover, theme.ColorNameFocus:
		return Navy()
	case theme.ColorNameInputBackground, theme.ColorNameInputBorder:
		return FieldBG()
	case theme.ColorNameShadow:
		return color.NRGBA{A: 0x40}
	case theme.ColorNameSuccess:
		return OK()
	case theme.ColorNameError:
		return Bad()
	case theme.ColorNameWarning:
		return Warn()
	}
	return theme.DefaultTheme().Color(name, theme.VariantLight)
}

func (Theme) Font(fyne.TextStyle) fyne.Resource       { return pixelFont }
func (Theme) Icon(n fyne.ThemeIconName) fyne.Resource { return theme.DefaultTheme().Icon(n) }

func (Theme) Size(name fyne.ThemeSizeName) float32 {
	switch name {
	case theme.SizeNameInputRadius, theme.SizeNameSelectionRadius, theme.SizeNameScrollBarRadius:
		return 0
	case theme.SizeNameText:
		return 13
	case theme.SizeNameInlineIcon:
		return 16
	case theme.SizeNamePadding:
		return 4
	case theme.SizeNameInnerPadding:
		return 6
	case theme.SizeNameInputBorder, theme.SizeNameSeparatorThickness:
		return 1
	case theme.SizeNameScrollBar:
		return 16
	}
	return theme.DefaultTheme().Size(name)
}
