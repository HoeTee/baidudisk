package media_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

type fixturePDF struct{ dependencies string }

func (fixturePDF) Version() string { return "fixture-pdfium-5.13.0" }

func (p fixturePDF) Render(ctx context.Context, src io.Reader, emit func(image.Image) error) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python", filepath.Join("testdata", "raster.py"))
	cmd.Env = append(os.Environ(), "PYTHONPATH="+p.dependencies, "PYTHONDONTWRITEBYTECODE=1")
	cmd.Stdin = src
	out, err := cmd.Output()
	if err != nil {
		return err
	}
	page, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		return err
	}
	return emit(page)
}

func sourcePDF() []byte {
	const drawing = "0.8 0.1 0.25 rg 0 0 200 160 re f\n"
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 160] /Resources << >> /Contents 4 0 R /Annots [5 0 R] >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(drawing), drawing),
		"<< /Type /Annot /Subtype /Link /Rect [0 0 100 100] /A << /S /URI /URI (https://example.invalid/raster-test) >> >>",
	}
	var data bytes.Buffer
	data.WriteString("%PDF-1.4\n")
	offsets := []int{0}
	for i, object := range objects {
		offsets = append(offsets, data.Len())
		fmt.Fprintf(&data, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	xref := data.Len()
	fmt.Fprintf(&data, "xref\n0 %d\n0000000000 65535 f \n", len(offsets))
	for _, offset := range offsets[1:] {
		fmt.Fprintf(&data, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&data, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets), xref)
	return data.Bytes()
}
