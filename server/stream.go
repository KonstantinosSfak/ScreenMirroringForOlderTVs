package main

import (
	"bufio"
	"encoding/binary"
	"log"
	"net/http"
	"strings"
	"sync"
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
	v := &viewer{ch: make(chan sample, 300), waitKey: true}
	s.mu.Lock()
	s.viewers[v] = true
	s.mu.Unlock()
	return v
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
// reads and throws away. We send a few when no video has gone out for a while.
var nullPackets = func() []byte {
	const n = 7
	b := make([]byte, 188*n)
	for i := range b {
		b[i] = 0xFF
	}
	for i := 0; i < n; i++ {
		copy(b[i*188:], []byte{0x47, 0x1F, 0xFF, 0x10})
	}
	return b
}()

// handleLive serves /live/<code>.ts: the room's live stream as MPEG-TS.
func handleLive(w http.ResponseWriter, r *http.Request) {
	code := strings.TrimSuffix(r.PathValue("name"), ".ts")
	mu.Lock()
	rm := rooms[code]
	mu.Unlock()
	if rm == nil {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)

	videoTrack := &mpegts.Track{Codec: &mpegts.CodecH264{}}
	soundTrack := &mpegts.Track{Codec: &mpegts.CodecMPEG4Audio{Config: mpeg4audio.Config{
		Type: mpeg4audio.ObjectTypeAACLC, SampleRate: 48000, ChannelConfig: 2,
	}}}
	out := bufio.NewWriterSize(w, 64<<10)
	ts := mpegts.NewWriter(out, []*mpegts.Track{videoTrack, soundTrack})
	if err := ts.Initialize(); err != nil {
		return
	}

	v := rm.stream.addViewer()
	defer rm.stream.removeViewer(v)
	log.Printf("room %s: TV video player connected (%s)", code, r.UserAgent())
	defer log.Printf("room %s: TV video player left", code)

	// Keep the connection alive when no video comes for a while (for example
	// while the laptop skips ahead to catch up): the JVC's player gives up with a
	// "network error" after a few seconds of silence and never tries again.
	keepAlive := time.NewTicker(250 * time.Millisecond)
	defer keepAlive.Stop()
	lastWrite := time.Now()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepAlive.C:
			if time.Since(lastWrite) < 250*time.Millisecond {
				continue
			}
			if _, err := out.Write(nullPackets); err != nil {
				return
			}
			if err := out.Flush(); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
			lastWrite = time.Now()
		case smp := <-v.ch:
			var err error
			if smp.video {
				err = ts.WriteH264(videoTrack, smp.pts, smp.pts, smp.data)
			} else {
				err = ts.WriteMPEG4Audio(soundTrack, smp.pts, smp.data)
			}
			if err == nil {
				err = out.Flush()
			}
			lastWrite = time.Now()
			if err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}
