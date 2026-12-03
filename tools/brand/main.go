// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Command brand draws token-rack-city's logo files from one definition:
// the Brick (a banded stack of bills) and the Tube wordmark, set in
// Monoton and converted to outlines so nothing needs the font. Run it from
// the repository root after changing anything here:
//
//	go run ./tools/brand
//
// It writes:
//
//	docs/brand/logo-night.svg, logo-day.svg   lockups for the README
//	docs/brand/social.png                     the repository's social preview
//	server/internal/web/static/{mark,wordmark,favicon}.svg
//	packaging/windows/trc.ico                 the MSI's icon
//	client/cmd/trc/rsrc_windows_*.syso        trc.exe's icon
package main

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tc-hib/winres"
	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

// Monoton is by Vernon Adams, under the SIL Open Font License (OFL.txt).
//
//go:embed Monoton-Regular.ttf
var monoton []byte

// palette is one theme's colors for the mark and the wordmark.
type palette struct {
	top, right, left, lines, band, bandSide, word, glow string
}

var (
	// Greenback Night: the night ground is #0b0918.
	night = palette{top: "#2bd67b", right: "#21985d", left: "#196545", lines: "#7fe3ad",
		band: "#efe6c8", bandSide: "#d9cfa8", word: "#ffd6f6", glow: "#ff4fd8"}
	// Its day version, on #f3f0fa: deeper steps of the same hues.
	day = palette{top: "#0d8a4a", right: "#0a6b39", left: "#08522c", lines: "#4fbf84",
		band: "#efe6c8", bandSide: "#d9cfa8", word: "#c4128f"}
)

const tileColor = "#14112a" // the app icon's ground, in both themes

type pt struct{ x, y float64 }

type shape struct {
	class string
	pts   []pt
}

// The Brick, in a 116×116 box centered on (58, 58): a stack of bills seen
// from above at an angle, with a paper band around it.
var brick = []shape{
	{"l", []pt{{16, 44}, {58, 64}, {58, 92}, {16, 72}}},
	{"r", []pt{{58, 64}, {100, 44}, {100, 72}, {58, 92}}},
	{"t", []pt{{16, 44}, {58, 24}, {100, 44}, {58, 64}}},
	{"b", []pt{{33.6, 35.6}, {40.4, 32.4}, {82.4, 52.4}, {75.6, 55.6}}},
	{"s", []pt{{75.6, 55.6}, {82.4, 52.4}, {82.4, 80.4}, {75.6, 83.6}}},
}

// billLines are the edges of the bills on the two sides.
func billLines() string {
	var b strings.Builder
	for _, k := range []float64{7, 14, 21} {
		fmt.Fprintf(&b, `<path class="k" d="M16 %s L58 %s M58 %s L100 %s"/>`, n(44+k), n(64+k), n(64+k), n(44+k))
	}
	return b.String()
}

func brickSVG() string {
	var b strings.Builder
	for i, s := range brick {
		if i == 3 { // the lines go under the band
			b.WriteString(billLines())
		}
		fmt.Fprintf(&b, `<path class="%s" d="%s"/>`, s.class, polyPath(s.pts))
	}
	return b.String()
}

func polyPath(ps []pt) string {
	var b strings.Builder
	for i, p := range ps {
		if i == 0 {
			b.WriteString("M")
		} else {
			b.WriteString(" L")
		}
		b.WriteString(n(p.x) + " " + n(p.y))
	}
	return b.String() + " Z"
}

func n(v float64) string {
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}

func style(p palette) string {
	s := fmt.Sprintf(".t{fill:%s}.r{fill:%s}.l{fill:%s}.b{fill:%s}.s{fill:%s}.k{stroke:%s;stroke-width:1;opacity:.6}.w{fill:%s}",
		p.top, p.right, p.left, p.band, p.bandSide, p.lines, p.word)
	if p.glow != "" {
		s += ".w{filter:url(#glow)}"
	} else {
		s += ".w{filter:none}"
	}
	return s
}

// autoStyle follows the viewer's light or dark setting.
func autoStyle() string {
	return style(night) + "@media (prefers-color-scheme:light){" + style(day) + "}"
}

func glowFilter() string {
	return fmt.Sprintf(`<defs><filter id="glow" x="-10%%" y="-30%%" width="120%%" height="160%%">`+
		`<feGaussianBlur in="SourceAlpha" stdDeviation="%s" result="b"/>`+
		`<feFlood flood-color="%s" flood-opacity=".75"/><feComposite in2="b" operator="in"/>`+
		`<feMerge><feMergeNode/><feMergeNode in="SourceGraphic"/></feMerge></filter></defs>`, "4", night.glow)
}

func svgDoc(viewBox, label, css, body string) []byte {
	return []byte(fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="%s" role="img" aria-label="%s"><title>%s</title><style>%s</style>%s</svg>`+"\n",
		viewBox, label, label, css, body))
}

// text is a string set in Monoton.
type text struct {
	d                      string
	minX, minY, maxX, maxY float64
}

func setText(f *sfnt.Font, s string, x, baseline, size float64) text {
	var buf sfnt.Buffer
	upem := float64(f.UnitsPerEm())
	ppem := fixed.Int26_6(f.UnitsPerEm()) << 6
	scale := size / upem
	fx := func(v fixed.Int26_6) float64 { return float64(v) / 64 }
	t := text{minX: math.Inf(1), minY: math.Inf(1), maxX: math.Inf(-1), maxY: math.Inf(-1)}
	var b strings.Builder
	pen := 0.0
	var prev sfnt.GlyphIndex
	point := func(p fixed.Point26_6) string {
		px, py := x+(pen+fx(p.X))*scale, baseline+fx(p.Y)*scale
		t.minX, t.maxX = min(t.minX, px), max(t.maxX, px)
		t.minY, t.maxY = min(t.minY, py), max(t.maxY, py)
		return n(px) + " " + n(py)
	}
	for i, r := range s {
		gi, err := f.GlyphIndex(&buf, r)
		if err != nil || gi == 0 {
			log.Fatalf("Monoton has no glyph for %q", r)
		}
		if i > 0 {
			if k, err := f.Kern(&buf, prev, gi, ppem, font.HintingNone); err == nil {
				pen += fx(k)
			}
		}
		segs, err := f.LoadGlyph(&buf, gi, ppem, nil)
		if err != nil {
			log.Fatal(err)
		}
		for _, sg := range segs {
			switch sg.Op {
			case sfnt.SegmentOpMoveTo:
				b.WriteString("M" + point(sg.Args[0]))
			case sfnt.SegmentOpLineTo:
				b.WriteString("L" + point(sg.Args[0]))
			case sfnt.SegmentOpQuadTo:
				b.WriteString("Q" + point(sg.Args[0]) + " " + point(sg.Args[1]))
			case sfnt.SegmentOpCubeTo:
				b.WriteString("C" + point(sg.Args[0]) + " " + point(sg.Args[1]) + " " + point(sg.Args[2]))
			}
		}
		adv, err := f.GlyphAdvance(&buf, gi, ppem, font.HintingNone)
		if err != nil {
			log.Fatal(err)
		}
		pen += fx(adv)
		prev = gi
	}
	t.d = b.String()
	return t
}

// rasterPath adds a path written by setText to z, scaled and moved.
func rasterPath(z *vector.Rasterizer, d string, sx, sy, dx, dy float64) {
	var cmd byte
	var nums []float32
	flush := func() {
		p := func(i int) (float32, float32) {
			return float32(float64(nums[i])*sx + dx), float32(float64(nums[i+1])*sy + dy)
		}
		switch cmd {
		case 'M':
			x, y := p(0)
			z.MoveTo(x, y)
		case 'L':
			x, y := p(0)
			z.LineTo(x, y)
		case 'Q':
			x1, y1 := p(0)
			x, y := p(2)
			z.QuadTo(x1, y1, x, y)
		case 'C':
			x1, y1 := p(0)
			x2, y2 := p(2)
			x, y := p(4)
			z.CubeTo(x1, y1, x2, y2, x, y)
		case 'Z':
			z.ClosePath()
		}
		nums = nums[:0]
	}
	var num strings.Builder
	endNum := func() {
		if num.Len() > 0 {
			v, err := strconv.ParseFloat(num.String(), 32)
			if err != nil {
				log.Fatal(err)
			}
			nums = append(nums, float32(v))
			num.Reset()
		}
	}
	for i := 0; i < len(d); i++ {
		c := d[i]
		switch {
		case c == 'M' || c == 'L' || c == 'Q' || c == 'C' || c == 'Z':
			endNum()
			if cmd != 0 {
				flush()
			}
			cmd = c
		case c == ' ':
			endNum()
		case c == '-' && num.Len() > 0:
			endNum()
			num.WriteByte(c)
		default:
			num.WriteByte(c)
		}
	}
	endNum()
	if cmd != 0 {
		flush()
	}
}

func hexColor(s string) color.NRGBA {
	v, err := strconv.ParseUint(strings.TrimPrefix(s, "#"), 16, 32)
	if err != nil {
		log.Fatal(err)
	}
	return color.NRGBA{uint8(v >> 16), uint8(v >> 8), uint8(v), 255}
}

func fill(dst *image.RGBA, z *vector.Rasterizer, c string) {
	z.Draw(dst, dst.Bounds(), image.NewUniform(hexColor(c)), image.Point{})
}

// tileIcon draws the app icon: the Brick on a rounded tile.
func tileIcon(size int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	s := float32(size) / 116
	z := vector.NewRasterizer(size, size)
	r := float32(26) * s
	w := float32(size)
	z.MoveTo(r, 0)
	z.LineTo(w-r, 0)
	z.QuadTo(w, 0, w, r)
	z.LineTo(w, w-r)
	z.QuadTo(w, w, w-r, w)
	z.LineTo(r, w)
	z.QuadTo(0, w, 0, w-r)
	z.LineTo(0, r)
	z.QuadTo(0, 0, r, 0)
	z.ClosePath()
	fill(img, z, tileColor)
	drawBrick(img, float64(size)/116*1.15, 58, 58, float64(size)/2, float64(size)/2)
	return img
}

// drawBrick paints the Brick scaled by k about (cx, cy), moved to (ox, oy).
func drawBrick(img *image.RGBA, k, cx, cy, ox, oy float64) {
	colors := map[string]string{"l": night.left, "r": night.right, "t": night.top, "b": night.band, "s": night.bandSide}
	b := img.Bounds()
	poly := func(ps []pt, c color.NRGBA) {
		z := vector.NewRasterizer(b.Dx(), b.Dy())
		for i, p := range ps {
			x, y := float32((p.x-cx)*k+ox), float32((p.y-cy)*k+oy)
			if i == 0 {
				z.MoveTo(x, y)
			} else {
				z.LineTo(x, y)
			}
		}
		z.ClosePath()
		z.Draw(img, b, image.NewUniform(c), image.Point{})
	}
	for i, sh := range brick {
		if i == 3 { // the bills' edges, under the band
			line := hexColor(night.lines)
			line.A = 153
			for _, d := range []float64{7, 14, 21} {
				poly([]pt{{16, 43.5 + d}, {58, 63.5 + d}, {58, 64.5 + d}, {16, 44.5 + d}}, line)
				poly([]pt{{58, 63.5 + d}, {100, 43.5 + d}, {100, 44.5 + d}, {58, 64.5 + d}}, line)
			}
		}
		poly(sh.pts, hexColor(colors[sh.class]))
	}
}

func encodePNG(img image.Image) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		log.Fatal(err)
	}
	return b.Bytes()
}

// ico packs PNG images into a Windows .ico file.
func ico(imgs []image.Image) []byte {
	var hdr, data bytes.Buffer
	binary.Write(&hdr, binary.LittleEndian, [3]uint16{0, 1, uint16(len(imgs))})
	offset := 6 + 16*len(imgs)
	for _, img := range imgs {
		p := encodePNG(img)
		w := img.Bounds().Dx()
		if w >= 256 {
			w = 0
		}
		hdr.Write([]byte{byte(w), byte(w), 0, 0})
		binary.Write(&hdr, binary.LittleEndian, [2]uint16{1, 32})
		binary.Write(&hdr, binary.LittleEndian, [2]uint32{uint32(len(p)), uint32(offset)})
		offset += len(p)
		data.Write(p)
	}
	return append(hdr.Bytes(), data.Bytes()...)
}

func write(path string, b []byte) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Println("wrote", path)
}

func main() {
	log.SetFlags(0)
	if _, err := os.Stat("tools/brand/main.go"); err != nil {
		log.Fatal("run this from the repository root: go run ./tools/brand")
	}
	f, err := sfnt.Parse(monoton)
	if err != nil {
		log.Fatal(err)
	}
	const name = "token-rack-city"

	// The web app's files follow the viewer's light or dark setting.
	static := "server/internal/web/static/"
	write(static+"mark.svg", svgDoc("0 0 116 116", name, autoStyle(), brickSVG()))
	line := setText(f, "TOKEN RACK CITY", 0, 0, 100)
	pad := 16.0
	write(static+"wordmark.svg", svgDoc(
		fmt.Sprintf("%s %s %s %s", n(line.minX-pad), n(line.minY-pad), n(line.maxX-line.minX+2*pad), n(line.maxY-line.minY+2*pad)),
		name, autoStyle(), glowFilter()+`<path class="w" d="`+line.d+`"/>`))
	write(static+"favicon.svg", svgDoc("0 0 116 116", name, style(night),
		`<rect width="116" height="116" rx="26" fill="`+tileColor+`"/><g transform="translate(58 58) scale(1.15) translate(-58 -58)">`+brickSVG()+`</g>`))

	// README lockups: the mark beside the name on two lines.
	top := setText(f, "TOKEN", 136, 52, 64)
	bottom := setText(f, "RACK CITY", 136, 108, 64)
	maxX := max(top.maxX, bottom.maxX) + pad
	lockup := func(p palette) []byte {
		return svgDoc(fmt.Sprintf("0 0 %s 116", n(maxX)), name, style(p),
			glowFilter()+brickSVG()+`<path class="w" d="`+top.d+bottom.d+`"/>`)
	}
	write("docs/brand/logo-night.svg", lockup(night))
	write("docs/brand/logo-day.svg", lockup(day))

	// The social preview, 1280×640: the lockup on the night ground.
	social := image.NewRGBA(image.Rect(0, 0, 1280, 640))
	draw.Draw(social, social.Bounds(), image.NewUniform(hexColor("#0b0918")), image.Point{}, draw.Src)
	k := min(3.4, 1100/maxX)
	ox := (1280 - maxX*k) / 2
	drawBrick(social, k, 58, 58, ox+58*k, 320)
	z := vector.NewRasterizer(1280, 640)
	rasterPath(z, top.d+bottom.d, k, k, ox, 320-58*k)
	fill(social, z, night.word)
	write("docs/brand/social.png", encodePNG(social))

	// Windows: the MSI's icon and trc.exe's.
	var icons []image.Image
	for _, s := range []int{16, 24, 32, 48, 64, 128, 256} {
		icons = append(icons, tileIcon(s))
	}
	write("packaging/windows/trc.ico", ico(icons))
	icon, err := winres.NewIconFromImages(icons)
	if err != nil {
		log.Fatal(err)
	}
	rs := winres.ResourceSet{}
	if err := rs.SetIcon(winres.Name("APP"), icon); err != nil {
		log.Fatal(err)
	}
	for _, arch := range []struct {
		name string
		a    winres.Arch
	}{{"amd64", winres.ArchAMD64}, {"arm64", winres.ArchARM64}} {
		var b bytes.Buffer
		if err := rs.WriteObject(&b, arch.a); err != nil {
			log.Fatal(err)
		}
		write("client/cmd/trc/rsrc_windows_"+arch.name+".syso", b.Bytes())
	}
}
