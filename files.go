package main

// What an uploaded file may be, and how it is kept (v2-A35, 0042): the rules
// for a proof and for a discussion file. An image is drawn again as a small
// upright JPEG, which also drops its GPS position; other files are kept as
// they came.

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"math"
	"mime"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	// fileMaxBytes is the most an upload may be, before an image is shrunk.
	fileMaxBytes = 10 << 20
	// imageMaxBytes is the most a kept image may be, as in tasko-app.
	imageMaxBytes = 200 << 10
	// imageMaxPixels holds a phone's 50 megapixel photo. A small file can
	// claim far more, and decoding it would take all the memory.
	imageMaxPixels = 52_000_000
	// keptPixels and keptSide are where shrinking starts: past them, 200 KB
	// leaves too little for each pixel.
	keptPixels = 2_500_000
	keptSide   = 8192
)

var (
	imageTypes = []string{"image/jpeg", "image/png", "image/webp", "image/gif"}
	// proofExts is what a File proof takes.
	proofExts = []string{".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".txt", ".csv"}
	// blockedExts is what a discussion does not take: files that run.
	blockedExts = []string{".php", ".phtml", ".exe", ".sh", ".bat", ".cmd", ".com", ".js", ".jar", ".msi", ".dll", ".bin"}
)

// fileExt is a name's extension in lower case. Trailing dots and spaces are
// dropped, as Windows drops them when it saves "run.exe.".
func fileExt(name string) string {
	return strings.ToLower(filepath.Ext(strings.TrimRight(name, ". ")))
}

func checkSize(body []byte) error {
	if len(body) == 0 {
		return bad("The file is empty")
	}
	if len(body) > fileMaxBytes {
		return fail(413, "The file must be 10 MB or less")
	}
	return nil
}

// proofFile checks an upload against the task's proof rule, image or file,
// and gives the extension and the bytes to keep.
func proofFile(rule, name string, body []byte) (string, []byte, error) {
	if err := checkSize(body); err != nil {
		return "", nil, err
	}
	if rule == "image" {
		if !slices.Contains(imageTypes, http.DetectContentType(body)) {
			return "", nil, fail(415, "This task's proof must be a JPG, PNG, WebP or GIF image")
		}
		kept, err := shrinkImage(body)
		return ".jpg", kept, err
	}
	ext := fileExt(name)
	if !slices.Contains(proofExts, ext) {
		return "", nil, fail(415, "This task's proof must be a PDF, Word, Excel, PowerPoint, TXT or CSV file")
	}
	return ext, body, nil
}

// discussionFile does the same for a file sent in a discussion (v2-A38): any
// type but those that run, and images only in a format read here.
func discussionFile(name string, body []byte) (string, []byte, error) {
	if err := checkSize(body); err != nil {
		return "", nil, err
	}
	ext := fileExt(name)
	if slices.Contains(blockedExts, ext) {
		return "", nil, fail(415, "This type of file can't be sent")
	}
	sniffed := http.DetectContentType(body)
	if slices.Contains(imageTypes, sniffed) {
		kept, err := shrinkImage(body)
		return ".jpg", kept, err
	}
	if strings.HasPrefix(sniffed, "image/") || strings.HasPrefix(mime.TypeByExtension(ext), "image/") || imageName.MatchString("x"+ext) {
		return "", nil, fail(415, "An image must be a JPG, PNG, WebP or GIF")
	}
	// The stored key keeps only a short, plain extension; the name keeps the rest.
	if len(ext) > 10 || strings.ContainsFunc(ext, func(r rune) bool {
		return r != '.' && (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}) {
		ext = ""
	}
	return ext, body, nil
}

// ponytail: one image at a time, as a 50 megapixel photo takes hundreds of MB
// to decode; a few at once if uploads start to queue.
var imageTurn sync.Mutex

// shrinkImage draws an image again as an upright JPEG under imageMaxBytes, on
// white where it was transparent. Nothing but the pixels is kept: no EXIF, no
// GPS. A GIF keeps its first frame.
func shrinkImage(body []byte) ([]byte, error) {
	size, _, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil || size.Width < 1 || size.Height < 1 {
		return nil, fail(415, "The image could not be read")
	}
	if size.Width > imageMaxPixels/size.Height {
		return nil, fail(413, "The image must be 50 megapixels or less")
	}
	imageTurn.Lock()
	defer imageTurn.Unlock()
	src, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		return nil, fail(415, "The image could not be read")
	}
	w, h := float64(src.Bounds().Dx()), float64(src.Bounds().Dy())
	scale := min(1, math.Sqrt(keptPixels/(w*h)), keptSide/max(w, h))
	// CatmullRom keeps text sharp but needs a lot of memory for a big source,
	// so a quick pass brings that down to twice the size first.
	if scale < 0.5 {
		src = resize(src, 2*scale, draw.ApproxBiLinear)
		scale = 0.5
	}
	img := upright(resize(src, scale, draw.CatmullRom), orientation(body))
	for next := image.Image(img); ; {
		for _, quality := range []int{82, 74, 66, 58, 50} {
			var out bytes.Buffer
			if err := jpeg.Encode(&out, next, &jpeg.Options{Quality: quality}); err != nil {
				return nil, err
			}
			if out.Len() <= imageMaxBytes {
				return out.Bytes(), nil
			}
		}
		next = resize(next, 0.82, draw.CatmullRom)
	}
}

// resize draws src on white at scale times its size.
func resize(src image.Image, scale float64, scaler draw.Scaler) *image.RGBA {
	b := src.Bounds()
	side := func(n int) int { return max(1, int(math.Round(float64(n)*scale))) }
	dst := image.NewRGBA(image.Rect(0, 0, side(b.Dx()), side(b.Dy())))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	scaler.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
	return dst
}

// orientation is how a JPEG's EXIF says to turn it, 1 to 8; 1 is upright.
// ponytail: JPEG only, what phone cameras write; read WebP's EXIF chunk too
// if sideways ones turn up.
func orientation(body []byte) int {
	if len(body) < 4 || body[0] != 0xFF || body[1] != 0xD8 {
		return 1
	}
	for at := 2; at+4 <= len(body) && body[at] == 0xFF && body[at+1] != 0xDA; {
		end := at + 2 + int(binary.BigEndian.Uint16(body[at+2:]))
		if end > len(body) || end < at+4 {
			return 1
		}
		if tiff, ok := bytes.CutPrefix(body[at+4:end], []byte("Exif\x00\x00")); ok && body[at+1] == 0xE1 {
			return tiffOrientation(tiff)
		}
		at = end
	}
	return 1
}

// tiffOrientation finds tag 0x0112 in the first directory of an EXIF block.
func tiffOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder = binary.BigEndian
	if tiff[0] == 'I' {
		order = binary.LittleEndian
	}
	start := uint64(order.Uint32(tiff[4:]))
	if start+2 > uint64(len(tiff)) {
		return 1
	}
	dir := tiff[start:]
	for i, entries := 0, int(order.Uint16(dir)); i < entries && 2+12*(i+1) <= len(dir); i++ {
		entry := dir[2+12*i:]
		if order.Uint16(entry) == 0x0112 {
			if o := int(order.Uint16(entry[8:])); o >= 1 && o <= 8 {
				return o
			}
			return 1
		}
	}
	return 1
}

// upright turns and flips an image by its EXIF orientation.
func upright(src *image.RGBA, o int) *image.RGBA {
	if o == 1 {
		return src
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if o >= 5 {
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
	}
	for y := range dst.Bounds().Dy() {
		for x := range dst.Bounds().Dx() {
			sx, sy := x, y
			switch o {
			case 2:
				sx = w - 1 - x
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sy = h - 1 - y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			dst.SetRGBA(x, y, src.RGBAAt(sx, sy))
		}
	}
	return dst
}
