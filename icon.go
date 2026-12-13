package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"sync"
)

const serverIconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 128 128">
  <defs>
    <linearGradient id="bg" x1="0" y1="0" x2="1" y2="1">
      <stop offset="0%" stop-color="#0f172a"/>
      <stop offset="100%" stop-color="#1e293b"/>
    </linearGradient>
  </defs>
  <rect x="4" y="4" width="120" height="120" rx="26" fill="url(#bg)" stroke="#38bdf8" stroke-width="5"/>
  <path d="M34 40 L64 64 L34 88" fill="none" stroke="#38bdf8" stroke-width="12" stroke-linecap="round" stroke-linejoin="round"/>
  <line x1="68" y1="88" x2="96" y2="88" stroke="#34d399" stroke-width="12" stroke-linecap="round"/>
</svg>`

const publicRootHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Web2local</title>
<link rel="icon" href="/favicon.ico" sizes="32x32">
<link rel="icon" type="image/png" href="/icon.png" sizes="128x128">
<link rel="icon" type="image/svg+xml" href="/icon.svg">
<link rel="apple-touch-icon" href="/icon.png">
</head>
<body>Web2local MCP</body>
</html>
`

var (
	iconOnce       sync.Once
	iconPNG128     []byte
	iconICO32      []byte
	iconPNG128Data string
)

func ensureIcons() {
	iconOnce.Do(func() {
		iconPNG128 = renderIconPNG(128)
		png32 := renderIconPNG(32)
		iconICO32 = wrapPNGAsICO(png32, 32)
		iconPNG128Data = "data:image/png;base64," + base64.StdEncoding.EncodeToString(iconPNG128)
	})
}

func renderIconPNG(size int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	s := float64(size)
	for y := 0; y < size; y++ {
		ny := (float64(y) + 0.5) * 128.0 / s
		for x := 0; x < size; x++ {
			nx := (float64(x) + 0.5) * 128.0 / s

			dBox := sdRoundedBox(nx-64, ny-64, 60, 60, 26)
			if dBox > 1.0 {
				continue
			}

			t := clamp01((nx + ny) / 256.0)
			r := lerp(15, 30, t)
			g := lerp(23, 41, t)
			b := lerp(42, 59, t)
			a := smoothCoverage(dBox)

			dBorder := math.Abs(dBox+2.5) - 2.5
			if cov := smoothCoverage(dBorder); cov > 0 {
				r = lerp(r, 56, cov)
				g = lerp(g, 189, cov)
				b = lerp(b, 248, cov)
			}

			d1 := sdSegment(nx, ny, 34, 40, 64, 64) - 6.0
			d2 := sdSegment(nx, ny, 64, 64, 34, 88) - 6.0
			dChev := math.Min(d1, d2)
			if cov := smoothCoverage(dChev); cov > 0 {
				r = lerp(r, 56, cov)
				g = lerp(g, 189, cov)
				b = lerp(b, 248, cov)
			}

			dBar := sdSegment(nx, ny, 68, 88, 96, 88) - 6.0
			if cov := smoothCoverage(dBar); cov > 0 {
				r = lerp(r, 52, cov)
				g = lerp(g, 211, cov)
				b = lerp(b, 153, cov)
			}

			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8(math.Round(r)),
				G: uint8(math.Round(g)),
				B: uint8(math.Round(b)),
				A: uint8(math.Round(a * 255)),
			})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func wrapPNGAsICO(pngData []byte, dim uint8) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	buf.WriteByte(dim)
	buf.WriteByte(dim)
	buf.WriteByte(0)
	buf.WriteByte(0)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(32))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(pngData)))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(6+16))
	buf.Write(pngData)
	return buf.Bytes()
}

func sdRoundedBox(px, py, bx, by, r float64) float64 {
	qx := math.Abs(px) - bx + r
	qy := math.Abs(py) - by + r
	return math.Hypot(math.Max(qx, 0), math.Max(qy, 0)) + math.Min(math.Max(qx, qy), 0) - r
}

func sdSegment(px, py, ax, ay, bx, by float64) float64 {
	pax, pay := px-ax, py-ay
	bax, bay := bx-ax, by-ay
	denom := bax*bax + bay*bay
	h := 0.0
	if denom > 0 {
		h = clamp01((pax*bax + pay*bay) / denom)
	}
	return math.Hypot(pax-bax*h, pay-bay*h)
}

func smoothCoverage(d float64) float64 {
	return clamp01(0.5 - d*0.75)
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func lerp(a, b, t float64) float64 {
	return a + (b-a)*t
}

func (s *server) serverIcons() []map[string]any {
	ensureIcons()
	var icons []map[string]any
	if base := s.publicBaseURL(); base != "" {
		icons = append(icons,
			map[string]any{
				"src":      base + "/icon.png",
				"mimeType": "image/png",
				"sizes":    []string{"128x128"},
			},
			map[string]any{
				"src":      base + "/icon.svg",
				"mimeType": "image/svg+xml",
				"sizes":    []string{"any"},
			},
		)
	}
	icons = append(icons, map[string]any{
		"src":      iconPNG128Data,
		"mimeType": "image/png",
		"sizes":    []string{"128x128"},
	})
	return icons
}

func (s *server) handleIcon(contentType string, payload func() []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		data := payload()
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write(data)
	}
}
