//go:build windows

package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"testing"
)

func TestUITransparentIconScalingPreservesAlphaWithoutHalos(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	src := image.NewNRGBA(image.Rect(0, 0, 128, 128))
	// Deliberately put green RGB behind zero alpha. The image must never acquire
	// green fringes when resized or composited against a different background.
	for y := 0; y < 128; y++ {
		for x := 0; x < 128; x++ {
			c := color.NRGBA{0, 255, 0, 0}
			if x >= 32 && x < 96 && y >= 48 && y < 80 {
				c = color.NRGBA{0, 0, 255, 255}
				if x == 32 || x == 95 || y == 48 || y == 79 {
					c.A = 96
				}
			}
			src.SetNRGBA(x, y, c)
		}
	}
	raster, err := uiNewIconRaster(src)
	if err != nil {
		t.Fatal(err)
	}
	defer raster.close()
	if raster.width >= 100 || raster.height >= 80 {
		t.Fatal("transparent margin did not fit to the visible illustration")
	}
	for _, dpi := range []uint32{96, 120, 144, 192} {
		for _, background := range []uintptr{rgb(255, 255, 255), rgb(40, 40, 40)} {
			t.Run(fmt.Sprintf("%dDPI_%06x", dpi, background), func(t *testing.T) {
				dc, pixel := uiTestCanvas(t, 160, 160)
				uiFill(dc, RECT{0, 0, 160, 160}, background)
				restore := uiBeginPaintScaleAtDPI(dc, dpi)
				defer restore()
				if !uiPaintIconRaster(dc, raster, 16, 16, 48) {
					t.Fatal("native icon draw failed")
				}
				if pixel(uiScale(40, dpi), uiScale(40, dpi)) != rgb(0, 0, 255) {
					t.Fatal("opaque image center was lost")
				}
				if pixel(uiScale(17, dpi), uiScale(17, dpi)) != background {
					t.Fatal("transparent corner painted a rectangular background")
				}
				colored, blended := 0, 0
				for y := uiScale(16, dpi); y < uiScale(64, dpi); y++ {
					for x := uiScale(16, dpi); x < uiScale(64, dpi); x++ {
						c := pixel(x, y)
						if c == background {
							continue
						}
						colored++
						red, green, blue := byte(c), byte(c>>8), byte(c>>16)
						// GDI+ compositing may round an 8-bit channel down by one.
						if green != red || green > byte(background) || int(blue)+1 < int(byte(background)) {
							t.Fatalf("transparent RGB leaked into the edge: color=%06x background=%06x", c, background)
						}
						if c != rgb(0, 0, 255) {
							blended++
						}
					}
				}
				if colored < 100 || blended < 20 {
					t.Fatalf("scaled icon lost detail or alpha: colored=%d blended=%d", colored, blended)
				}
			})
		}
	}
	if len(raster.sizes) != 4 {
		t.Fatalf("same display size was not reused across backgrounds: %d cached rasters", len(raster.sizes))
	}
}

func TestUIEmptyIconReturnsFallback(t *testing.T) {
	raster, err := uiNewIconRaster(image.NewNRGBA(image.Rect(0, 0, 16, 16)))
	if err == nil || raster != nil {
		t.Fatal("invisible artwork must fall back to a readable feature icon")
	}
}

func TestUIGeneratedIconsCoverEveryFeatureWithTransparentArtwork(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for _, id := range allLauncherTools() {
		asset := uiGeneratedIcons[id]
		if asset == nil {
			t.Errorf("feature %d has no generated artwork", id)
			continue
		}
		t.Run(asset.name, func(t *testing.T) {
			data, err := uiGeneratedAssets.ReadFile("assets/generated/" + asset.name + ".png")
			if err != nil {
				t.Fatal(err)
			}
			src, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			bounds := src.Bounds()
			if bounds.Dx() < 256 || bounds.Dy() < 256 {
				t.Fatal("generated artwork is too small for high-DPI use")
			}
			transparent, visible := 0, 0
			for y := bounds.Min.Y; y < bounds.Max.Y; y += 16 {
				for x := bounds.Min.X; x < bounds.Max.X; x += 16 {
					_, _, _, a := src.At(x, y).RGBA()
					if a == 0 {
						transparent++
					} else {
						visible++
					}
				}
			}
			if transparent < 100 || visible < 100 {
				t.Fatalf("expected a visible transparent icon: transparent=%d visible=%d", transparent, visible)
			}
			for _, dpi := range []uint32{96, 192} {
				dc, pixel := uiTestCanvas(t, 160, 160)
				restore := uiBeginPaintScaleAtDPI(dc, dpi)
				if !drawGeneratedToolIcon(dc, id, 16, 16, 48) {
					restore()
					t.Fatalf("generated artwork failed to draw at %d DPI", dpi)
				}
				restore()
				changed := 0
				for y := uiScale(16, dpi); y < uiScale(64, dpi); y++ {
					for x := uiScale(16, dpi); x < uiScale(64, dpi); x++ {
						if pixel(x, y) != rgb(255, 255, 255) {
							changed++
						}
					}
				}
				if changed < 100 {
					t.Fatalf("generated image was not visible at %d DPI", dpi)
				}
				if pixel(uiScale(12, dpi), uiScale(40, dpi)) != rgb(255, 255, 255) {
					t.Fatal("icon painted outside its layout bounds")
				}
			}
		})
	}
}
