package pipeline

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"sync"
	"time"
)

const (
	FrameFlagConfig   byte = 0x01
	FrameFlagKeyframe byte = 0x02
	FrameFlagHEVC     byte = 0x04
)

// ReadFramedH264Stream reads length-prefixed packets emitted by the Android companion app:
// [uint32 big-endian length][uint8 flags][Annex-B NAL payload]
// and writes raw Annex-B NAL bytes to dst.
func ReadFramedH264Stream(r io.Reader, dst io.Writer) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var hdr [5]byte

	for {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		length := binary.BigEndian.Uint32(hdr[0:4])
		if length == 0 {
			continue
		}
		if length > 8*1024*1024 {
			return fmt.Errorf("frame length %d exceeds 8MB limit", length)
		}

		if _, err := io.CopyN(dst, br, int64(length)); err != nil {
			return err
		}
	}
}

// AndroidStreamSource represents a live TCP connection from the Android companion app.
// It caches codec config headers (SPS/PPS/VPS) so FFmpeg filter restarts (rotation,
// flip, LUTs, sliders) can swap sinks without dropping the TCP connection.
type AndroidStreamSource struct {
	Codec string

	conn         net.Conn
	done         chan struct{}
	mu           sync.Mutex
	sink         io.WriteCloser
	needKey      bool
	lastConfig   []byte
	lastKeyframe []byte
	pending      [][]byte
	attached     bool
	closed       bool
}

// AttachSink replaces the active downstream writer, prepending cached SPS/PPS/VPS
// and syncing on the next keyframe (or flushing buffered initial packets on first attach).
func (s *AndroidStreamSource) AttachSink(w io.WriteCloser, waitForKeyframe bool) {
	s.mu.Lock()
	if s.sink != nil {
		_ = s.sink.Close()
	}
	s.sink = w
	s.needKey = waitForKeyframe
	firstAttach := !s.attached
	s.attached = true
	pending := s.pending
	s.pending = nil
	lastCfg := s.lastConfig
	lastKey := s.lastKeyframe
	closed := s.closed

	// Flush buffered headers/frames asynchronously so unbuffered io.Pipe writers
	// never block before ffmpegCmd.Start() begins reading from the pipe.
	// On filter restarts (waitForKeyframe), write cached SPS/PPS + last IDR immediately
	// so FFmpeg completes stream probing without waiting for the next keyframe.
	if (firstAttach && len(pending) > 0) || (len(lastCfg) > 0) || (waitForKeyframe && len(lastKey) > 0) || closed {
		go func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if firstAttach && len(pending) > 0 {
				for _, pkt := range pending {
					if _, err := w.Write(pkt); err != nil {
						_ = w.Close()
						if s.sink == w {
							s.sink = nil
						}
						return
					}
				}
			} else {
				if len(lastCfg) > 0 {
					if _, err := w.Write(lastCfg); err != nil {
						_ = w.Close()
						if s.sink == w {
							s.sink = nil
						}
						return
					}
				}
				if waitForKeyframe && len(lastKey) > 0 {
					if _, err := w.Write(lastKey); err != nil {
						_ = w.Close()
						if s.sink == w {
							s.sink = nil
						}
						return
					}
				}
			}
			if closed || s.closed {
				_ = w.Close()
				if s.sink == w {
					s.sink = nil
				}
			}
		}()
	}
	s.mu.Unlock()
}

// Done is closed when the underlying TCP stream finishes or closes.
func (s *AndroidStreamSource) Done() <-chan struct{} {
	return s.done
}

// Close shuts down the active sink and underlying TCP socket.
func (s *AndroidStreamSource) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.sink != nil {
		_ = s.sink.Close()
		s.sink = nil
	}
	s.mu.Unlock()
	_ = s.conn.Close()
}

func (s *AndroidStreamSource) dispatchPacket(flags byte, payload []byte) {
	isConfig := (flags & FrameFlagConfig) != 0
	isKey := (flags & FrameFlagKeyframe) != 0

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if isConfig {
		cp := make([]byte, len(payload))
		copy(cp, payload)
		s.lastConfig = cp
	}
	if isKey && !isConfig {
		cp := make([]byte, len(payload))
		copy(cp, payload)
		s.lastKeyframe = cp
	}
	if s.sink == nil {
		if !s.attached && len(s.pending) < 64 {
			cp := make([]byte, len(payload))
			copy(cp, payload)
			s.pending = append(s.pending, cp)
		}
		return
	}
	if s.needKey {
		if !isKey {
			return
		}
		s.needKey = false
		if len(s.lastConfig) > 0 && !isConfig {
			if _, err := s.sink.Write(s.lastConfig); err != nil {
				_ = s.sink.Close()
				s.sink = nil
				return
			}
		}
	}
	if _, err := s.sink.Write(payload); err != nil {
		_ = s.sink.Close()
		s.sink = nil
	}
}

// StartPersistentTCPServer listens on listenAddr (e.g. ":9000", bound on all interfaces)
// and dispatches each incoming Android companion stream to onStream.
func StartPersistentTCPServer(ctx context.Context, listenAddr string, onStream func(src *AndroidStreamSource)) error {
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", listenAddr, err)
	}
	log.Printf("[tcp-ingest] Listening on %s for Android companion streams", ln.Addr().String())

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	go func() {
		defer ln.Close()
		for {
			conn, err := ln.Accept()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				log.Printf("[tcp-ingest] accept error: %v", err)
				continue
			}
			if tcpConn, ok := conn.(*net.TCPConn); ok {
				_ = tcpConn.SetNoDelay(true)
			}
			go handleTCPClient(ctx, conn, onStream)
		}
	}()
	return nil
}

func handleTCPClient(ctx context.Context, conn net.Conn, onStream func(src *AndroidStreamSource)) {
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		_ = tcpConn.SetNoDelay(true)
	}
	remote := conn.RemoteAddr().String()
	log.Printf("[tcp-ingest] Android video stream connected from %s", remote)

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var firstHdr [5]byte
	if _, err := io.ReadFull(conn, firstHdr[:]); err != nil {
		_ = conn.Close()
		log.Printf("[tcp-ingest] %s closed before first frame: %v", remote, err)
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	firstLen := binary.BigEndian.Uint32(firstHdr[0:4])
	if firstLen > 8*1024*1024 {
		_ = conn.Close()
		log.Printf("[tcp-ingest] %s invalid initial frame length %d", remote, firstLen)
		return
	}

	firstPayload := make([]byte, firstLen)
	if firstLen > 0 {
		if _, err := io.ReadFull(conn, firstPayload); err != nil {
			_ = conn.Close()
			return
		}
	}

	codec := "h264"
	if (firstHdr[4] & FrameFlagHEVC) != 0 {
		codec = "hevc"
	}

	src := &AndroidStreamSource{
		Codec: codec,
		conn:  conn,
		done:  make(chan struct{}),
	}
	src.dispatchPacket(firstHdr[4], firstPayload)

	go onStream(src)

	br := bufio.NewReaderSize(conn, 64*1024)
	var hdr [5]byte
	for {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			if !errors.Is(err, io.EOF) && ctx.Err() == nil {
				log.Printf("[tcp-ingest] %s ended: %v", remote, err)
			}
			break
		}
		length := binary.BigEndian.Uint32(hdr[0:4])
		if length == 0 {
			continue
		}
		if length > 8*1024*1024 {
			log.Printf("[tcp-ingest] %s frame length %d exceeds limit", remote, length)
			break
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(br, payload); err != nil {
			break
		}
		src.dispatchPacket(hdr[4], payload)
	}

	src.Close()
	close(src.done)
	log.Printf("[tcp-ingest] Android video stream disconnected (%s)", remote)
}
