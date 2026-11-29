package main

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
)

// Movie mode.
//
// Some TVs (like the JVC) have a weak processor for web pages but a hardware
// video chip. For them, the laptop encodes the screen as H.264 video and AAC
// sound with Chrome's built-in encoders and sends the pieces over its
// WebSocket. We pack them into an MPEG-TS live stream (the format TV
// broadcasts use) at http://<laptop>:8080/live/<code>.ts, which the TV's own
// video player plays smoothly with its hardware chip.
//
// Binary messages from the laptop (first byte = kind):
//   3 = video: [3][1 if keyframe else 0][time in microseconds, 8 bytes][H.264 Annex-B]
//   4 = sound: [4][0][time in microseconds, 8 bytes][one raw AAC frame]

const (
	kindVideo = 3
	kindSound = 4
)

// A sample is one piece of the stream: a video frame or a sound frame.
type sample struct {
	video bool
	key   bool
	pts   int64    // in 90 kHz units, as MPEG-TS uses
	data  [][]byte // video: the frame's NAL units; sound: one AAC frame
}

// A viewer is one TV video player reading the stream.
type viewer struct {
	ch      chan sample
	waitKey bool // after a viewer falls behind, skip ahead to the next keyframe
	since   time.Time
	// The video time (90 kHz) of the first and the newest frame sent to this
	// viewer, so a TV page can work out how far behind live its player is.
	firstPTS, lastPTS atomic.Int64
}

// liveStream fans the laptop's samples out to every connected viewer.
type liveStream struct {
	mu      sync.Mutex
	viewers map[*viewer]bool
	base    int64 // laptop time (µs) that becomes 1 second in the stream
	hasBase bool
}

func newLiveStream() *liveStream {
	return &liveStream{viewers: map[*viewer]bool{}}
}

// receive turns one binary message from the laptop into a sample and sends it
// to every viewer. It returns false if the message isn't a stream piece.
func (s *liveStream) receive(msg []byte) bool {
	if len(msg) < 11 || (msg[0] != kindVideo && msg[0] != kindSound) {
		return false
	}
	us := int64(binary.BigEndian.Uint64(msg[2:10]))
	payload := msg[10:]

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasBase {
		s.base, s.hasBase = us-1_000_000, true // start the stream clock at 1 s
	}
	smp := sample{video: msg[0] == kindVideo, key: msg[1] == 1, pts: (us - s.base) * 90 / 1000}
	if smp.video {
		var au h264.AnnexB
		if err := au.Unmarshal(payload); err != nil {
			return true // a broken frame: skip it
		}
		smp.data = au
	} else {
		smp.data = [][]byte{payload}
	}

	for v := range s.viewers {
		if v.waitKey {
			if !(smp.video && smp.key) {
				continue // still skipping to the next keyframe
			}
			v.waitKey = false
		}
		select {
		case v.ch <- smp:
		default:
			v.waitKey = true // this viewer fell behind: drop and resume at the next keyframe
		}
	}
	return true
}

func (s *liveStream) addViewer() *viewer {
	v := &viewer{ch: make(chan sample, 300), waitKey: true, since: time.Now()}
	v.firstPTS.Store(-1)
	s.mu.Lock()
	s.viewers[v] = true
	s.mu.Unlock()
	return v
}

// newestViewer is the most recently connected TV video player, or nil.
func (s *liveStream) newestViewer() *viewer {
	s.mu.Lock()
	defer s.mu.Unlock()
	var newest *viewer
	for v := range s.viewers {
		if newest == nil || v.since.After(newest.since) {
			newest = v
		}
	}
	return newest
}

func (s *liveStream) removeViewer(v *viewer) {
	s.mu.Lock()
	delete(s.viewers, v)
	s.mu.Unlock()
}

// reset forgets the clock, so the next sharing session starts fresh.
func (s *liveStream) reset() {
	s.mu.Lock()
	s.hasBase = false
	for v := range s.viewers {
		v.waitKey = true
	}
	s.mu.Unlock()
}

// nullPackets are MPEG-TS "nothing" packets (PID 0x1FFF), which every player
// reads and throws away. We use them to keep the data rate steady (see handleLive).
var nullPackets = func() []byte {
	const n = 64
	b := make([]byte, 188*n)
	for i := range b {
		b[i] = 0xFF
	}
	for i := 0; i < n; i++ {
		copy(b[i*188:], []byte{0x47, 0x1F, 0xFF, 0x10})
	}
	return b
}()

// countingWriter counts the bytes that go out to the TV.
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// handleLive serves /live/<code>.ts: the room's live stream as MPEG-TS, and
// /live/<code>.json: how much video the newest TV player connection has received.
func handleLive(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	info := strings.HasSuffix(name, ".json")
	code := strings.TrimSuffix(strings.TrimSuffix(name, ".ts"), ".json")
	mu.Lock()
	rm := rooms[code]
	mu.Unlock()
	if rm == nil {
		http.NotFound(w, r)
		return
	}
	if info {
		handleLiveInfo(w, rm)
		return
	}

	note := fmt.Sprintf("live video asked for: %s %s, Range %q, player %q", r.Method, r.URL.Path, r.Header.Get("Range"), r.UserAgent())
	probeNote(r.RemoteAddr, note)

	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "no-cache")
	if r.Method == http.MethodHead { // a player only checking what's there: headers, no endless body
		return
	}
	flusher, _ := w.(http.Flusher)

	videoTrack := &mpegts.Track{Codec: &mpegts.CodecH264{}}
	soundTrack := &mpegts.Track{Codec: &mpegts.CodecMPEG4Audio{Config: mpeg4audio.Config{
		Type: mpeg4audio.ObjectTypeAACLC, SampleRate: 48000, ChannelConfig: 2,
	}}}
	sentBytes := &countingWriter{w: w}
	out := bufio.NewWriterSize(sentBytes, 64<<10)
	ts := mpegts.NewWriter(out, []*mpegts.Track{videoTrack, soundTrack})
	if err := ts.Initialize(); err != nil {
		return
	}

	v := rm.stream.addViewer()
	defer rm.stream.removeViewer(v)
	started := time.Now()
	defer func() {
		probeNote(r.RemoteAddr, fmt.Sprintf("live video connection closed after %.1f s (%s)", time.Since(started).Seconds(), r.UserAgent()))
	}()
	log.Printf("room %s: TV video player connected (%s)", code, r.UserAgent())
	defer log.Printf("room %s: TV video player left", code)

	// A steady data rate. The JVC's TV-style player (GStreamer) judges its reserve
	// by the amount of DATA waiting, not by seconds. When the laptop screen stands
	// still, the video shrinks to ~2 Mbit/s, the player thinks it is running out,
	// and stops for seconds to refill. So we top the stream up to a steady
	// 10 Mbit/s with null packets, like TV broadcasts do. This also keeps the
	// connection alive while the laptop skips ahead (the JVC's players give up
	// with a "network error" after a few seconds without any data).
	const padRate = 10_000_000 / 8 // bytes per second
	pad := time.NewTicker(20 * time.Millisecond)
	defer pad.Stop()
	padStart, padBase := time.Now(), sentBytes.n

	for {
		select {
		case <-r.Context().Done():
			return
		case <-pad.C:
			missing := padBase + int64(time.Since(padStart).Seconds()*padRate) - sentBytes.n
			if missing > padRate/2 || missing < -padRate/4 {
				// Far behind (the network was slow for a moment: don't burst) or far
				// ahead (a burst of big frames: don't save it up): count afresh from now.
				padStart, padBase = time.Now(), sentBytes.n
				continue
			}
			if missing < 188 {
				continue
			}
			for missing >= 188 {
				chunk := nullPackets[:min(len(nullPackets), int(missing/188)*188)]
				if _, err := out.Write(chunk); err != nil {
					return
				}
				missing -= int64(len(chunk))
			}
			if err := out.Flush(); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		case smp := <-v.ch:
			var err error
			if smp.video {
				if v.firstPTS.Load() < 0 {
					v.firstPTS.Store(smp.pts)
				}
				v.lastPTS.Store(smp.pts)
				err = ts.WriteH264(videoTrack, smp.pts, smp.pts, smp.data)
			} else {
				err = ts.WriteMPEG4Audio(soundTrack, smp.pts, smp.data)
			}
			if err == nil {
				err = out.Flush()
			}
			if err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

// handleLiveInfo tells a TV page how much video its player connection has
// received: sentMs = newest minus first frame time. A TV player that reports
// only its play position (like the OIPF TV-style player) can then compute
// how far behind live it is: sentMs - playPosition.
func handleLiveInfo(w http.ResponseWriter, rm *room) {
	w.Header().Set("Cache-Control", "no-cache")
	v := rm.stream.newestViewer()
	if v == nil || v.firstPTS.Load() < 0 {
		writeJSON(w, http.StatusOK, map[string]any{"sentMs": -1})
		return
	}
	first, last := v.firstPTS.Load(), v.lastPTS.Load()
	writeJSON(w, http.StatusOK, map[string]any{
		"sentMs":      (last - first) / 90,
		"firstMs":     first / 90,
		"lastMs":      last / 90,
		"connectedMs": time.Since(v.since).Milliseconds(),
	})
}
