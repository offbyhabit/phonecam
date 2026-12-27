package pipeline

import (
	"bytes"
	"io"
	"sync"
)

// PreviewHub fans out latest JPEG preview frames to connected HTTP MJPEG clients.
type PreviewHub struct {
	mu          sync.RWMutex
	subscribers map[chan []byte]struct{}
	latest      []byte
	frameCount  uint64
}

// NewPreviewHub creates a PreviewHub.
func NewPreviewHub() *PreviewHub {
	return &PreviewHub{
		subscribers: make(map[chan []byte]struct{}),
	}
}

// Subscribe registers a slow-drop channel for receiving JPEG frames.
func (h *PreviewHub) Subscribe() chan []byte {
	ch := make(chan []byte, 4)
	h.mu.Lock()
	h.subscribers[ch] = struct{}{}
	latest := h.latest
	h.mu.Unlock()

	if len(latest) > 0 {
		select {
		case ch <- latest:
		default:
		}
	}
	return ch
}

// Unsubscribe removes a frame subscriber.
func (h *PreviewHub) Unsubscribe(ch chan []byte) {
	h.mu.Lock()
	if _, ok := h.subscribers[ch]; ok {
		delete(h.subscribers, ch)
		close(ch)
	}
	h.mu.Unlock()
}

// Publish broadcasts a complete JPEG frame to all subscribers.
func (h *PreviewHub) Publish(frame []byte) {
	cp := make([]byte, len(frame))
	copy(cp, frame)

	h.mu.Lock()
	h.latest = cp
	h.frameCount++
	for ch := range h.subscribers {
		select {
		case ch <- cp:
		default:
			// Drop stale buffered frame and keep preview low-latency.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- cp:
			default:
			}
		}
	}
	h.mu.Unlock()
}

// FrameCount returns total preview frames published so far.
func (h *PreviewHub) FrameCount() uint64 {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.frameCount
}

// ReadMJPEGStream parses concatenated JPEG frames (SOI 0xFF 0xD8 ... EOI 0xFF 0xD9)
// from FFmpeg image2pipe stdout and publishes each frame to the hub.
func ReadMJPEGStream(r io.Reader, hub *PreviewHub, onFrame func(size int)) error {
	buf := make([]byte, 64*1024)
	var acc bytes.Buffer
	soi := []byte{0xFF, 0xD8}
	eoi := []byte{0xFF, 0xD9}

	for {
		n, err := r.Read(buf)
		if n > 0 {
			acc.Write(buf[:n])
			for {
				data := acc.Bytes()
				start := bytes.Index(data, soi)
				if start < 0 {
					// Keep trailing 0xFF in case SOI spans reads.
					if len(data) > 0 && data[len(data)-1] == 0xFF {
						acc.Reset()
						acc.WriteByte(0xFF)
					} else {
						acc.Reset()
					}
					break
				}
				if start > 0 {
					// Discard bytes before SOI.
					remaining := append([]byte(nil), data[start:]...)
					acc.Reset()
					acc.Write(remaining)
					data = acc.Bytes()
				}
				end := bytes.Index(data[2:], eoi)
				if end < 0 {
					break
				}
				frameEnd := 2 + end + 2
				frame := make([]byte, frameEnd)
				copy(frame, data[:frameEnd])
				hub.Publish(frame)
				if onFrame != nil {
					onFrame(len(frame))
				}

				tail := append([]byte(nil), data[frameEnd:]...)
				acc.Reset()
				acc.Write(tail)
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}
