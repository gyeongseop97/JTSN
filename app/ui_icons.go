//go:build windows

package main

import (
	"bytes"
	"embed"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"math"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

// Original transparent artwork stays embedded without rewriting the PNG files.
//
//go:embed assets/generated/*.png
var uiGeneratedAssets embed.FS

// This is the original application mark, not generated replacement artwork.
//
//go:embed jtsn_logo_full.png
var uiOriginalBrandPNG []byte
var uiOriginalBrandOnce sync.Once
var uiOriginalBrandRaster *uiIconRaster

var uiGeneratedIcons = map[int]*uiIconAsset{
	ID_NAV_PRINT: {name: "print"}, ID_NAV_PDF: {name: "pdf"},
	ID_NAV_RENAME: {name: "rename"}, ID_NAV_FOLDERS: {name: "folders"},
	ID_NAV_DUP: {name: "duplicate"}, ID_NAV_IMAGE: {name: "convert"},
	ID_NAV_COLOR: {name: "color"}, ID_NAV_TEXT: {name: "text"},
	ID_NAV_CLIP: {name: "clipboard"}, ID_NAV_BUNDLE: {name: "bundle"},
	ID_NAV_OCR: {name: "ocr"},
}

type uiIconAsset struct {
	name   string
	once   sync.Once
	raster *uiIconRaster
}

type uiIconSize struct{ width, height int }
type uiIconRaster struct {
	bitmap        uintptr
	width, height int
	pixels        []byte
	pinned        runtime.Pinner
	mu            sync.Mutex
	sizes         map[uiIconSize]uintptr
}

const uiPixelFormatPARGB = 0x000e200b

func uiIconContentBounds(src image.Image) image.Rectangle {
	bounds := src.Bounds()
	var alphaAt func(int, int) byte
	switch pixels := src.(type) {
	case *image.NRGBA:
		alphaAt = func(x, y int) byte { return pixels.Pix[pixels.PixOffset(x, y)+3] }
	case *image.RGBA:
		alphaAt = func(x, y int) byte { return pixels.Pix[pixels.PixOffset(x, y)+3] }
	default:
		alphaAt = func(x, y int) byte { _, _, _, a := src.At(x, y).RGBA(); return byte(a >> 8) }
	}
	content := image.Rectangle{Min: bounds.Max, Max: bounds.Min}
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if alphaAt(x, y) <= 4 {
				continue
			}
			if x < content.Min.X {
				content.Min.X = x
			}
			if y < content.Min.Y {
				content.Min.Y = y
			}
			if x >= content.Max.X {
				content.Max.X = x + 1
			}
			if y >= content.Max.Y {
				content.Max.Y = y + 1
			}
		}
	}
	if content.Empty() {
		return image.Rectangle{}
	}
	// Retain a little room around antialiased edges and soft illustration shadows.
	padding := max(2, max(content.Dx(), content.Dy())/30)
	return content.Inset(-padding).Intersect(bounds)
}

func uiNewIconRaster(src image.Image) (*uiIconRaster, error) {
	if !uiStartGDIPlus() {
		return nil, fmt.Errorf("GDI+ is unavailable")
	}
	bounds := uiIconContentBounds(src)
	if bounds.Empty() {
		return nil, fmt.Errorf("icon has no visible pixels")
	}
	r := &uiIconRaster{width: bounds.Dx(), height: bounds.Dy(), sizes: make(map[uiIconSize]uintptr)}
	r.pixels = make([]byte, r.width*r.height*4)
	// The standard library has a fast premultiplied conversion for PNG's NRGBA.
	// Avoid allocating an interface color per pixel for each 1280px illustration.
	rgba := image.NewRGBA(bounds)
	draw.Draw(rgba, bounds, src, bounds.Min, draw.Src)
	for y := 0; y < r.height; y++ {
		for x := 0; x < r.width; x++ {
			p := rgba.PixOffset(bounds.Min.X+x, bounds.Min.Y+y)
			i := (y*r.width + x) * 4
			// RGBA returns premultiplied components. BGRA/PARGB avoids colored
			// fringes from fully transparent source pixels during downsampling.
			r.pixels[i], r.pixels[i+1], r.pixels[i+2], r.pixels[i+3] = rgba.Pix[p+2], rgba.Pix[p+1], rgba.Pix[p], rgba.Pix[p+3]
		}
	}
	r.pinned.Pin(&r.pixels[0])
	status, _, _ := uiGdip.NewProc("GdipCreateBitmapFromScan0").Call(uintptr(r.width), uintptr(r.height), uintptr(r.width*4), uiPixelFormatPARGB, uintptr(unsafe.Pointer(&r.pixels[0])), uintptr(unsafe.Pointer(&r.bitmap)))
	if status != 0 {
		r.pinned.Unpin()
		return nil, fmt.Errorf("icon bitmap creation failed: %d", status)
	}
	return r, nil
}

func (r *uiIconRaster) close() {
	for _, bitmap := range r.sizes {
		uiGdip.NewProc("GdipDisposeImage").Call(bitmap)
	}
	uiGdip.NewProc("GdipDisposeImage").Call(r.bitmap)
	r.pinned.Unpin()
	r.pixels = nil
}

func uiDrawIconImage(graphics, bitmap uintptr, x, y, w, h float32, sourceWidth, sourceHeight int) bool {
	uiGdip.NewProc("GdipSetInterpolationMode").Call(graphics, 7) // HighQualityBicubic
	uiGdip.NewProc("GdipSetPixelOffsetMode").Call(graphics, 4)   // Half-pixel sampling
	var attributes uintptr
	uiGdip.NewProc("GdipCreateImageAttributes").Call(uintptr(unsafe.Pointer(&attributes)))
	if attributes != 0 {
		defer uiGdip.NewProc("GdipDisposeImageAttributes").Call(attributes)
		// Clamp to transparent outside the source. This prevents edge repetition
		// when bicubic interpolation samples beyond the image boundary.
		uiGdip.NewProc("GdipSetImageAttributesWrapMode").Call(attributes, 4, 0, 0)
	}
	status, _, _ := uiGdip.NewProc("GdipDrawImageRectRect").Call(graphics, bitmap,
		uiFloat(x), uiFloat(y), uiFloat(w), uiFloat(h), 0, 0, uiFloat(float32(sourceWidth)), uiFloat(float32(sourceHeight)), 2, attributes, 0, 0)
	return status == 0
}

// Downsample once per actual pixel size, keeping hover frames inexpensive.
func (r *uiIconRaster) atSize(width, height int) uintptr {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := uiIconSize{width, height}
	if cached := r.sizes[key]; cached != 0 {
		return cached
	}
	var bitmap, graphics uintptr
	status, _, _ := uiGdip.NewProc("GdipCreateBitmapFromScan0").Call(uintptr(width), uintptr(height), 0, uiPixelFormatPARGB, 0, uintptr(unsafe.Pointer(&bitmap)))
	if status != 0 {
		return 0
	}
	status, _, _ = uiGdip.NewProc("GdipGetImageGraphicsContext").Call(bitmap, uintptr(unsafe.Pointer(&graphics)))
	if status != 0 {
		uiGdip.NewProc("GdipDisposeImage").Call(bitmap)
		return 0
	}
	uiGdip.NewProc("GdipGraphicsClear").Call(graphics, 0)
	uiGdip.NewProc("GdipSetCompositingMode").Call(graphics, 1) // SourceCopy preserves alpha.
	ok := uiDrawIconImage(graphics, r.bitmap, 0, 0, float32(width), float32(height), r.width, r.height)
	uiGdipDeleteGraphics.Call(graphics)
	if !ok {
		uiGdip.NewProc("GdipDisposeImage").Call(bitmap)
		return 0
	}
	r.sizes[key] = bitmap
	return bitmap
}

func uiPaintIconRaster(hdc syscall.Handle, r *uiIconRaster, x, y, size int32) bool {
	if r == nil || size <= 0 {
		return false
	}
	fit := float32(size) / float32(max(r.width, r.height))
	w, h := float32(r.width)*fit, float32(r.height)*fit
	dx, dy := float32(x)+(float32(size)-w)/2, float32(y)+(float32(size)-h)/2
	points := [3]POINT{{0, 0}, {1024, 0}, {0, 1024}}
	uiLPtoDP.Call(uintptr(hdc), uintptr(unsafe.Pointer(&points[0])), 3)
	sx := math.Hypot(float64(points[1].X-points[0].X), float64(points[1].Y-points[0].Y)) / 1024
	sy := math.Hypot(float64(points[2].X-points[0].X), float64(points[2].Y-points[0].Y)) / 1024
	width, height := max(1, int(math.Round(float64(w)*sx))), max(1, int(math.Round(float64(h)*sy)))
	bitmap := r.atSize(width, height)
	if bitmap == 0 {
		return false
	}
	g := uiBeginGraphics(hdc)
	if g == nil {
		return false
	}
	defer g.close()
	return uiDrawIconImage(g.graphics, bitmap, dx, dy, w, h, width, height)
}

func drawGeneratedToolIcon(hdc syscall.Handle, id int, x, y, size int32) bool {
	asset := uiGeneratedIcons[id]
	if asset == nil {
		return false
	}
	asset.once.Do(func() {
		data, err := uiGeneratedAssets.ReadFile("assets/generated/" + asset.name + ".png")
		if err != nil {
			return
		}
		src, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			return
		}
		asset.raster, _ = uiNewIconRaster(src)
	})
	return uiPaintIconRaster(hdc, asset.raster, x, y, size)
}

func drawGeneratedBrand(hdc syscall.Handle, x, y, size int32) bool {
	uiOriginalBrandOnce.Do(func() {
		src, err := png.Decode(bytes.NewReader(uiOriginalBrandPNG))
		if err == nil {
			uiOriginalBrandRaster, _ = uiNewIconRaster(src)
		}
	})
	return uiPaintIconRaster(hdc, uiOriginalBrandRaster, x, y, size)
}
