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

// ListenTCPVideoIngest accepts a connection from the Android companion app on listenAddr
// (via LAN Wi-Fi or USB `adb reverse tcp:9000 tcp:9000`) and forwards raw Annex-B video
// frames into dst until ctx is cancelled or the client disconnects.
func ListenTCPVideoIngest(ctx context.Context, listenAddr string, dst io.WriteCloser) error {
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", listenAddr, err)
	}
	defer ln.Close()
	defer dst.Close()

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		log.Printf("[tcp-ingest] Android video stream connected from %s", conn.RemoteAddr())
		readErr := ReadFramedH264Stream(conn, dst)
		_ = conn.Close()
		if readErr != nil && ctx.Err() == nil {
			log.Printf("[tcp-ingest] stream ended: %v", readErr)
		}
		return nil
	}
}
