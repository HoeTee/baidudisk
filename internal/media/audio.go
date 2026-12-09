package media

import (
	"encoding/binary"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

type audioMetadata struct {
	FileID     contract.FileID `json:"file_id"`
	Duration   float64         `json:"duration_secs"`
	Format     string          `json:"format"`
	Channels   uint16          `json:"channels"`
	SampleRate uint32          `json:"sample_rate"`
	Bitrate    uint64          `json:"bitrate"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

func (s *Service) audioMetadata(catalog MusicCatalog) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.cfg.Authenticate(r, false)
		id := r.PathValue("id")
		if err == nil && !upload.IsUUID(id) {
			err = download.ErrNotFound
		}
		if err == nil {
			err = s.withSource(r, p, contract.FileID(id), s.cfg.Pin, func(file download.Original, src contract.ReadSeekCloser) error {
				typ, _, _ := mime.ParseMediaType(file.Version.MIMEType)
				switch typ {
				case "audio/wav", "audio/wave", "audio/x-wav":
				default:
					return ErrUnsupported
				}
				result, err := waveMetadata(src, file.Version.SizeBytes)
				if err != nil {
					return err
				}
				result.FileID = file.Version.FileID
				result.CreatedAt, result.UpdatedAt, err = catalog.AudioDates(r.Context(), p, file.Version)
				if err != nil {
					return err
				}
				writeJSON(w, http.StatusOK, result)
				return nil
			})
		}
		if err != nil {
			writeError(w, r, p, err)
		}
	}
}

func waveMetadata(src io.ReadSeeker, length int64) (audioMetadata, error) {
	var result audioMetadata
	var header [12]byte
	if _, err := io.ReadFull(src, header[:]); err != nil || string(header[:4]) != "RIFF" || string(header[8:]) != "WAVE" {
		return result, ErrUnsupported
	}
	end := int64(binary.LittleEndian.Uint32(header[4:])) + 8
	if end > length {
		return result, ErrUnsupported
	}
	var bytesPerSecond uint32
	for pos := int64(len(header)); pos+8 <= min(end, 64<<10); {
		var chunk [8]byte
		if _, err := io.ReadFull(src, chunk[:]); err != nil {
			return result, ErrUnsupported
		}
		size := int64(binary.LittleEndian.Uint32(chunk[4:]))
		pos += int64(len(chunk))
		if pos+size > end {
			return result, ErrUnsupported
		}
		switch string(chunk[:4]) {
		case "fmt ":
			var format [16]byte
			if size < int64(len(format)) {
				return result, ErrUnsupported
			}
			if _, err := io.ReadFull(src, format[:]); err != nil || binary.LittleEndian.Uint16(format[:]) != 1 {
				return result, ErrUnsupported
			}
			result.Channels = binary.LittleEndian.Uint16(format[2:])
			result.SampleRate = binary.LittleEndian.Uint32(format[4:])
			bytesPerSecond = binary.LittleEndian.Uint32(format[8:])
			align := binary.LittleEndian.Uint16(format[12:])
			if result.Channels == 0 || align == 0 || bytesPerSecond == 0 ||
				uint64(result.SampleRate)*uint64(align) != uint64(bytesPerSecond) {
				return result, ErrUnsupported
			}
		case "data":
			if bytesPerSecond == 0 {
				return result, ErrUnsupported
			}
			result.Format, result.Bitrate = "wav", uint64(bytesPerSecond)*8
			result.Duration = float64(size) / float64(bytesPerSecond)
			return result, nil
		}
		pos += size + size%2
		if _, err := src.Seek(pos, io.SeekStart); err != nil {
			return result, err
		}
	}
	return result, ErrUnsupported
}
