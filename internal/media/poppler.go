package media

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os/exec"
	"strings"
	"time"
)

// Poppler runs an operator-installed Linux image with no host mounts. The
// image must supply sh, timeout, tar and the Poppler pdftoppm command.
type Poppler struct{ docker, image string }

func OpenPoppler(ctx context.Context, imageID string) (*Poppler, error) {
	digest, ok := strings.CutPrefix(imageID, "sha256:")
	if _, err := hex.DecodeString(digest); !ok || len(digest) != 64 || err != nil {
		return nil, errors.New("OXICLOUD_PDF_RENDERER_IMAGE requires a local Docker image ID (sha256:…)")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		return nil, err
	}
	p := &Poppler{docker: docker, image: imageID}
	if err := p.command(ctx, `pdftoppm -v && tar --help >/dev/null && timeout 1 true`).Run(); err != nil {
		return nil, fmt.Errorf("PDF renderer sandbox unavailable: %w", err)
	}
	return p, nil
}

func (p *Poppler) Version() string { return "poppler-v1:" + p.image }

func (p *Poppler) command(ctx context.Context, script string) *exec.Cmd {
	return exec.CommandContext(ctx, p.docker, "run", "--rm", "--interactive", "--pull=never",
		"--network=none", "--read-only", "--tmpfs=/tmp:rw,noexec,nosuid,nodev,size=96m,mode=1777",
		"--user=65534:65534", "--cap-drop=ALL", "--security-opt=no-new-privileges",
		"--memory=256m", "--memory-swap=256m", "--cpus=1", "--pids-limit=32", "--log-driver=none",
		"--entrypoint=/bin/sh", p.image, "-ec", script)
}

func (p *Poppler) Render(ctx context.Context, pdf io.Reader, page func(image.Image) error) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// Stop even if the Docker client disconnects. The extra page distinguishes
	// overflow from a document ending exactly at the limit.
	script := fmt.Sprintf(`exec timeout -s KILL 15 /bin/sh -ec '
		cd /tmp
		cat > source.pdf
		pdftoppm -l %d -scale-to 1400 -png source.pdf page
		tar -cf - page-*.png'`, maxPDFPages+1)
	cmd := p.command(ctx, script)
	cmd.Stdin = pdf
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	err = readRasterPages(stdout, page)
	if err != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if err != nil {
		return err
	}
	if waitErr != nil {
		return fmt.Errorf("PDF sandbox execution: %w", waitErr)
	}
	return nil
}

func readRasterPages(stdout io.Reader, page func(image.Image) error) error {
	bounded := &io.LimitedReader{R: stdout, N: 96 << 20}
	pages := tar.NewReader(bounded)
	for count := 0; ; count++ {
		header, err := pages.Next()
		if errors.Is(err, io.EOF) && count > 0 && bounded.N > 0 {
			// Drain tar padding so the child can exit with stdout still connected.
			_, err = io.Copy(io.Discard, bounded)
			if bounded.N == 0 {
				return ErrUnsupported
			}
			return err
		}
		if err != nil || count == maxPDFPages || header.Typeflag != tar.TypeReg || header.Size > 8<<20 {
			return ErrUnsupported
		}
		data, err := io.ReadAll(pages)
		if err != nil {
			return err
		}
		shape, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || shape.Width < 1 || shape.Height < 1 || shape.Width > 1400 || shape.Height > 1400 {
			return ErrUnsupported
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			return ErrUnsupported
		}
		if err := page(img); err != nil {
			return err
		}
	}
}
