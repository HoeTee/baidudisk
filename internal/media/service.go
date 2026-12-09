// Package media serves version-bound representations of authorized files.
package media

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime"
	"net/http"
	"unicode/utf8"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
)

const (
	maxPNGBytes = 24 << 20
	maxPixels   = 12_000_000
	maxPDFBytes = 16 << 20
)

var ErrUnsupported = errors.New("unsupported media representation")

// PDFRenderer emits raster pages synchronously. Implementations must isolate
// untrusted document rendering and bound execution time, pixels and output.
// Version must change when raster output changes.
type PDFRenderer interface {
	Render(context.Context, io.Reader, func(image.Image) error) error
	Version() string
}

type Config struct {
	Authenticate download.Authenticate
	Pin          download.PinOriginal
	Objects      contract.ObjectReader
	PDF          PDFRenderer
	Thumbnails   bool
	Concurrency  int
}

type Service struct {
	cfg   Config
	slots chan struct{}
}

func New(cfg Config) (*Service, error) {
	if cfg.Authenticate == nil || cfg.Pin == nil || cfg.Objects == nil || cfg.Concurrency < 1 || cfg.Concurrency > 8 {
		return nil, errors.New("invalid media configuration")
	}
	return &Service{cfg: cfg, slots: make(chan struct{}, cfg.Concurrency)}, nil
}

type representation struct {
	body        io.ReadSeeker
	size        int64
	mime, codec string
}

var thumbnailSizes = map[string]int{"icon": 64, "preview": 320, "large": 1024}

func (s *Service) represent(ctx context.Context, src io.ReadSeeker, size int64, declared, variant string) (representation, error) {
	typ, _, err := mime.ParseMediaType(declared)
	if err != nil {
		return representation{}, ErrUnsupported
	}
	actualSize, err := src.Seek(0, io.SeekEnd)
	if err != nil || actualSize != size || size < 0 || size >= 1<<53 {
		return representation{}, download.ErrUnavailable
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return representation{}, err
	}
	if variant == "" && (typ == "text/plain" || typ == "text/markdown") && size <= 500_000 {
		data, err := io.ReadAll(io.LimitReader(src, size+1))
		if err != nil || int64(len(data)) != size {
			return representation{}, download.ErrUnavailable
		}
		if !utf8.Valid(data) {
			return representation{}, ErrUnsupported
		}
		return representation{bytes.NewReader(data), size, "text/plain; charset=utf-8", "utf8-v1"}, nil
	}
	if size == 0 {
		return representation{}, ErrUnsupported
	}
	var header [512]byte
	n, err := io.ReadFull(src, header[:min(size, int64(len(header)))])
	if err != nil {
		return representation{}, err
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return representation{}, err
	}
	sniffed := http.DetectContentType(header[:n])
	if typ == "image/png" && sniffed == typ && size <= maxPNGBytes {
		return renderPNG(src, variant)
	}
	if variant != "" {
		return representation{}, ErrUnsupported
	}
	switch typ {
	case "application/pdf":
		if sniffed != typ || s.cfg.PDF == nil || size > maxPDFBytes {
			break
		}
		return rasterPDF(ctx, src, s.cfg.PDF)
	case "audio/wav", "audio/wave", "audio/x-wav":
		if sniffed == "audio/wave" {
			return representation{src, size, "audio/wav", "native-v1"}, nil
		}
	case "audio/mpeg", "video/mp4", "video/webm":
		if sniffed == typ {
			return representation{src, size, typ, "native-v1"}, nil
		}
	}
	return representation{}, ErrUnsupported
}

type boundedBuffer struct{ data bytes.Buffer }

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(p) > maxPDFBytes-b.data.Len() {
		return 0, ErrUnsupported
	}
	return b.data.Write(p)
}

func renderPNG(src io.ReadSeeker, variant string) (representation, error) {
	config, err := png.DecodeConfig(src)
	if err != nil || config.Width < 1 || config.Height < 1 || config.Width > maxPixels/config.Height {
		return representation{}, ErrUnsupported
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return representation{}, err
	}
	img, err := png.Decode(src)
	if err != nil {
		return representation{}, ErrUnsupported
	}
	if edge := thumbnailSizes[variant]; edge != 0 && max(config.Width, config.Height) > edge {
		largest := int64(max(config.Width, config.Height))
		width := max(1, int(int64(config.Width)*int64(edge)/largest))
		height := max(1, int(int64(config.Height)*int64(edge)/largest))
		scaled := image.NewNRGBA(image.Rect(0, 0, width, height))
		for y := range height {
			for x := range width {
				pixel := img.At(x*config.Width/width, y*config.Height/height)
				scaled.SetNRGBA(x, y, color.NRGBAModel.Convert(pixel).(color.NRGBA))
			}
		}
		img = scaled
	}
	var buf boundedBuffer
	if err := png.Encode(&buf, img); err != nil {
		return representation{}, err
	}
	return representation{bytes.NewReader(buf.data.Bytes()), int64(buf.data.Len()), "image/png", "png-v1"}, nil
}
