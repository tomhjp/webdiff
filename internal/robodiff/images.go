package robodiff

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"  // image.Decode of GIF
	_ "image/jpeg" // image.Decode of JPEG
	"image/png"
	"path"
	"strconv"
	"strings"

	_ "golang.org/x/image/bmp"  // image.Decode of BMP
	_ "golang.org/x/image/tiff" // image.Decode of TIFF
	_ "golang.org/x/image/webp" // image.Decode of WebP
)

// This file shows an image file that changed as the image, not as
// "binary files differ". The scrollback view draws it with kitty
// graphics: one placement on the first row, then blank rows under it, so
// that it scrolls with the text. The full-screen view, which draws rows
// in parts, uses half blocks ("▀" with the top pixel as the foreground and
// the bottom pixel as the background).

// maxImageBytes is the largest image that robo decodes.
const maxImageBytes = 25 << 20

// FileImage is one version of an image file.
type FileImage struct {
	Label  string // "before" or "after"
	Img    image.Image
	Format string
	Bytes  int
	Err    string // why there is no image, or ""

	raw   []byte // the file
	png64 string // the image as base64 PNG, for kitty graphics
}

var imageExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".webp": true, ".bmp": true, ".tif": true, ".tiff": true,
}

func isImagePath(p string) bool {
	return imageExts[strings.ToLower(path.Ext(p))]
}

// loadImages reads the old and the new image of each binary image file of
// d.
func loadImages(ctx context.Context, repo *Repo, rg *Range, d *Diff) {
	for _, f := range d.Files {
		if !f.Binary || !isImagePath(f.Path) {
			continue
		}
		if f.Status != 'A' {
			old := f.Path
			if f.OldPath != "" {
				old = f.OldPath
			}
			f.Images = append(f.Images, readImage(ctx, repo, rg, rg.Base, old, "before"))
		}
		if f.Status != 'D' {
			f.Images = append(f.Images, readImage(ctx, repo, rg, rg.Target, f.Path, "after"))
		}
	}
}

func readImage(ctx context.Context, repo *Repo, rg *Range, rev, p, label string) FileImage {
	fi := FileImage{
		Label: label,
	}
	obj := rev + ":" + p
	size, err := repo.git(ctx, rg.Env, "cat-file", "-s", obj)
	if err != nil {
		fi.Err = "not found"
		return fi
	}
	fi.Bytes, _ = strconv.Atoi(size)
	if fi.Bytes > maxImageBytes {
		fi.Err = "too large to show"
		return fi
	}
	b, err := runGit(ctx, repo.Top, rg.Env, "cat-file", "blob", obj)
	if err != nil {
		fi.Err = "cannot read"
		return fi
	}
	img, format, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		fi.Err = "cannot decode: " + err.Error()
		return fi
	}
	fi.Img, fi.Format, fi.raw = img, format, b
	return fi
}

// maxKittyPixels is the most pixels on a side that robo sends.
const maxKittyPixels = 2048

// kittyData returns the image as base64 PNG: the file if it is a PNG of
// a size that it can send, else a PNG of the image, made smaller.
func (fi *FileImage) kittyData() string {
	if fi.png64 != "" {
		return fi.png64
	}
	b := fi.Img.Bounds()
	if fi.Format == "png" && b.Dx() <= maxKittyPixels && b.Dy() <= maxKittyPixels {
		fi.png64 = base64.StdEncoding.EncodeToString(fi.raw)
		return fi.png64
	}
	img := fi.Img
	if w, h := b.Dx(), b.Dy(); w > maxKittyPixels || h > maxKittyPixels {
		nw, nh := maxKittyPixels, max(1, h*maxKittyPixels/w)
		if h > w {
			nw, nh = max(1, w*maxKittyPixels/h), maxKittyPixels
		}
		px := scaleImage(img, nw, nh)
		out := image.NewRGBA(image.Rect(0, 0, nw, nh))
		for i, p := range px {
			out.Pix[i*4], out.Pix[i*4+1], out.Pix[i*4+2], out.Pix[i*4+3] = uint8(p[0]), uint8(p[1]), uint8(p[2]), 255
		}
		img = out
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	fi.png64 = base64.StdEncoding.EncodeToString(buf.Bytes())
	return fi.png64
}

// kittyImage returns the escape sequences that send and place an image
// over cols×rows cells at the cursor, without a move of the cursor (C=1),
// and with no replies (q=2), which would come back as input.
func kittyImage(id int, data string, cols, rows int) string {
	var b strings.Builder
	const chunk = 4096
	for i := 0; i < len(data); i += chunk {
		end := min(i+chunk, len(data))
		more := 0
		if end < len(data) {
			more = 1
		}
		if i == 0 {
			fmt.Fprintf(&b, "\x1b_Ga=T,f=100,t=d,i=%d,q=2,C=1,c=%d,r=%d,m=%d;%s\x1b\\", id, cols, rows, more, data[i:end])
		} else {
			fmt.Fprintf(&b, "\x1b_Gm=%d;%s\x1b\\", more, data[i:end])
		}
	}
	return b.String()
}

// kittyDeleteAll deletes all images and placements.
const kittyDeleteAll = "\x1b_Ga=d,d=A,q=2\x1b\\"

// kittySize returns the cells of an image: at most cols wide, and not
// larger than the image.
func kittySize(img image.Image, cols, cellW, cellH int) (int, int) {
	if cellW <= 0 || cellH <= 0 {
		cellW, cellH = 8, 16
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	c := max(1, min(cols, (w+cellW-1)/cellW))
	r := max(1, (h*c*cellW/w+cellH-1)/cellH)
	if r > maxImageRows {
		r = maxImageRows
		c = max(1, min(c, w*r*cellH/h/cellW))
	}
	return c, r
}

// imageBG is the color under transparent pixels.
var imageBG = [3]uint32{30, 30, 30}

// maxImageRows is the most rows that one image takes.
const maxImageRows = 160

// imageRows lays out an image in at most cols cells. A cell has two
// pixels, one above the other, which are about square in a terminal
// font. A small image keeps its size.
func imageRows(img image.Image, cols int) [][]cell {
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 || cols <= 0 {
		return nil
	}
	w := min(cols, sw)
	h := max(1, sh*w/sw)
	if h > 2*maxImageRows {
		h = 2 * maxImageRows
		w = max(1, sw*h/sh)
	}
	px := scaleImage(img, w, h)
	var rows [][]cell
	for y := 0; y < h; y += 2 {
		row := make([]cell, w)
		for x := range w {
			top := px[y*w+x]
			bot := imageBG
			if y+1 < h {
				bot = px[(y+1)*w+x]
			}
			row[x] = cell{
				text: "▀",
				w:    1,
				style: Style{
					FG: rgb(top[0], top[1], top[2]),
					BG: rgb(bot[0], bot[1], bot[2]),
				},
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// scaleImage returns w×h pixels of img, each the mean of a few samples of
// its box, over imageBG.
func scaleImage(img image.Image, w, h int) [][3]uint32 {
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	out := make([][3]uint32, w*h)
	const maxSamples = 4 // in each direction
	for y := range h {
		y0, y1 := y*sh/h, max((y+1)*sh/h, y*sh/h+1)
		sy := max(1, (y1-y0)/maxSamples)
		for x := range w {
			x0, x1 := x*sw/w, max((x+1)*sw/w, x*sw/w+1)
			sx := max(1, (x1-x0)/maxSamples)
			var r, g, bl, a, n uint64
			for yy := y0; yy < y1; yy += sy {
				for xx := x0; xx < x1; xx += sx {
					cr, cg, cb, ca := img.At(b.Min.X+xx, b.Min.Y+yy).RGBA()
					r, g, bl, a = r+uint64(cr), g+uint64(cg), bl+uint64(cb), a+uint64(ca)
					n++
				}
			}
			// The colors are premultiplied: add the background where
			// the pixel is transparent.
			rest := 0xffff - a/n
			mix := func(c uint64, bg uint32) uint32 {
				return uint32((c/n + rest*uint64(bg)*0x101/0xffff) >> 8)
			}
			out[y*w+x] = [3]uint32{mix(r, imageBG[0]), mix(g, imageBG[1]), mix(bl, imageBG[2])}
		}
	}
	return out
}

// imageCaption is the row above an image.
func imageCaption(fi FileImage) string {
	s := "  " + fi.Label
	if fi.Img != nil {
		b := fi.Img.Bounds()
		s += fmt.Sprintf(" · %d×%d %s", b.Dx(), b.Dy(), fi.Format)
	}
	if fi.Bytes > 0 {
		s += " · " + humanBytes(fi.Bytes)
	}
	if fi.Err != "" {
		s += " · " + fi.Err
	}
	return s
}

func humanBytes(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
