package scene3d

import (
	"bytes"
	"image"
	"image/png"

	"github.com/pjerra/forever-agent/internal/blp"
)

// maxTexture is the largest embedded texture side. A client minimap tile is 512 px; the cap keeps a larger picture
// (a 1024 px tile of another map) small enough to embed without dominating the file.
const maxTexture = 512

// texturePNG decodes a BLP minimap tile and returns it as a PNG of at most maxTexture pixels a side. A payload
// that already is a PNG (a character texture composed in memory) is returned as it is; the exporter that built
// it keeps it within the same cap.
func texturePNG(data []byte) ([]byte, error) {
	if bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		return data, nil
	}
	img, err := blp.Decode(data)
	if err != nil {
		return nil, err
	}
	img = shrink(img, maxTexture)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// shrink returns img unchanged when it fits, else a box-filtered copy with its longer side at most side pixels.
// The minimap is viewed at a few pixels per yard, so a plain average is enough (and a nearest pick would alias the
// roads the picture is there for).
func shrink(img *image.NRGBA, side int) *image.NRGBA {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	if w <= side && h <= side {
		return img
	}
	nw, nh := side, h*side/w
	if w < h {
		nw, nh = w*side/h, side
	}
	nw, nh = max(1, nw), max(1, nh)
	out := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	for y := range nh {
		y0, y1 := y*h/nh, (y+1)*h/nh
		for x := range nw {
			x0, x1 := x*w/nw, (x+1)*w/nw
			var r, g, b, a, n int
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					i := img.PixOffset(sx, sy)
					r += int(img.Pix[i])
					g += int(img.Pix[i+1])
					b += int(img.Pix[i+2])
					a += int(img.Pix[i+3])
					n++
				}
			}
			o := out.PixOffset(x, y)
			out.Pix[o] = uint8(r / n)
			out.Pix[o+1] = uint8(g / n)
			out.Pix[o+2] = uint8(b / n)
			out.Pix[o+3] = uint8(a / n)
		}
	}
	return out
}
