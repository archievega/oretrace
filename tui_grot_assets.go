package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

const grotBackdropImageID = 181101
const grotResizeQuietPeriod = 140 * time.Millisecond

type grotResizeSettled struct{}

func waitForGrotResize(delay time.Duration) tea.Cmd {
	return tea.Tick(delay, func(time.Time) tea.Msg { return grotResizeSettled{} })
}

type grotMenuAssets struct {
	backdrop image.Image
	buttons  *image.NRGBA
}

type grotMenuButton struct {
	x, y, width int
	focused     bool
}

type grotMenuPlacement struct {
	width, height, cellWidth, cellHeight int
	buttons                              [3]grotMenuButton
	buttonCount                          int
}

type grotMenuFrame struct {
	placement grotMenuPlacement
	graphics  string
}

type grotMenuPrepared grotMenuFrame

func (frame grotMenuFrame) String() string { return frame.graphics }

func openGrotMenu(path, accent string) (*grotMenuAssets, error) {
	if (os.Getenv("TERM") != "xterm-ghostty" && os.Getenv("TERM_PROGRAM") != "ghostty") ||
		os.Getenv("NO_COLOR") != "" || accent == "" {
		return nil, nil
	}
	explicit := path != ""
	if !explicit {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, nil
		}
		path = filepath.Join(home, "Library", "Application Support", "minecraft", "versions", "1.20.1", "1.20.1.jar")
	}
	assets, err := loadGrotMenu(path)
	if err != nil && !explicit {
		return nil, nil
	}
	return assets, err
}

func loadGrotMenu(path string) (*grotMenuAssets, error) {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return nil, errors.New("could not open the Minecraft Java menu asset archive")
	}
	defer archive.Close()
	read := func(name string) image.Image {
		entry, err := archive.Open("assets/minecraft/textures/gui/" + name + ".png")
		if err != nil {
			return nil
		}
		defer entry.Close()
		data, err := io.ReadAll(io.LimitReader(entry, 1<<20))
		if err != nil {
			return nil
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width > 512 || cfg.Height > 512 {
			return nil
		}
		asset, _ := png.Decode(bytes.NewReader(data))
		return asset
	}
	background, buttons := read("options_background"), read("widgets")
	if background == nil || buttons == nil || !image.Rect(0, 46, 200, 106).In(buttons.Bounds()) {
		return nil, errors.New("archive does not contain the Minecraft Java 1.20.1 menu textures")
	}
	atlas := image.NewNRGBA(buttons.Bounds())
	draw.Draw(atlas, atlas.Bounds(), buttons, buttons.Bounds().Min, draw.Src)
	return &grotMenuAssets{backdrop: darkenGrotBackdrop(background), buttons: atlas}, nil
}

func (m tuiModel) withGrotMenu(cmd tea.Cmd) (tuiModel, tea.Cmd) {
	if m.menuAssets == nil {
		return m, cmd
	}
	var next grotMenuPlacement
	var placement *grotMenuPlacement
	if m.menuResizeUntil.IsZero() && !m.monochrome && m.cellWidth > 0 && m.cellHeight > 0 &&
		m.width <= 8192/m.cellWidth && m.height <= 8192/m.cellHeight &&
		m.width*m.cellWidth*m.height*m.cellHeight <= 16_000_000 {
		placement = &next
		next.cellWidth, next.cellHeight = m.cellWidth, m.cellHeight
	}
	view := m.grotView(placement)
	if next.width == 0 {
		next = grotMenuPlacement{}
	}
	if placement != nil && next != m.menuPlacement {
		// Keep the controls visible while Ghostty waits for the new sprites.
		view = m.grotView(nil)
	}
	m.menuView = &view
	m.menuDesired = next
	return m.scheduleGrotMenu(cmd)
}

func (m tuiModel) scheduleGrotMenu(cmd tea.Cmd) (tuiModel, tea.Cmd) {
	previous, next := m.menuPlacement, m.menuDesired
	if m.menuInFlight || previous == next {
		return m, cmd
	}
	m.menuInFlight = true
	if next.width == 0 {
		return m, tea.Batch(cmd, tea.Raw(grotMenuFrame{graphics: deleteGrotMenu()}))
	}
	assets := m.menuAssets
	return m, tea.Batch(cmd, func() tea.Msg {
		return grotMenuPrepared{placement: next, graphics: assets.render(previous, next)}
	})
}

func deleteGrotMenu() string {
	var out strings.Builder
	for i := range 4 {
		deleteGrotImage(&out, grotBackdropImageID+i)
	}
	return out.String()
}

func deleteGrotImage(out *strings.Builder, id int) {
	fmt.Fprintf(out, "\x1b_Ga=d,d=I,i=%d,q=2\x1b\\", id)
}

func (a *grotMenuAssets) render(previous, next grotMenuPlacement) string {
	if next.width == 0 {
		return deleteGrotMenu()
	}
	resize := previous.width != next.width || previous.height != next.height ||
		previous.cellWidth != next.cellWidth || previous.cellHeight != next.cellHeight
	var out strings.Builder
	out.WriteString("\x1b7")
	if resize {
		if previous.width > 0 {
			deleteGrotImage(&out, grotBackdropImageID)
		}
		image := grotMenuBackdropImage(a.backdrop, next.width*next.cellWidth, next.height*next.cellHeight,
			max(1, next.cellHeight*2/5))
		uploadGrotImage(&out, image, grotBackdropImageID)
		placeGrotImage(&out, grotBackdropImageID, 0, 0, next.width, next.height, -2147483648)
	}
	for i, button := range next.buttons {
		if !resize && button == previous.buttons[i] {
			continue
		}
		id := grotBackdropImageID + 1 + i
		old := previous.buttons[i]
		width := button.width * next.cellWidth
		sameBitmap := old.width > 0 && width == old.width*previous.cellWidth &&
			old.focused == button.focused && previous.cellHeight == next.cellHeight
		if !sameBitmap && old.width > 0 {
			deleteGrotImage(&out, id)
		}
		if button.width == 0 {
			continue
		}
		if !sameBitmap {
			state := 1
			if button.focused {
				state = 2
			}
			uploadGrotImage(&out, grotButtonCanvas(a.buttons, state, width, next.cellHeight), id)
		}
		placeGrotImage(&out, id, button.x, button.y-1, button.width, 3, -1)
	}
	out.WriteString("\x1b8")
	return out.String()
}

func uploadGrotImage(out *strings.Builder, image image.Image, id int) {
	var data bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := encoder.Encode(&data, image); err != nil {
		return
	}
	const chunk = 4096
	encoded := base64.StdEncoding.EncodeToString(data.Bytes())
	fmt.Fprintf(out, "\x1b_Ga=t,f=100,i=%d,q=2,", id)
	for len(encoded) > chunk {
		fmt.Fprintf(out, "m=1;%s\x1b\\\x1b_G", encoded[:chunk])
		encoded = encoded[chunk:]
	}
	fmt.Fprintf(out, "m=0;%s\x1b\\", encoded)
}

// A fixed placement ID lets Ghostty move a sprite without sending its pixels again.
func placeGrotImage(out *strings.Builder, id, col, row, cols, rows, z int) {
	fmt.Fprintf(out, "\x1b[%d;%dH\x1b_Ga=p,i=%d,p=1,c=%d,r=%d,z=%d,C=1,q=2\x1b\\", row+1, col+1, id, cols, rows, z)
}

// These two samplers use the same pixel scale and atlas rows as the original
// subscription form in lab-tui/oretrace/minecraft_menu.go.
func darkenGrotBackdrop(texture image.Image) image.Image {
	bounds := texture.Bounds()
	rect := image.Rect(0, 0, bounds.Dx(), bounds.Dy())
	raster := image.NewNRGBA(rect)
	palette := make(color.Palette, 0, 16)
	colors := make(map[color.NRGBA]uint8)
	indices := make([]byte, rect.Dx()*rect.Dy())
	for y := range rect.Dy() {
		for x := range rect.Dx() {
			c := color.NRGBAModel.Convert(texture.At(bounds.Min.X+x, bounds.Min.Y+y)).(color.NRGBA)
			c = color.NRGBA{R: c.R / 4, G: c.G / 4, B: c.B / 4, A: 255}
			raster.SetNRGBA(x, y, c)
			if colors == nil {
				continue
			}
			index, ok := colors[c]
			if !ok {
				if len(palette) == 256 {
					colors = nil
					continue
				}
				index = uint8(len(palette))
				colors[c] = index
				palette = append(palette, c)
			}
			indices[y*rect.Dx()+x] = index
		}
	}
	// The vanilla texture fits in a small exact palette. Custom textures
	// with too many colors keep their full color depth.
	if colors == nil {
		return raster
	}
	return &image.Paletted{Pix: indices, Stride: rect.Dx(), Rect: rect, Palette: palette}
}

func grotMenuBackdropImage(texture image.Image, width, height, scale int) image.Image {
	rect := image.Rect(0, 0, width, height)
	if tile, ok := texture.(*image.Paletted); ok {
		img := image.NewPaletted(rect, tile.Palette)
		tileGrotPixels(img.Pix, img.Stride, tile.Pix, tile.Stride, scale, 1)
		return img
	}
	tile := texture.(*image.NRGBA)
	img := image.NewNRGBA(rect)
	tileGrotPixels(img.Pix, img.Stride, tile.Pix, tile.Stride, scale, 4)
	return img
}

func tileGrotPixels(dst []byte, stride int, src []byte, srcStride, scale, pixelSize int) {
	height := len(dst) / stride
	y := 0
	for sy := 0; sy < len(src) && y < height; sy += srcStride {
		row := dst[y*stride:][:stride]
		tileWidth := min(stride, srcStride*scale)
		for x := 0; x < tileWidth; x += pixelSize {
			pixel := sy + x/(pixelSize*scale)*pixelSize
			copy(row[x:x+pixelSize], src[pixel:pixel+pixelSize])
		}
		for filled := tileWidth; filled < stride; {
			filled += copy(row[filled:], row[:filled])
		}
		y++
		for repeat := 1; repeat < scale && y < height; repeat++ {
			copy(dst[y*stride:][:stride], row)
			y++
		}
	}
	for filled := y * stride; filled < len(dst); {
		filled += copy(dst[filled:], dst[:filled])
	}
}

const grotButtonTextureHeight = 20

// Use the same three terminal rows as menuButton. Center the pixels inside
// the image so Ghostty never has to place a sprite at a fractional row.
func grotButtonCanvas(texture *image.NRGBA, state, width, cellHeight int) *image.NRGBA {
	canvas := image.NewNRGBA(image.Rect(0, 0, width, 3*cellHeight))
	button := grotMenuButtonImage(texture, state, width, max(1, (cellHeight+4)/12))
	top := (canvas.Rect.Dy() - button.Rect.Dy()) / 2
	draw.Draw(canvas, button.Rect.Add(image.Pt(0, top)), button, image.Point{}, draw.Src)
	return canvas
}

func grotMenuButtonImage(texture *image.NRGBA, state int, width, scale int) *image.NRGBA {
	const sourceWidth, edge = 200, 4
	top := 46 + state*grotButtonTextureHeight
	img := image.NewNRGBA(image.Rect(0, 0, width, grotButtonTextureHeight*scale))
	for y := 0; y < img.Rect.Dy(); y += scale {
		row := img.Pix[y*img.Stride:][:img.Stride]
		for x := range width {
			px := x / scale
			switch {
			case x >= width-edge*scale:
				px = sourceWidth - 1 - (width-1-x)/scale
			case px >= edge:
				px = edge + (px-edge)%(sourceWidth-2*edge)
			}
			pixel := texture.PixOffset(px, top+y/scale)
			copy(row[x*4:x*4+4], texture.Pix[pixel:pixel+4])
		}
		for repeat := 1; repeat < scale; repeat++ {
			copy(img.Pix[(y+repeat)*img.Stride:][:img.Stride], row)
		}
	}
	return img
}
