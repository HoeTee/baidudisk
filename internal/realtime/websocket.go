package realtime

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxFrame    = 16 * 1024
	textFrame   = 1
	binaryFrame = 2
	closeFrame  = 8
	pingFrame   = 9
	pongFrame   = 10
)

var (
	errProtocol = errors.New("invalid websocket frame")
	errTooLarge = errors.New("websocket frame too large")
)

type socket struct {
	net.Conn
	rw *bufio.ReadWriter
}

type frame struct {
	opcode byte
	body   []byte
}

func headerToken(r *http.Request, header, want string) bool {
	for _, line := range r.Header.Values(header) {
		for token := range strings.SplitSeq(line, ",") {
			if strings.EqualFold(strings.TrimSpace(token), want) {
				return true
			}
		}
	}
	return false
}

func validSocketKey(r *http.Request) bool {
	keys := r.Header.Values("Sec-WebSocket-Key")
	if len(keys) != 1 {
		return false
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(keys[0])
	return err == nil && len(decoded) == 16
}

func acceptSocket(w http.ResponseWriter, r *http.Request, protocol string) (*socket, error) {
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "WebSocket upgrade unavailable", 503)
		return nil, err
	}
	if err = conn.SetDeadline(time.Now().Add(3 * time.Second)); err == nil {
		key := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		_, err = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
			base64.StdEncoding.EncodeToString(key[:]) + "\r\nSec-WebSocket-Protocol: " + protocol + "\r\n\r\n")
	}
	if err == nil {
		err = rw.Flush()
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return &socket{Conn: conn, rw: rw}, nil
}

func (s *socket) readFrames(emit func(frame) bool) error {
	var message []byte
	var kind byte
	reader := s.rw.Reader
	for {
		var h [2]byte
		if err := s.SetReadDeadline(time.Now().Add(60 * time.Second)); err != nil {
			return err
		}
		if _, err := io.ReadFull(reader, h[:]); err != nil {
			return err
		}
		final, opcode := h[0]&0x80 != 0, h[0]&0x0f
		if h[0]&0x70 != 0 || h[1]&0x80 == 0 {
			return errProtocol
		}
		length := uint64(h[1] & 0x7f)
		switch length {
		case 126:
			var v uint16
			if err := binary.Read(reader, binary.BigEndian, &v); err != nil {
				return err
			}
			if v < 126 {
				return errProtocol
			}
			length = uint64(v)
		case 127:
			if err := binary.Read(reader, binary.BigEndian, &length); err != nil {
				return err
			}
			if length < 65536 || length>>63 != 0 {
				return errProtocol
			}
		}
		control := opcode >= 8
		switch opcode {
		case closeFrame, pingFrame, pongFrame:
			if !final || length > 125 {
				return errProtocol
			}
		case 0:
			if kind == 0 {
				return errProtocol
			}
		case textFrame, binaryFrame:
			if kind != 0 {
				return errProtocol
			}
			kind = opcode
		default:
			return errProtocol
		}
		if !control && length > uint64(maxFrame-len(message)) {
			return errTooLarge
		}
		var mask [4]byte
		if _, err := io.ReadFull(reader, mask[:]); err != nil {
			return err
		}
		body := make([]byte, int(length))
		if _, err := io.ReadFull(reader, body); err != nil {
			return err
		}
		for i := range body {
			body[i] ^= mask[i%4]
		}
		if control {
			if opcode == closeFrame && !validClose(body) {
				return errProtocol
			}
			if !emit(frame{opcode, body}) || opcode == closeFrame {
				return nil
			}
			continue
		}
		message = append(message, body...)
		if final {
			if kind == textFrame && !utf8.Valid(message) {
				return errProtocol
			}
			if !emit(frame{kind, message}) {
				return nil
			}
			kind, message = 0, nil
		}
	}
}

func validClose(body []byte) bool {
	if len(body) == 0 {
		return true
	}
	if len(body) < 2 || !utf8.Valid(body[2:]) {
		return false
	}
	code := binary.BigEndian.Uint16(body)
	return (code >= 1000 && code <= 1014 && code != 1004 && code != 1005 && code != 1006) || code >= 3000 && code <= 4999
}

func (s *socket) writeFrame(opcode byte, body []byte) error {
	if len(body) > maxFrame {
		return errTooLarge
	}
	if err := s.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	h := []byte{0x80 | opcode, byte(len(body))}
	if len(body) >= 126 {
		h = []byte{0x80 | opcode, 126, byte(len(body) >> 8), byte(len(body))}
	}
	if _, err := s.rw.Writer.Write(h); err != nil {
		return err
	}
	if _, err := s.rw.Writer.Write(body); err != nil {
		return err
	}
	return s.rw.Writer.Flush()
}
