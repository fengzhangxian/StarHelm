package desktop

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"

	"golang.org/x/image/vector"
)

var (
	iconCacheOnce sync.Once
	iconNormalPNG []byte
	iconAttnPNG   []byte
)

// AppIcon renders a crisp 256x256 StarHelm PNG icon (matching StarHelm.ico) for tray & notifications.
// When hasAttention is true, draws a visible amber indicator badge in the top-right corner.
func AppIcon(hasAttention bool) []byte {
	iconCacheOnce.Do(func() {
		iconNormalPNG = renderAppIconPNG(false)
		iconAttnPNG = renderAppIconPNG(true)
	})
	if hasAttention {
		return iconAttnPNG
	}
	return iconNormalPNG
}

func renderAppIconPNG(hasAttention bool) []byte {
	const sz = 256
	const s = float32(sz) / 128.0
	img := image.NewNRGBA(image.Rect(0, 0, sz, sz))

	fillPoly := func(c color.NRGBA, pts ...[2]float32) {
		r := vector.NewRasterizer(sz, sz)
		r.MoveTo(pts[0][0]*s, pts[0][1]*s)
		for _, p := range pts[1:] {
			r.LineTo(p[0]*s, p[1]*s)
		}
		r.ClosePath()
		r.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{})
	}
	fillCircle := func(cx, cy, rad float64, c color.NRGBA) {
		const segs = 48
		pts := make([][2]float32, segs)
		for i := 0; i < segs; i++ {
			ang := 2 * math.Pi * float64(i) / segs
			pts[i] = [2]float32{float32(cx + rad*math.Cos(ang)), float32(cy + rad*math.Sin(ang))}
		}
		fillPoly(c, pts...)
	}
	fillRoundedRect := func(margin, radius float64, c color.NRGBA) {
		const segsPerCorner = 12
		pts := make([][2]float32, 0, segsPerCorner*4)
		corners := [][3]float64{
			{128 - margin - radius, margin + radius, -math.Pi / 2},
			{128 - margin - radius, 128 - margin - radius, 0},
			{margin + radius, 128 - margin - radius, math.Pi / 2},
			{margin + radius, margin + radius, math.Pi},
		}
		for _, cn := range corners {
			for i := 0; i <= segsPerCorner; i++ {
				ang := cn[2] + (math.Pi/2)*float64(i)/segsPerCorner
				pts = append(pts, [2]float32{
					float32(cn[0] + radius*math.Cos(ang)),
					float32(cn[1] + radius*math.Sin(ang)),
				})
			}
		}
		fillPoly(c, pts...)
	}

	bg := color.NRGBA{R: 20, G: 24, B: 36, A: 255}
	rim := color.NRGBA{R: 99, G: 132, B: 248, A: 255}
	ring := color.NRGBA{R: 130, G: 152, B: 206, A: 230}
	accent := color.NRGBA{R: 108, G: 142, B: 255, A: 255}
	core := color.NRGBA{R: 246, G: 249, B: 255, A: 255}

	fillRoundedRect(4, 28, rim)
	fillRoundedRect(7.5, 25, bg)

	// Compass ring (outer + inner cutout)
	fillCircle(64, 64, 38.5, ring)
	fillCircle(64, 64, 32.5, bg)

	// 4 bold StarHelm cardinal spokes
	fillPoly(accent, [2]float32{59, 16}, [2]float32{69, 16}, [2]float32{69, 44}, [2]float32{59, 44})
	fillPoly(accent, [2]float32{59, 84}, [2]float32{69, 84}, [2]float32{69, 112}, [2]float32{59, 112})
	fillPoly(accent, [2]float32{16, 59}, [2]float32{44, 59}, [2]float32{44, 69}, [2]float32{16, 69})
	fillPoly(accent, [2]float32{84, 59}, [2]float32{112, 59}, [2]float32{112, 69}, [2]float32{84, 69})

	// Center North Star diamond & bright core
	fillPoly(accent, [2]float32{64, 40}, [2]float32{88, 64}, [2]float32{64, 88}, [2]float32{40, 64})
	fillCircle(64, 64, 7.2, core)

	if hasAttention {
		fillCircle(103, 25, 19, bg)
		fillCircle(103, 25, 14.5, color.NRGBA{R: 245, G: 166, B: 35, A: 255})
	}

	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}
