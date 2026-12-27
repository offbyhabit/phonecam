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

// StartPersistentTCPServer listens on listenAddr (e.g. ":9000", bound on all interfaces)
// and dispatches each incoming Android companion stream to onStream as raw Annex-B bytes.
func StartPersistentTCPServer(ctx context.Context, listenAddr string, onStream func(codec string, stream io.ReadCloser)) error {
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

			go handleTCPClient(ctx, conn, onStream)
		}
	}()
	return nil
}

func handleTCPClient(ctx context.Context, conn net.Conn, onStream func(codec string, stream io.ReadCloser)) {
	defer conn.Close()
	remote := conn.RemoteAddr().String()
	log.Printf("[tcp-ingest] Android video stream connected from %s", remote)

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var firstHdr [5]byte
	if _, err := io.ReadFull(conn, firstHdr[:]); err != nil {
		log.Printf("[tcp-ingest] %s closed before first frame: %v", remote, err)
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	firstLen := binary.BigEndian.Uint32(firstHdr[0:4])
	if firstLen > 8*1024*1024 {
		log.Printf("[tcp-ingest] %s invalid initial frame length %d", remote, firstLen)
		return
	}

	codec := "h264"
	if (firstHdr[4] & FrameFlagHEVC) != 0 {
		codec = "hevc"
	}

	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		if firstLen > 0 {
			if _, err := io.CopyN(pw, conn, int64(firstLen)); err != nil {
				return
			}
		}
		if err := ReadFramedH264Stream(conn, pw); err != nil && ctx.Err() == nil {
			log.Printf("[tcp-ingest] %s ended: %v", remote, err)
		}
	}()

	onStream(codec, pr)
	_ = pr.Close()
	log.Printf("[tcp-ingest] Android video stream disconnected (%s)", remote)
}
