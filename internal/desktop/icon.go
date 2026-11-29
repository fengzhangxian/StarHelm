package desktop

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"

	"golang.org/x/image/vector"
)

// AppIcon renders a crisp 64x64 StarHelm PNG icon for the Windows window and system tray.
// When hasAttention is true, draws a visible amber indicator badge in the top-right corner (§5.1).
func AppIcon(hasAttention bool) []byte {
	const sz = 64
	img := image.NewNRGBA(image.Rect(0, 0, sz, sz))

	fillPoly := func(c color.NRGBA, pts ...[2]float32) {
		r := vector.NewRasterizer(sz, sz)
		r.MoveTo(pts[0][0], pts[0][1])
		for _, p := range pts[1:] {
			r.LineTo(p[0], p[1])
		}
		r.ClosePath()
		r.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{})
	}
	fillCircle := func(cx, cy, rad float64, c color.NRGBA) {
		const segs = 32
		pts := make([][2]float32, segs)
		for i := 0; i < segs; i++ {
			ang := 2 * math.Pi * float64(i) / segs
			pts[i] = [2]float32{float32(cx + rad*math.Cos(ang)), float32(cy + rad*math.Sin(ang))}
		}
		fillPoly(c, pts...)
	}

	// Deep graphite octagonal badge
	bg := color.NRGBA{R: 20, G: 22, B: 27, A: 255}
	rim := color.NRGBA{R: 54, G: 60, B: 74, A: 255}
	accent := color.NRGBA{R: 94, G: 129, B: 244, A: 255}
	core := color.NRGBA{R: 236, G: 238, B: 242, A: 255}

	fillPoly(rim,
		[2]float32{18, 2}, [2]float32{46, 2}, [2]float32{62, 18}, [2]float32{62, 46},
		[2]float32{46, 62}, [2]float32{18, 62}, [2]float32{2, 46}, [2]float32{2, 18},
	)
	fillPoly(bg,
		[2]float32{19, 4}, [2]float32{45, 4}, [2]float32{60, 19}, [2]float32{60, 45},
		[2]float32{45, 60}, [2]float32{19, 60}, [2]float32{4, 45}, [2]float32{4, 19},
	)

	// 4 StarHelm radial spokes
	fillPoly(accent, [2]float32{30, 8}, [2]float32{34, 8}, [2]float32{34, 21}, [2]float32{30, 21})
	fillPoly(accent, [2]float32{30, 43}, [2]float32{34, 43}, [2]float32{34, 56}, [2]float32{30, 56})
	fillPoly(accent, [2]float32{8, 30}, [2]float32{21, 30}, [2]float32{21, 34}, [2]float32{8, 34})
	fillPoly(accent, [2]float32{43, 30}, [2]float32{56, 30}, [2]float32{56, 34}, [2]float32{43, 34})

	// Center diamond helm
	fillPoly(accent, [2]float32{32, 18}, [2]float32{46, 32}, [2]float32{32, 46}, [2]float32{18, 32})
	fillCircle(32, 32, 4.2, core)

	// Attention badge dot when needs_me or review > 0
	if hasAttention {
		fillCircle(51, 13, 9.5, bg)
		fillCircle(51, 13, 7.2, color.NRGBA{R: 235, G: 162, B: 48, A: 255})
	}

	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}
