package main

// v2-A35: the file rules.

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	pngcodec "image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/gofiber/fiber/v3"
)

var (
	red  = color.RGBA{220, 20, 20, 255}
	blue = color.RGBA{20, 20, 220, 255}
)

// twoHalves is an image whose left half is one color and right half another.
func twoHalves(w, h int, left, right color.Color) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			if x < w/2 {
				img.Set(x, y, left)
			} else {
				img.Set(x, y, right)
			}
		}
	}
	return img
}

func pngOf(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := pngcodec.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// phonePhoto is a JPEG as a phone writes it: an EXIF block with the way to
// turn it and a GPS position.
func phonePhoto(t *testing.T, img image.Image, orientation uint16) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	tiff := le.AppendUint32([]byte{'I', 'I', 42, 0}, 8)
	tiff = le.AppendUint16(tiff, 2)
	tiff = append(tiff, 0x12, 0x01, 3, 0, 1, 0, 0, 0, byte(orientation), 0, 0, 0)
	tiff = append(tiff, 0x25, 0x88, 4, 0, 1, 0, 0, 0, 38, 0, 0, 0) // the GPS directory's place
	tiff = append(tiff, "GPS 6.2088S 106.8456E"...)
	segment := append([]byte("Exif\x00\x00"), tiff...)
	out := []byte{0xFF, 0xD8, 0xFF, 0xE1}
	out = binary.BigEndian.AppendUint16(out, uint16(len(segment)+2))
	out = append(out, segment...)
	return append(out, b.Bytes()[2:]...)
}

func decoded(t *testing.T, body []byte) image.Image {
	t.Helper()
	img, format, err := image.Decode(bytes.NewReader(body))
	if err != nil || format != "jpeg" {
		t.Fatalf("kept as %q, %v", format, err)
	}
	return img
}

func near(a, b color.Color) bool {
	r1, g1, b1, _ := a.RGBA()
	r2, g2, b2, _ := b.RGBA()
	off := func(x, y uint32) bool { return max(x, y)-min(x, y) > 30<<8 }
	return !off(r1, r2) && !off(g1, g2) && !off(b1, b2)
}

func statusOf(err error) int {
	var fe *fiber.Error
	if errors.As(err, &fe) {
		return fe.Code
	}
	return 0
}

func TestFilesASidewaysPhotoIsTurnedAndLosesItsGPS(t *testing.T) {
	photo := phonePhoto(t, twoHalves(80, 40, red, blue), 6)
	if !bytes.Contains(photo, []byte("GPS 6.2088S")) {
		t.Fatal("the sample has no GPS")
	}
	ext, kept, err := proofFile("image", "IMG_1.jpg", photo)
	if err != nil || ext != ".jpg" {
		t.Fatalf("= %q %v", ext, err)
	}
	if bytes.Contains(kept, []byte("GPS")) || bytes.Contains(kept, []byte("Exif")) {
		t.Error("the EXIF block is kept")
	}
	// Turned a quarter clockwise, the left half is on top.
	img := decoded(t, kept)
	if b := img.Bounds(); b.Dx() != 40 || b.Dy() != 80 || !near(img.At(20, 10), red) || !near(img.At(20, 70), blue) {
		t.Errorf("= %v, top %v, bottom %v", b, img.At(20, 10), img.At(20, 70))
	}
}

// Where the EXIF standard puts the stored first row's start and end.
func TestFilesUprightFollowsEachOrientation(t *testing.T) {
	const w, h = 3, 2
	src := image.NewRGBA(image.Rect(0, 0, w, h))
	src.Set(0, 0, red)
	src.Set(w-1, 0, blue)
	for o, want := range map[int]struct{ size, start, end image.Point }{
		1: {image.Pt(3, 2), image.Pt(0, 0), image.Pt(2, 0)},
		2: {image.Pt(3, 2), image.Pt(2, 0), image.Pt(0, 0)},
		3: {image.Pt(3, 2), image.Pt(2, 1), image.Pt(0, 1)},
		4: {image.Pt(3, 2), image.Pt(0, 1), image.Pt(2, 1)},
		5: {image.Pt(2, 3), image.Pt(0, 0), image.Pt(0, 2)},
		6: {image.Pt(2, 3), image.Pt(1, 0), image.Pt(1, 2)},
		7: {image.Pt(2, 3), image.Pt(1, 2), image.Pt(1, 0)},
		8: {image.Pt(2, 3), image.Pt(0, 2), image.Pt(0, 0)},
	} {
		got := upright(src, o)
		if got.Bounds().Size() != want.size || got.RGBAAt(want.start.X, want.start.Y) != red || got.RGBAAt(want.end.X, want.end.Y) != blue {
			t.Errorf("orientation %d = %v %v", o, got.Bounds().Size(), got.Pix)
		}
	}
}

func TestFilesABrokenEXIFBlockIsUpright(t *testing.T) {
	photo := phonePhoto(t, twoHalves(8, 8, red, blue), 6)
	for n := range 80 {
		orientation(photo[:n]) // never panics, however short
	}
	for _, at := range []int{4, 5, 16, 17, 18, 19, 20} {
		broken := bytes.Clone(photo)
		broken[at] = 0xFF
		orientation(broken)
	}
	if o := orientation([]byte("\x89PNG\r\n\x1a\n")); o != 1 {
		t.Errorf("a PNG = %d", o)
	}
}

func TestFilesATransparentPNGIsOnWhite(t *testing.T) {
	kept, err := shrinkImage(pngOf(t, twoHalves(40, 40, color.Transparent, red)))
	if err != nil {
		t.Fatal(err)
	}
	if img := decoded(t, kept); !near(img.At(5, 20), color.White) || !near(img.At(35, 20), red) {
		t.Errorf("= %v %v", img.At(5, 20), img.At(35, 20))
	}
}

// Noise is the hardest image to shrink.
func TestFilesABigImageComesUnder200KB(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 4000, 3000))
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range img.Pix {
		img.Pix[i] = byte(rng.Uint32())
		if i%4 == 3 {
			img.Pix[i] = 255
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 60}); err != nil {
		t.Fatal(err)
	}
	kept, err := shrinkImage(b.Bytes())
	if err != nil || len(kept) > imageMaxBytes {
		t.Fatalf("= %d bytes, %v", len(kept), err)
	}
	if s := decoded(t, kept).Bounds().Size(); s.X < 400 || s.X*3/4-s.Y > 2 || s.Y-s.X*3/4 > 2 {
		t.Errorf("size = %v", s)
	}
}

func TestFilesALongThinImageStillFits(t *testing.T) {
	kept, err := shrinkImage(pngOf(t, image.NewRGBA(image.Rect(0, 0, 2, 70000))))
	if err != nil {
		t.Fatal(err)
	}
	if s := decoded(t, kept).Bounds().Size(); s.X != 1 || s.Y > keptSide {
		t.Errorf("= %v", s)
	}
}

// A few bytes that claim 60000 x 60000 pixels: refused before decoding.
func TestFilesAnImageWithTooManyPixelsIsRefused(t *testing.T) {
	body := pngOf(t, image.NewRGBA(image.Rect(0, 0, 1, 1)))
	binary.BigEndian.PutUint32(body[16:], 60000)
	binary.BigEndian.PutUint32(body[20:], 60000)
	binary.BigEndian.PutUint32(body[29:], crc32.ChecksumIEEE(body[12:29]))
	if _, err := shrinkImage(body); statusOf(err) != 413 {
		t.Errorf("= %v", err)
	}
}

func TestFilesWhatEachPlaceTakes(t *testing.T) {
	pic := pngOf(t, twoHalves(10, 10, red, blue))
	var anim bytes.Buffer
	if err := gif.Encode(&anim, twoHalves(10, 10, red, blue), nil); err != nil {
		t.Fatal(err)
	}
	webp, _ := base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA")
	text := []byte("plain words")
	heic := []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic")
	big := make([]byte, fileMaxBytes+1)
	for _, tc := range []struct {
		place, name string
		body        []byte
		ext         string
		status      int
	}{
		{"image", "a.png", pic, ".jpg", 0},
		{"image", "a.gif", anim.Bytes(), ".jpg", 0},
		{"image", "a.webp", webp, ".jpg", 0},
		{"image", "a.png", text, "", 415},
		{"image", "a.png", pngBytes, "", 415}, // starts as a PNG, then isn't one
		{"image", "a.heic", heic, "", 415},
		{"image", "a.png", nil, "", 400},
		{"image", "a.png", big, "", 413},
		{"file", "Report.PDF", text, ".pdf", 0},
		{"file", "a.csv", text, ".csv", 0},
		{"file", "a.xlsx", text, ".xlsx", 0},
		{"file", "a.zip", text, "", 415},
		{"file", "a.html", text, "", 415},
		{"file", "a.png", pic, "", 415},
		{"file", "proof", text, "", 415},
		{"file", "a.pdf", big, "", 413},
		{"discussion", "a.png", pic, ".jpg", 0},
		{"discussion", "a.zip", text, ".zip", 0},
		{"discussion", "notes", text, "", 0},
		{"discussion", "a.we ird", text, "", 0},
		{"discussion", "run.EXE", text, "", 415},
		{"discussion", "run.exe. .", text, "", 415},
		{"discussion", "a.js", text, "", 415},
		{"discussion", "a.svg", []byte("<svg/>"), "", 415},
		{"discussion", "a.heic", heic, "", 415},
		{"discussion", "a.txt", nil, "", 400},
		{"discussion", "a.zip", big, "", 413},
	} {
		var ext string
		var kept []byte
		var err error
		if tc.place == "discussion" {
			ext, kept, err = discussionFile(tc.name, tc.body)
		} else {
			ext, kept, err = proofFile(tc.place, tc.name, tc.body)
		}
		if statusOf(err) != tc.status || (err != nil) != (tc.status != 0) || err == nil && ext != tc.ext {
			t.Errorf("%s %s = %q %v", tc.place, tc.name, ext, err)
		}
		if err == nil && ext != ".jpg" && !bytes.Equal(kept, tc.body) {
			t.Errorf("%s %s was changed", tc.place, tc.name)
		}
	}
}

// Only images and PDFs open in the browser; an HTML page or SVG from an older
// row downloads.
func TestFilesOnlyImagesAndPDFsOpenInline(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	file := firstImage(t, mira)
	for name, want := range map[string]string{
		"a.png": "inline", "a.pdf": "inline", "a.html": "attachment", "a.svg": "attachment", "a.txt": "attachment",
	} {
		putMedia(t, "rules/"+name, []byte("x"))
		mustExec(t, "UPDATE attachments SET file = ?, original_name = ? WHERE CONCAT('attachment-', id) = ?", "rules/"+name, name, file.ID)
		res := open(t, file.URL)
		res.Body.Close()
		if got := res.Header.Get("Content-Disposition"); res.StatusCode != 200 || got != want+`; filename="`+name+`"` || res.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s = %d %q %v", name, res.StatusCode, got, res.Header)
		}
	}
	os.RemoveAll(filepath.Join(testMediaDir, "rules"))
}
