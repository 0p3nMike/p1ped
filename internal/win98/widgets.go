package win98

import (
	"image"
	"image/color"
	"math"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
)

// --- Bevel ------------------------------------------------------------------

type BevelStyle int

const (
	Raised BevelStyle = iota
	Sunken
	Thin
)

const bevelThickness = 2

type Bevel struct {
	widget.BaseWidget
	Style   BevelStyle
	Fill    color.Color
	Content fyne.CanvasObject
	Padding float32
}

func NewBevel(style BevelStyle, fill color.Color, content fyne.CanvasObject) *Bevel {
	b := &Bevel{Style: style, Fill: fill, Content: content, Padding: 4}
	b.ExtendBaseWidget(b)
	return b
}

func NewPanel(content fyne.CanvasObject) *Bevel { return NewBevel(Raised, ButtonFace(), content) }
func NewWell(content fyne.CanvasObject) *Bevel  { return NewBevel(Sunken, FieldBG(), content) }

func (b *Bevel) tones() (outerTL, outerBR, innerTL, innerBR color.Color) {
	switch b.Style {
	case Sunken:
		return BevelShadow(), BevelWhite(), BevelDark(), BevelLight()
	case Thin:
		return BevelShadow(), BevelWhite(), BevelShadow(), BevelWhite()
	default:
		return BevelWhite(), BevelDark(), BevelLight(), BevelShadow()
	}
}

func (b *Bevel) CreateRenderer() fyne.WidgetRenderer {
	r := &bevelRenderer{bevel: b, bg: canvas.NewRectangle(b.Fill)}
	for i := range r.edges {
		r.edges[i] = canvas.NewRectangle(color.Transparent)
	}
	r.applyTones()
	return r
}

func (b *Bevel) MinSize() fyne.Size {
	b.ExtendBaseWidget(b)
	inset := 2 * (bevelThickness + b.Padding)
	if b.Content == nil {
		return fyne.NewSize(inset, inset)
	}
	m := b.Content.MinSize()
	return fyne.NewSize(m.Width+inset, m.Height+inset)
}

type bevelRenderer struct {
	bevel *Bevel
	bg    *canvas.Rectangle
	edges [8]*canvas.Rectangle
}

func (r *bevelRenderer) applyTones() {
	oTL, oBR, iTL, iBR := r.bevel.tones()
	r.edges[0].FillColor, r.edges[1].FillColor = oTL, oTL
	r.edges[2].FillColor, r.edges[3].FillColor = oBR, oBR
	r.edges[4].FillColor, r.edges[5].FillColor = iTL, iTL
	r.edges[6].FillColor, r.edges[7].FillColor = iBR, iBR
}

func (r *bevelRenderer) Layout(size fyne.Size) {
	r.bg.Resize(size)
	r.bg.Move(fyne.NewPos(0, 0))
	w, h := size.Width, size.Height
	place := func(i int, x, y, rw, rh float32) {
		r.edges[i].Move(fyne.NewPos(x, y))
		r.edges[i].Resize(fyne.NewSize(rw, rh))
	}
	place(0, 0, 0, w, 1)
	place(1, 0, 0, 1, h)
	place(2, 0, h-1, w, 1)
	place(3, w-1, 0, 1, h)
	place(4, 1, 1, w-2, 1)
	place(5, 1, 1, 1, h-2)
	place(6, 1, h-2, w-2, 1)
	place(7, w-2, 1, 1, h-2)
	if r.bevel.Content != nil {
		inset := bevelThickness + r.bevel.Padding
		r.bevel.Content.Move(fyne.NewPos(inset, inset))
		r.bevel.Content.Resize(fyne.NewSize(w-2*inset, h-2*inset))
	}
}

func (r *bevelRenderer) MinSize() fyne.Size { return r.bevel.MinSize() }
func (r *bevelRenderer) Refresh() {
	if r.bevel.Style == Raised {
		r.bg.FillColor = ButtonFace()
	} else if r.bevel.Style == Sunken {
		r.bg.FillColor = FieldBG()
	}
	r.bg.Refresh()
	r.applyTones()
	for _, e := range r.edges {
		e.Refresh()
	}
	if r.bevel.Content != nil {
		r.bevel.Content.Refresh()
	}
}
func (r *bevelRenderer) Objects() []fyne.CanvasObject {
	out := make([]fyne.CanvasObject, 0, 10)
	out = append(out, r.bg)
	for _, e := range r.edges {
		out = append(out, e)
	}
	if r.bevel.Content != nil {
		out = append(out, r.bevel.Content)
	}
	return out
}
func (r *bevelRenderer) Destroy() {}

// --- Button -----------------------------------------------------------------

type Button struct {
	widget.BaseWidget
	Text     string
	OnTapped func()
	Active   bool
	Danger   bool

	pressed  bool
	hovered  bool
	disabled bool
}

func NewButton(text string, tapped func()) *Button {
	b := &Button{Text: text, OnTapped: tapped}
	b.ExtendBaseWidget(b)
	return b
}

func (b *Button) SetText(s string) {
	if b.Text != s {
		b.Text = s
		b.Refresh()
	}
}
func (b *Button) SetActive(on bool) {
	if b.Active != on {
		b.Active = on
		b.Refresh()
	}
}
func (b *Button) SetDanger(on bool) {
	if b.Danger != on {
		b.Danger = on
		b.Refresh()
	}
}
func (b *Button) Disable() {
	if !b.disabled {
		b.disabled = true
		b.Refresh()
	}
}
func (b *Button) Enable() {
	if b.disabled {
		b.disabled = false
		b.Refresh()
	}
}
func (b *Button) Disabled() bool { return b.disabled }
func (b *Button) down() bool     { return b.pressed || b.Active }

func (b *Button) Tapped(*fyne.PointEvent) {
	if !b.disabled && b.OnTapped != nil {
		b.OnTapped()
	}
}
func (b *Button) MouseDown(*desktop.MouseEvent) {
	if !b.disabled {
		b.pressed = true
		b.Refresh()
	}
}
func (b *Button) MouseUp(*desktop.MouseEvent) { b.pressed = false; b.Refresh() }
func (b *Button) MouseIn(*desktop.MouseEvent) {
	if !b.disabled {
		b.hovered = true
		b.Refresh()
	}
}
func (b *Button) MouseMoved(*desktop.MouseEvent) {}
func (b *Button) MouseOut()                      { b.hovered, b.pressed = false, false; b.Refresh() }

func (b *Button) MinSize() fyne.Size {
	b.ExtendBaseWidget(b)
	t := fyne.MeasureText(b.Text, 12, fyne.TextStyle{Monospace: true})
	return fyne.NewSize(t.Width+16, t.Height+8)
}

func (b *Button) CreateRenderer() fyne.WidgetRenderer {
	lbl := canvas.NewText(b.Text, Text())
	lbl.TextStyle = fyne.TextStyle{Monospace: true}
	lbl.TextSize = 12
	lbl.Alignment = fyne.TextAlignCenter
	return &buttonRenderer{b: b, face: canvas.NewRaster(b.draw), lbl: lbl}
}

func (b *Button) draw(w, h int) image.Image {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	if w <= 0 || h <= 0 {
		return img
	}
	face := ButtonFace()
	if b.hovered && !b.down() {
		add := func(v uint8) uint8 {
			if int(v)+10 > 255 {
				return 255
			}
			return v + 10
		}
		face = color.NRGBA{R: add(face.R), G: add(face.G), B: add(face.B), A: face.A}
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, face)
		}
	}
	oTL, oBR, iTL, iBR := BevelWhite(), BevelDark(), BevelLight(), BevelShadow()
	if b.down() {
		oTL, oBR, iTL, iBR = BevelShadow(), BevelWhite(), BevelDark(), BevelLight()
	}
	line := func(x0, y0, x1, y1 int, c color.NRGBA) {
		for y := y0; y <= y1 && y < h; y++ {
			for x := x0; x <= x1 && x < w; x++ {
				if x >= 0 && y >= 0 {
					img.Set(x, y, c)
				}
			}
		}
	}
	line(0, 0, w-1, 0, oTL)
	line(0, 0, 0, h-1, oTL)
	line(0, h-1, w-1, h-1, oBR)
	line(w-1, 0, w-1, h-1, oBR)
	line(1, 1, w-2, 1, iTL)
	line(1, 1, 1, h-2, iTL)
	line(1, h-2, w-2, h-2, iBR)
	line(w-2, 1, w-2, h-2, iBR)
	return img
}

type buttonRenderer struct {
	b    *Button
	face *canvas.Raster
	lbl  *canvas.Text
}

func (r *buttonRenderer) Layout(sz fyne.Size) {
	r.face.Resize(sz)
	r.face.Move(fyne.NewPos(0, 0))
	h := r.lbl.MinSize().Height
	var off float32
	if r.b.down() {
		off = 1
	}
	r.lbl.Move(fyne.NewPos(off, (sz.Height-h)/2+off))
	r.lbl.Resize(fyne.NewSize(sz.Width, h))
}
func (r *buttonRenderer) MinSize() fyne.Size { return r.b.MinSize() }
func (r *buttonRenderer) Refresh() {
	r.lbl.Text = r.b.Text
	r.lbl.Color = Text()
	if r.b.Danger {
		r.lbl.Color = Bad()
	}
	if r.b.disabled {
		r.lbl.Color = Muted()
	}
	r.lbl.Refresh()
	r.face.Refresh()
}
func (r *buttonRenderer) Objects() []fyne.CanvasObject { return []fyne.CanvasObject{r.face, r.lbl} }
func (r *buttonRenderer) Destroy()                     {}

// --- LED --------------------------------------------------------------------

type LEDState int

const (
	LEDOff LEDState = iota
	LEDOn
	LEDWarn
	LEDIdle
)

type LED struct {
	widget.BaseWidget
	State LEDState
}

func NewLED(state LEDState) *LED {
	l := &LED{State: state}
	l.ExtendBaseWidget(l)
	return l
}
func (l *LED) Set(state LEDState) {
	if l.State != state {
		l.State = state
		l.Refresh()
	}
}
func (l *LED) MinSize() fyne.Size { l.ExtendBaseWidget(l); return fyne.NewSize(11, 11) }
func (l *LED) CreateRenderer() fyne.WidgetRenderer {
	return &rasterRenderer{min: l.MinSize, raster: canvas.NewRaster(func(w, h int) image.Image {
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		fill := color.NRGBA{0x77, 0x77, 0x77, 0xff}
		switch l.State {
		case LEDOn:
			fill = color.NRGBA{0x16, 0xc6, 0x0c, 0xff}
		case LEDOff:
			fill = color.NRGBA{0xc5, 0x0f, 0x1f, 0xff}
		case LEDWarn:
			fill = color.NRGBA{0xf7, 0xbd, 0x00, 0xff}
		}
		border := color.NRGBA{0x55, 0x55, 0x55, 0xff}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				if x == 0 || y == 0 || x == w-1 || y == h-1 {
					img.Set(x, y, border)
				} else {
					img.Set(x, y, fill)
				}
			}
		}
		return img
	})}
}

// --- Fader ------------------------------------------------------------------

type Fader struct {
	widget.BaseWidget
	Value    float64
	Min, Max float64
	Step     float64
	OnChange func(float64)
	dragging bool
}

func NewFader(min, max, value float64) *Fader {
	f := &Fader{Min: min, Max: max, Step: 0.5}
	f.Value = f.clamp(value)
	f.ExtendBaseWidget(f)
	return f
}

func (f *Fader) clamp(v float64) float64 {
	if math.IsNaN(v) {
		return f.Min
	}
	return math.Max(f.Min, math.Min(f.Max, v))
}

func (f *Fader) SetValue(v float64) {
	v = f.clamp(v)
	if math.Abs(f.Value-v) < 0.05 {
		return
	}
	f.Value = v
	f.Refresh()
}

func (f *Fader) Dragging() bool { return f.dragging }

func (f *Fader) MinSize() fyne.Size { l := fyne.NewSize(100, 22); f.ExtendBaseWidget(f); return l }

func (f *Fader) setFromX(x, width float32) {
	usable := float64(width) - 11
	if usable <= 0 || f.Max == f.Min {
		return
	}
	frac := math.Max(0, math.Min(1, (float64(x)-5.5)/usable))
	step := f.Step
	if step <= 0 {
		step = 0.5
	}
	v := f.clamp(math.Round((f.Min+frac*(f.Max-f.Min))/step) * step)
	if v == f.Value {
		return
	}
	f.Value = v
	f.Refresh()
	if f.OnChange != nil {
		f.OnChange(v)
	}
}

func (f *Fader) Tapped(e *fyne.PointEvent) { f.setFromX(e.Position.X, f.Size().Width) }
func (f *Fader) Dragged(e *fyne.DragEvent) {
	f.dragging = true
	f.setFromX(e.Position.X, f.Size().Width)
}
func (f *Fader) DragEnd() { f.dragging = false }
func (f *Fader) Scrolled(e *fyne.ScrollEvent) {
	notch := (f.Max - f.Min) / 40
	if notch <= 0 {
		notch = 1
	}
	if e.Scrolled.DY < 0 {
		notch = -notch
	}
	step := f.Step
	if step <= 0 {
		step = 0.5
	}
	v := f.clamp(math.Round((f.Value+notch)/step) * step)
	if v != f.Value {
		f.Value = v
		f.Refresh()
		if f.OnChange != nil {
			f.OnChange(v)
		}
	}
}

func (f *Fader) CreateRenderer() fyne.WidgetRenderer {
	return &rasterRenderer{min: f.MinSize, raster: canvas.NewRaster(func(w, h int) image.Image {
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		if w <= 0 || h <= 0 {
			return img
		}
		face := ButtonFace()
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				img.Set(x, y, face)
			}
		}
		trackY := (h - 4) / 2
		for x := 0; x < w; x++ {
			for y := trackY; y < trackY+4 && y < h; y++ {
				img.Set(x, y, FieldBG())
			}
			img.Set(x, trackY, BevelShadow())
			if trackY+3 < h {
				img.Set(x, trackY+3, BevelWhite())
			}
		}
		frac := 0.0
		if f.Max != f.Min {
			frac = (f.Value - f.Min) / (f.Max - f.Min)
		}
		tx := int(frac * float64(max(w-11, 0)))
		ty := max((h-20)/2, 0)
		th := min(20, h-ty)
		for y := ty; y < ty+th; y++ {
			for x := tx; x < tx+11 && x < w; x++ {
				switch {
				case x == tx || y == ty:
					img.Set(x, y, BevelWhite())
				case x == tx+10 || y == ty+th-1:
					img.Set(x, y, BevelDark())
				case x == tx+1 || y == ty+1:
					img.Set(x, y, BevelLight())
				case x == tx+9 || y == ty+th-2:
					img.Set(x, y, BevelShadow())
				default:
					img.Set(x, y, face)
				}
			}
		}
		return img
	})}
}

// --- Meter ------------------------------------------------------------------

type Meter struct {
	widget.BaseWidget
	level float64
	peak  float64
	Dim   bool
}

func NewHMeter() *Meter {
	m := &Meter{}
	m.ExtendBaseWidget(m)
	return m
}

func (m *Meter) Set(level float64) {
	if level < 0 {
		level = 0
	}
	m.level = level
	if level >= m.peak {
		m.peak = level
	} else {
		m.peak *= 0.94
		if m.peak < level {
			m.peak = level
		}
	}
	m.Refresh()
}

func (m *Meter) MinSize() fyne.Size { m.ExtendBaseWidget(m); return fyne.NewSize(90, 12) }

func (m *Meter) CreateRenderer() fyne.WidgetRenderer {
	return &rasterRenderer{min: m.MinSize, raster: canvas.NewRaster(func(w, h int) image.Image {
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		if w <= 0 || h <= 0 {
			return img
		}
		well := FieldBG()
		if IsDark() {
			well = Black()
		}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				img.Set(x, y, well)
			}
		}
		dbFrac := func(lin float64) float64 {
			if lin <= 0 {
				return 0
			}
			db := 20 * math.Log10(lin)
			if db <= -60 {
				return 0
			}
			if db > 0 {
				db = 0
			}
			return 1 - db/-60
		}
		lit := int(dbFrac(m.level) * float64(w))
		peakAt := int(dbFrac(m.peak) * float64(w))
		col := func(frac float64) color.NRGBA {
			c := OK()
			if frac > 0.92 {
				c = Bad()
			} else if frac > 0.78 {
				c = Warn()
			}
			if m.Dim {
				c = color.NRGBA{R: c.R / 2, G: c.G / 2, B: c.B / 2, A: c.A}
			}
			return c
		}
		for x := 0; x < lit && x < w; x++ {
			if x%4 >= 3 {
				continue
			}
			c := col(float64(x+1) / float64(w))
			for y := 0; y < h; y++ {
				img.Set(x, y, c)
			}
		}
		if m.peak > 0 && peakAt > 0 && peakAt <= w {
			c := col(float64(peakAt) / float64(w))
			for y := 0; y < h; y++ {
				img.Set(peakAt-1, y, c)
			}
		}
		return img
	})}
}

type rasterRenderer struct {
	min    func() fyne.Size
	raster *canvas.Raster
}

func (r *rasterRenderer) Layout(sz fyne.Size)          { r.raster.Resize(sz); r.raster.Move(fyne.NewPos(0, 0)) }
func (r *rasterRenderer) MinSize() fyne.Size           { return r.min() }
func (r *rasterRenderer) Refresh()                     { r.raster.Refresh() }
func (r *rasterRenderer) Objects() []fyne.CanvasObject { return []fyne.CanvasObject{r.raster} }
func (r *rasterRenderer) Destroy()                     {}
