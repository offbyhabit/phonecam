package ws

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebSocketHandshakeAndEcho(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := Upgrade(w, r)
		if err != nil {
			t.Fatalf("upgrade failed: %v", err)
		}
		defer conn.Close()

		msg, err := conn.ReadText()
		if err != nil {
			t.Fatalf("read text failed: %v", err)
		}
		if err := conn.WriteText(append([]byte("echo:"), msg...)); err != nil {
			t.Fatalf("write text failed: %v", err)
		}
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	rawConn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial failed: %v", err)
	}
	defer rawConn.Close()

	req := "GET / HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := rawConn.Write([]byte(req)); err != nil {
		t.Fatalf("write handshake failed: %v", err)
	}

	br := bufio.NewReader(rawConn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("read handshake response failed: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101 Switching Protocols, got %d", resp.StatusCode)
	}
	if resp.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("unexpected Sec-WebSocket-Accept: %q", resp.Header.Get("Sec-WebSocket-Accept"))
	}

	// Send masked client text frame "hello"
	writeMaskedClientFrame(t, rawConn, OpText, []byte("hello"))

	// Read unmasked server frame
	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		t.Fatalf("read server frame header: %v", err)
	}
	length := int(hdr[1] & 0x7F)
	payload := make([]byte, length)
	if _, err := io.ReadFull(br, payload); err != nil {
		t.Fatalf("read server frame payload: %v", err)
	}
	if string(payload) != "echo:hello" {
		t.Fatalf("expected echo:hello, got %q", string(payload))
	}
}

func writeMaskedClientFrame(t *testing.T, w io.Writer, opcode byte, payload []byte) {
	t.Helper()
	var mask [4]byte
	_, _ = rand.Read(mask[:])

	var header []byte
	if len(payload) < 126 {
		header = []byte{0x80 | opcode, 0x80 | byte(len(payload))}
	} else {
		header = make([]byte, 4)
		header[0] = 0x80 | opcode
		header[1] = 0x80 | 126
		binary.BigEndian.PutUint16(header[2:], uint16(len(payload)))
	}
	masked := make([]byte, len(payload))
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}

	if _, err := w.Write(header); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(mask[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(masked); err != nil {
		t.Fatal(err)
	}
}
