package media

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"io"
)

const maxPDFPages = 32

// rasterPDF constructs a new PDF from raster pixels. Source objects, links,
// annotations, attachments and scripts cannot enter the emitted document.
func rasterPDF(ctx context.Context, src io.Reader, renderer PDFRenderer) (representation, error) {
	var pdf pdfDocument
	_, _ = io.WriteString(&pdf, "%PDF-1.4\n")
	pdf.offsets = append(pdf.offsets, 0, 0, 0) // Catalog and Pages are written last.
	err := renderer.Render(ctx, io.LimitReader(src, maxPDFBytes), func(img image.Image) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return pdf.page(img)
	})
	if err != nil {
		return representation{}, err
	}
	n := (len(pdf.offsets) - 3) / 3
	if n == 0 || pdf.err != nil {
		return representation{}, ErrUnsupported
	}
	pdf.object(1, "<< /Type /Catalog /Pages 2 0 R >>\n")
	pdf.start(2)
	fmt.Fprintf(&pdf, "<< /Type /Pages /Count %d /Kids [", n)
	for id := 3; id < len(pdf.offsets); id += 3 {
		fmt.Fprintf(&pdf, " %d 0 R", id)
	}
	_, _ = io.WriteString(&pdf, " ] >>\nendobj\n")
	xref := pdf.data.Len()
	fmt.Fprintf(&pdf, "xref\n0 %d\n0000000000 65535 f \n", len(pdf.offsets))
	for _, offset := range pdf.offsets[1:] {
		fmt.Fprintf(&pdf, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&pdf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(pdf.offsets), xref)
	if pdf.err != nil {
		return representation{}, pdf.err
	}
	return representation{bytes.NewReader(pdf.data.Bytes()), int64(pdf.data.Len()), "application/pdf", "raster-pdf-v1:" + renderer.Version()}, nil
}

type pdfDocument struct {
	boundedBuffer
	offsets []int
	err     error
}

func (p *pdfDocument) Write(data []byte) (int, error) {
	if p.err != nil {
		return 0, p.err
	}
	n, err := p.boundedBuffer.Write(data)
	p.err = err
	return n, err
}

func (p *pdfDocument) start(id int) {
	if id == len(p.offsets) {
		p.offsets = append(p.offsets, 0)
	}
	p.offsets[id] = p.data.Len()
	fmt.Fprintf(p, "%d 0 obj\n", id)
}

func (p *pdfDocument) object(id int, body string) {
	p.start(id)
	_, _ = io.WriteString(p, body)
	_, _ = io.WriteString(p, "endobj\n")
}

func (p *pdfDocument) stream(id int, fields string, data []byte) {
	p.start(id)
	fmt.Fprintf(p, "<< /Length %d %s >>\nstream\n", len(data), fields)
	_, _ = p.Write(data)
	_, _ = io.WriteString(p, "\nendstream\nendobj\n")
}

func (p *pdfDocument) page(img image.Image) error {
	if p.err != nil {
		return p.err
	}
	if img == nil || len(p.offsets) == 3+3*maxPDFPages {
		p.err = ErrUnsupported
		return p.err
	}
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	if width < 1 || height < 1 || width > 4096 || height > 4096 || width > maxPixels/height {
		p.err = ErrUnsupported
		return p.err
	}
	var pixels boundedBuffer
	if err := jpeg.Encode(&pixels, struct{ image.Image }{img}, &jpeg.Options{Quality: 85}); err != nil {
		p.err = err
		return err
	}
	id := len(p.offsets)
	p.object(id, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %d %d] /Resources << /XObject << /PageImage %d 0 R >> >> /Contents %d 0 R >>\n", width, height, id+1, id+2))
	p.stream(id+1, fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode", width, height), pixels.data.Bytes())
	p.stream(id+2, "", fmt.Appendf(nil, "q %d 0 0 %d 0 0 cm /PageImage Do Q\n", width, height))
	return p.err
}
